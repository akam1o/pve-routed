package frr

import (
	"net/netip"
	"os"
	"strings"
	"testing"

	"github.com/akam1o/pve-routed/internal/config"
)

const testConfig = `
mode: dry-run
proxmox:
  node: auto
  endpoint: https://pve01.example.invalid:8006
  token_file: /tmp/token
  ca_file: /tmp/ca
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
bgp_peers:
  - vmid: 201
    nic: net0
    allowed_prefixes: [10.66.101.100/32]
    maximum_prefix: 1
`

func mustConfig(t *testing.T) *config.Config {
	t.Helper()
	cfg, err := config.Load([]byte(testConfig))
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func TestBuildDesiredStaticAndPeer(t *testing.T) {
	cfg := mustConfig(t)
	owners := []Owner{
		{VMID: 101, NIC: 0, Bridge: "vmbr_bgp", MAC: "bc:24:11:aa:bb:01", IP: netip.MustParseAddr("10.66.100.11")},
		{VMID: 201, NIC: 0, Bridge: "vmbr_bgp", MAC: "bc:24:11:aa:cc:01", IP: netip.MustParseAddr("10.66.100.21"), Tags: []string{"bgp-peer", "bgp-peer"}},
	}
	d := BuildDesired(cfg, owners)
	if len(d.StaticRoutes) != 2 || len(d.Networks) != 2 {
		t.Fatalf("static=%d network=%d", len(d.StaticRoutes), len(d.Networks))
	}
	if _, ok := d.Peers["10.66.100.21"]; !ok {
		t.Fatalf("missing peer: %+v", d.Peers)
	}
	if _, ok := d.Peers["10.66.100.11"]; ok {
		t.Fatal("VM 101 must not have a BGP peer")
	}
	if p := d.Peers["10.66.100.21"]; p.Description != "pve-routed-vm201-net0" || p.MaximumPrefix != 1 {
		t.Fatalf("peer = %+v", p)
	}
}

func TestDiffFromEmptyAndRoundTrip(t *testing.T) {
	cfg := mustConfig(t)
	d := BuildDesired(cfg, []Owner{
		{VMID: 201, NIC: 0, Bridge: "vmbr_bgp", MAC: "bc:24:11:aa:cc:01", IP: netip.MustParseAddr("10.66.100.21"), Tags: []string{"bgp-peer"}},
	})
	plan := Diff(EmptyCurrent(), d, cfg)
	joined := strings.Join(plan.Lines, "\n")
	for _, want := range []string{
		"ip route 10.66.100.21/32 vmbr_bgp tag 42000",
		"network 10.66.100.21/32",
		"ip prefix-list PVER-201-0 seq 10 permit 10.66.101.100/32",
		"route-map PVER-201-0 permit 10",
		"neighbor 10.66.100.21 peer-group PVE-VM",
		"neighbor 10.66.100.21 description pve-routed-vm201-net0",
		"neighbor 10.66.100.21 route-map PVER-201-0 in",
		"neighbor 10.66.100.21 maximum-prefix 1",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("plan missing %q:\n%s", want, joined)
		}
	}
	// Order: static route before network before policy before neighbor.
	checkOrder(t, joined, "ip route 10.66.100.21/32", "network 10.66.100.21/32")
	checkOrder(t, joined, "network 10.66.100.21/32", "ip prefix-list PVER-201-0")
	checkOrder(t, joined, "ip prefix-list PVER-201-0", "neighbor 10.66.100.21 peer-group")

	// Simulate the applied running config and check that no diff remains.
	running := renderForTest(cfg, d)
	cur := ParseRunningConfig(running, cfg)
	if len(cur.Peers) != 1 || len(cur.Networks) != 1 || len(cur.StaticRoutes) != 1 || len(cur.Policies) != 1 {
		t.Fatalf("parsed current = %+v", cur)
	}
	plan2 := Diff(cur, d, cfg)
	if len(plan2.Lines) != 0 {
		t.Fatalf("expected empty diff, got:\n%s", strings.Join(plan2.Lines, "\n"))
	}
}

func TestDiffRemovalOrder(t *testing.T) {
	cfg := mustConfig(t)
	d := BuildDesired(cfg, []Owner{
		{VMID: 201, NIC: 0, Bridge: "vmbr_bgp", MAC: "bc:24:11:aa:cc:01", IP: netip.MustParseAddr("10.66.100.21"), Tags: []string{"bgp-peer"}},
	})
	cur := ParseRunningConfig(renderForTest(cfg, d), cfg)
	plan := Diff(cur, NewDesired(), cfg)
	joined := strings.Join(plan.Lines, "\n")
	checkOrder(t, joined, "no neighbor 10.66.100.21", "no network 10.66.100.21/32")
	checkOrder(t, joined, "no network 10.66.100.21/32", "no route-map PVER-201-0")
	checkOrder(t, joined, "no route-map PVER-201-0", "no ip prefix-list PVER-201-0")
	checkOrder(t, joined, "no ip prefix-list PVER-201-0", "no ip route 10.66.100.21/32 vmbr_bgp tag 42000")
}

func TestParseRealFRR10RunningConfig(t *testing.T) {
	cfg := mustConfig(t)
	b, err := os.ReadFile("testdata/running-config.txt")
	if err != nil {
		t.Fatal(err)
	}
	cur := ParseRunningConfig(string(b), cfg)
	if len(cur.StaticRoutes) != 1 || len(cur.Networks) != 1 || len(cur.Peers) != 1 || len(cur.Policies) != 1 {
		t.Fatalf("parsed current = %+v", cur)
	}
	if _, ok := cur.Networks["10.66.100.21/32"]; !ok {
		t.Fatalf("networks = %+v", cur.Networks)
	}
	if _, ok := cur.Networks["10.66.12.38/32"]; ok {
		t.Fatal("base host network was adopted")
	}
	p := cur.Peers["10.66.100.21"]
	if p.Description != "pve-routed-vm201-net0" || p.MaximumPrefix != 1 || p.PeerGroup != "PVE-VM" {
		t.Fatalf("peer = %+v", p)
	}
}

func TestParseIgnoresBaseConfig(t *testing.T) {
	cfg := mustConfig(t)
	running := `
router bgp 65101
 bgp router-id 10.66.12.38
 address-family ipv4 unicast
  network 10.66.12.38/32
 exit-address-family
!
ip route 10.66.100.0/24 192.0.2.1 tag 999
`
	cur := ParseRunningConfig(running, cfg)
	if len(cur.Networks) != 0 || len(cur.StaticRoutes) != 0 {
		t.Fatalf("base config was adopted: %+v", cur)
	}
}

func renderForTest(cfg *config.Config, d Desired) string {
	plan := Diff(EmptyCurrent(), d, cfg)
	return strings.Join(plan.Lines, "\n")
}

func checkOrder(t *testing.T, s, first, second string) {
	t.Helper()
	i := strings.Index(s, first)
	j := strings.Index(s, second)
	if i < 0 || j < 0 || i >= j {
		t.Errorf("order check failed: %q (at %d) must precede %q (at %d)\n%s", first, i, second, j, s)
	}
}
