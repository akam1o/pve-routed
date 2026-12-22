package controller

import (
	"context"
	"fmt"
	"os"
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

// Discover reads the cluster inventory and builds ownership observations.
// A single failed API call marks the pass incomplete; callers must not treat
// missing observations as stopped VMs in that case.
func Discover(ctx context.Context, client *proxmox.Client, cfg *config.Config, localNode string) Discovery {
	d := Discovery{LocalNode: localNode, Complete: true}
	resources, err := client.ClusterResources(ctx)
	if err != nil {
		d.Complete = false
		d.Errors = append(d.Errors, "cluster/resources: "+err.Error())
		return d
	}
	vms := make([]proxmox.ClusterResource, 0, len(resources))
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
	}

	type result struct {
		vm  model.VM
		err error
	}
	results := make([]result, len(vms))
	limit := cfg.Events.APIConcurrency
	if limit <= 0 {
		limit = 8
	}
	sem := make(chan struct{}, limit)
	var wg sync.WaitGroup
	for i := range vms {
		i := i
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			r := vms[i]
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

	for _, r := range results {
		if r.err != nil {
			d.Complete = false
			d.Errors = append(d.Errors, r.err.Error())
			continue
		}
		vm := r.vm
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
	if !netCfg.FixedPool.Contains(nic.IP.IP) {
		return "fixed ip outside fixed_pool"
	}
	if netCfg.Excluded[nic.IP.IP] {
		return "fixed ip is excluded/reserved"
	}
	if nic.IP.HasGW && nic.IP.Gateway != netCfg.Gateway {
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
