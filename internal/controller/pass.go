package controller

import (
	"context"
	"fmt"
	"time"

	"github.com/akam1o/pve-routed/internal/config"
	"github.com/akam1o/pve-routed/internal/frr"
	"github.com/akam1o/pve-routed/internal/ownership"
	"github.com/akam1o/pve-routed/internal/proxmox"
	"github.com/akam1o/pve-routed/internal/snapshot"
)

type PassOptions struct {
	Active    bool
	Now       time.Time
	Cache     *InventoryCache
	Targets   map[int]bool
	Full      bool
	Snapshots *snapshot.Store
}

type PassResult struct {
	Discovery        Discovery
	Evaluation       ReconcileResult
	Current          frr.Current
	Plan             frr.Plan
	Drift            []Drift
	Applied          bool
	Verified         bool
	PeersEstablished int
	PeersTotal       int
	SkippedReason    string
}

// RunPass executes one discovery, ownership, FRR diff, and optional apply pass.
func RunPass(
	ctx context.Context,
	cfg *config.Config,
	client *proxmox.Client,
	runner frr.Runner,
	localNode string,
	previous map[ownership.RecordKey]ownership.Record,
	opts PassOptions,
) (PassResult, error) {
	if opts.Now.IsZero() {
		opts.Now = time.Now()
	}
	var res PassResult
	var d Discovery
	if opts.Cache != nil {
		d = DiscoverCached(ctx, client, cfg, localNode, opts.Cache, opts.Targets, opts.Full, opts.Now)
	} else {
		d = Discover(ctx, client, cfg, localNode)
	}
	if opts.Snapshots.Enabled() {
		var drifts []Drift
		var err error
		d, drifts, err = ApplySnapshots(cfg, d, opts.Snapshots, opts.Now, opts.Active)
		if err != nil {
			return res, fmt.Errorf("apply snapshots: %w", err)
		}
		res.Drift = drifts
	}
	res.Discovery = d
	res.Evaluation = Evaluate(cfg, d, previous, opts.Now)
	res.Current = frr.EmptyCurrent()
	if runner != nil {
		text, err := runner.ShowRunningConfig(ctx)
		if err != nil {
			return res, fmt.Errorf("read FRR running config: %w", err)
		}
		res.Current = frr.ParseRunningConfig(text, cfg)
	}
	res.Plan = frr.Diff(res.Current, res.Evaluation.Desired, cfg)
	if !opts.Active {
		return res, nil
	}
	if runner == nil {
		return res, fmt.Errorf("active mode requires an FRR runner")
	}
	if !d.Complete {
		// Without a complete inventory we cannot distinguish a stopped VM from
		// a failed API call. Keep all existing state and skip writes.
		res.SkippedReason = "inventory incomplete; skipping FRR writes"
		return res, nil
	}
	if len(res.Plan.Lines) > 0 {
		if err := runner.RunConfig(ctx, res.Plan.Lines); err != nil {
			return res, err
		}
		res.Applied = true
		text, err := runner.ShowRunningConfig(ctx)
		if err != nil {
			return res, fmt.Errorf("read back FRR running config: %w", err)
		}
		after := frr.ParseRunningConfig(text, cfg)
		if remaining := frr.Diff(after, res.Evaluation.Desired, cfg); len(remaining.Lines) > 0 {
			return res, fmt.Errorf("FRR read-back mismatch; remaining plan: %v", remaining.Lines)
		}
		res.Current = after
		if verifier, ok := runner.(frr.Verifier); ok {
			if err := verifyWithRetry(ctx, verifier, res.Evaluation.Desired, 3*time.Second); err != nil {
				return res, fmt.Errorf("post-apply verification: %w", err)
			}
			res.Verified = true
		}
	}
	if inspector, ok := runner.(frr.PeerInspector); ok {
		if raw, err := inspector.BGPNeighborSummaryJSON(ctx); err == nil {
			if est, total, err := frr.CountEstablishedPeers(raw); err == nil {
				res.PeersEstablished = est
				res.PeersTotal = total
			}
		}
	}
	if opts.Active && d.Complete && opts.Snapshots.Enabled() {
		if err := SaveOwnerSnapshots(opts.Snapshots, res.Evaluation.Ownership.Decisions, opts.Now); err != nil {
			return res, fmt.Errorf("save snapshots: %w", err)
		}
	}
	return res, nil
}

// verifyWithRetry tolerates the short delay between vtysh configuration
// application and FRR updating FIB/BGP operational state.
func verifyWithRetry(ctx context.Context, v frr.Verifier, desired frr.Desired, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for {
		err := frr.VerifyDesired(ctx, v, desired)
		if err == nil {
			return nil
		}
		if time.Now().After(deadline) {
			return err
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(100 * time.Millisecond):
		}
	}
}
