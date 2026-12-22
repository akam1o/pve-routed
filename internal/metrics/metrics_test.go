package metrics

import (
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestHandler(t *testing.T) {
	m := New()
	m.ObserveEvent("link-new")
	m.ObserveDecision("advertise")
	m.ObserveDecision("duplicate")
	m.ObservePass(PassObservation{
		Duration: 250 * time.Millisecond, ExpectedRoutes: 3, ActualRoutes: 3,
		ExpectedPeers: 1, ActualPeers: 1, Conflicts: 1, Unknown: 0,
		Drift: 1, QueueDepth: 2, PeersEstablished: 1, PeersTotal: 2,
		EventLatency: 50 * time.Millisecond,
		Applied:      true, Verified: true,
	})
	req := httptest.NewRequest("GET", "/metrics", nil)
	rec := httptest.NewRecorder()
	m.Handler().ServeHTTP(rec, req)
	body := rec.Body.String()
	for _, want := range []string{
		"pve_routed_passes_total 1",
		"pve_routed_event_to_frr_latency_seconds 0.050000",
		"pve_routed_expected_routes 3",
		"pve_routed_conflicts 1",
		"pve_routed_drift 1",
		"pve_routed_queue_depth 2",
		"pve_routed_peers_established 1",
		"pve_routed_peers_total 2",
		"pve_routed_applied_total 1",
		"pve_routed_verified_total 1",
		`pve_routed_events_total{kind="link-new"} 1`,
		`pve_routed_decisions_total{kind="duplicate"} 1`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q in:\n%s", want, body)
		}
	}
}
