package main

import (
	"context"
	"flag"
	"fmt"
	"time"

	"github.com/akam1o/pve-routed/internal/config"
	"github.com/akam1o/pve-routed/internal/sourceguard"
)

type tapFlags []string

func (t *tapFlags) String() string { return fmt.Sprint([]string(*t)) }
func (t *tapFlags) Set(v string) error {
	*t = append(*t, v)
	return nil
}

func cmdSourceGuard(args []string) error {
	fs := flag.NewFlagSet("source-guard", flag.ContinueOnError)
	path := fs.String("config", "/etc/pve-routed/config.yaml", "config file")
	bridge := fs.String("bridge", "", "bridge for the TAPs (default: first configured network)")
	apply := fs.Bool("apply", false, "apply the generated nftables table (requires mode: active)")
	cleanup := fs.Bool("cleanup", false, "remove the pve-routed nftables table")
	var tapList tapFlags
	fs.Var(&tapList, "tap", "TAP name to guard (repeatable)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfg, err := config.LoadFile(*path)
	if err != nil {
		return err
	}
	var script string
	if *cleanup {
		script = sourceguard.CleanupNftables()
	} else {
		bridgeName := *bridge
		if bridgeName == "" && len(cfg.Networks) > 0 {
			bridgeName = cfg.Networks[0].Bridge
		}
		if bridgeName == "" {
			return fmt.Errorf("no bridge configured")
		}
		taps := make([]sourceguard.TAP, 0, len(tapList))
		for _, name := range tapList {
			taps = append(taps, sourceguard.TAP{Name: name, Bridge: bridgeName})
		}
		script = sourceguard.RenderNftables(sourceguard.FromConfig(cfg), taps)
	}
	fmt.Print(script)
	if !*apply {
		fmt.Println("dry-run; pass -apply to apply nftables rules")
		return nil
	}
	if cfg.Mode != "active" {
		return fmt.Errorf("-apply requires mode: active in config")
	}
	applier := &sourceguard.NftApplier{Path: cfg.SourceGuard.Nft, Timeout: cfg.SourceGuard.Timeout.Std()}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := applier.Apply(ctx, script); err != nil {
		return err
	}
	fmt.Println("source guard applied")
	return nil
}
