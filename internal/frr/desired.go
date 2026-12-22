package frr

import (
	"fmt"
	"net/netip"
	"sort"

	"github.com/akam1o/pve-routed/internal/config"
)

// Owner is a local VM/NIC whose fixed IP is owned and should be advertised.
type Owner struct {
	VMID   int
	NIC    int
	Bridge string
	MAC    string
	IP     netip.Addr
	Tags   []string
}

type StaticRoute struct {
	Prefix netip.Prefix
	Bridge string
	Tag    uint32
}

type Network struct {
	Prefix netip.Prefix
}

type Peer struct {
	VMID            int
	NIC             int
	IP              netip.Addr
	PeerGroup       string
	Description     string
	PrefixListName  string
	RouteMapName    string
	AllowedPrefixes []netip.Prefix
	MaximumPrefix   int
}

type Policy struct {
	Name        string
	Prefixes    []netip.Prefix
	HasRouteMap bool
}

// Desired is the complete FRR dynamic configuration owned by pve-routed.
type Desired struct {
	StaticRoutes map[string]StaticRoute
	Networks     map[string]Network
	Peers        map[string]Peer
	Policies     map[string]Policy
}

func NewDesired() Desired {
	return Desired{
		StaticRoutes: map[string]StaticRoute{},
		Networks:     map[string]Network{},
		Peers:        map[string]Peer{},
		Policies:     map[string]Policy{},
	}
}

// BuildDesired derives FRR state from owned VM/NICs and validated config.
func BuildDesired(cfg *config.Config, owners []Owner) Desired {
	d := NewDesired()
	for _, o := range owners {
		if !o.IP.Is4() {
			continue
		}
		netCfg, ok := cfg.Network(o.Bridge)
		if !ok {
			continue
		}
		prefix := netip.PrefixFrom(o.IP, 32)
		d.StaticRoutes[prefix.String()] = StaticRoute{
			Prefix: prefix,
			Bridge: o.Bridge,
			Tag:    cfg.FRR.StaticTag,
		}
		d.Networks[prefix.String()] = Network{Prefix: prefix}

		if netCfg.BGP == nil || !hasTag(o.Tags, netCfg.BGP.Config.Tag) {
			continue
		}
		pc, ok := cfg.Peer(o.VMID, o.NIC)
		if !ok {
			continue
		}
		allowed := make([]netip.Prefix, 0, len(pc.AllowedPrefixes))
		for _, p := range pc.AllowedPrefixes {
			if netCfg.BGP.VIPPool.Bits() <= p.Bits() && netCfg.BGP.VIPPool.Contains(p.Addr()) &&
				withinAny(p, netCfg.AcceptRanges) {
				allowed = append(allowed, p)
			}
		}
		if len(allowed) == 0 {
			continue
		}
		name := PolicyName(o.VMID, o.NIC)
		d.Policies[name] = Policy{
			Name:        name,
			Prefixes:    append([]netip.Prefix(nil), allowed...),
			HasRouteMap: true,
		}
		d.Peers[o.IP.String()] = Peer{
			VMID:            o.VMID,
			NIC:             o.NIC,
			IP:              o.IP,
			PeerGroup:       netCfg.BGP.Config.PeerGroup,
			Description:     fmt.Sprintf("pve-routed-vm%d-net%d", o.VMID, o.NIC),
			PrefixListName:  name,
			RouteMapName:    name,
			AllowedPrefixes: allowed,
			MaximumPrefix:   pc.MaximumPrefix,
		}
	}
	return d
}

func PolicyName(vmid, nic int) string {
	return fmt.Sprintf("PVER-%d-%d", vmid, nic)
}

func hasTag(tags []string, want string) bool {
	for _, t := range tags {
		if t == want {
			return true
		}
	}
	return false
}

func withinAny(p netip.Prefix, ranges []netip.Prefix) bool {
	for _, r := range ranges {
		if r.Bits() <= p.Bits() && r.Contains(p.Addr()) {
			return true
		}
	}
	return false
}

func sortedPrefixes(in []netip.Prefix) []netip.Prefix {
	out := append([]netip.Prefix(nil), in...)
	sort.Slice(out, func(i, j int) bool { return out[i].String() < out[j].String() })
	return out
}
