package snapshot

import (
	"net/netip"
	"path/filepath"
	"testing"
	"time"
)

func TestStoreRoundTrip(t *testing.T) {
	s := &Store{Dir: filepath.Join(t.TempDir(), "shared")}
	if !s.Enabled() {
		t.Fatal("expected enabled")
	}
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	in := Record{
		VMID: 101, NIC: 0, Node: "n1", MAC: "bc:24:11:aa:bb:01",
		Bridge: "vmbr_bgp", IP: netip.MustParseAddr("10.66.100.11"),
		Digest: "abc", UpdatedAt: now,
	}
	if err := s.Save(in); err != nil {
		t.Fatal(err)
	}
	got, ok, err := s.Load(101, 0)
	if err != nil || !ok {
		t.Fatalf("load ok=%v err=%v", ok, err)
	}
	if got.IP != in.IP || got.Digest != "abc" || got.MAC != in.MAC {
		t.Fatalf("got %+v", got)
	}
	list, err := s.List()
	if err != nil || len(list) != 1 {
		t.Fatalf("list=%v err=%v", list, err)
	}
	if err := s.Delete(101, 0); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := s.Load(101, 0); err != nil || ok {
		t.Fatalf("after delete ok=%v err=%v", ok, err)
	}
}

func TestDisabledStore(t *testing.T) {
	var s *Store
	if s.Enabled() {
		t.Fatal("nil store must be disabled")
	}
	if _, ok, err := s.Load(1, 0); err != nil || ok {
		t.Fatalf("ok=%v err=%v", ok, err)
	}
}
