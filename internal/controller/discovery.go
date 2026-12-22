package controller

import (
	"context"
	"fmt"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/akam1o/pve-routed/internal/config"
	"github.com/akam1o/pve-routed/internal/frr"
	"github.com/akam1o/pve-routed/internal/model"
	"github.com/akam1o/pve-routed/internal/ownership"
	"github.com/akam1o/pve-routed/internal/proxmox"
	"github.com/akam1o/pve-routed/internal/sourceguard"
)

// ExcludedNIC records why a NIC was not managed.
type ExcludedNIC struct {
	VMID   int
	NIC    int
	Node   string
	Reason string
}

// Discovery is the result of a read-only inventory pass.
type Discovery struct {
	LocalNode    string
	VMs          []model.VM
	Observations []ownership.Observation
	Excluded     []ExcludedNIC
	Complete     bool
	Errors       []string
}

// InventoryCache caches per-VM config/status responses so event-driven passes
// only refetch the target VM. A full cluster resource list is still fetched on
// every pass.
type InventoryCache struct {
	mu        sync.Mutex
	vms       map[int]model.VM
	fetchedAt map[int]time.Time
}

func NewInventoryCache() *InventoryCache {
	return &InventoryCache{vms: map[int]model.VM{}, fetchedAt: map[int]time.Time{}}
}

// ResolveLocalNode resolves proxmox.node=auto to the local hostname.
func ResolveLocalNode(cfg *config.Config) (string, error) {
	if cfg.Proxmox.Node != "" && cfg.Proxmox.Node != "auto" {
		return cfg.Proxmox.Node, nil
	}
	h, err := os.Hostname()
	if err != nil {
		return "", err
	}
	if i := strings.IndexByte(h, '.'); i >= 0 {
		h = h[:i]
	}
	return h, nil
}

// Discover reads the full cluster inventory.
func Discover(ctx context.Context, client *proxmox.Client, cfg *config.Config, localNode string) Discovery {
	return discover(ctx, client, cfg, localNode, nil, nil, true, time.Now())
}

// DiscoverCached reads the cluster inventory, refetching only target VMs when
// the cache is otherwise valid. A nil cache or full=true fetches everything.
func DiscoverCached(
	ctx context.Context,
	client *proxmox.Client,
	cfg *config.Config,
	localNode string,
	cache *InventoryCache,
	targets map[int]bool,
	full bool,
	now time.Time,
) Discovery {
	return discover(ctx, client, cfg, localNode, cache, targets, full, now)
}

func discover(
	ctx context.Context,
	client *proxmox.Client,
	cfg *config.Config,
	localNode string,
	cache *InventoryCache,
	targets map[int]bool,
	full bool,
	now time.Time,
) Discovery {
	if now.IsZero() {
		now = time.Now()
	}
	d := Discovery{LocalNode: localNode, Complete: true}
	resources, err := client.ClusterResources(ctx)
	if err != nil {
		d.Complete = false
		d.Errors = append(d.Errors, "cluster/resources: "+err.Error())
		return d
	}
	vms := make([]proxmox.ClusterResource, 0, len(resources))
	resourceByVMID := map[int]proxmox.ClusterResource{}
	for _, r := range resources {
		if r.Type != "qemu" && !strings.HasPrefix(r.ID, "qemu/") {
			continue
		}
		if r.VMID == 0 || r.Node == "" {
			d.Complete = false
			d.Errors = append(d.Errors, fmt.Sprintf("resource %q has no vmid/node", r.ID))
			continue
		}
		vms = append(vms, r)
		resourceByVMID[r.VMID] = r
	}
	sort.Slice(vms, func(i, j int) bool { return vms[i].VMID < vms[j].VMID })

	ttl := cfg.Reconcile.ConfigCacheTTL.Std()
	if ttl <= 0 {
		ttl = 10 * time.Second
	}

	var cachedVMs map[int]model.VM
	var cachedAt map[int]time.Time
	if cache != nil && !full {
		cache.mu.Lock()
		cachedVMs = make(map[int]model.VM, len(cache.vms))
		for k, v := range cache.vms {
			cachedVMs[k] = v
		}
		cachedAt = make(map[int]time.Time, len(cache.fetchedAt))
		for k, v := range cache.fetchedAt {
			cachedAt[k] = v
		}
		cache.mu.Unlock()
	}

	toFetch := make([]proxmox.ClusterResource, 0, len(vms))
	resultVMs := make(map[int]model.VM, len(vms))
	for _, r := range vms {
		if cache == nil || full || targets[r.VMID] {
			toFetch = append(toFetch, r)
			continue
		}
		vm, ok := cachedVMs[r.VMID]
		at := cachedAt[r.VMID]
		if !ok || now.Sub(at) > ttl || vm.Node != r.Node || (r.Status != "" && vm.Status != r.Status) {
			toFetch = append(toFetch, r)
			continue
		}
		resultVMs[r.VMID] = vm
	}

	type result struct {
		vm  model.VM
		err error
	}
	results := make([]result, len(toFetch))
	limit := cfg.Events.APIConcurrency
	if limit <= 0 {
		limit = 8
	}
	sem := make(chan struct{}, limit)
	var wg sync.WaitGroup
	for i := range toFetch {
		i := i
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			r := toFetch[i]
			rawCfg, err := client.VMConfig(ctx, r.Node, r.VMID)
			if err != nil {
				results[i] = result{err: fmt.Errorf("vmid %d config: %w", r.VMID, err)}
				return
			}
			st, err := client.VMStatus(ctx, r.Node, r.VMID)
			if err != nil {
				results[i] = result{err: fmt.Errorf("vmid %d status: %w", r.VMID, err)}
				return
			}
			vm, err := proxmox.ParseVM(r.VMID, r.Node, rawCfg, st)
			if err != nil {
				results[i] = result{err: fmt.Errorf("vmid %d parse: %w", r.VMID, err)}
				return
			}
			results[i] = result{vm: vm}
		}()
	}
	wg.Wait()

	fetchedOK := map[int]model.VM{}
	failed := map[int]bool{}
	for i, r := range results {
		if r.err != nil {
			d.Complete = false
			d.Errors = append(d.Errors, r.err.Error())
			failed[toFetch[i].VMID] = true
			continue
		}
		resultVMs[r.vm.VMID] = r.vm
		fetchedOK[r.vm.VMID] = r.vm
	}

	// Update the cache: add successful fetches, remove VMs that vanished or
	// failed so the next pass retries them.
	if cache != nil {
		cache.mu.Lock()
		for vmid, vm := range fetchedOK {
			cache.vms[vmid] = vm
			cache.fetchedAt[vmid] = now
		}
		for vmid := range failed {
			delete(cache.vms, vmid)
			delete(cache.fetchedAt, vmid)
		}
		for vmid := range cache.vms {
			if _, ok := resourceByVMID[vmid]; !ok {
				delete(cache.vms, vmid)
				delete(cache.fetchedAt, vmid)
			}
		}
		cache.mu.Unlock()
	}

	// Stable order by VMID.
	ordered := make([]model.VM, 0, len(resultVMs))
	for _, vm := range resultVMs {
		ordered = append(ordered, vm)
	}
	sort.Slice(ordered, func(i, j int) bool { return ordered[i].VMID < ordered[j].VMID })

	for _, vm := range ordered {
		d.VMs = append(d.VMs, vm)
		for _, nic := range vm.SortedNICs() {
			reason := nic.ExcludeReason
			if reason == "" {
				reason = validateNIC(cfg, nic)
			}
			if reason != "" {
				d.Excluded = append(d.Excluded, ExcludedNIC{VMID: vm.VMID, NIC: nic.Index, Node: vm.Node, Reason: reason})
				continue
			}
			d.Observations = append(d.Observations, ownership.Observation{
				VMID: vm.VMID, NIC: nic.Index, Node: vm.Node, MAC: nic.Net.MAC,
				Bridge: nic.Net.Bridge, IP: nic.IP.IP, Digest: vm.Digest,
				Uptime: vm.Uptime, Status: vm.Status, QMPStatus: vm.QMPStatus, Lock: vm.Lock,
			})
		}
	}
	return d
}

func validateNIC(cfg *config.Config, nic model.NIC) string {
	netCfg, ok := cfg.Network(nic.Net.Bridge)
	if !ok {
		return "bridge not managed"
	}
	if !netCfg.ContainsFixedIP(nic.IP.IP) {
		return "fixed ip outside fixed pools"
	}
	if netCfg.IsExcluded(nic.IP.IP) {
		return "fixed ip is excluded/reserved"
	}
	if nic.IP.HasGW && netCfg.Gateway.IsValid() && nic.IP.Gateway != netCfg.Gateway {
		return fmt.Sprintf("gateway %s does not match %s", nic.IP.Gateway, netCfg.Gateway)
	}
	return ""
}

// ReconcileResult is one read-only reconciliation result.
type ReconcileResult struct {
	Discovery   Discovery
	Ownership   ownership.Result
	Owners      []frr.Owner
	Desired     frr.Desired
	SourceGuard []sourceguard.Policy
}

// Evaluate runs ownership evaluation over a discovery result.
func Evaluate(cfg *config.Config, d Discovery, previous map[ownership.RecordKey]ownership.Record, now time.Time) ReconcileResult {
	r := ownership.Evaluate(d.LocalNode, d.Observations, previous, d.Complete, now)
	tagsByVM := map[int][]string{}
	for _, vm := range d.VMs {
		tagsByVM[vm.VMID] = vm.Tags
	}
	owners := make([]frr.Owner, 0)
	for _, dec := range r.Decisions {
		if dec.Outcome != ownership.OutcomeAdvertise && dec.Outcome != ownership.OutcomeKeep {
			continue
		}
		owners = append(owners, frr.Owner{
			VMID: dec.VMID, NIC: dec.NIC, Bridge: dec.Bridge, MAC: dec.MAC,
			IP: dec.IP, Tags: tagsByVM[dec.VMID],
		})
	}
	return ReconcileResult{
		Discovery:   d,
		Ownership:   r,
		Owners:      owners,
		Desired:     frr.BuildDesired(cfg, owners),
		SourceGuard: sourceguard.FromConfig(cfg),
	}
}
