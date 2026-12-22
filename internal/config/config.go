package config

import (
	"bytes"
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"os"
	"regexp"
	"sort"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// Duration is a YAML-friendly time.Duration.
type Duration time.Duration

func (d *Duration) UnmarshalYAML(value *yaml.Node) error {
	var s string
	if err := value.Decode(&s); err != nil {
		return fmt.Errorf("duration must be a string: %w", err)
	}
	parsed, err := time.ParseDuration(s)
	if err != nil {
		return fmt.Errorf("invalid duration %q: %w", s, err)
	}
	*d = Duration(parsed)
	return nil
}

func (d Duration) Std() time.Duration { return time.Duration(d) }

type Config struct {
	Mode        string            `yaml:"mode"`
	Proxmox     ProxmoxConfig     `yaml:"proxmox"`
	Events      EventsConfig      `yaml:"events"`
	Reconcile   ReconcileConfig   `yaml:"reconcile"`
	FRR         FRRConfig         `yaml:"frr"`
	Networks    []NetworkConfig   `yaml:"networks"`
	BGPPeers    []BGPPeerConfig   `yaml:"bgp_peers"`
	Metrics     MetricsConfig     `yaml:"metrics"`
	State       StateConfig       `yaml:"state"`
	SourceGuard SourceGuardConfig `yaml:"source_guard"`
	compiled    compiledConfig
}

type SourceGuardConfig struct {
	Enabled bool     `yaml:"enabled"`
	Nft     string   `yaml:"nft"`
	Timeout Duration `yaml:"timeout"`
}

type StateConfig struct {
	// SharedDir is a directory on storage readable by all nodes, used for
	// applied-IP snapshots during live migration. Empty disables snapshots.
	SharedDir string `yaml:"shared_dir"`
}

type ProxmoxConfig struct {
	Node      string `yaml:"node"`
	Endpoint  string `yaml:"endpoint"`
	TokenFile string `yaml:"token_file"`
	CAFile    string `yaml:"ca_file"`
}

type EventsConfig struct {
	TAPPattern     string   `yaml:"tap_pattern"`
	QEMUSource     string   `yaml:"qemu_source"`
	QMPSocket      string   `yaml:"qmp_socket"`
	Debounce       Duration `yaml:"debounce"`
	QueueCapacity  int      `yaml:"queue_capacity"`
	APIConcurrency int      `yaml:"api_concurrency"`
}

type ReconcileConfig struct {
	InventoryInterval    Duration `yaml:"inventory_interval"`
	TransitionInterval   Duration `yaml:"transition_interval"`
	TransitionBurst      Duration `yaml:"transition_burst"`
	TransitionBackoffMax Duration `yaml:"transition_backoff_max"`
	FullInterval         Duration `yaml:"full_interval"`
	ConfigCacheTTL       Duration `yaml:"config_cache_ttl"`
	RetryMin             Duration `yaml:"retry_min"`
	RetryMax             Duration `yaml:"retry_max"`
}

type FRRConfig struct {
	ASN       uint32   `yaml:"asn"`
	Vtysh     string   `yaml:"vtysh"`
	Timeout   Duration `yaml:"timeout"`
	StaticTag uint32   `yaml:"static_tag"`
}

type NetworkConfig struct {
	Bridge             string     `yaml:"bridge"`
	Gateway            string     `yaml:"gateway"`
	FixedPool          string     `yaml:"fixed_pool"`
	FixedPools         []string   `yaml:"fixed_pools"`
	ExcludedAddresses  []string   `yaml:"excluded_addresses"`
	SourceAcceptRanges []string   `yaml:"source_accept_ranges"`
	BGP                *BGPConfig `yaml:"bgp"`
}

type BGPConfig struct {
	Tag       string `yaml:"tag"`
	PeerGroup string `yaml:"peer_group"`
	LocalAS   uint32 `yaml:"local_as"`
	RemoteAS  uint32 `yaml:"remote_as"`
	VIPPool   string `yaml:"vip_pool"`
}

type BGPPeerConfig struct {
	VMID            int      `yaml:"vmid"`
	NIC             string   `yaml:"nic"`
	AllowedPrefixes []string `yaml:"allowed_prefixes"`
	MaximumPrefix   int      `yaml:"maximum_prefix"`
}

type MetricsConfig struct {
	Listen string `yaml:"listen"`
}

// CompiledNetwork holds validated, parsed network settings.
type CompiledNetwork struct {
	Config       NetworkConfig
	Gateway      netip.Addr
	FixedPools   []netip.Prefix
	Excluded     map[netip.Addr]bool
	AcceptRanges []netip.Prefix
	BGP          *CompiledBGP
}

// ContainsFixedIP reports whether addr belongs to any configured fixed pool.
func (n *CompiledNetwork) ContainsFixedIP(addr netip.Addr) bool {
	for _, p := range n.FixedPools {
		if p.Contains(addr) {
			return true
		}
	}
	return false
}

// IsExcluded reports whether addr is reserved in any fixed pool.
func (n *CompiledNetwork) IsExcluded(addr netip.Addr) bool {
	return n.Excluded[addr]
}

type CompiledBGP struct {
	Config  BGPConfig
	VIPPool netip.Prefix
}

type PeerKey struct {
	VMID int
	NIC  int
}

// CompiledPeer is a validated bgp_peers entry.
type CompiledPeer struct {
	Config          BGPPeerConfig
	NICIndex        int
	AllowedPrefixes []netip.Prefix
	MaximumPrefix   int
}

type compiledConfig struct {
	Networks map[string]*CompiledNetwork
	Peers    map[PeerKey]*CompiledPeer
}

// Network returns the compiled network configuration for bridge.
func (c *Config) Network(bridge string) (*CompiledNetwork, bool) {
	n, ok := c.compiled.Networks[bridge]
	return n, ok
}

// Networks returns compiled networks in configuration order.
func (c *Config) CompiledNetworks() []*CompiledNetwork {
	out := make([]*CompiledNetwork, 0, len(c.Networks))
	for i := range c.Networks {
		if n, ok := c.compiled.Networks[c.Networks[i].Bridge]; ok {
			out = append(out, n)
		}
	}
	return out
}

// Peer returns a compiled peer entry.
func (c *Config) Peer(vmid, nic int) (*CompiledPeer, bool) {
	p, ok := c.compiled.Peers[PeerKey{VMID: vmid, NIC: nic}]
	return p, ok
}

// LoadFile reads, strictly decodes, and validates a config file.
func LoadFile(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return Load(data)
}

// Load decodes and validates config YAML.
func Load(data []byte) (*Config, error) {
	if err := rejectDuplicateKeys(data); err != nil {
		return nil, err
	}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	var cfg Config
	if err := dec.Decode(&cfg); err != nil {
		return nil, fmt.Errorf("decode config: %w", err)
	}
	cfg.applyDefaults()
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return &cfg, nil
}

// applyDefaults fills in the operational defaults so ordinary deployments do
// not need to repeat the Proxmox/event/reconcile boilerplate.
func (c *Config) applyDefaults() {
	if c.Mode == "" {
		c.Mode = "dry-run"
	}
	if c.Proxmox.Node == "" {
		c.Proxmox.Node = "auto"
	}
	if c.Proxmox.Endpoint == "" {
		c.Proxmox.Endpoint = "https://127.0.0.1:8006"
	}
	if c.Proxmox.TokenFile == "" {
		c.Proxmox.TokenFile = "/etc/pve-routed/api-token"
	}
	if c.Proxmox.CAFile == "" {
		c.Proxmox.CAFile = "/etc/pve/pve-root-ca.pem"
	}
	if c.Events.TAPPattern == "" {
		c.Events.TAPPattern = `^tap([0-9]+)i([0-9]+)$`
	}
	if c.Events.QEMUSource == "" {
		c.Events.QEMUSource = "auto"
	}
	if c.Events.Debounce == 0 {
		c.Events.Debounce = Duration(20 * time.Millisecond)
	}
	if c.Events.QueueCapacity == 0 {
		c.Events.QueueCapacity = 4096
	}
	if c.Events.APIConcurrency == 0 {
		c.Events.APIConcurrency = 8
	}
	if c.Reconcile.InventoryInterval == 0 {
		c.Reconcile.InventoryInterval = Duration(10 * time.Second)
	}
	if c.Reconcile.TransitionInterval == 0 {
		c.Reconcile.TransitionInterval = Duration(100 * time.Millisecond)
	}
	if c.Reconcile.TransitionBurst == 0 {
		c.Reconcile.TransitionBurst = Duration(5 * time.Second)
	}
	if c.Reconcile.TransitionBackoffMax == 0 {
		c.Reconcile.TransitionBackoffMax = Duration(time.Second)
	}
	if c.Reconcile.FullInterval == 0 {
		c.Reconcile.FullInterval = Duration(30 * time.Second)
	}
	if c.Reconcile.ConfigCacheTTL == 0 {
		c.Reconcile.ConfigCacheTTL = Duration(10 * time.Second)
	}
	if c.Reconcile.RetryMin == 0 {
		c.Reconcile.RetryMin = Duration(time.Second)
	}
	if c.Reconcile.RetryMax == 0 {
		c.Reconcile.RetryMax = Duration(30 * time.Second)
	}
	if c.FRR.Vtysh == "" {
		c.FRR.Vtysh = "/usr/bin/vtysh"
	}
	if c.FRR.Timeout == 0 {
		c.FRR.Timeout = Duration(3 * time.Second)
	}
	if c.FRR.StaticTag == 0 {
		c.FRR.StaticTag = 42000
	}
	if c.Metrics.Listen == "" {
		c.Metrics.Listen = "127.0.0.1:9810"
	}
	if c.Metrics.Listen == "off" || c.Metrics.Listen == "none" {
		c.Metrics.Listen = ""
	}
	if c.SourceGuard.Nft == "" {
		c.SourceGuard.Nft = "/usr/sbin/nft"
	}
	if c.SourceGuard.Timeout == 0 {
		c.SourceGuard.Timeout = Duration(3 * time.Second)
	}
}

func rejectDuplicateKeys(data []byte) error {
	var root yaml.Node
	if err := yaml.Unmarshal(data, &root); err != nil {
		return fmt.Errorf("parse yaml: %w", err)
	}
	return checkNode(&root)
}

func checkNode(n *yaml.Node) error {
	if n == nil {
		return nil
	}
	if n.Kind == yaml.MappingNode {
		seen := map[string]int{}
		for i := 0; i+1 < len(n.Content); i += 2 {
			k := n.Content[i]
			v := n.Content[i+1]
			if k.Kind == yaml.ScalarNode {
				if prev, ok := seen[k.Value]; ok {
					return fmt.Errorf("duplicate config key %q at line %d (previously line %d)", k.Value, k.Line, prev)
				}
				seen[k.Value] = k.Line
			}
			if err := checkNode(v); err != nil {
				return err
			}
		}
		return nil
	}
	for _, c := range n.Content {
		if err := checkNode(c); err != nil {
			return err
		}
	}
	return nil
}

// Validate checks all invariants and populates the compiled view.
func (c *Config) Validate() error {
	var errs []string
	add := func(format string, args ...any) { errs = append(errs, fmt.Sprintf(format, args...)) }

	switch c.Mode {
	case "dry-run", "active":
	default:
		add("mode must be dry-run or active, got %q", c.Mode)
	}
	if c.Proxmox.Endpoint == "" {
		add("proxmox.endpoint is required")
	} else if u, err := url.Parse(c.Proxmox.Endpoint); err != nil || u.Scheme == "" || u.Host == "" {
		add("proxmox.endpoint must be a URL: %q", c.Proxmox.Endpoint)
	}
	if c.Proxmox.Node == "" {
		add("proxmox.node is required (use auto or a node name)")
	}
	if c.FRR.ASN == 0 || c.FRR.ASN > 4294967295 {
		add("frr.asn must be 1..4294967295")
	}
	if c.FRR.StaticTag == 0 {
		add("frr.static_tag must be non-zero")
	}
	if c.Events.TAPPattern != "" {
		if _, err := regexp.Compile(c.Events.TAPPattern); err != nil {
			add("events.tap_pattern is invalid: %v", err)
		}
	}
	switch c.Events.QEMUSource {
	case "", "auto", "qmp", "pidfd":
	default:
		add("events.qemu_source must be auto, qmp, or pidfd, got %q", c.Events.QEMUSource)
	}
	if c.Events.QueueCapacity < 0 || c.Events.APIConcurrency < 0 {
		add("events queue_capacity and api_concurrency must be non-negative")
	}

	compiled := compiledConfig{
		Networks: map[string]*CompiledNetwork{},
		Peers:    map[PeerKey]*CompiledPeer{},
	}
	poolSeen := []netip.Prefix{}
	gatewaySeen := map[netip.Addr]string{}

	if len(c.Networks) == 0 {
		add("at least one networks entry is required")
	}
	for i := range c.Networks {
		nc := &c.Networks[i]
		prefix := fmt.Sprintf("networks[%d]", i)
		if nc.Bridge == "" {
			add("%s.bridge is required", prefix)
			continue
		}
		if _, exists := compiled.Networks[nc.Bridge]; exists {
			add("%s.bridge %q is duplicated", prefix, nc.Bridge)
			continue
		}
		var gateway netip.Addr
		if strings.TrimSpace(nc.Gateway) != "" {
			var ok bool
			gateway, ok = parseIPv4(prefix+".gateway", nc.Gateway, add)
			if !ok {
				continue
			}
		}
		if strings.TrimSpace(nc.FixedPool) != "" && len(nc.FixedPools) > 0 {
			add("%s: specify either fixed_pool or fixed_pools, not both", prefix)
			continue
		}
		rawPools := nc.FixedPools
		usingList := len(nc.FixedPools) > 0
		if !usingList {
			if strings.TrimSpace(nc.FixedPool) == "" {
				add("%s.fixed_pool or fixed_pools is required", prefix)
				continue
			}
			rawPools = []string{nc.FixedPool}
		}
		var pools []netip.Prefix
		localSeen := map[netip.Prefix]bool{}
		for j, raw := range rawPools {
			field := prefix + ".fixed_pool"
			if usingList {
				field = fmt.Sprintf("%s.fixed_pools[%d]", prefix, j)
			}
			pool, ok := parseIPv4Prefix(field, raw, add)
			if !ok {
				continue
			}
			if localSeen[pool] {
				add("%s %s is duplicated", field, pool)
				continue
			}
			localSeen[pool] = true
			if pool.Bits() > 30 {
				add("%s %s is too small for a VM pool", field, pool)
			}
			for _, p := range poolSeen {
				if p.Overlaps(pool) {
					add("%s %s overlaps %s", field, pool, p)
				}
			}
			poolSeen = append(poolSeen, pool)
			pools = append(pools, pool)
		}
		if len(pools) == 0 {
			continue
		}
		if gateway.IsValid() {
			if prev, ok := gatewaySeen[gateway]; ok {
				add("%s.gateway %s is already used by %s", prefix, gateway, prev)
			} else {
				gatewaySeen[gateway] = nc.Bridge
			}
		}

		excluded := map[netip.Addr]bool{}
		for j, raw := range nc.ExcludedAddresses {
			addr, ok := parseIPv4(fmt.Sprintf("%s.excluded_addresses[%d]", prefix, j), raw, add)
			if !ok {
				continue
			}
			inPool := false
			for _, p := range pools {
				if p.Contains(addr) {
					inPool = true
					break
				}
			}
			if !inPool && (!gateway.IsValid() || addr != gateway) {
				add("%s.excluded_addresses[%d] %s is outside fixed pools", prefix, j, addr)
			}
			excluded[addr] = true
		}
		if gateway.IsValid() && !excluded[gateway] {
			excluded[gateway] = true
		}
		// Network and broadcast addresses are never assignable.
		for _, p := range pools {
			excluded[p.Addr()] = true
			excluded[lastAddr(p)] = true
		}

		cn := &CompiledNetwork{
			Config:     *nc,
			Gateway:    gateway,
			FixedPools: pools,
			Excluded:   excluded,
		}

		var vipPool netip.Prefix
		hasVIP := false
		if nc.BGP != nil {
			b := nc.BGP
			bprefix := prefix + ".bgp"
			if b.Tag == "" {
				add("%s.tag is required", bprefix)
			}
			if b.PeerGroup == "" {
				add("%s.peer_group is required", bprefix)
			}
			if b.LocalAS == 0 || b.LocalAS > 4294967295 {
				add("%s.local_as must be 1..4294967295", bprefix)
			}
			if b.RemoteAS == 0 || b.RemoteAS > 4294967295 {
				add("%s.remote_as must be 1..4294967295", bprefix)
			}
			if b.LocalAS != 0 && b.LocalAS == b.RemoteAS {
				add("%s.local_as and remote_as must differ", bprefix)
			}
			vp, ok := parseIPv4Prefix(bprefix+".vip_pool", b.VIPPool, add)
			if ok {
				for _, pool := range pools {
					if vp.Overlaps(pool) {
						add("%s.vip_pool %s overlaps fixed pool %s", bprefix, vp, pool)
					}
				}
				cn.BGP = &CompiledBGP{Config: *b, VIPPool: vp}
				vipPool = vp
				hasVIP = true
			}
		}

		if len(nc.SourceAcceptRanges) == 0 {
			cn.AcceptRanges = append(cn.AcceptRanges, pools...)
			if hasVIP {
				cn.AcceptRanges = append(cn.AcceptRanges, vipPool)
			}
		} else {
			seenRanges := map[netip.Prefix]bool{}
			for j, raw := range nc.SourceAcceptRanges {
				p, ok := parseIPv4Prefix(fmt.Sprintf("%s.source_accept_ranges[%d]", prefix, j), raw, add)
				if !ok {
					continue
				}
				if seenRanges[p] {
					add("%s.source_accept_ranges[%d] %s is duplicated", prefix, j, p)
					continue
				}
				seenRanges[p] = true
				cn.AcceptRanges = append(cn.AcceptRanges, p)
			}
			for _, pool := range pools {
				if !prefixContainedInAny(pool, cn.AcceptRanges) {
					add("%s.source_accept_ranges must contain fixed pool %s", prefix, pool)
				}
			}
			if hasVIP && !prefixContainedInAny(vipPool, cn.AcceptRanges) {
				add("%s.source_accept_ranges must contain bgp.vip_pool %s", prefix, vipPool)
			}
		}
		compiled.Networks[nc.Bridge] = cn
	}
	// Expose the networks so the peer validation below can inspect them.
	c.compiled = compiled

	for i := range c.BGPPeers {
		pc := &c.BGPPeers[i]
		prefix := fmt.Sprintf("bgp_peers[%d]", i)
		if pc.VMID <= 0 {
			add("%s.vmid must be positive", prefix)
		}
		nic, ok := parseNICIndex(prefix+".nic", pc.NIC, add)
		if !ok {
			continue
		}
		key := PeerKey{VMID: pc.VMID, NIC: nic}
		if _, exists := compiled.Peers[key]; exists {
			add("%s duplicates vmid=%d nic=%s", prefix, pc.VMID, pc.NIC)
			continue
		}
		if len(pc.AllowedPrefixes) == 0 {
			add("%s.allowed_prefixes must not be empty", prefix)
		}
		allowed := make([]netip.Prefix, 0, len(pc.AllowedPrefixes))
		seen := map[netip.Prefix]bool{}
		for j, raw := range pc.AllowedPrefixes {
			p, ok := parseIPv4Prefix(fmt.Sprintf("%s.allowed_prefixes[%d]", prefix, j), raw, add)
			if !ok {
				continue
			}
			if p.Bits() != 32 {
				add("%s.allowed_prefixes[%d] %s must be a /32", prefix, j, p)
			}
			if seen[p] {
				add("%s.allowed_prefixes[%d] %s is duplicated", prefix, j, p)
				continue
			}
			seen[p] = true
			if !allowedByAnyNetwork(p, c.CompiledNetworks()) {
				add("%s.allowed_prefixes[%d] %s is outside every network bgp.vip_pool or source_accept_ranges", prefix, j, p)
			}
			allowed = append(allowed, p)
		}
		maxPrefix := pc.MaximumPrefix
		if maxPrefix == 0 {
			maxPrefix = len(allowed)
			if maxPrefix == 0 {
				maxPrefix = 1
			}
		}
		if maxPrefix < len(allowed) {
			add("%s.maximum_prefix %d is smaller than allowed_prefixes count %d", prefix, maxPrefix, len(allowed))
		}
		compiled.Peers[key] = &CompiledPeer{
			Config:          *pc,
			NICIndex:        nic,
			AllowedPrefixes: allowed,
			MaximumPrefix:   maxPrefix,
		}
	}

	// BGP peers require at least one network with BGP enabled.
	if len(c.BGPPeers) > 0 {
		found := false
		for _, n := range compiled.Networks {
			if n.BGP != nil {
				found = true
				break
			}
		}
		if !found {
			add("bgp_peers require a network with bgp settings")
		}
	}

	if len(errs) > 0 {
		sort.Strings(errs)
		return errors.New("invalid config:\n  - " + strings.Join(errs, "\n  - "))
	}
	c.compiled = compiled
	return nil
}

func parseIPv4(field, raw string, add func(string, ...any)) (netip.Addr, bool) {
	addr, err := netip.ParseAddr(strings.TrimSpace(raw))
	if err != nil || !addr.Is4() {
		add("%s must be an IPv4 address: %q", field, raw)
		return netip.Addr{}, false
	}
	return addr, true
}

func parseIPv4Prefix(field, raw string, add func(string, ...any)) (netip.Prefix, bool) {
	p, err := netip.ParsePrefix(strings.TrimSpace(raw))
	if err != nil || !p.Addr().Is4() {
		add("%s must be an IPv4 CIDR: %q", field, raw)
		return netip.Prefix{}, false
	}
	if p != p.Masked() {
		add("%s must be a canonical network prefix (no host bits): %q", field, raw)
		return netip.Prefix{}, false
	}
	return p, true
}

func parseNICIndex(field, raw string, add func(string, ...any)) (int, bool) {
	m := regexp.MustCompile(`^net([0-9]+)$`).FindStringSubmatch(strings.TrimSpace(raw))
	if m == nil {
		add("%s must look like net0: %q", field, raw)
		return 0, false
	}
	var n int
	if _, err := fmt.Sscanf(m[1], "%d", &n); err != nil {
		add("%s has an invalid NIC index: %q", field, raw)
		return 0, false
	}
	return n, true
}

func lastAddr(p netip.Prefix) netip.Addr {
	p = p.Masked()
	addr := p.Addr().As4()
	bits := p.Bits()
	for i := 0; i < 32-bits; i++ {
		addr[3-i/8] |= 1 << uint(i%8)
	}
	return netip.AddrFrom4(addr)
}

func prefixContainedIn(inner, outer netip.Prefix) bool {
	return outer.Bits() <= inner.Bits() && outer.Contains(inner.Addr()) && outer.Contains(lastAddr(inner))
}

func prefixContainedInAny(inner netip.Prefix, outers []netip.Prefix) bool {
	for _, o := range outers {
		if prefixContainedIn(inner, o) {
			return true
		}
	}
	return false
}

func allowedByAnyNetwork(p netip.Prefix, nets []*CompiledNetwork) bool {
	for _, n := range nets {
		if n.BGP != nil && prefixContainedIn(p, n.BGP.VIPPool) && prefixContainedInAny(p, n.AcceptRanges) {
			return true
		}
	}
	return false
}
