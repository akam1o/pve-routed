package controller

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/akam1o/pve-routed/internal/config"
	"github.com/akam1o/pve-routed/internal/frr"
	"github.com/akam1o/pve-routed/internal/ownership"
	"github.com/akam1o/pve-routed/internal/proxmox"
)

type fakeRunner struct {
	running string
	calls   [][]string
}

func (f *fakeRunner) ShowRunningConfig(context.Context) (string, error) { return f.running, nil }
func (f *fakeRunner) RunConfig(_ context.Context, lines []string) error {
	f.calls = append(f.calls, append([]string(nil), lines...))
	f.running = strings.Join(lines, "\n")
	return nil
}

func passTestServer(t *testing.T, failConfig bool) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api2/json/cluster/resources":
			_, _ = w.Write([]byte(`[{"id":"qemu/101","type":"qemu","vmid":101,"node":"n1"}]`))
		case "/api2/json/nodes/n1/qemu/101/config":
			if failConfig {
				http.Error(w, "boom", http.StatusInternalServerError)
				return
			}
			_, _ = w.Write([]byte(`{"net0":"virtio=BC:24:11:AA:BB:01,bridge=vmbr_bgp","ipconfig0":"ip=10.66.100.11/32,gw=10.66.100.1","digest":"d101"}`))
		case "/api2/json/nodes/n1/qemu/101/status/current":
			_, _ = w.Write([]byte(`{"vmid":101,"status":"running","qmpstatus":"running","pid":101,"uptime":200}`))
		default:
			http.NotFound(w, r)
		}
	}))
}

func passTestClient(t *testing.T, cfg *config.Config, url string) *proxmox.Client {
	t.Helper()
	tokenPath := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenPath, []byte("root@pam!pve-routed=secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg.Proxmox.Endpoint = url
	c, err := proxmox.NewClient(url, tokenPath, "")
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestRunPassDryRunDoesNotWrite(t *testing.T) {
	srv := passTestServer(t, false)
	defer srv.Close()
	cfg, err := config.Load([]byte(controllerConfig))
	if err != nil {
		t.Fatal(err)
	}
	client := passTestClient(t, cfg, srv.URL)
	runner := &fakeRunner{}
	res, err := RunPass(context.Background(), cfg, client, runner, "n1", nil, PassOptions{Now: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	if len(runner.calls) != 0 {
		t.Fatalf("dry-run wrote FRR: %v", runner.calls)
	}
	if len(res.Plan.Lines) == 0 {
		t.Fatal("expected plan lines")
	}
}

func TestRunPassActiveApplies(t *testing.T) {
	srv := passTestServer(t, false)
	defer srv.Close()
	cfg, err := config.Load([]byte(controllerConfig))
	if err != nil {
		t.Fatal(err)
	}
	client := passTestClient(t, cfg, srv.URL)
	runner := &fakeRunner{}
	res, err := RunPass(context.Background(), cfg, client, runner, "n1", nil, PassOptions{Active: true, Now: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	if !res.Applied || len(runner.calls) != 1 {
		t.Fatalf("applied=%v calls=%d", res.Applied, len(runner.calls))
	}
	if !strings.Contains(strings.Join(runner.calls[0], "\n"), "ip route 10.66.100.11/32 vmbr_bgp tag 42000") {
		t.Fatalf("calls = %v", runner.calls)
	}
}

func TestRunPassActiveSkipsIncompleteInventory(t *testing.T) {
	srv := passTestServer(t, true)
	defer srv.Close()
	cfg, err := config.Load([]byte(controllerConfig))
	if err != nil {
		t.Fatal(err)
	}
	client := passTestClient(t, cfg, srv.URL)
	prev := map[ownership.RecordKey]ownership.Record{
		{VMID: 101, NIC: 0}: {
			VMID: 101, NIC: 0, Node: "n1", Bridge: "vmbr_bgp",
			IP: netipMust("10.66.100.11"), Outcome: ownership.OutcomeAdvertise,
			Phase: ownership.PhaseActive,
		},
	}
	runner := &fakeRunner{}
	res, err := RunPass(context.Background(), cfg, client, runner, "n1", prev, PassOptions{Active: true, Now: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	if res.Discovery.Complete {
		t.Fatal("expected incomplete discovery")
	}
	if res.Applied || len(runner.calls) != 0 {
		t.Fatalf("writes happened on incomplete inventory: %v", runner.calls)
	}
	if res.SkippedReason == "" {
		t.Fatal("expected skipped reason")
	}
}

type fakeVerifierRunner struct {
	fakeRunner
	routeJSON []byte
	bgpJSON   []byte
}

func (f *fakeVerifierRunner) ShowIPRouteJSON(context.Context, netip.Prefix) ([]byte, error) {
	return f.routeJSON, nil
}
func (f *fakeVerifierRunner) ShowBGPIPv4JSON(context.Context, netip.Prefix) ([]byte, error) {
	return f.bgpJSON, nil
}

func TestRunPassVerifiesOperationalState(t *testing.T) {
	srv := passTestServer(t, false)
	defer srv.Close()
	cfg, err := config.Load([]byte(controllerConfig))
	if err != nil {
		t.Fatal(err)
	}
	client := passTestClient(t, cfg, srv.URL)
	runner := &fakeVerifierRunner{
		routeJSON: []byte(`{"10.66.100.11/32":{"nexthops":[{"interfaceName":"vmbr_bgp","fib":true,"active":true}]}}`),
		bgpJSON:   []byte(`{"10.66.100.11/32":{"paths":[{"valid":true,"bestpath":true}]}}`),
	}
	res, err := RunPass(context.Background(), cfg, client, runner, "n1", nil, PassOptions{Active: true, Now: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	if !res.Applied || !res.Verified {
		t.Fatalf("applied=%v verified=%v", res.Applied, res.Verified)
	}

	runner2 := &fakeVerifierRunner{
		routeJSON: []byte(`{"10.66.100.11/32":{"nexthops":[{"interfaceName":"vmbr0","fib":true,"active":true}]}}`),
		bgpJSON:   []byte(`{"10.66.100.11/32":{"paths":[{"valid":true,"bestpath":true}]}}`),
	}
	if _, err := RunPass(context.Background(), cfg, client, runner2, "n1", nil, PassOptions{Active: true, Now: time.Now()}); err == nil {
		t.Fatal("expected operational verification failure")
	}
}

type flakyVerifier struct{ calls int }

func (f *flakyVerifier) ShowIPRouteJSON(context.Context, netip.Prefix) ([]byte, error) {
	f.calls++
	if f.calls == 1 {
		return []byte(`{}`), nil
	}
	return []byte(`{"10.66.100.11/32":[{"nexthops":[{"interfaceName":"vmbr_bgp","fib":true,"active":true}]}]}`), nil
}
func (f *flakyVerifier) ShowBGPIPv4JSON(context.Context, netip.Prefix) ([]byte, error) {
	return []byte(`{"prefix":"10.66.100.11/32","paths":[{"valid":true}]}`), nil
}

func TestVerifyWithRetry(t *testing.T) {
	d := frr.NewDesired()
	p := netip.MustParsePrefix("10.66.100.11/32")
	d.StaticRoutes[p.String()] = frr.StaticRoute{Prefix: p, Bridge: "vmbr_bgp", Tag: 42000}
	d.Networks[p.String()] = frr.Network{Prefix: p}
	v := &flakyVerifier{}
	if err := verifyWithRetry(context.Background(), v, d, time.Second); err != nil {
		t.Fatal(err)
	}
	if v.calls < 2 {
		t.Fatalf("expected retry, calls=%d", v.calls)
	}
}

func netipMust(s string) netip.Addr {
	return netip.MustParseAddr(s)
}
