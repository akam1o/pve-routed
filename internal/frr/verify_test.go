package frr

import (
	"context"
	"net/netip"
	"testing"
)

type fakeVerifier struct {
	routeJSON []byte
	bgpJSON   []byte
}

func (f *fakeVerifier) ShowIPRouteJSON(context.Context, netip.Prefix) ([]byte, error) {
	return f.routeJSON, nil
}
func (f *fakeVerifier) ShowBGPIPv4JSON(context.Context, netip.Prefix) ([]byte, error) {
	return f.bgpJSON, nil
}

func TestVerifyDesiredSuccess(t *testing.T) {
	d := NewDesired()
	p := netip.MustParsePrefix("10.66.100.21/32")
	d.StaticRoutes[p.String()] = StaticRoute{Prefix: p, Bridge: "vmbr_bgp", Tag: 42000}
	d.Networks[p.String()] = Network{Prefix: p}
	v := &fakeVerifier{
		routeJSON: []byte(`{"10.66.100.21/32":{"nexthops":[{"interfaceName":"vmbr_bgp","fib":true,"active":true}]}}`),
		bgpJSON:   []byte(`{"10.66.100.21/32":{"paths":[{"valid":true,"bestpath":true}]}}`),
	}
	if err := VerifyDesired(context.Background(), v, d); err != nil {
		t.Fatal(err)
	}
}

func TestVerifyDesiredWrongBridge(t *testing.T) {
	d := NewDesired()
	p := netip.MustParsePrefix("10.66.100.21/32")
	d.StaticRoutes[p.String()] = StaticRoute{Prefix: p, Bridge: "vmbr_bgp", Tag: 42000}
	v := &fakeVerifier{
		routeJSON: []byte(`{"10.66.100.21/32":{"nexthops":[{"interfaceName":"vmbr0","fib":true,"active":true}]}}`),
	}
	if err := VerifyDesired(context.Background(), v, d); err == nil {
		t.Fatal("expected wrong bridge error")
	}
}

func TestVerifyDesiredMissingBGP(t *testing.T) {
	d := NewDesired()
	p := netip.MustParsePrefix("10.66.100.21/32")
	d.Networks[p.String()] = Network{Prefix: p}
	v := &fakeVerifier{bgpJSON: []byte(`{}`)}
	if err := VerifyDesired(context.Background(), v, d); err == nil {
		t.Fatal("expected missing BGP path error")
	}
}
