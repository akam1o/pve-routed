package controller

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/akam1o/pve-routed/internal/config"
	"github.com/akam1o/pve-routed/internal/ownership"
	"github.com/akam1o/pve-routed/internal/proxmox"
)

const controllerConfig = `
mode: dry-run
proxmox:
  node: n1
  endpoint: http://example.invalid
  token_file: /tmp/token
  ca_file: /tmp/ca
events:
  api_concurrency: 4
frr:
  asn: 65101
  vtysh: /usr/bin/vtysh
  timeout: 3s
  static_tag: 42000
networks:
  - bridge: vmbr_bgp
    gateway: 10.66.100.1
    fixed_pool: 10.66.100.0/24
    excluded_addresses: [10.66.100.0, 10.66.100.1, 10.66.100.255]
    source_accept_ranges: [10.66.100.0/24, 10.66.101.0/24]
    bgp:
      tag: bgp-peer
      peer_group: PVE-VM
      local_as: 65200
      remote_as: 65300
      vip_pool: 10.66.101.0/24
`

func TestDiscoverAndDuplicate(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/cluster/resources":
			_, _ = w.Write([]byte(`[
				{"id":"qemu/101","type":"qemu","vmid":101,"node":"n1"},
				{"id":"qemu/102","type":"qemu","vmid":102,"node":"n1"}
			]`))
		case "/nodes/n1/qemu/101/config":
			_, _ = w.Write([]byte(`{"net0":"virtio=BC:24:11:AA:BB:01,bridge=vmbr_bgp","ipconfig0":"ip=10.66.100.11/32,gw=10.66.100.1","digest":"d101"}`))
		case "/nodes/n1/qemu/101/status/current":
			_, _ = w.Write([]byte(`{"vmid":101,"status":"running","qmpstatus":"running","pid":101,"uptime":200}`))
		case "/nodes/n1/qemu/102/config":
			_, _ = w.Write([]byte(`{"net0":"virtio=BC:24:11:AA:BB:02,bridge=vmbr_bgp","ipconfig0":"ip=10.66.100.11/32,gw=10.66.100.1","digest":"d102"}`))
		case "/nodes/n1/qemu/102/status/current":
			_, _ = w.Write([]byte(`{"vmid":102,"status":"running","qmpstatus":"running","pid":102,"uptime":100}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	tokenPath := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenPath, []byte("root@pam!pve-routed=secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load([]byte(controllerConfig))
	if err != nil {
		t.Fatal(err)
	}
	cfg.Proxmox.Endpoint = srv.URL
	client, err := proxmox.NewClient(cfg.Proxmox.Endpoint, tokenPath, "")
	if err != nil {
		t.Fatal(err)
	}
	d := Discover(context.Background(), client, cfg, "n1")
	if !d.Complete || len(d.Observations) != 2 {
		t.Fatalf("discovery complete=%v obs=%d errors=%v", d.Complete, len(d.Observations), d.Errors)
	}
	res := Evaluate(cfg, d, nil, time.Now())
	byVM := map[int]ownership.Outcome{}
	for _, dec := range res.Ownership.Decisions {
		byVM[dec.VMID] = dec.Outcome
	}
	if byVM[101] != ownership.OutcomeAdvertise || byVM[102] != ownership.OutcomeDuplicate {
		t.Fatalf("outcomes = %v", byVM)
	}
	if len(res.Desired.Peers) != 0 {
		t.Fatalf("no BGP peer expected without tag: %+v", res.Desired.Peers)
	}
	if len(res.Desired.StaticRoutes) != 1 {
		t.Fatalf("expected one static route, got %d", len(res.Desired.StaticRoutes))
	}
}
