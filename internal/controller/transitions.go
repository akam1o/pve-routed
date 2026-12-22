package controller

import (
	"time"

	"github.com/akam1o/pve-routed/internal/ownership"
)

type transitionState struct {
	start    time.Time
	next     time.Time
	interval time.Duration
}

// TransitionTracker schedules short rechecks for VMs in Preparing or
// MigratingOut phases. It rechecks every interval for the first burst period
// and then backs off to maxInterval until the transition resolves.
type TransitionTracker struct {
	interval    time.Duration
	burst       time.Duration
	maxInterval time.Duration
	states      map[int]*transitionState
}

func NewTransitionTracker(interval, burst, maxInterval time.Duration) *TransitionTracker {
	if interval <= 0 {
		interval = 100 * time.Millisecond
	}
	if burst <= 0 {
		burst = 5 * time.Second
	}
	if maxInterval <= 0 {
		maxInterval = time.Second
	}
	if maxInterval < interval {
		maxInterval = interval
	}
	return &TransitionTracker{
		interval: interval, burst: burst, maxInterval: maxInterval,
		states: map[int]*transitionState{},
	}
}

// Update reconciles the active transition set from the latest decisions.
func (t *TransitionTracker) Update(decisions []ownership.Decision, now time.Time) {
	active := map[int]bool{}
	for _, dec := range decisions {
		switch dec.Phase {
		case ownership.PhasePreparing, ownership.PhaseMigratingOut:
			active[dec.VMID] = true
		}
	}
	for vmid := range t.states {
		if !active[vmid] {
			delete(t.states, vmid)
		}
	}
	for vmid := range active {
		st := t.states[vmid]
		if st == nil {
			st = &transitionState{start: now}
			t.states[vmid] = st
		}
		if now.Sub(st.start) < t.burst {
			st.interval = t.interval
		} else {
			st.interval = t.maxInterval
		}
		st.next = now.Add(st.interval)
	}
}

// Next returns the earliest scheduled recheck time and whether one exists.
func (t *TransitionTracker) Next() (time.Time, bool) {
	var earliest time.Time
	found := false
	for _, st := range t.states {
		if !found || st.next.Before(earliest) {
			earliest = st.next
			found = true
		}
	}
	return earliest, found
}

// Targets returns the VMIDs currently in transition.
func (t *TransitionTracker) Targets() map[int]bool {
	if len(t.states) == 0 {
		return nil
	}
	out := make(map[int]bool, len(t.states))
	for vmid := range t.states {
		out[vmid] = true
	}
	return out
}

func (t *TransitionTracker) Len() int { return len(t.states) }
