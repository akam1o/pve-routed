package watchers

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/akam1o/pve-routed/internal/events"
)

type EventKind string

const (
	EventResume          EventKind = "resume"
	EventStop            EventKind = "stop"
	EventShutdown        EventKind = "shutdown"
	EventReset           EventKind = "reset"
	EventMigration       EventKind = "migration"
	EventNICChange       EventKind = "nic-change"
	EventProcessExit     EventKind = "process-exit"
	EventQMPConnected    EventKind = "qmp-connected"
	EventQMPDisconnected EventKind = "qmp-disconnected"
	EventDegraded        EventKind = "degraded"
	EventOther           EventKind = "other"
)

type Event struct {
	VMID   int
	Kind   EventKind
	Detail string
	At     time.Time
}

type Config struct {
	Source     string // auto, qmp, pidfd
	QMPSocket  string // optional printf-style pattern with %d for VMID
	QMPTimeout time.Duration
}

type monitor struct {
	vmid   int
	pid    int
	start  uint64
	source string
	cancel context.CancelFunc
}

// Watcher manages one QEMU event monitor per local VMID, keyed by PID and
// process start time. Multiple TAPs for the same VM share one monitor.
type Watcher struct {
	ctx     context.Context
	cancel  context.CancelFunc
	cfg     Config
	onEvent func(Event)

	mu       sync.Mutex
	monitors map[int]*monitor
	wg       sync.WaitGroup

	qmpDial    func(ctx context.Context, path string) (*events.QMPClient, error)
	pidfdWatch func(ctx context.Context, pid int, onExit func()) error
	procStart  func(pid int) (uint64, error)
}

func New(ctx context.Context, cfg Config, onEvent func(Event)) *Watcher {
	wctx, cancel := context.WithCancel(ctx)
	if cfg.QMPTimeout <= 0 {
		cfg.QMPTimeout = 3 * time.Second
	}
	if cfg.Source == "" {
		cfg.Source = "auto"
	}
	return &Watcher{
		ctx: wctx, cancel: cancel, cfg: cfg, onEvent: onEvent,
		monitors:   map[int]*monitor{},
		qmpDial:    events.DialQMP,
		pidfdWatch: events.WatchProcessExit,
		procStart:  events.ProcessStartTime,
	}
}

func (w *Watcher) emit(vmid int, kind EventKind, detail string) {
	if w.onEvent == nil {
		return
	}
	w.onEvent(Event{VMID: vmid, Kind: kind, Detail: detail, At: time.Now()})
}

// Sync ensures monitors exist for local running VMs and stops monitors for VMs
// that are no longer present.
func (w *Watcher) Sync(local map[int]int) {
	for vmid, pid := range local {
		w.Ensure(vmid, pid)
	}
	w.mu.Lock()
	for vmid, m := range w.monitors {
		if _, ok := local[vmid]; !ok {
			m.cancel()
			delete(w.monitors, vmid)
		}
	}
	w.mu.Unlock()
}

// Ensure starts or replaces a monitor for vmid/pid. If the PID and process
// start time match an existing monitor, it is left running.
func (w *Watcher) Ensure(vmid, pid int) {
	if vmid <= 0 || pid <= 0 {
		return
	}
	start, _ := w.procStart(pid)
	w.mu.Lock()
	if m := w.monitors[vmid]; m != nil && m.pid == pid && m.start == start {
		w.mu.Unlock()
		return
	}
	if m := w.monitors[vmid]; m != nil {
		m.cancel()
	}
	ctx, cancel := context.WithCancel(w.ctx)
	m := &monitor{vmid: vmid, pid: pid, start: start, cancel: cancel}
	w.monitors[vmid] = m
	w.wg.Add(1)
	w.mu.Unlock()
	go w.runMonitor(ctx, m)
}

func (w *Watcher) Close() {
	w.cancel()
	w.mu.Lock()
	for vmid, m := range w.monitors {
		m.cancel()
		delete(w.monitors, vmid)
	}
	w.mu.Unlock()
	w.wg.Wait()
}

func (w *Watcher) runMonitor(ctx context.Context, m *monitor) {
	defer func() {
		w.wg.Done()
		w.mu.Lock()
		if w.monitors[m.vmid] == m {
			delete(w.monitors, m.vmid)
		}
		w.mu.Unlock()
	}()

	// Process-exit monitoring is always useful as a safety net.
	w.wg.Add(1)
	go func() {
		defer w.wg.Done()
		err := w.pidfdWatch(ctx, m.pid, func() {
			w.emit(m.vmid, EventProcessExit, fmt.Sprintf("pid %d exited", m.pid))
			m.cancel()
		})
		if err != nil && ctx.Err() == nil {
			w.emit(m.vmid, EventDegraded, "pidfd: "+err.Error())
		}
	}()

	useQMP := w.cfg.Source == "qmp" || (w.cfg.Source == "auto" && w.cfg.QMPSocket != "")
	if useQMP {
		w.runQMP(ctx, m)
	} else {
		<-ctx.Done()
	}
}

func (w *Watcher) socketPath(vmid int) string {
	pattern := w.cfg.QMPSocket
	if pattern == "" {
		pattern = "/run/qemu-server/%d.qmp"
	}
	if strings.Contains(pattern, "%d") {
		return fmt.Sprintf(pattern, vmid)
	}
	return pattern
}

func (w *Watcher) runQMP(ctx context.Context, m *monitor) {
	backoff := 100 * time.Millisecond
	path := w.socketPath(m.vmid)
	for {
		if ctx.Err() != nil {
			return
		}
		client, err := w.qmpDial(ctx, path)
		if err != nil {
			w.emit(m.vmid, EventQMPDisconnected, err.Error())
			if !sleepCtx(ctx, backoff) {
				return
			}
			backoff = nextBackoff(backoff)
			continue
		}
		capCtx, cancel := context.WithTimeout(ctx, w.cfg.QMPTimeout)
		err = client.Capabilities(capCtx)
		if err == nil {
			if status, qerr := client.QueryStatus(capCtx); qerr == nil && status != "" {
				w.emit(m.vmid, EventOther, "query-status:"+status)
			}
		}
		cancel()
		if err != nil {
			_ = client.Close()
			w.emit(m.vmid, EventQMPDisconnected, err.Error())
			if !sleepCtx(ctx, backoff) {
				return
			}
			backoff = nextBackoff(backoff)
			continue
		}
		backoff = 100 * time.Millisecond
		w.emit(m.vmid, EventQMPConnected, path)

		disconnected := false
		for !disconnected {
			select {
			case <-ctx.Done():
				_ = client.Close()
				return
			case ev, ok := <-client.Events():
				if !ok {
					_ = client.Close()
					w.emit(m.vmid, EventQMPDisconnected, "connection closed")
					disconnected = true
					break
				}
				kind, detail := mapQMPEvent(ev)
				w.emit(m.vmid, kind, detail)
			}
		}
		if !sleepCtx(ctx, backoff) {
			return
		}
		backoff = nextBackoff(backoff)
	}
}

func mapQMPEvent(ev events.QMPEvent) (EventKind, string) {
	switch ev.Name {
	case "RESUME":
		return EventResume, ev.Name
	case "STOP":
		return EventStop, ev.Name
	case "SHUTDOWN":
		return EventShutdown, ev.Name
	case "RESET":
		return EventReset, ev.Name
	case "MIGRATION":
		status := ""
		if ev.Data != nil {
			if s, ok := ev.Data["status"].(string); ok {
				status = s
			}
		}
		return EventMigration, strings.TrimSpace(ev.Name + " " + status)
	case "DEVICE_DELETED", "DEVICE_UNPLUG_GUEST_ERROR", "NIC_RX_FILTER_CHANGED":
		return EventNICChange, ev.Name
	default:
		return EventOther, ev.Name
	}
}

func sleepCtx(ctx context.Context, d time.Duration) bool {
	select {
	case <-ctx.Done():
		return false
	case <-time.After(d):
		return true
	}
}

func nextBackoff(d time.Duration) time.Duration {
	d *= 2
	if d > 5*time.Second {
		return 5 * time.Second
	}
	return d
}
