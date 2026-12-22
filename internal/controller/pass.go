package controller

import (
	"context"
	"fmt"
	"time"

	"github.com/akam1o/pve-routed/internal/config"
	"github.com/akam1o/pve-routed/internal/frr"
	"github.com/akam1o/pve-routed/internal/ownership"
	"github.com/akam1o/pve-routed/internal/proxmox"
)

type PassOptions struct {
	Active  bool
	Now     time.Time
	Cache   *InventoryCache
	Targets map[int]bool
	Full    bool
}

type PassResult struct {
	Discovery     Discovery
	Evaluation    ReconcileResult
	Current       frr.Current
	Plan          frr.Plan
	Applied       bool
	SkippedReason string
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
	}
	return res, nil
}
