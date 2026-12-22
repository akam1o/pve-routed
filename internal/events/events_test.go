package events

import (
	"testing"
	"time"
)

func TestParseTAPName(t *testing.T) {
	got, ok, err := ParseTAPName("tap201i0", "")
	if err != nil || !ok || got.VMID != 201 || got.NIC != 0 {
		t.Fatalf("got=%+v ok=%v err=%v", got, ok, err)
	}
	if _, ok, _ := ParseTAPName("fwbr201i0", ""); ok {
		t.Fatal("fwbr must not parse as TAP")
	}
	if _, _, err := ParseTAPName("tap1i0", "("); err == nil {
		t.Fatal("expected invalid pattern error")
	}
	if TAPName(101, 2) != "tap101i2" {
		t.Fatal("TAPName mismatch")
	}
}

func TestDebouncerCoalesces(t *testing.T) {
	d := NewDebouncer(30*time.Millisecond, 8)
	defer d.Close()
	for i := 0; i < 5; i++ {
		d.Notify(101, false)
	}
	if d.Pending() != 1 {
		t.Fatalf("pending = %d", d.Pending())
	}
	select {
	case key := <-d.C():
		if key != 101 {
			t.Fatalf("key = %d", key)
		}
	case <-time.After(200 * time.Millisecond):
		t.Fatal("timed out waiting for debounced event")
	}
	// A second burst after the first fires must be delivered again.
	d.Notify(101, false)
	select {
	case key := <-d.C():
		if key != 101 {
			t.Fatalf("key = %d", key)
		}
	case <-time.After(200 * time.Millisecond):
		t.Fatal("timed out waiting for second event")
	}
}

func TestDebouncerImmediateAndOverflow(t *testing.T) {
	d := NewDebouncer(time.Hour, 1)
	defer d.Close()
	d.Notify(1, false)
	d.Notify(1, true)
	select {
	case key := <-d.C():
		if key != 1 {
			t.Fatalf("key = %d", key)
		}
	case <-time.After(100 * time.Millisecond):
		t.Fatal("immediate notification not delivered")
	}
	d.Notify(1, true)
	d.Notify(2, true)
	if !d.Overflow() {
		t.Fatal("expected overflow flag")
	}
	d.ClearOverflow()
	if d.Overflow() {
		t.Fatal("overflow flag not cleared")
	}
}
