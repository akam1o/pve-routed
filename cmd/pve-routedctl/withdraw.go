package main

import (
	"context"
	"flag"
	"fmt"
	"net/netip"
	"time"

	"github.com/akam1o/pve-routed/internal/config"
	"github.com/akam1o/pve-routed/internal/frr"
	"github.com/akam1o/pve-routed/internal/ownership"
	"github.com/akam1o/pve-routed/internal/sourceguard"
	"github.com/akam1o/pve-routed/internal/state"
)

func cmdWithdraw(args []string) error {
	fs := flag.NewFlagSet("withdraw", flag.ContinueOnError)
	path := fs.String("config", "/etc/pve-routed/config.yaml", "config file")
	apply := fs.Bool("apply", false, "actually withdraw managed FRR objects (requires mode: active)")
	statePath := fs.String("state", "/var/lib/pve-routed/state.json", "local ownership state file")
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfg, err := config.LoadFile(*path)
	if err != nil {
		return err
	}
	runner := &frr.VtyshRunner{Path: cfg.FRR.Vtysh, Timeout: cfg.FRR.Timeout.Std()}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	text, err := runner.ShowRunningConfig(ctx)
	if err != nil {
		return err
	}
	current := frr.ParseRunningConfig(text, cfg)
	prefixSet := map[netip.Prefix]bool{}
	for k := range current.StaticRoutes {
		if p, err := netip.ParsePrefix(k); err == nil {
			prefixSet[p] = true
		}
	}
	for k := range current.Networks {
		if p, err := netip.ParsePrefix(k); err == nil {
			prefixSet[p] = true
		}
	}
	prefixes := make([]netip.Prefix, 0, len(prefixSet))
	for p := range prefixSet {
		prefixes = append(prefixes, p)
	}
	plan := frr.Diff(current, frr.NewDesired(), cfg)
	for _, line := range plan.Lines {
		fmt.Println(line)
	}
	if len(plan.Lines) == 0 {
		fmt.Println("no managed FRR objects to withdraw")
	}
	if !*apply {
		fmt.Println("dry-run; pass -apply to withdraw managed objects")
		return nil
	}
	if cfg.Mode != "active" {
		return fmt.Errorf("-apply requires mode: active in config")
	}
	if len(plan.Lines) > 0 {
		if err := runner.RunConfig(ctx, plan.Lines); err != nil {
			return err
		}
		text, err := runner.ShowRunningConfig(ctx)
		if err != nil {
			return err
		}
		after := frr.ParseRunningConfig(text, cfg)
		if remaining := frr.Diff(after, frr.NewDesired(), cfg); len(remaining.Lines) > 0 {
			return fmt.Errorf("withdraw verification failed; remaining plan: %v", remaining.Lines)
		}
		if len(prefixes) > 0 {
			deadline := time.Now().Add(3 * time.Second)
			for {
				err = frr.VerifyAbsent(ctx, runner, prefixes)
				if err == nil {
					break
				}
				if time.Now().After(deadline) {
					return fmt.Errorf("withdraw operational verification failed: %w", err)
				}
				select {
				case <-ctx.Done():
					return fmt.Errorf("withdraw operational verification failed: %w", err)
				case <-time.After(100 * time.Millisecond):
				}
			}
		}
	}
	if cfg.SourceGuard.Enabled {
		applier := &sourceguard.NftApplier{Path: cfg.SourceGuard.Nft, Timeout: cfg.SourceGuard.Timeout.Std()}
		if err := applier.Apply(ctx, sourceguard.CleanupNftables()); err != nil {
			return fmt.Errorf("remove source guard: %w", err)
		}
	}
	if err := state.Save(*statePath, map[ownership.RecordKey]ownership.Record{}); err != nil {
		return err
	}
	fmt.Println("withdrawn managed FRR objects and cleared local state")
	return nil
}
