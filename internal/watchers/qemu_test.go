package watchers

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/akam1o/pve-routed/internal/events"
)

func TestWatcherProcessExitAndSync(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	evCh := make(chan Event, 16)
	w := New(ctx, Config{Source: "pidfd"}, func(e Event) { evCh <- e })
	w.procStart = func(pid int) (uint64, error) { return uint64(pid), nil }
	w.pidfdWatch = func(ctx context.Context, pid int, onExit func()) error {
		onExit()
		return nil
	}
	w.Ensure(101, 1001)
	select {
	case ev := <-evCh:
		if ev.Kind != EventProcessExit || ev.VMID != 101 {
			t.Fatalf("event = %+v", ev)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for process exit")
	}
	w.Close()
}

func TestWatcherGenerationChangeAndSync(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	w := New(ctx, Config{Source: "pidfd"}, nil)
	var started, active int32
	start := func(pid int) (uint64, error) { return uint64(pid), nil }
	w.procStart = start
	w.pidfdWatch = func(ctx context.Context, pid int, onExit func()) error {
		atomic.AddInt32(&started, 1)
		atomic.AddInt32(&active, 1)
		<-ctx.Done()
		atomic.AddInt32(&active, -1)
		return ctx.Err()
	}
	w.Ensure(101, 1001)
	waitFor(t, func() bool { return atomic.LoadInt32(&active) == 1 })
	// Same PID and start time must not restart the monitor.
	w.Ensure(101, 1001)
	time.Sleep(30 * time.Millisecond)
	if atomic.LoadInt32(&started) != 1 {
		t.Fatalf("monitor restarted unnecessarily: started=%d", started)
	}
	// Changed start time (PID reuse) must replace the monitor.
	w.procStart = func(pid int) (uint64, error) { return 999, nil }
	w.Ensure(101, 1001)
	waitFor(t, func() bool { return atomic.LoadInt32(&started) == 2 && atomic.LoadInt32(&active) == 1 })
	// Sync with an empty set stops the monitor.
	w.Sync(map[int]int{})
	waitFor(t, func() bool { return atomic.LoadInt32(&active) == 0 })
	w.Close()
}

func TestMapQMPEvent(t *testing.T) {
	kind, detail := mapQMPEvent(events.QMPEvent{Name: "RESUME"})
	if kind != EventResume {
		t.Fatalf("kind=%s detail=%s", kind, detail)
	}
	kind, detail = mapQMPEvent(events.QMPEvent{Name: "MIGRATION", Data: map[string]any{"status": "completed"}})
	if kind != EventMigration || detail != "MIGRATION completed" {
		t.Fatalf("kind=%s detail=%s", kind, detail)
	}
	kind, _ = mapQMPEvent(events.QMPEvent{Name: "DEVICE_DELETED"})
	if kind != EventNICChange {
		t.Fatalf("kind=%s", kind)
	}
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("condition not met in time")
}
