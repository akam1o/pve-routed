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
	"github.com/akam1o/pve-routed/internal/frr"
	"github.com/akam1o/pve-routed/internal/ownership"
	"github.com/akam1o/pve-routed/internal/preflight"
	"github.com/akam1o/pve-routed/internal/proxmox"
	"github.com/akam1o/pve-routed/internal/state"
)

func main() {
	var (
		configPath = flag.String("config", "/etc/pve-routed/config.yaml", "config file")
		statePath  = flag.String("state", "/var/lib/pve-routed/state.json", "local ownership state file")
		once       = flag.Bool("once", false, "run one reconcile pass and exit")
		readFRR    = flag.Bool("read-frr", false, "read FRR running-config in dry-run mode")
		skipCheck  = flag.Bool("skip-preflight", false, "skip host network/FRR preflight checks (not recommended)")
	)
	flag.Parse()

	log := slog.New(slog.NewJSONHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
	cfg, err := config.LoadFile(*configPath)
	if err != nil {
		log.Error("config load failed", "error", err)
		os.Exit(1)
	}
	active := cfg.Mode == "active"

	if !*skipCheck {
		bridges := make([]string, 0, len(cfg.Networks))
		for _, n := range cfg.Networks {
			bridges = append(bridges, n.Bridge)
		}
		report, err := preflight.AnalyzeHost(preflight.HostOptions{Bridges: bridges})
		if err != nil {
			log.Error("preflight failed to read host configuration", "error", err)
			if active {
				os.Exit(1)
			}
		} else {
			for _, c := range report.Checks {
				if c.Severity == preflight.SeverityOK {
					continue
				}
				log.Warn("preflight", "check", c.Name, "severity", string(c.Severity), "message", c.Message)
			}
			if active && !report.OK() {
				log.Error("preflight found errors; refusing active mode")
				os.Exit(1)
			}
		}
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

	var runner frr.Runner
	if active || *readFRR {
		runner = &frr.VtyshRunner{Path: cfg.FRR.Vtysh, Timeout: cfg.FRR.Timeout.Std()}
	}

	previous := map[ownership.RecordKey]ownership.Record{}
	if active {
		loaded, err := state.Load(*statePath)
		if err != nil {
			log.Error("state load failed", "error", err)
			os.Exit(1)
		}
		previous = loaded
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	interval := cfg.Reconcile.InventoryInterval.Std()
	if interval <= 0 {
		interval = 10 * time.Second
	}
	for {
		passCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
		res, err := controller.RunPass(passCtx, cfg, client, runner, localNode, previous, controller.PassOptions{
			Active: active,
			Now:    time.Now(),
		})
		cancel()
		if err != nil {
			log.Error("reconcile pass failed", "error", err)
			if *once {
				os.Exit(1)
			}
		} else {
			if !res.Discovery.Complete {
				log.Warn("inventory incomplete", "errors", res.Discovery.Errors)
			}
			for _, dec := range res.Evaluation.Ownership.Decisions {
				log.Info("decision",
					"node", localNode, "vmid", dec.VMID, "nic", dec.NIC,
					"prefix", dec.IP.String(), "phase", string(dec.Phase),
					"outcome", string(dec.Outcome), "reason", dec.Reason)
			}
			if len(res.Plan.Lines) > 0 {
				log.Info("frr plan", "lines", len(res.Plan.Lines), "applied", res.Applied, "skipped", res.SkippedReason)
			}
			if active {
				if err := state.Save(*statePath, res.Evaluation.Ownership.Records); err != nil {
					log.Error("state save failed", "error", err)
					if *once {
						os.Exit(1)
					}
				}
				previous = res.Evaluation.Ownership.Records
			} else {
				previous = res.Evaluation.Ownership.Records
			}
		}
		if *once {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(interval):
		}
	}
}
