package controller

import (
	"net/netip"
	"time"

	"github.com/akam1o/pve-routed/internal/config"
	"github.com/akam1o/pve-routed/internal/ownership"
	"github.com/akam1o/pve-routed/internal/snapshot"
)

// Drift describes a running VM whose Cloud-Init IP differs from the last
// applied snapshot. The old applied IP is kept on purpose.
type Drift struct {
	VMID           int
	NIC            int
	Bridge         string
	AppliedIP      netip.Addr
	ConfigIP       netip.Addr
	SnapshotDigest string
	ConfigDigest   string
}

// ApplySnapshots overrides observation IPs with the last applied IP when a
// shared snapshot exists. Stopped VMs on the local node refresh the snapshot
// to their configured IP for the next cold boot.
func ApplySnapshots(cfg *config.Config, d Discovery, store *snapshot.Store, now time.Time, write bool) (Discovery, []Drift, error) {
	if !store.Enabled() {
		return d, nil, nil
	}
	obs := append([]ownership.Observation(nil), d.Observations...)
	var drifts []Drift
	for i := range obs {
		o := obs[i]
		netCfg, ok := cfg.Network(o.Bridge)
		if !ok {
			continue
		}
		rec, found, err := store.Load(o.VMID, o.NIC)
		if err != nil {
			return d, nil, err
		}
		phase := o.Phase()
		if !found {
			if write && (phase == ownership.PhaseStopped || phase == ownership.PhaseReleased) && o.Node == d.LocalNode {
				_ = store.Save(snapshot.Record{
					VMID: o.VMID, NIC: o.NIC, Node: o.Node, MAC: o.MAC,
					Bridge: o.Bridge, IP: o.IP, Digest: o.Digest, UpdatedAt: now,
				})
			}
			continue
		}
		valid := rec.Bridge == o.Bridge && rec.MAC == o.MAC && rec.IP.IsValid() &&
			netCfg.FixedPool.Contains(rec.IP) && !netCfg.Excluded[rec.IP]
		if !valid {
			continue
		}
		if phase == ownership.PhaseStopped || phase == ownership.PhaseReleased {
			if write && o.Node == d.LocalNode && (rec.IP != o.IP || rec.Digest != o.Digest) {
				rec.Node = o.Node
				rec.IP = o.IP
				rec.Digest = o.Digest
				rec.UpdatedAt = now
				if err := store.Save(rec); err != nil {
					return d, nil, err
				}
			}
			continue
		}
		if rec.Digest != o.Digest {
			drifts = append(drifts, Drift{
				VMID: o.VMID, NIC: o.NIC, Bridge: o.Bridge,
				AppliedIP: rec.IP, ConfigIP: o.IP,
				SnapshotDigest: rec.Digest, ConfigDigest: o.Digest,
			})
		}
		o.IP = rec.IP
		obs[i] = o
	}
	d.Observations = obs
	return d, drifts, nil
}

// SaveOwnerSnapshots persists applied IPs for local owned VM/NICs.
func SaveOwnerSnapshots(store *snapshot.Store, decisions []ownership.Decision, now time.Time) error {
	if !store.Enabled() {
		return nil
	}
	for _, dec := range decisions {
		if dec.Outcome != ownership.OutcomeAdvertise && dec.Outcome != ownership.OutcomeKeep {
			continue
		}
		if !dec.IP.IsValid() {
			continue
		}
		if existing, ok, err := store.Load(dec.VMID, dec.NIC); err != nil {
			return err
		} else if ok && existing.Bridge == dec.Bridge && existing.MAC == dec.MAC && existing.IP == dec.IP {
			// Keep the old digest on drift so the drift stays visible. Avoid
			// rewriting shared storage on every pass when nothing changed.
			if existing.Node == dec.Node {
				continue
			}
			existing.Node = dec.Node
			existing.UpdatedAt = now
			if err := store.Save(existing); err != nil {
				return err
			}
			continue
		}
		if err := store.Save(snapshot.Record{
			VMID: dec.VMID, NIC: dec.NIC, Node: dec.Node, MAC: dec.MAC,
			Bridge: dec.Bridge, IP: dec.IP, Digest: dec.Digest, UpdatedAt: now,
		}); err != nil {
			return err
		}
	}
	return nil
}
