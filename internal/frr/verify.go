package frr

import (
	"context"
	"encoding/json"
	"fmt"
	"net/netip"
)

// Verifier checks operational FRR state (FIB and BGP) after configuration is
// applied. It is optional on Runner implementations.
type Verifier interface {
	ShowIPRouteJSON(ctx context.Context, prefix netip.Prefix) ([]byte, error)
	ShowBGPIPv4JSON(ctx context.Context, prefix netip.Prefix) ([]byte, error)
}

func (v *VtyshRunner) ShowIPRouteJSON(ctx context.Context, prefix netip.Prefix) ([]byte, error) {
	return v.exec(ctx, "-c", "show ip route "+prefix.String()+" json")
}

func (v *VtyshRunner) ShowBGPIPv4JSON(ctx context.Context, prefix netip.Prefix) ([]byte, error) {
	return v.exec(ctx, "-c", "show bgp ipv4 unicast "+prefix.String()+" json")
}

// VerifyDesired checks that every desired static route points at the expected
// bridge in the FIB and that every desired /32 is present as a BGP path.
func VerifyDesired(ctx context.Context, v Verifier, desired Desired) error {
	for _, key := range sortedKeys(desired.StaticRoutes) {
		r := desired.StaticRoutes[key]
		raw, err := v.ShowIPRouteJSON(ctx, r.Prefix)
		if err != nil {
			return fmt.Errorf("verify FIB %s: %w", r.Prefix, err)
		}
		if err := verifyRouteJSON(raw, r.Bridge); err != nil {
			return fmt.Errorf("verify FIB %s via %s: %w", r.Prefix, r.Bridge, err)
		}
	}
	for _, key := range sortedKeys(desired.Networks) {
		n := desired.Networks[key]
		raw, err := v.ShowBGPIPv4JSON(ctx, n.Prefix)
		if err != nil {
			return fmt.Errorf("verify BGP %s: %w", n.Prefix, err)
		}
		if err := verifyBGPJSON(raw); err != nil {
			return fmt.Errorf("verify BGP %s: %w", n.Prefix, err)
		}
	}
	return nil
}

func verifyRouteJSON(raw []byte, bridge string) error {
	var doc any
	if err := json.Unmarshal(raw, &doc); err != nil {
		return fmt.Errorf("decode JSON: %w", err)
	}
	foundNexthops := false
	var walk func(any) bool
	walk = func(v any) bool {
		switch x := v.(type) {
		case map[string]any:
			if nh, ok := x["nexthops"].([]any); ok {
				foundNexthops = true
				for _, item := range nh {
					m, ok := item.(map[string]any)
					if !ok {
						continue
					}
					ifName, _ := m["interfaceName"].(string)
					if ifName != bridge {
						continue
					}
					if fib, ok := m["fib"].(bool); ok && !fib {
						continue
					}
					if active, ok := m["active"].(bool); ok && !active {
						continue
					}
					return true
				}
			}
			for _, child := range x {
				if walk(child) {
					return true
				}
			}
		case []any:
			for _, child := range x {
				if walk(child) {
					return true
				}
			}
		}
		return false
	}
	if walk(doc) {
		return nil
	}
	if !foundNexthops {
		return fmt.Errorf("no nexthops found in route JSON")
	}
	return fmt.Errorf("no active FIB nexthop via %s", bridge)
}

func verifyBGPJSON(raw []byte) error {
	var doc any
	if err := json.Unmarshal(raw, &doc); err != nil {
		return fmt.Errorf("decode JSON: %w", err)
	}
	foundPaths := false
	var walk func(any) bool
	walk = func(v any) bool {
		switch x := v.(type) {
		case map[string]any:
			if paths, ok := x["paths"].([]any); ok {
				foundPaths = true
				for _, item := range paths {
					m, ok := item.(map[string]any)
					if !ok {
						continue
					}
					if valid, ok := m["valid"].(bool); ok && !valid {
						continue
					}
					if best, ok := m["bestpath"].(bool); ok && !best {
						continue
					}
					return true
				}
			}
			for _, child := range x {
				if walk(child) {
					return true
				}
			}
		case []any:
			for _, child := range x {
				if walk(child) {
					return true
				}
			}
		}
		return false
	}
	if walk(doc) {
		return nil
	}
	if !foundPaths {
		return fmt.Errorf("no BGP paths found")
	}
	return fmt.Errorf("no valid/best BGP path")
}
