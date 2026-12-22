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
		routeJSON: []byte(`{"10.66.100.21/32":[{"prefix":"10.66.100.21/32","protocol":"static","tag":42000,"nexthops":[{"fib":true,"interfaceName":"vmbr_bgp","active":true}]}]}`),
		bgpJSON:   []byte(`{"prefix":"10.66.100.21/32","pathCount":1,"paths":[{"valid":true,"local":true,"sourced":true,"bestpath":{"overall":true}}]}`),
	}
	if err := VerifyDesired(context.Background(), v, d); err != nil {
		t.Fatal(err)
	}
}

func TestVerifyDesiredRejectsRemovedBGPPath(t *testing.T) {
	d := NewDesired()
	p := netip.MustParsePrefix("10.66.100.21/32")
	d.Networks[p.String()] = Network{Prefix: p}
	v := &fakeVerifier{
		bgpJSON: []byte(`{"prefix":"10.66.100.21/32","paths":[{"valid":false,"removed":true,"bestpath":{"overall":true}}]}`),
	}
	if err := VerifyDesired(context.Background(), v, d); err == nil {
		t.Fatal("expected removed BGP path to fail verification")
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

func TestVerifyAbsent(t *testing.T) {
	p := netip.MustParsePrefix("10.66.100.21/32")
	v := &fakeVerifier{routeJSON: []byte(`{}`), bgpJSON: []byte(`{}`)}
	if err := VerifyAbsent(context.Background(), v, []netip.Prefix{p}); err != nil {
		t.Fatal(err)
	}
	// A transient removed BGP path is also considered absent.
	v = &fakeVerifier{routeJSON: []byte(`{}`), bgpJSON: []byte(`{"paths":[{"valid":false,"removed":true}]}`)}
	if err := VerifyAbsent(context.Background(), v, []netip.Prefix{p}); err != nil {
		t.Fatal(err)
	}
	v = &fakeVerifier{routeJSON: []byte(`{"10.66.100.21/32":[{"nexthops":[]}]}`), bgpJSON: []byte(`{}`)}
	if err := VerifyAbsent(context.Background(), v, []netip.Prefix{p}); err == nil {
		t.Fatal("expected FIB route still present")
	}
	v = &fakeVerifier{routeJSON: []byte(`{}`), bgpJSON: []byte(`{"paths":[{"valid":true}]}`)}
	if err := VerifyAbsent(context.Background(), v, []netip.Prefix{p}); err == nil {
		t.Fatal("expected BGP path still active")
	}
}

func TestCountEstablishedPeers(t *testing.T) {
	raw := []byte(`{"ipv4Unicast":{"peers":{
		"10.66.100.21":{"state":"Established"},
		"10.66.100.22":{"state":"Active"}
	}}}`)
	est, total, err := CountEstablishedPeers(raw)
	if err != nil || est != 1 || total != 2 {
		t.Fatalf("est=%d total=%d err=%v", est, total, err)
	}
	est, total, err = CountEstablishedPeers([]byte(`{}`))
	if err != nil || est != 0 || total != 0 {
		t.Fatalf("empty est=%d total=%d err=%v", est, total, err)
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
