package sourceguard

import (
	"fmt"
	"net/netip"
	"sort"
	"strings"

	"github.com/akam1o/pve-routed/internal/config"
)

// Policy is the per-bridge allow-list for IPv4 source addresses emitted by
// VMs. Packets from a VM TAP whose source is outside these ranges are dropped
// by the host.
type Policy struct {
	Bridge       string
	AcceptRanges []netip.Prefix
}

// TAP identifies a VM TAP device and the bridge it is attached to.
type TAP struct {
	Name   string
	Bridge string
}

// FromConfig builds source-guard policies for all configured networks.
func FromConfig(cfg *config.Config) []Policy {
	out := make([]Policy, 0, len(cfg.Networks))
	for _, n := range cfg.CompiledNetworks() {
		out = append(out, Policy{
			Bridge:       n.Config.Bridge,
			AcceptRanges: append([]netip.Prefix(nil), n.AcceptRanges...),
		})
	}
	return out
}

// AllowsSource reports whether addr is inside any accept range.
func (p Policy) AllowsSource(addr netip.Addr) bool {
	if !addr.Is4() {
		return false
	}
	for _, r := range p.AcceptRanges {
		if r.Contains(addr) {
			return true
		}
	}
	return false
}

// RenderNftables renders an idempotent nftables source-guard table for the
// given TAPs. It is a pure function so it can be tested without touching the
// host firewall.
func RenderNftables(policies []Policy, taps []TAP) string {
	byBridge := map[string]Policy{}
	for _, p := range policies {
		byBridge[p.Bridge] = p
	}
	sortedTaps := append([]TAP(nil), taps...)
	sort.Slice(sortedTaps, func(i, j int) bool { return sortedTaps[i].Name < sortedTaps[j].Name })

	var b strings.Builder
	// The table/flush preamble makes the script idempotent and atomic when
	// applied with `nft -f -`.
	b.WriteString("table inet pve_routed\n")
	b.WriteString("flush table inet pve_routed\n")
	b.WriteString("table inet pve_routed {\n")
	b.WriteString("  chain source_guard {\n")
	b.WriteString("    type filter hook prerouting priority -300; policy accept;\n")
	for _, tap := range sortedTaps {
		p, ok := byBridge[tap.Bridge]
		if !ok || len(p.AcceptRanges) == 0 {
			continue
		}
		ranges := make([]string, 0, len(p.AcceptRanges))
		for _, r := range p.AcceptRanges {
			ranges = append(ranges, r.String())
		}
		sort.Strings(ranges)
		fmt.Fprintf(&b, "    iifname %q ip saddr != { %s } drop\n", tap.Name, strings.Join(ranges, ", "))
	}
	b.WriteString("  }\n")
	b.WriteString("}\n")
	return b.String()
}

// CleanupNftables returns a script that removes the pve-routed table.
func CleanupNftables() string {
	return "table inet pve_routed\ndelete table inet pve_routed\n"
}
