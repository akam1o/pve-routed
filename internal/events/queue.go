package events

import (
	"sync"
	"time"
)

// Debouncer coalesces notifications per key. The first notification starts a
// timer; further notifications for the same key during that window are
// collapsed. Immediate notifications bypass the timer. When the output channel
// is full, the event is dropped and Overflow is set so callers can request a
// full sync.
type Debouncer struct {
	mu       sync.Mutex
	debounce time.Duration
	timers   map[int]*time.Timer
	out      chan int
	closed   bool
	overflow bool
}

func NewDebouncer(debounce time.Duration, capacity int) *Debouncer {
	if debounce <= 0 {
		debounce = 20 * time.Millisecond
	}
	if capacity <= 0 {
		capacity = 256
	}
	return &Debouncer{
		debounce: debounce,
		timers:   map[int]*time.Timer{},
		out:      make(chan int, capacity),
	}
}

func (d *Debouncer) C() <-chan int { return d.out }

// Pending returns the number of timers waiting plus queued output keys.
func (d *Debouncer) Pending() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return len(d.timers) + len(d.out)
}

func (d *Debouncer) Overflow() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.overflow
}

// ClearOverflow resets the overflow flag.
func (d *Debouncer) ClearOverflow() {
	d.mu.Lock()
	d.overflow = false
	d.mu.Unlock()
}

func (d *Debouncer) sendLocked(key int) {
	select {
	case d.out <- key:
	default:
		d.overflow = true
	}
}

// Notify schedules key. If immediate is true, an existing timer is cancelled
// and the key is emitted immediately.
func (d *Debouncer) Notify(key int, immediate bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return
	}
	if immediate {
		if t, ok := d.timers[key]; ok {
			t.Stop()
			delete(d.timers, key)
		}
		d.sendLocked(key)
		return
	}
	if _, ok := d.timers[key]; ok {
		return
	}
	var timer *time.Timer
	timer = time.AfterFunc(d.debounce, func() {
		d.mu.Lock()
		defer d.mu.Unlock()
		if d.closed {
			return
		}
		if d.timers[key] == timer {
			delete(d.timers, key)
		}
		d.sendLocked(key)
	})
	d.timers[key] = timer
}

func (d *Debouncer) Close() {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return
	}
	d.closed = true
	for k, t := range d.timers {
		t.Stop()
		delete(d.timers, k)
	}
	close(d.out)
}
