package config

import (
	"net/netip"
	"strings"
	"testing"
	"time"
)

const sampleConfig = `
mode: dry-run
proxmox:
  node: auto
  endpoint: https://pve01.example.invalid:8006
  token_file: /etc/pve-routed/api-token
  ca_file: /etc/pve/pve-root-ca.pem
events:
  tap_pattern: '^tap([0-9]+)i([0-9]+)$'
  qemu_source: auto
  debounce: 20ms
  queue_capacity: 4096
  api_concurrency: 8
reconcile:
  inventory_interval: 10s
  transition_interval: 100ms
  transition_burst: 5s
  transition_backoff_max: 1s
  full_interval: 30s
  config_cache_ttl: 10s
  retry_min: 1s
  retry_max: 30s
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
    source_accept_ranges:
      - 10.66.100.0/24
      - 10.66.101.0/24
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
  - vmid: 202
    nic: net0
    allowed_prefixes: [10.66.101.100/32]
    maximum_prefix: 1
metrics:
  listen: 127.0.0.1:9810
`

func TestLoadSample(t *testing.T) {
	cfg, err := Load([]byte(sampleConfig))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	n, ok := cfg.Network("vmbr_bgp")
	if !ok {
		t.Fatal("network vmbr_bgp not compiled")
	}
	if n.Gateway.String() != "10.66.100.1" {
		t.Fatalf("gateway = %s", n.Gateway)
	}
	if len(n.AcceptRanges) != 2 {
		t.Fatalf("accept ranges = %v", n.AcceptRanges)
	}
	p, ok := cfg.Peer(201, 0)
	if !ok || p.MaximumPrefix != 1 || len(p.AllowedPrefixes) != 1 {
		t.Fatalf("peer 201 = %+v, %v", p, ok)
	}
	if n.Excluded[n.Gateway] != true {
		t.Fatal("gateway must be excluded")
	}
}

func TestDefaultsSourceAcceptRanges(t *testing.T) {
	cfg, err := Load([]byte(strings.Replace(sampleConfig, `    source_accept_ranges:
      - 10.66.100.0/24
      - 10.66.101.0/24
`, "", 1)))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	n, _ := cfg.Network("vmbr_bgp")
	if len(n.AcceptRanges) != 2 {
		t.Fatalf("default accept ranges = %v", n.AcceptRanges)
	}
}

func TestOperationalDefaults(t *testing.T) {
	minimal := `
frr:
  asn: 65101
networks:
  - bridge: vmbr_bgp
    gateway: 10.66.100.1
    fixed_pool: 10.66.100.0/24
`
	cfg, err := Load([]byte(minimal))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Mode != "dry-run" {
		t.Fatalf("mode default = %q", cfg.Mode)
	}
	if cfg.Proxmox.Node != "auto" || cfg.Proxmox.Endpoint != "https://127.0.0.1:8006" ||
		cfg.Proxmox.TokenFile != "/etc/pve-routed/api-token" || cfg.Proxmox.CAFile != "/etc/pve/pve-root-ca.pem" {
		t.Fatalf("proxmox defaults = %+v", cfg.Proxmox)
	}
	if cfg.Events.TAPPattern != `^tap([0-9]+)i([0-9]+)$` || cfg.Events.QEMUSource != "auto" ||
		cfg.Events.Debounce.Std() != 20*time.Millisecond || cfg.Events.QueueCapacity != 4096 || cfg.Events.APIConcurrency != 8 {
		t.Fatalf("events defaults = %+v", cfg.Events)
	}
	if cfg.Reconcile.InventoryInterval.Std() != 10*time.Second ||
		cfg.Reconcile.TransitionInterval.Std() != 100*time.Millisecond ||
		cfg.Reconcile.TransitionBurst.Std() != 5*time.Second ||
		cfg.Reconcile.TransitionBackoffMax.Std() != time.Second ||
		cfg.Reconcile.FullInterval.Std() != 30*time.Second ||
		cfg.Reconcile.ConfigCacheTTL.Std() != 10*time.Second ||
		cfg.Reconcile.RetryMin.Std() != time.Second ||
		cfg.Reconcile.RetryMax.Std() != 30*time.Second {
		t.Fatalf("reconcile defaults = %+v", cfg.Reconcile)
	}
	if cfg.FRR.Vtysh != "/usr/bin/vtysh" || cfg.FRR.Timeout.Std() != 3*time.Second || cfg.FRR.StaticTag != 42000 {
		t.Fatalf("frr defaults = %+v", cfg.FRR)
	}
	if cfg.Metrics.Listen != "127.0.0.1:9810" {
		t.Fatalf("metrics default = %q", cfg.Metrics.Listen)
	}
	if cfg.SourceGuard.Nft != "/usr/sbin/nft" || cfg.SourceGuard.Timeout.Std() != 3*time.Second {
		t.Fatalf("source_guard defaults = %+v", cfg.SourceGuard)
	}
}

func TestNetworkWithoutGateway(t *testing.T) {
	cfg, err := Load([]byte(`
frr:
  asn: 65101
networks:
  - bridge: vmbr_bgp
    fixed_pool: 10.66.100.0/24
`))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	n, ok := cfg.Network("vmbr_bgp")
	if !ok {
		t.Fatal("network not compiled")
	}
	if n.Gateway.IsValid() {
		t.Fatalf("gateway should be unset: %s", n.Gateway)
	}
	if len(n.FixedPools) != 1 {
		t.Fatalf("fixed pools = %v", n.FixedPools)
	}
	if n.Excluded[n.FixedPools[0].Addr()] != true || n.Excluded[lastAddr(n.FixedPools[0])] != true {
		t.Fatal("network/broadcast should still be excluded")
	}
}

func TestMultipleFixedPools(t *testing.T) {
	cfg, err := Load([]byte(`
frr:
  asn: 65101
networks:
  - bridge: vmbr_bgp
    gateway: 10.66.100.1
    fixed_pools:
      - 10.66.100.0/24
      - 10.66.102.0/23
    bgp:
      tag: bgp-peer
      peer_group: PVE-VM
      local_as: 65200
      remote_as: 65300
      vip_pool: 10.66.101.0/24
`))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	n, _ := cfg.Network("vmbr_bgp")
	if len(n.FixedPools) != 2 {
		t.Fatalf("pools = %v", n.FixedPools)
	}
	for _, raw := range []string{"10.66.100.11", "10.66.102.11", "10.66.103.254"} {
		if !n.ContainsFixedIP(netip.MustParseAddr(raw)) {
			t.Fatalf("%s should be in fixed pools", raw)
		}
	}
	if n.ContainsFixedIP(netip.MustParseAddr("10.66.104.1")) {
		t.Fatal("10.66.104.1 should not be in fixed pools")
	}
	if len(n.AcceptRanges) != 3 {
		t.Fatalf("default accept ranges = %v", n.AcceptRanges)
	}
}

func TestRejectOverlappingFixedPools(t *testing.T) {
	_, err := Load([]byte(`
frr:
  asn: 65101
networks:
  - bridge: vmbr_bgp
    fixed_pools:
      - 10.66.100.0/24
      - 10.66.100.0/23
`))
	if err == nil || !strings.Contains(err.Error(), "overlaps") {
		t.Fatalf("expected overlap error, got %v", err)
	}
}

func TestMetricsCanBeDisabled(t *testing.T) {
	cfg, err := Load([]byte(`
metrics:
  listen: off
frr:
  asn: 65101
networks:
  - bridge: vmbr_bgp
    gateway: 10.66.100.1
    fixed_pool: 10.66.100.0/24
`))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Metrics.Listen != "" {
		t.Fatalf("metrics listen = %q", cfg.Metrics.Listen)
	}
}

func TestRejectUnknownKey(t *testing.T) {
	_, err := Load([]byte(sampleConfig + "\nunknown_key: true\n"))
	if err == nil || !strings.Contains(err.Error(), "unknown_key") {
		t.Fatalf("expected unknown key error, got %v", err)
	}
}

func TestRejectDuplicateKey(t *testing.T) {
	bad := strings.Replace(sampleConfig, "mode: dry-run", "mode: dry-run\nmode: active", 1)
	_, err := Load([]byte(bad))
	if err == nil || !strings.Contains(err.Error(), "duplicate config key") {
		t.Fatalf("expected duplicate key error, got %v", err)
	}
}

func TestRejectAcceptRangeMissingPool(t *testing.T) {
	bad := strings.Replace(sampleConfig, "      - 10.66.100.0/24\n      - 10.66.101.0/24", "      - 10.66.101.0/24", 1)
	_, err := Load([]byte(bad))
	if err == nil || !strings.Contains(err.Error(), "must contain fixed pool") {
		t.Fatalf("expected accept range error, got %v", err)
	}
}

func TestRejectNon32AllowedPrefix(t *testing.T) {
	bad := strings.Replace(sampleConfig, "allowed_prefixes: [10.66.101.100/32]", "allowed_prefixes: [10.66.101.0/24]", 1)
	_, err := Load([]byte(bad))
	if err == nil || !strings.Contains(err.Error(), "must be a /32") {
		t.Fatalf("expected /32 error, got %v", err)
	}
}

func TestRejectDuplicatePeer(t *testing.T) {
	bad := strings.Replace(sampleConfig, "metrics:", `  - vmid: 201
    nic: net0
    allowed_prefixes: [10.66.101.101/32]
metrics:`, 1)
	_, err := Load([]byte(bad))
	if err == nil || !strings.Contains(err.Error(), "duplicates vmid=201") {
		t.Fatalf("expected duplicate peer error, got %v", err)
	}
}

func TestRejectInvalidQEMUSource(t *testing.T) {
	bad := strings.Replace(sampleConfig, "qemu_source: auto", "qemu_source: invalid", 1)
	_, err := Load([]byte(bad))
	if err == nil || !strings.Contains(err.Error(), "qemu_source") {
		t.Fatalf("expected qemu_source error, got %v", err)
	}
}

func TestRejectNonCanonicalPrefix(t *testing.T) {
	bad := strings.Replace(sampleConfig, "fixed_pool: 10.66.100.0/24", "fixed_pool: 10.66.100.1/24", 1)
	_, err := Load([]byte(bad))
	if err == nil || !strings.Contains(err.Error(), "canonical") {
		t.Fatalf("expected canonical prefix error, got %v", err)
	}
}
