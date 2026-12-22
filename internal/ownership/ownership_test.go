package ownership

import (
	"net/netip"
	"testing"
	"time"
)

var now = time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)

func obs(vmid int, nic int, ip string, uptime int64) Observation {
	return Observation{
		VMID: vmid, NIC: nic, Node: "n1", MAC: "bc:24:11:aa:bb:01",
		Bridge: "vmbr_bgp", IP: netip.MustParseAddr(ip),
		Status: "running", QMPStatus: "running", Uptime: uptime,
	}
}

func findDecision(r Result, vmid, nic int) Decision {
	for _, d := range r.Decisions {
		if d.VMID == vmid && d.NIC == nic {
			return d
		}
	}
	return Decision{}
}

func TestSingleActiveAdvertiseThenKeep(t *testing.T) {
	o := obs(101, 0, "10.66.100.11", 100)
	r := Evaluate("n1", []Observation{o}, nil, true, now)
	d := findDecision(r, 101, 0)
	if d.Outcome != OutcomeAdvertise {
		t.Fatalf("outcome = %s (%s)", d.Outcome, d.Reason)
	}
	r2 := Evaluate("n1", []Observation{o}, r.Records, true, now.Add(time.Second))
	d2 := findDecision(r2, 101, 0)
	if d2.Outcome != OutcomeKeep {
		t.Fatalf("second outcome = %s", d2.Outcome)
	}
}

func TestDuplicateFirstWinsByUptime(t *testing.T) {
	a := obs(101, 0, "10.66.100.11", 100)
	b := obs(102, 0, "10.66.100.11", 50)
	r := Evaluate("n1", []Observation{a, b}, nil, true, now)
	da := findDecision(r, 101, 0)
	db := findDecision(r, 102, 0)
	if da.Outcome != OutcomeAdvertise {
		t.Fatalf("101 outcome = %s", da.Outcome)
	}
	if db.Outcome != OutcomeDuplicate || db.Owner == nil || db.Owner.VMID != 101 {
		t.Fatalf("102 outcome = %s owner=%+v", db.Outcome, db.Owner)
	}
}

func TestExistingOwnerNotPreempted(t *testing.T) {
	a := obs(101, 0, "10.66.100.11", 100)
	r := Evaluate("n1", []Observation{a}, nil, true, now)
	// A new VM starts and somehow reports a larger uptime; existing owner wins.
	b := obs(102, 0, "10.66.100.11", 999)
	r2 := Evaluate("n1", []Observation{a, b}, r.Records, true, now.Add(time.Second))
	da := findDecision(r2, 101, 0)
	db := findDecision(r2, 102, 0)
	if da.Outcome != OutcomeKeep {
		t.Fatalf("101 outcome = %s", da.Outcome)
	}
	if db.Outcome != OutcomeDuplicate {
		t.Fatalf("102 outcome = %s", db.Outcome)
	}
}

func TestDuplicateAcquiresAfterOwnerStops(t *testing.T) {
	a := obs(101, 0, "10.66.100.11", 100)
	b := obs(102, 0, "10.66.100.11", 50)
	r := Evaluate("n1", []Observation{a, b}, nil, true, now)
	stopped := a
	stopped.Status = "stopped"
	stopped.QMPStatus = "stopped"
	r2 := Evaluate("n1", []Observation{stopped, b}, r.Records, true, now.Add(time.Second))
	db := findDecision(r2, 102, 0)
	if db.Outcome != OutcomeAdvertise {
		t.Fatalf("102 outcome = %s (%s)", db.Outcome, db.Reason)
	}
}

func TestPreparingAndUnknownHold(t *testing.T) {
	prep := obs(101, 0, "10.66.100.11", 100)
	prep.Migration = "inmigrate"
	r := Evaluate("n1", []Observation{prep}, nil, true, now)
	if d := findDecision(r, 101, 0); d.Outcome != OutcomeHold {
		t.Fatalf("preparing outcome = %s", d.Outcome)
	}
	paused := obs(102, 0, "10.66.100.12", 100)
	paused.Status = "paused"
	paused.QMPStatus = "paused"
	r = Evaluate("n1", []Observation{paused}, nil, true, now)
	if d := findDecision(r, 102, 0); d.Outcome != OutcomeHold {
		t.Fatalf("paused outcome = %s", d.Outcome)
	}
}

func TestMigratingOutKeepsOwnership(t *testing.T) {
	a := obs(101, 0, "10.66.100.11", 100)
	r := Evaluate("n1", []Observation{a}, nil, true, now)
	mig := a
	mig.Migration = "migrating-out"
	r2 := Evaluate("n1", []Observation{mig}, r.Records, true, now.Add(time.Second))
	if d := findDecision(r2, 101, 0); d.Outcome != OutcomeKeep {
		t.Fatalf("migrating out outcome = %s", d.Outcome)
	}
}

func TestIncompleteInventoryKeepsExisting(t *testing.T) {
	a := obs(101, 0, "10.66.100.11", 100)
	r := Evaluate("n1", []Observation{a}, nil, true, now)
	r2 := Evaluate("n1", nil, r.Records, false, now.Add(time.Second))
	if d := findDecision(r2, 101, 0); d.Outcome != OutcomeKeep {
		t.Fatalf("incomplete outcome = %s", d.Outcome)
	}
	r3 := Evaluate("n1", nil, r.Records, true, now.Add(time.Second))
	if d := findDecision(r3, 101, 0); d.Outcome != OutcomeWithdraw {
		t.Fatalf("complete missing outcome = %s", d.Outcome)
	}
}

func TestDuplicateIsPerBridge(t *testing.T) {
	a := obs(101, 0, "10.66.100.11", 100)
	b := obs(102, 0, "10.66.100.11", 50)
	b.Bridge = "vmbr_other"
	r := Evaluate("n1", []Observation{a, b}, nil, true, now)
	if d := findDecision(r, 101, 0); d.Outcome != OutcomeAdvertise {
		t.Fatalf("101 outcome = %s", d.Outcome)
	}
	if d := findDecision(r, 102, 0); d.Outcome != OutcomeAdvertise {
		t.Fatalf("102 outcome = %s", d.Outcome)
	}
}

func TestIncompleteInventoryHoldsNewAcquisition(t *testing.T) {
	a := obs(101, 0, "10.66.100.11", 100)
	r := Evaluate("n1", []Observation{a}, nil, false, now)
	if d := findDecision(r, 101, 0); d.Outcome != OutcomeHold {
		t.Fatalf("incomplete new acquisition outcome = %s", d.Outcome)
	}
}

func TestMovedToAnotherNodeWithdraws(t *testing.T) {
	a := obs(101, 0, "10.66.100.11", 100)
	r := Evaluate("n1", []Observation{a}, nil, true, now)
	moved := a
	moved.Node = "n2"
	r2 := Evaluate("n1", []Observation{moved}, r.Records, true, now.Add(time.Second))
	if d := findDecision(r2, 101, 0); d.Outcome != OutcomeWithdraw {
		t.Fatalf("moved outcome = %s", d.Outcome)
	}
}
