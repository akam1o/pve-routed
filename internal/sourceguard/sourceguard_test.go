package sourceguard

import (
	"net/netip"
	"strings"
	"testing"

	"github.com/akam1o/pve-routed/internal/config"
)

const guardConfig = `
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
`

func TestFromConfigAndRender(t *testing.T) {
	cfg, err := config.Load([]byte(guardConfig))
	if err != nil {
		t.Fatal(err)
	}
	policies := FromConfig(cfg)
	if len(policies) != 1 || len(policies[0].AcceptRanges) != 2 {
		t.Fatalf("policies = %+v", policies)
	}
	if !policies[0].AllowsSource(netip.MustParseAddr("10.66.101.100")) {
		t.Fatal("VIP should be allowed")
	}
	if policies[0].AllowsSource(netip.MustParseAddr("192.0.2.1")) {
		t.Fatal("outside source should be denied")
	}
	out := RenderNftables(policies, []TAP{
		{Name: "tap101i0", Bridge: "vmbr_bgp"},
		{Name: "tap102i0", Bridge: "vmbr_bgp"},
	})
	for _, want := range []string{
		`iifname "tap101i0" ip saddr != { 10.66.100.0/24, 10.66.101.0/24 } drop`,
		`iifname "tap102i0" ip saddr != { 10.66.100.0/24, 10.66.101.0/24 } drop`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
}
