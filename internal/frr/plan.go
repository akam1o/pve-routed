package frr

import (
	"bufio"
	"fmt"
	"net/netip"
	"sort"
	"strconv"
	"strings"

	"github.com/akam1o/pve-routed/internal/config"
)

// Current is the managed subset parsed from FRR's running config.
type Current struct {
	StaticRoutes map[string]StaticRoute
	Networks     map[string]Network
	Peers        map[string]Peer
	Policies     map[string]Policy
}

func EmptyCurrent() Current {
	return Current{
		StaticRoutes: map[string]StaticRoute{},
		Networks:     map[string]Network{},
		Peers:        map[string]Peer{},
		Policies:     map[string]Policy{},
	}
}

// ParseRunningConfig extracts pve-routed-owned objects from `show
// running-config`. Base configuration (host IP, leaf neighbors, manual
// routes) is intentionally ignored.
func ParseRunningConfig(text string, cfg *config.Config) Current {
	cur := EmptyCurrent()
	inBGP := false
	inAF := false
	peersByIP := map[string]*Peer{}
	prefixesByName := map[string][]netip.Prefix{}
	routeMaps := map[string]bool{}

	scanner := bufio.NewScanner(strings.NewReader(text))
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "!") || strings.HasPrefix(line, "#") {
			continue
		}
		f := strings.Fields(line)
		switch {
		case len(f) >= 3 && f[0] == "router" && f[1] == "bgp":
			inBGP = true
			inAF = false
		case inBGP && len(f) >= 3 && f[0] == "address-family" && f[1] == "ipv4" && f[2] == "unicast":
			inAF = true
		case inBGP && len(f) >= 1 && f[0] == "exit-address-family":
			inAF = false
		case inBGP && len(f) == 1 && f[0] == "exit":
			inBGP = false
			inAF = false
		case len(f) >= 4 && f[0] == "ip" && f[1] == "route":
			p, err := netip.ParsePrefix(f[2])
			if err != nil || !p.Addr().Is4() || p.Bits() != 32 {
				continue
			}
			bridge := f[3]
			if _, ok := cfg.Network(bridge); !ok {
				continue
			}
			var tag uint32
			hasTag := false
			for i := 4; i+1 < len(f); i++ {
				if f[i] == "tag" {
					v, err := strconv.ParseUint(f[i+1], 10, 32)
					if err == nil {
						tag = uint32(v)
						hasTag = true
					}
					break
				}
			}
			if !hasTag || tag != cfg.FRR.StaticTag {
				continue
			}
			cur.StaticRoutes[p.String()] = StaticRoute{Prefix: p, Bridge: bridge, Tag: tag}
		case len(f) >= 2 && f[0] == "ip" && f[1] == "prefix-list":
			if len(f) >= 7 && strings.HasPrefix(f[2], "PVER-") && f[5] == "permit" {
				p, err := netip.ParsePrefix(f[6])
				if err == nil && p.Addr().Is4() {
					prefixesByName[f[2]] = append(prefixesByName[f[2]], p)
				}
			}
		case len(f) >= 2 && f[0] == "route-map" && strings.HasPrefix(f[1], "PVER-"):
			routeMaps[f[1]] = true
		case inBGP && inAF && len(f) >= 2 && f[0] == "network":
			p, err := netip.ParsePrefix(f[1])
			if err == nil && isManagedFixedPrefix(cfg, p) {
				cur.Networks[p.String()] = Network{Prefix: p}
			}
		case inBGP && len(f) >= 3 && f[0] == "neighbor":
			ip, err := netip.ParseAddr(f[1])
			if err != nil || !ip.Is4() {
				continue
			}
			key := ip.String()
			peer := peersByIP[key]
			if peer == nil {
				peer = &Peer{IP: ip}
				peersByIP[key] = peer
			}
			switch f[2] {
			case "peer-group":
				if len(f) >= 4 {
					peer.PeerGroup = f[3]
				}
			case "description":
				peer.Description = strings.Join(f[3:], " ")
			case "route-map":
				if len(f) >= 5 && f[4] == "in" {
					peer.RouteMapName = f[3]
				}
			case "maximum-prefix":
				if len(f) >= 4 {
					if n, err := strconv.Atoi(f[3]); err == nil {
						peer.MaximumPrefix = n
					}
				}
			}
		}
	}

	for name, prefixes := range prefixesByName {
		cur.Policies[name] = Policy{
			Name:        name,
			Prefixes:    sortedPrefixes(prefixes),
			HasRouteMap: routeMaps[name],
		}
	}
	for name := range routeMaps {
		if _, ok := cur.Policies[name]; !ok {
			cur.Policies[name] = Policy{Name: name, HasRouteMap: true}
		}
	}
	for key, peer := range peersByIP {
		if !strings.HasPrefix(peer.Description, "pve-routed-vm") {
			continue
		}
		if p, ok := cur.Policies[peer.RouteMapName]; ok {
			peer.PrefixListName = p.Name
			peer.AllowedPrefixes = append([]netip.Prefix(nil), p.Prefixes...)
		}
		cur.Peers[key] = *peer
	}
	return cur
}

func isManagedFixedPrefix(cfg *config.Config, p netip.Prefix) bool {
	if !p.Addr().Is4() || p.Bits() != 32 {
		return false
	}
	for _, n := range cfg.CompiledNetworks() {
		if n.FixedPool.Contains(p.Addr()) && !n.Excluded[p.Addr()] {
			return true
		}
	}
	return false
}

// Plan is an ordered list of vtysh config lines. Context lines such as
// "router bgp" and "address-family" are included so the plan can be fed to
// vtysh in order.
type Plan struct {
	Lines []string
}

func Diff(current Current, desired Desired, cfg *config.Config) Plan {
	var p Plan

	// 1. Withdraw peers that are gone or changed.
	for _, key := range sortedKeys(current.Peers) {
		cur := current.Peers[key]
		des, ok := desired.Peers[key]
		if ok && peersEqual(cur, des) {
			continue
		}
		p.Lines = append(p.Lines, fmt.Sprintf("router bgp %d", cfg.FRR.ASN))
		p.Lines = append(p.Lines, "no neighbor "+key)
		p.Lines = append(p.Lines, "exit")
	}

	// 2. Withdraw networks.
	for _, key := range sortedKeys(current.Networks) {
		if _, ok := desired.Networks[key]; ok {
			continue
		}
		p.Lines = append(p.Lines,
			fmt.Sprintf("router bgp %d", cfg.FRR.ASN),
			"address-family ipv4 unicast",
			"no network "+key,
			"exit-address-family",
			"exit",
		)
	}

	// 3. Withdraw policies.
	for _, name := range sortedKeys(current.Policies) {
		cur := current.Policies[name]
		des, ok := desired.Policies[name]
		if ok && policiesEqual(cur, des) {
			continue
		}
		if cur.HasRouteMap {
			p.Lines = append(p.Lines, "no route-map "+name)
		}
		p.Lines = append(p.Lines, "no ip prefix-list "+name)
	}

	// 4. Withdraw static routes.
	for _, key := range sortedKeys(current.StaticRoutes) {
		cur := current.StaticRoutes[key]
		des, ok := desired.StaticRoutes[key]
		if ok && staticRoutesEqual(cur, des) {
			continue
		}
		p.Lines = append(p.Lines, fmt.Sprintf("no ip route %s %s tag %d", key, cur.Bridge, cur.Tag))
	}

	// 5. Add/update static routes before networks (FIB before BGP).
	for _, key := range sortedKeys(desired.StaticRoutes) {
		des := desired.StaticRoutes[key]
		cur, ok := current.StaticRoutes[key]
		if ok && staticRoutesEqual(cur, des) {
			continue
		}
		p.Lines = append(p.Lines, fmt.Sprintf("ip route %s %s tag %d", key, des.Bridge, des.Tag))
	}

	// 6. Add/update networks.
	for _, key := range sortedKeys(desired.Networks) {
		if _, ok := current.Networks[key]; ok {
			continue
		}
		p.Lines = append(p.Lines,
			fmt.Sprintf("router bgp %d", cfg.FRR.ASN),
			"address-family ipv4 unicast",
			"network "+key,
			"exit-address-family",
			"exit",
		)
	}

	// 7. Add/update policies before peers.
	for _, name := range sortedKeys(desired.Policies) {
		des := desired.Policies[name]
		cur, ok := current.Policies[name]
		if ok && policiesEqual(cur, des) {
			continue
		}
		for i, prefix := range sortedPrefixes(des.Prefixes) {
			p.Lines = append(p.Lines, fmt.Sprintf("ip prefix-list %s seq %d permit %s", name, (i+1)*10, prefix))
		}
		if des.HasRouteMap {
			p.Lines = append(p.Lines,
				"route-map "+name+" permit 10",
				"match ip address prefix-list "+name,
				"exit",
			)
		}
	}

	// 8. Add/update peers.
	for _, key := range sortedKeys(desired.Peers) {
		des := desired.Peers[key]
		cur, ok := current.Peers[key]
		if ok && peersEqual(cur, des) {
			continue
		}
		p.Lines = append(p.Lines,
			fmt.Sprintf("router bgp %d", cfg.FRR.ASN),
			fmt.Sprintf("neighbor %s peer-group %s", key, des.PeerGroup),
			fmt.Sprintf("neighbor %s description %s", key, des.Description),
			"address-family ipv4 unicast",
			fmt.Sprintf("neighbor %s route-map %s in", key, des.RouteMapName),
			fmt.Sprintf("neighbor %s maximum-prefix %d", key, des.MaximumPrefix),
			"exit-address-family",
			"exit",
		)
	}
	return p
}

func staticRoutesEqual(a, b StaticRoute) bool {
	return a.Prefix == b.Prefix && a.Bridge == b.Bridge && a.Tag == b.Tag
}

func policiesEqual(a, b Policy) bool {
	if a.Name != b.Name || a.HasRouteMap != b.HasRouteMap || len(a.Prefixes) != len(b.Prefixes) {
		return false
	}
	ap := sortedPrefixes(a.Prefixes)
	bp := sortedPrefixes(b.Prefixes)
	for i := range ap {
		if ap[i] != bp[i] {
			return false
		}
	}
	return true
}

func peersEqual(a, b Peer) bool {
	if a.IP != b.IP || a.PeerGroup != b.PeerGroup || a.Description != b.Description ||
		a.PrefixListName != b.PrefixListName || a.RouteMapName != b.RouteMapName ||
		a.MaximumPrefix != b.MaximumPrefix || len(a.AllowedPrefixes) != len(b.AllowedPrefixes) {
		return false
	}
	ap := sortedPrefixes(a.AllowedPrefixes)
	bp := sortedPrefixes(b.AllowedPrefixes)
	for i := range ap {
		if ap[i] != bp[i] {
			return false
		}
	}
	return true
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
