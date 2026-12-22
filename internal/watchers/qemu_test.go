package watchers

import (
	"bufio"
	"context"
	"encoding/json"
	"net"
	"path/filepath"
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

func TestWatcherQMPPath(t *testing.T) {
	dir := t.TempDir()
	sock := filepath.Join(dir, "qmp.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		_, _ = conn.Write([]byte(`{"QMP":{"version":{"qemu":{"major":11,"minor":1,"micro":3}}}}` + "\n"))
		sc := bufio.NewScanner(conn)
		for sc.Scan() {
			var req map[string]any
			if err := json.Unmarshal(sc.Bytes(), &req); err != nil {
				return
			}
			id := req["id"]
			exec, _ := req["execute"].(string)
			switch exec {
			case "qmp_capabilities":
				b, _ := json.Marshal(map[string]any{"return": map[string]any{}, "id": id})
				_, _ = conn.Write(append(b, '\n'))
			case "query-status":
				b, _ := json.Marshal(map[string]any{"return": map[string]any{"status": "running"}, "id": id})
				_, _ = conn.Write(append(b, '\n'))
				_, _ = conn.Write([]byte(`{"event":"RESUME","data":{}}` + "\n"))
			}
		}
	}()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	evCh := make(chan Event, 32)
	w := New(ctx, Config{Source: "qmp", QMPSocket: sock}, func(e Event) { evCh <- e })
	w.procStart = func(pid int) (uint64, error) { return uint64(pid), nil }
	w.pidfdWatch = func(ctx context.Context, pid int, onExit func()) error {
		<-ctx.Done()
		return ctx.Err()
	}
	w.Ensure(201, 1001)
	deadline := time.After(2 * time.Second)
	gotResume := false
	for !gotResume {
		select {
		case ev := <-evCh:
			if ev.Kind == EventResume && ev.VMID == 201 {
				gotResume = true
			}
		case <-deadline:
			t.Fatal("timed out waiting for QMP RESUME event")
		}
	}
	w.Close()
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
