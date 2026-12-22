package controller

import (
	"net/netip"
	"path/filepath"
	"testing"
	"time"

	"github.com/akam1o/pve-routed/internal/config"
	"github.com/akam1o/pve-routed/internal/ownership"
	"github.com/akam1o/pve-routed/internal/snapshot"
)

func snapshotTestConfig(t *testing.T) *config.Config {
	t.Helper()
	cfg, err := config.Load([]byte(controllerConfig))
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func TestApplySnapshotsKeepsAppliedIPOnDrift(t *testing.T) {
	cfg := snapshotTestConfig(t)
	store := &snapshot.Store{Dir: filepath.Join(t.TempDir(), "shared")}
	now := time.Now()
	if err := store.Save(snapshot.Record{
		VMID: 101, NIC: 0, Node: "n1", MAC: "bc:24:11:aa:bb:01",
		Bridge: "vmbr_bgp", IP: netip.MustParseAddr("10.66.100.11"),
		Digest: "old", UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	d := Discovery{
		LocalNode: "n1", Complete: true,
		Observations: []ownership.Observation{{
			VMID: 101, NIC: 0, Node: "n1", MAC: "bc:24:11:aa:bb:01",
			Bridge: "vmbr_bgp", IP: netip.MustParseAddr("10.66.100.12"),
			Digest: "new", Status: "running", QMPStatus: "running",
		}},
	}
	got, drifts, err := ApplySnapshots(cfg, d, store, now, false)
	if err != nil {
		t.Fatal(err)
	}
	if got.Observations[0].IP.String() != "10.66.100.11" {
		t.Fatalf("observation IP = %s", got.Observations[0].IP)
	}
	if len(drifts) != 1 || drifts[0].AppliedIP.String() != "10.66.100.11" || drifts[0].ConfigIP.String() != "10.66.100.12" {
		t.Fatalf("drifts = %+v", drifts)
	}
}

func TestApplySnapshotsUpdatesStoppedVM(t *testing.T) {
	cfg := snapshotTestConfig(t)
	store := &snapshot.Store{Dir: filepath.Join(t.TempDir(), "shared")}
	now := time.Now()
	if err := store.Save(snapshot.Record{
		VMID: 101, NIC: 0, Node: "n1", MAC: "bc:24:11:aa:bb:01",
		Bridge: "vmbr_bgp", IP: netip.MustParseAddr("10.66.100.11"),
		Digest: "old", UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	d := Discovery{
		LocalNode: "n1", Complete: true,
		Observations: []ownership.Observation{{
			VMID: 101, NIC: 0, Node: "n1", MAC: "bc:24:11:aa:bb:01",
			Bridge: "vmbr_bgp", IP: netip.MustParseAddr("10.66.100.12"),
			Digest: "new", Status: "stopped",
		}},
	}
	if _, _, err := ApplySnapshots(cfg, d, store, now.Add(time.Second), true); err != nil {
		t.Fatal(err)
	}
	rec, ok, err := store.Load(101, 0)
	if err != nil || !ok {
		t.Fatalf("load ok=%v err=%v", ok, err)
	}
	if rec.IP.String() != "10.66.100.12" || rec.Digest != "new" {
		t.Fatalf("snapshot = %+v", rec)
	}
}

func TestSaveOwnerSnapshots(t *testing.T) {
	store := &snapshot.Store{Dir: filepath.Join(t.TempDir(), "shared")}
	now := time.Now()
	dec := ownership.Decision{
		VMID: 101, NIC: 0, Node: "n1", MAC: "bc:24:11:aa:bb:01",
		Bridge: "vmbr_bgp", IP: netip.MustParseAddr("10.66.100.11"),
		Digest: "d1", Outcome: ownership.OutcomeAdvertise,
	}
	if err := SaveOwnerSnapshots(store, []ownership.Decision{dec}, now); err != nil {
		t.Fatal(err)
	}
	rec, ok, err := store.Load(101, 0)
	if err != nil || !ok || rec.IP != dec.IP || rec.Digest != "d1" {
		t.Fatalf("rec=%+v ok=%v err=%v", rec, ok, err)
	}
}
