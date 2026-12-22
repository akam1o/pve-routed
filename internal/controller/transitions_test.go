package controller

import (
	"testing"
	"time"

	"github.com/akam1o/pve-routed/internal/ownership"
)

func TestTransitionTracker(t *testing.T) {
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	tr := NewTransitionTracker(100*time.Millisecond, 5*time.Second, time.Second)
	dec := []ownership.Decision{
		{VMID: 201, Phase: ownership.PhasePreparing},
		{VMID: 202, Phase: ownership.PhaseActive},
	}
	tr.Update(dec, now)
	if tr.Len() != 1 {
		t.Fatalf("len = %d", tr.Len())
	}
	if got, ok := tr.Targets()[201]; !ok || !got {
		t.Fatalf("targets = %v", tr.Targets())
	}
	next, ok := tr.Next()
	if !ok || !next.Equal(now.Add(100*time.Millisecond)) {
		t.Fatalf("next = %v ok=%v", next, ok)
	}
	// After the burst period the interval backs off to maxInterval.
	tr.Update(dec, now.Add(6*time.Second))
	next, _ = tr.Next()
	if !next.Equal(now.Add(6*time.Second + time.Second)) {
		t.Fatalf("backoff next = %v", next)
	}
	// Resolving the transition removes the target.
	tr.Update([]ownership.Decision{{VMID: 201, Phase: ownership.PhaseActive}}, now.Add(7*time.Second))
	if tr.Len() != 0 {
		t.Fatalf("len after resolve = %d", tr.Len())
	}
	if _, ok := tr.Next(); ok {
		t.Fatal("expected no next after resolve")
	}
}
