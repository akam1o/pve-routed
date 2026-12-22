package metrics

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"
)

type Metrics struct {
	mu sync.Mutex

	lastSuccess      float64
	passesTotal      uint64
	passFailures     uint64
	lastDuration     float64
	expectedRoutes   int
	actualRoutes     int
	expectedPeers    int
	actualPeers      int
	conflicts        int
	unknown          int
	drift            int
	queueDepth       int
	peersEstablished int
	peersTotal       int
	eventLatency     float64
	appliedTotal     uint64
	verifiedTotal    uint64
	incompleteTotal  uint64
	eventCounts      map[string]uint64
	decisionCounts   map[string]uint64
}

func New() *Metrics {
	return &Metrics{
		eventCounts:    map[string]uint64{},
		decisionCounts: map[string]uint64{},
	}
}

func (m *Metrics) ObserveEvent(kind string) {
	m.mu.Lock()
	m.eventCounts[kind]++
	m.mu.Unlock()
}

func (m *Metrics) ObserveDecision(outcome string) {
	m.mu.Lock()
	m.decisionCounts[outcome]++
	m.mu.Unlock()
}

type PassObservation struct {
	Duration         time.Duration
	Failed           bool
	ExpectedRoutes   int
	ActualRoutes     int
	ExpectedPeers    int
	ActualPeers      int
	Conflicts        int
	Unknown          int
	Drift            int
	QueueDepth       int
	PeersEstablished int
	PeersTotal       int
	EventLatency     time.Duration
	Applied          bool
	Verified         bool
	Incomplete       bool
}

func (m *Metrics) ObservePass(o PassObservation) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.passesTotal++
	m.lastDuration = o.Duration.Seconds()
	if o.Failed {
		m.passFailures++
	} else {
		m.lastSuccess = float64(time.Now().UnixNano()) / 1e9
	}
	m.expectedRoutes = o.ExpectedRoutes
	m.actualRoutes = o.ActualRoutes
	m.expectedPeers = o.ExpectedPeers
	m.actualPeers = o.ActualPeers
	m.conflicts = o.Conflicts
	m.unknown = o.Unknown
	m.drift = o.Drift
	m.queueDepth = o.QueueDepth
	m.peersEstablished = o.PeersEstablished
	m.peersTotal = o.PeersTotal
	if o.EventLatency > 0 {
		m.eventLatency = o.EventLatency.Seconds()
	}
	if o.Applied {
		m.appliedTotal++
	}
	if o.Verified {
		m.verifiedTotal++
	}
	if o.Incomplete {
		m.incompleteTotal++
	}
}

func (m *Metrics) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/metrics" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		m.mu.Lock()
		defer m.mu.Unlock()
		var b strings.Builder
		writeMetric(&b, "pve_routed_last_success_timestamp_seconds", "gauge", "Unix timestamp of the last successful reconcile pass.", fmt.Sprintf("%.3f", m.lastSuccess))
		writeMetric(&b, "pve_routed_passes_total", "counter", "Total reconcile passes.", fmt.Sprintf("%d", m.passesTotal))
		writeMetric(&b, "pve_routed_pass_failures_total", "counter", "Failed reconcile passes.", fmt.Sprintf("%d", m.passFailures))
		writeMetric(&b, "pve_routed_sync_duration_seconds", "gauge", "Duration of the last reconcile pass.", fmt.Sprintf("%.6f", m.lastDuration))
		writeMetric(&b, "pve_routed_event_to_frr_latency_seconds", "gauge", "Latency from an event trigger to reconcile completion.", fmt.Sprintf("%.6f", m.eventLatency))
		writeMetric(&b, "pve_routed_expected_routes", "gauge", "Desired managed /32 static routes.", fmt.Sprintf("%d", m.expectedRoutes))
		writeMetric(&b, "pve_routed_actual_routes", "gauge", "Managed /32 static routes present in FRR.", fmt.Sprintf("%d", m.actualRoutes))
		writeMetric(&b, "pve_routed_expected_peers", "gauge", "Desired managed BGP peers.", fmt.Sprintf("%d", m.expectedPeers))
		writeMetric(&b, "pve_routed_actual_peers", "gauge", "Managed BGP peers present in FRR.", fmt.Sprintf("%d", m.actualPeers))
		writeMetric(&b, "pve_routed_peers_established", "gauge", "BGP peers in Established state.", fmt.Sprintf("%d", m.peersEstablished))
		writeMetric(&b, "pve_routed_peers_total", "gauge", "BGP peers reported by FRR summary.", fmt.Sprintf("%d", m.peersTotal))
		writeMetric(&b, "pve_routed_conflicts", "gauge", "Duplicate fixed-IP conflicts in the last pass.", fmt.Sprintf("%d", m.conflicts))
		writeMetric(&b, "pve_routed_unknown", "gauge", "VMs in Unknown phase in the last pass.", fmt.Sprintf("%d", m.unknown))
		writeMetric(&b, "pve_routed_drift", "gauge", "Running-IP drift entries in the last pass.", fmt.Sprintf("%d", m.drift))
		writeMetric(&b, "pve_routed_queue_depth", "gauge", "Pending event keys in the debouncer queue.", fmt.Sprintf("%d", m.queueDepth))
		writeMetric(&b, "pve_routed_applied_total", "counter", "Passes that applied FRR changes.", fmt.Sprintf("%d", m.appliedTotal))
		writeMetric(&b, "pve_routed_verified_total", "counter", "Passes that verified FIB and BGP state.", fmt.Sprintf("%d", m.verifiedTotal))
		writeMetric(&b, "pve_routed_incomplete_inventory_total", "counter", "Passes with incomplete inventory.", fmt.Sprintf("%d", m.incompleteTotal))
		writeMapMetrics(&b, "pve_routed_events_total", "Events observed by kind.", m.eventCounts)
		writeMapMetrics(&b, "pve_routed_decisions_total", "Ownership decisions by outcome.", m.decisionCounts)
		_, _ = w.Write([]byte(b.String()))
	})
}

func writeMetric(b *strings.Builder, name, typ, help, value string) {
	fmt.Fprintf(b, "# HELP %s %s\n# TYPE %s %s\n%s %s\n", name, help, name, typ, name, value)
}

func writeMapMetrics(b *strings.Builder, name, help string, values map[string]uint64) {
	fmt.Fprintf(b, "# HELP %s %s\n# TYPE %s counter\n", name, help, name)
	keys := make([]string, 0, len(values))
	for k := range values {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		fmt.Fprintf(b, "%s{kind=%q} %d\n", name, k, values[k])
	}
}

// Serve exposes /metrics until ctx is cancelled.
func Serve(ctx context.Context, addr string, m *Metrics) error {
	if addr == "" {
		return nil
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	srv := &http.Server{Handler: m.Handler()}
	go func() {
		<-ctx.Done()
		_ = srv.Close()
	}()
	err = srv.Serve(ln)
	if err == http.ErrServerClosed {
		return nil
	}
	return err
}
