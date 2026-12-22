package main

import (
	"context"
	"flag"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/akam1o/pve-routed/internal/config"
	"github.com/akam1o/pve-routed/internal/controller"
	"github.com/akam1o/pve-routed/internal/ownership"
	"github.com/akam1o/pve-routed/internal/proxmox"
)

func main() {
	var (
		configPath = flag.String("config", "/etc/pve-routed/config.yaml", "config file")
		once       = flag.Bool("once", false, "run one read-only reconcile pass and exit")
	)
	flag.Parse()

	log := slog.New(slog.NewJSONHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
	cfg, err := config.LoadFile(*configPath)
	if err != nil {
		log.Error("config load failed", "error", err)
		os.Exit(1)
	}
	if cfg.Mode != "dry-run" {
		log.Error("active mode is not implemented in this build; use mode: dry-run", "mode", cfg.Mode)
		os.Exit(1)
	}
	client, err := proxmox.NewClient(cfg.Proxmox.Endpoint, cfg.Proxmox.TokenFile, cfg.Proxmox.CAFile)
	if err != nil {
		log.Error("proxmox client init failed", "error", err)
		os.Exit(1)
	}
	localNode, err := controller.ResolveLocalNode(cfg)
	if err != nil {
		log.Error("local node resolution failed", "error", err)
		os.Exit(1)
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	interval := cfg.Reconcile.InventoryInterval.Std()
	if interval <= 0 {
		interval = 10 * time.Second
	}
	// In dry-run mode, keep first-seen data only in memory. Nothing is written
	// to FRR, PVE, or /var/lib.
	previous := map[ownership.RecordKey]ownership.Record{}
	for {
		passCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
		d := controller.Discover(passCtx, client, cfg, localNode)
		res := controller.Evaluate(cfg, d, previous, time.Now())
		cancel()

		if !d.Complete {
			log.Warn("inventory incomplete", "errors", d.Errors)
		}
		for _, dec := range res.Ownership.Decisions {
			log.Info("decision",
				"node", localNode, "vmid", dec.VMID, "nic", dec.NIC,
				"prefix", dec.IP.String(), "phase", string(dec.Phase),
				"outcome", string(dec.Outcome), "reason", dec.Reason)
		}
		if *once {
			return
		}
		previous = res.Ownership.Records
		select {
		case <-ctx.Done():
			return
		case <-time.After(interval):
		}
	}
}
