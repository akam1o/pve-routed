package controller

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/akam1o/pve-routed/internal/config"
	"github.com/akam1o/pve-routed/internal/ownership"
	"github.com/akam1o/pve-routed/internal/proxmox"
)

type simVM struct {
	VMID     int
	Node     string
	Status   string
	QMP      string
	Lock     string
	Uptime   int64
	Net      string
	IPConfig string
	Tags     string
}

type simCluster struct {
	mu  sync.Mutex
	vms map[int]*simVM
}

func (c *simCluster) set(vm *simVM) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.vms[vm.VMID] = vm
}

func (c *simCluster) get(vmid int) *simVM {
	c.mu.Lock()
	defer c.mu.Unlock()
	v := *c.vms[vmid]
	return &v
}

func (c *simCluster) handler(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	defer c.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	switch {
	case r.URL.Path == "/api2/json/cluster/resources":
		var out []map[string]any
		for _, vm := range c.vms {
			out = append(out, map[string]any{
				"id": "qemu/" + strconv.Itoa(vm.VMID), "type": "qemu", "vmid": vm.VMID,
				"node": vm.Node, "status": vm.Status,
			})
		}
		_ = json.NewEncoder(w).Encode(out)
	case strings.HasPrefix(r.URL.Path, "/api2/json/nodes/"):
		parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/api2/json/nodes/"), "/")
		if len(parts) < 4 || parts[1] != "qemu" {
			http.NotFound(w, r)
			return
		}
		node := parts[0]
		vmid, err := strconv.Atoi(parts[2])
		if err != nil {
			http.NotFound(w, r)
			return
		}
		vm := c.vms[vmid]
		if vm == nil || vm.Node != node {
			http.NotFound(w, r)
			return
		}
		if strings.HasSuffix(r.URL.Path, "/config") {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"net0": vm.Net, "ipconfig0": vm.IPConfig, "tags": vm.Tags,
				"digest": "digest-" + strconv.Itoa(vm.VMID),
			})
			return
		}
		if strings.HasSuffix(r.URL.Path, "/status/current") {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"vmid": vm.VMID, "status": vm.Status, "qmpstatus": vm.QMP,
				"pid": 1000 + vm.VMID, "uptime": vm.Uptime, "lock": vm.Lock,
			})
			return
		}
		http.NotFound(w, r)
	default:
		http.NotFound(w, r)
	}
}

func newAcceptanceCluster(t *testing.T) (*config.Config, *proxmox.Client, *simCluster) {
	t.Helper()
	cluster := &simCluster{vms: map[int]*simVM{}}
	srv := httptest.NewServer(http.HandlerFunc(cluster.handler))
	t.Cleanup(srv.Close)
	cfg, err := config.Load([]byte(controllerConfig))
	if err != nil {
		t.Fatal(err)
	}
	tokenPath := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenPath, []byte("root@pam!pve-routed=secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	client, err := proxmox.NewClient(srv.URL, tokenPath, "")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Proxmox.Endpoint = srv.URL
	return cfg, client, cluster
}

func runNodePass(t *testing.T, cfg *config.Config, client *proxmox.Client, node string, runner *fakeRunner, prev map[ownership.RecordKey]ownership.Record) (PassResult, map[ownership.RecordKey]ownership.Record) {
	t.Helper()
	res, err := RunPass(context.Background(), cfg, client, runner, node, prev, PassOptions{Active: true, Now: time.Now()})
	if err != nil {
		t.Fatalf("node %s pass: %v", node, err)
	}
	return res, res.Evaluation.Ownership.Records
}

func TestAcceptanceMigrationHAAndReload(t *testing.T) {
	cfg, client, cluster := newAcceptanceCluster(t)
	baseVM := func(node string) *simVM {
		return &simVM{
			VMID: 201, Node: node, Status: "running", QMP: "running", Uptime: 100,
			Net:      "virtio=BC:24:11:AA:CC:01,bridge=vmbr_bgp",
			IPConfig: "ip=10.66.100.21/32,gw=10.66.100.1",
			Tags:     "bgp-peer",
		}
	}
	cluster.set(baseVM("n1"))
	r1, r2 := &fakeRunner{}, &fakeRunner{}
	var p1, p2 map[ownership.RecordKey]ownership.Record

	_, p1 = runNodePass(t, cfg, client, "n1", r1, p1)
	_, p2 = runNodePass(t, cfg, client, "n2", r2, p2)
	if !hasLine(r1.running, "ip route 10.66.100.21/32 vmbr_bgp tag 42000") ||
		!hasLine(r1.running, "neighbor 10.66.100.21 peer-group PVE-VM") {
		t.Fatalf("n1 did not advertise: %s", r1.running)
	}
	if strings.TrimSpace(r2.running) != "" {
		t.Fatalf("n2 unexpectedly advertised: %s", r2.running)
	}

	// Live migration: source holds ownership while PVE reports migrate lock.
	vm := baseVM("n1")
	vm.Lock = "migrate"
	cluster.set(vm)
	_, p1 = runNodePass(t, cfg, client, "n1", r1, p1)
	if !hasLine(r1.running, "ip route 10.66.100.21/32") {
		t.Fatalf("n1 dropped route during migration: %s", r1.running)
	}

	// Migration completes on n2; n1 withdraws and n2 advertises.
	cluster.set(baseVM("n2"))
	_, p1 = runNodePass(t, cfg, client, "n1", r1, p1)
	_, p2 = runNodePass(t, cfg, client, "n2", r2, p2)
	if hasLine(r1.running, "ip route 10.66.100.21/32") {
		t.Fatalf("n1 still has route after migration: %s", r1.running)
	}
	if !hasLine(r2.running, "ip route 10.66.100.21/32") ||
		!hasLine(r2.running, "neighbor 10.66.100.21 peer-group PVE-VM") {
		t.Fatalf("n2 did not advertise after migration: %s", r2.running)
	}

	// FRR reload on n2 loses dynamic config; next pass re-applies it.
	r2.running = ""
	_, p2 = runNodePass(t, cfg, client, "n2", r2, p2)
	if !hasLine(r2.running, "ip route 10.66.100.21/32") {
		t.Fatalf("n2 did not recover after FRR reload: %s", r2.running)
	}

	// HA restart: VM stops on n2, starts on n1.
	stopped := baseVM("n2")
	stopped.Status = "stopped"
	stopped.QMP = "stopped"
	cluster.set(stopped)
	_, p2 = runNodePass(t, cfg, client, "n2", r2, p2)
	if hasLine(r2.running, "ip route 10.66.100.21/32") {
		t.Fatalf("n2 did not withdraw on stop: %s", r2.running)
	}
	cluster.set(baseVM("n1"))
	_, p1 = runNodePass(t, cfg, client, "n1", r1, p1)
	if !hasLine(r1.running, "ip route 10.66.100.21/32") {
		t.Fatalf("n1 did not advertise after HA restart: %s", r1.running)
	}
}

func TestAcceptanceDuplicateFirstWinsAcrossNodes(t *testing.T) {
	cfg, client, cluster := newAcceptanceCluster(t)
	cluster.set(&simVM{
		VMID: 101, Node: "n1", Status: "running", QMP: "running", Uptime: 200,
		Net: "virtio=BC:24:11:AA:BB:01,bridge=vmbr_bgp", IPConfig: "ip=10.66.100.11/32,gw=10.66.100.1",
	})
	cluster.set(&simVM{
		VMID: 102, Node: "n2", Status: "running", QMP: "running", Uptime: 100,
		Net: "virtio=BC:24:11:AA:BB:02,bridge=vmbr_bgp", IPConfig: "ip=10.66.100.11/32,gw=10.66.100.1",
	})
	r1, r2 := &fakeRunner{}, &fakeRunner{}
	var p1, p2 map[ownership.RecordKey]ownership.Record
	_, p1 = runNodePass(t, cfg, client, "n1", r1, p1)
	_, p2 = runNodePass(t, cfg, client, "n2", r2, p2)
	if !hasLine(r1.running, "ip route 10.66.100.11/32") {
		t.Fatalf("n1 should win duplicate: %s", r1.running)
	}
	if hasLine(r2.running, "ip route 10.66.100.11/32") {
		t.Fatalf("n2 must not advertise duplicate: %s", r2.running)
	}
	// n1 stops; n2 acquires on the next pass.
	vm101 := cluster.get(101)
	vm101.Status = "stopped"
	vm101.QMP = "stopped"
	cluster.set(vm101)
	_, p1 = runNodePass(t, cfg, client, "n1", r1, p1)
	_, p2 = runNodePass(t, cfg, client, "n2", r2, p2)
	if hasLine(r1.running, "ip route 10.66.100.11/32") {
		t.Fatalf("n1 did not withdraw duplicate: %s", r1.running)
	}
	if !hasLine(r2.running, "ip route 10.66.100.11/32") {
		t.Fatalf("n2 did not acquire after n1 stopped: %s", r2.running)
	}
}

func hasLine(s, prefix string) bool {
	for _, line := range strings.Split(s, "\n") {
		t := strings.TrimSpace(line)
		if t == prefix || strings.HasPrefix(t, prefix+" ") {
			return true
		}
	}
	return false
}
