package state

import (
	"net/netip"
	"path/filepath"
	"testing"
	"time"

	"github.com/akam1o/pve-routed/internal/ownership"
)

func TestSaveLoadRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	in := map[ownership.RecordKey]ownership.Record{
		{VMID: 101, NIC: 0}: {
			VMID: 101, NIC: 0, Node: "n1", MAC: "bc:24:11:aa:bb:01",
			Bridge: "vmbr_bgp", IP: netip.MustParseAddr("10.66.100.11"),
			Phase: ownership.PhaseActive, Outcome: ownership.OutcomeAdvertise,
			FirstSeen: now, UpdatedAt: now,
		},
	}
	if err := Save(path, in); err != nil {
		t.Fatal(err)
	}
	out, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != 1 {
		t.Fatalf("records = %d", len(out))
	}
	got := out[ownership.RecordKey{VMID: 101, NIC: 0}]
	if got.IP != in[ownership.RecordKey{VMID: 101, NIC: 0}].IP || got.Outcome != ownership.OutcomeAdvertise {
		t.Fatalf("got %+v", got)
	}
}

func TestLoadMissingIsEmpty(t *testing.T) {
	out, err := Load(filepath.Join(t.TempDir(), "missing.json"))
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != 0 {
		t.Fatalf("expected empty, got %v", out)
	}
}
