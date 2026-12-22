package ownership

import (
	"net/netip"
	"sort"
	"time"
)

// Phase is the observed lifecycle phase of a VM/NIC.
type Phase string

const (
	PhaseActive       Phase = "active"
	PhasePreparing    Phase = "preparing"
	PhaseMigratingOut Phase = "migrating-out"
	PhaseUnknown      Phase = "unknown"
	PhaseStopped      Phase = "stopped"
	PhaseReleased     Phase = "released"
)

// Observation is a single VM/NIC candidate with a valid fixed IP.
type Observation struct {
	VMID      int
	NIC       int
	Node      string
	MAC       string
	Bridge    string
	IP        netip.Addr
	Digest    string
	Uptime    int64
	FirstSeen time.Time
	Status    string
	QMPStatus string
	Lock      string
	// Migration is an optional normalized hint from QMP/API:
	// "migrating-out", "inmigrate", "postmigrate".
	Migration string
}

// Phase classifies the observation.
func (o Observation) Phase() Phase {
	switch o.Migration {
	case "migrating-out":
		return PhaseMigratingOut
	case "inmigrate":
		return PhasePreparing
	case "postmigrate":
		return PhaseReleased
	}
	switch o.QMPStatus {
	case "inmigrate":
		return PhasePreparing
	case "postmigrate":
		return PhaseReleased
	case "paused":
		return PhaseUnknown
	}
	switch o.Status {
	case "stopped":
		return PhaseStopped
	case "paused":
		return PhaseUnknown
	case "inmigrate":
		return PhasePreparing
	case "postmigrate":
		return PhaseReleased
	case "running":
		if o.Lock != "" {
			return PhaseUnknown
		}
		if o.QMPStatus == "running" || o.QMPStatus == "" {
			return PhaseActive
		}
		return PhaseUnknown
	}
	return PhaseUnknown
}

// OwnerKey identifies an IP on a bridge.
type OwnerKey struct {
	Bridge string
	IP     netip.Addr
}

// RecordKey identifies a VM NIC in local state.
type RecordKey struct {
	VMID int
	NIC  int
}

// Outcome is the reconciliation decision for a local VM/NIC.
type Outcome string

const (
	OutcomeAdvertise Outcome = "advertise"
	OutcomeKeep      Outcome = "keep"
	OutcomeWithdraw  Outcome = "withdraw"
	OutcomeDuplicate Outcome = "duplicate"
	OutcomeHold      Outcome = "hold"
)

// Record is a local ownership/decision record persisted in state.
type Record struct {
	VMID      int        `json:"vmid"`
	NIC       int        `json:"nic"`
	Node      string     `json:"node"`
	MAC       string     `json:"mac"`
	Bridge    string     `json:"bridge"`
	IP        netip.Addr `json:"ip"`
	Digest    string     `json:"digest,omitempty"`
	Phase     Phase      `json:"phase"`
	Outcome   Outcome    `json:"outcome"`
	FirstSeen time.Time  `json:"first_seen"`
	UpdatedAt time.Time  `json:"updated_at"`
}

// Owner identifies the winner of an IP.
type Owner struct {
	VMID int
	NIC  int
	Node string
	MAC  string
}

// Decision is the result for one local VM/NIC.
type Decision struct {
	VMID    int
	NIC     int
	Node    string
	Bridge  string
	IP      netip.Addr
	MAC     string
	Digest  string
	Phase   Phase
	Outcome Outcome
	Reason  string
	Owner   *Owner
}

// Result contains decisions and the next local state records.
type Result struct {
	Decisions []Decision
	Records   map[RecordKey]Record
}

// Evaluate applies the ownership state machine. Duplicate fixed IPs are
// resolved first-wins: an existing owner is never preempted; among new
// claimants the VM with the earliest start (largest uptime) wins, then the
// earliest first observation, then the lowest VMID/NIC.
func Evaluate(localNode string, observations []Observation, previous map[RecordKey]Record, complete bool, now time.Time) Result {
	if now.IsZero() {
		now = time.Now()
	}
	obsByVMNIC := map[RecordKey]Observation{}
	for _, o := range observations {
		if !o.IP.IsValid() || o.Bridge == "" {
			continue
		}
		obsByVMNIC[RecordKey{VMID: o.VMID, NIC: o.NIC}] = o
	}
	prev := map[RecordKey]Record{}
	for k, r := range previous {
		prev[k] = r
	}

	// Determine which previous local owners are still valid.
	keptOwners := map[OwnerKey]Record{}
	releasedPrev := map[RecordKey]bool{}
	for k, r := range prev {
		if r.Outcome != OutcomeAdvertise && r.Outcome != OutcomeKeep {
			continue
		}
		ok := OwnerKey{Bridge: r.Bridge, IP: r.IP}
		o, seen := obsByVMNIC[k]
		if !seen {
			if complete {
				releasedPrev[k] = true
			} else {
				keptOwners[ok] = r
			}
			continue
		}
		if o.Node != localNode {
			// The VM is now reported on another node; this node must release.
			releasedPrev[k] = true
			continue
		}
		switch o.Phase() {
		case PhaseStopped, PhaseReleased:
			releasedPrev[k] = true
		case PhaseActive, PhaseMigratingOut, PhaseUnknown, PhasePreparing:
			keptOwners[ok] = r
		default:
			keptOwners[ok] = r
		}
	}

	// Collect active claims per owner key.
	claims := map[OwnerKey][]Observation{}
	for _, o := range observations {
		if o.Phase() != PhaseActive {
			continue
		}
		k := OwnerKey{Bridge: o.Bridge, IP: o.IP}
		claims[k] = append(claims[k], o)
	}

	// Choose a winner for every claimed key.
	winners := map[OwnerKey]Owner{}
	for k, list := range claims {
		if _, exists := keptOwners[k]; exists {
			r := keptOwners[k]
			winners[k] = Owner{VMID: r.VMID, NIC: r.NIC, Node: r.Node, MAC: r.MAC}
			continue
		}
		sort.SliceStable(list, func(i, j int) bool {
			a, b := list[i], list[j]
			// Larger uptime means started earlier.
			if a.Uptime != b.Uptime {
				return a.Uptime > b.Uptime
			}
			fa, fb := a.FirstSeen, b.FirstSeen
			if fa.IsZero() {
				fa = now
			}
			if fb.IsZero() {
				fb = now
			}
			if !fa.Equal(fb) {
				return fa.Before(fb)
			}
			if a.VMID != b.VMID {
				return a.VMID < b.VMID
			}
			return a.NIC < b.NIC
		})
		w := list[0]
		winners[k] = Owner{VMID: w.VMID, NIC: w.NIC, Node: w.Node, MAC: w.MAC}
	}
	// Previous owners that are kept but have no current claims still win.
	for k, r := range keptOwners {
		if _, exists := winners[k]; !exists {
			winners[k] = Owner{VMID: r.VMID, NIC: r.NIC, Node: r.Node, MAC: r.MAC}
		}
	}

	decisions := make([]Decision, 0)
	next := map[RecordKey]Record{}
	seenLocal := map[RecordKey]bool{}

	makeDecision := func(o Observation, outcome Outcome, reason string, owner *Owner) {
		key := RecordKey{VMID: o.VMID, NIC: o.NIC}
		seenLocal[key] = true
		firstSeen := o.FirstSeen
		if p, ok := prev[key]; ok && !p.FirstSeen.IsZero() {
			firstSeen = p.FirstSeen
		}
		if firstSeen.IsZero() {
			firstSeen = now
		}
		d := Decision{
			VMID: o.VMID, NIC: o.NIC, Node: o.Node, Bridge: o.Bridge,
			IP: o.IP, MAC: o.MAC, Digest: o.Digest, Phase: o.Phase(),
			Outcome: outcome, Reason: reason, Owner: owner,
		}
		decisions = append(decisions, d)
		if outcome != OutcomeWithdraw {
			next[key] = Record{
				VMID: o.VMID, NIC: o.NIC, Node: o.Node, MAC: o.MAC,
				Bridge: o.Bridge, IP: o.IP, Digest: o.Digest,
				Phase: o.Phase(), Outcome: outcome,
				FirstSeen: firstSeen, UpdatedAt: now,
			}
		}
	}

	// Evaluate local observations.
	localKeys := make([]RecordKey, 0)
	for k, o := range obsByVMNIC {
		if o.Node == localNode {
			localKeys = append(localKeys, k)
		}
	}
	sort.Slice(localKeys, func(i, j int) bool {
		if localKeys[i].VMID != localKeys[j].VMID {
			return localKeys[i].VMID < localKeys[j].VMID
		}
		return localKeys[i].NIC < localKeys[j].NIC
	})

	for _, key := range localKeys {
		o := obsByVMNIC[key]
		prevRec, hadPrev := prev[key]
		wasOwner := hadPrev && (prevRec.Outcome == OutcomeAdvertise || prevRec.Outcome == OutcomeKeep)
		ok := OwnerKey{Bridge: o.Bridge, IP: o.IP}
		phase := o.Phase()
		switch phase {
		case PhaseActive:
			w := winners[ok]
			if w.VMID == o.VMID && w.NIC == o.NIC {
				if wasOwner {
					makeDecision(o, OutcomeKeep, "active owner", nil)
				} else if !complete {
					makeDecision(o, OutcomeHold, "inventory incomplete; new acquisition held", nil)
				} else {
					makeDecision(o, OutcomeAdvertise, "active owner", nil)
				}
			} else {
				owner := w
				makeDecision(o, OutcomeDuplicate, "duplicate fixed IP; first-wins owner is VMID/NIC "+itoa(w.VMID)+"/"+itoa(w.NIC), &owner)
			}
		case PhasePreparing:
			if wasOwner {
				makeDecision(o, OutcomeKeep, "preparing/inmigrate; keep existing ownership", nil)
			} else {
				makeDecision(o, OutcomeHold, "preparing/inmigrate; new advertisement prohibited", nil)
			}
		case PhaseMigratingOut:
			if wasOwner {
				makeDecision(o, OutcomeKeep, "migrating out; keep existing ownership", nil)
			} else {
				makeDecision(o, OutcomeHold, "migrating out without ownership", nil)
			}
		case PhaseUnknown:
			if wasOwner {
				makeDecision(o, OutcomeKeep, "unknown state; keep existing ownership", nil)
			} else {
				makeDecision(o, OutcomeHold, "unknown state; new acquisition held", nil)
			}
		case PhaseStopped, PhaseReleased:
			if wasOwner {
				makeDecision(o, OutcomeWithdraw, string(phase)+"; release ownership", nil)
			}
		}
	}

	// Handle previous owners that have no local observation (or moved away).
	for k, r := range prev {
		if seenLocal[k] {
			continue
		}
		if r.Outcome != OutcomeAdvertise && r.Outcome != OutcomeKeep {
			continue
		}
		o := Observation{
			VMID: r.VMID, NIC: r.NIC, Node: r.Node, MAC: r.MAC,
			Bridge: r.Bridge, IP: r.IP, Digest: r.Digest,
			FirstSeen: r.FirstSeen, Status: "stopped",
		}
		if _, seen := obsByVMNIC[k]; seen {
			o = obsByVMNIC[k]
			o.Node = localNode // decision is for this local owner
			if releasedPrev[k] {
				makeDecision(o, OutcomeWithdraw, "owner moved or released", nil)
			} else {
				makeDecision(o, OutcomeKeep, "owner still held", nil)
			}
			continue
		}
		if releasedPrev[k] {
			makeDecision(o, OutcomeWithdraw, "owner no longer observed (complete inventory)", nil)
		} else if complete {
			makeDecision(o, OutcomeWithdraw, "owner no longer observed (complete inventory)", nil)
		} else {
			makeDecision(o, OutcomeKeep, "owner not observed (incomplete inventory); keep existing", nil)
		}
	}

	sort.SliceStable(decisions, func(i, j int) bool {
		if decisions[i].VMID != decisions[j].VMID {
			return decisions[i].VMID < decisions[j].VMID
		}
		return decisions[i].NIC < decisions[j].NIC
	})
	return Result{Decisions: decisions, Records: next}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}
