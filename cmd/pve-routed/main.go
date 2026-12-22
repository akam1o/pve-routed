package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/akam1o/pve-routed/internal/config"
	"github.com/akam1o/pve-routed/internal/controller"
	"github.com/akam1o/pve-routed/internal/events"
	"github.com/akam1o/pve-routed/internal/frr"
	"github.com/akam1o/pve-routed/internal/metrics"
	"github.com/akam1o/pve-routed/internal/ownership"
	"github.com/akam1o/pve-routed/internal/preflight"
	"github.com/akam1o/pve-routed/internal/proxmox"
	"github.com/akam1o/pve-routed/internal/snapshot"
	"github.com/akam1o/pve-routed/internal/sourceguard"
	"github.com/akam1o/pve-routed/internal/state"
	"github.com/akam1o/pve-routed/internal/watchers"
)

var version = "0.1.0-dev"

func main() {
	var (
		configPath = flag.String("config", "/etc/pve-routed/config.yaml", "config file")
		statePath  = flag.String("state", "/var/lib/pve-routed/state.json", "local ownership state file")
		once       = flag.Bool("once", false, "run one reconcile pass and exit")
		readFRR    = flag.Bool("read-frr", false, "read FRR running-config in dry-run mode")
		skipCheck  = flag.Bool("skip-preflight", false, "skip host network/FRR preflight checks (not recommended)")
		watchLinks = flag.Bool("watch-links", true, "watch rtnetlink TAP events for immediate reconciliation")
		showVer    = flag.Bool("version", false, "print version and exit")
	)
	flag.Parse()
	if *showVer {
		fmt.Println("pve-routed", version)
		return
	}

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

	snapStore := &snapshot.Store{Dir: cfg.State.SharedDir}
	sourceApplier := &sourceguard.NftApplier{Path: cfg.SourceGuard.Nft, Timeout: cfg.SourceGuard.Timeout.Std()}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	reloadCh := make(chan os.Signal, 1)
	signal.Notify(reloadCh, syscall.SIGHUP)
	defer signal.Stop(reloadCh)

	metricsRegistry := metrics.New()
	if cfg.Metrics.Listen != "" {
		go func() {
			if err := metrics.Serve(ctx, cfg.Metrics.Listen, metricsRegistry); err != nil {
				log.Warn("metrics server stopped", "error", err)
			}
		}()
	}

	deb := events.NewDebouncer(cfg.Events.Debounce.Std(), cfg.Events.QueueCapacity)
	qemuWatcher := watchers.New(ctx, watchers.Config{
		Source:    cfg.Events.QEMUSource,
		QMPSocket: cfg.Events.QMPSocket,
	}, func(ev watchers.Event) {
		metricsRegistry.ObserveEvent("qemu-" + string(ev.Kind))
		switch ev.Kind {
		case watchers.EventQMPConnected, watchers.EventQMPDisconnected, watchers.EventDegraded:
			log.Info("qemu watcher", "vmid", ev.VMID, "kind", string(ev.Kind), "detail", ev.Detail)
		}
		if ev.VMID > 0 {
			immediate := ev.Kind == watchers.EventProcessExit || ev.Kind == watchers.EventShutdown
			deb.Notify(ev.VMID, immediate)
		} else {
			deb.Notify(0, true)
		}
	})
	watchCtx, cancelWatch := context.WithCancel(ctx)
	defer func() {
		cancelWatch()
		qemuWatcher.Close()
		deb.Close()
	}()
	if !*once && *watchLinks {
		go func() {
			err := events.WatchLinks(watchCtx, cfg.Events.TAPPattern, func(ev events.LinkEvent) {
				metricsRegistry.ObserveEvent("link-" + string(ev.Kind))
				switch ev.Kind {
				case events.LinkEventNew, events.LinkEventDelete:
					immediate := ev.Kind == events.LinkEventDelete
					deb.Notify(ev.TAP.VMID, immediate)
				case events.LinkEventResync, events.LinkEventIncomplete:
					if ev.Err != nil {
						log.Warn("link watcher", "kind", string(ev.Kind), "error", ev.Err)
					} else {
						log.Info("link watcher", "kind", string(ev.Kind))
					}
					deb.Notify(0, true)
				}
			})
			if err != nil && !errors.Is(err, context.Canceled) {
				log.Warn("link watcher stopped; continuing with periodic discovery", "error", err)
			}
		}()
	}

	interval := cfg.Reconcile.InventoryInterval.Std()
	if interval <= 0 {
		interval = 10 * time.Second
	}
	fullInterval := cfg.Reconcile.FullInterval.Std()
	if fullInterval <= 0 {
		fullInterval = 30 * time.Second
	}
	retryMin := cfg.Reconcile.RetryMin.Std()
	if retryMin <= 0 {
		retryMin = time.Second
	}
	retryMax := cfg.Reconcile.RetryMax.Std()
	if retryMax < retryMin {
		retryMax = 30 * time.Second
	}
	retryDelay := retryMin
	ticker := time.NewTicker(interval)
	defer func() { ticker.Stop() }()

	cache := controller.NewInventoryCache()
	transitions := controller.NewTransitionTracker(
		cfg.Reconcile.TransitionInterval.Std(),
		cfg.Reconcile.TransitionBurst.Std(),
		cfg.Reconcile.TransitionBackoffMax.Std(),
	)
	var transitionTimer *time.Timer
	var transitionC <-chan time.Time
	resetTransitionTimer := func() {
		if transitionTimer != nil {
			if !transitionTimer.Stop() {
				select {
				case <-transitionTimer.C:
				default:
				}
			}
			transitionTimer = nil
			transitionC = nil
		}
		if next, ok := transitions.Next(); ok {
			d := time.Until(next)
			if d < 0 {
				d = 0
			}
			transitionTimer = time.NewTimer(d)
			transitionC = transitionTimer.C
		}
	}
	defer func() {
		if transitionTimer != nil {
			transitionTimer.Stop()
		}
	}()

	reloadConfig := func() error {
		newCfg, err := config.LoadFile(*configPath)
		if err != nil {
			return err
		}
		if newCfg.Mode != cfg.Mode {
			return fmt.Errorf("mode changes require restart")
		}
		if newCfg.Proxmox.Node != cfg.Proxmox.Node {
			return fmt.Errorf("proxmox.node changes require restart")
		}
		if newCfg.Events != cfg.Events {
			return fmt.Errorf("events changes require restart")
		}
		if newCfg.Metrics != cfg.Metrics {
			return fmt.Errorf("metrics changes require restart")
		}
		if newCfg.Mode == "active" && !*skipCheck {
			bridges := make([]string, 0, len(newCfg.Networks))
			for _, n := range newCfg.Networks {
				bridges = append(bridges, n.Bridge)
			}
			report, err := preflight.AnalyzeHost(preflight.HostOptions{Bridges: bridges})
			if err != nil {
				return fmt.Errorf("preflight on reload: %w", err)
			}
			if !report.OK() {
				return fmt.Errorf("preflight on reload found errors")
			}
		}
		newClient, err := proxmox.NewClient(newCfg.Proxmox.Endpoint, newCfg.Proxmox.TokenFile, newCfg.Proxmox.CAFile)
		if err != nil {
			return err
		}
		cfg = newCfg
		client = newClient
		active = cfg.Mode == "active"
		if active || *readFRR {
			runner = &frr.VtyshRunner{Path: cfg.FRR.Vtysh, Timeout: cfg.FRR.Timeout.Std()}
		} else {
			runner = nil
		}
		snapStore = &snapshot.Store{Dir: cfg.State.SharedDir}
		sourceApplier = &sourceguard.NftApplier{Path: cfg.SourceGuard.Nft, Timeout: cfg.SourceGuard.Timeout.Std()}

		newInterval := cfg.Reconcile.InventoryInterval.Std()
		if newInterval <= 0 {
			newInterval = 10 * time.Second
		}
		if newInterval != interval {
			interval = newInterval
			ticker.Stop()
			ticker = time.NewTicker(interval)
		}
		fullInterval = cfg.Reconcile.FullInterval.Std()
		if fullInterval <= 0 {
			fullInterval = 30 * time.Second
		}
		retryMin = cfg.Reconcile.RetryMin.Std()
		if retryMin <= 0 {
			retryMin = time.Second
		}
		retryMax = cfg.Reconcile.RetryMax.Std()
		if retryMax < retryMin {
			retryMax = 30 * time.Second
		}
		retryDelay = retryMin
		transitions = controller.NewTransitionTracker(
			cfg.Reconcile.TransitionInterval.Std(),
			cfg.Reconcile.TransitionBurst.Std(),
			cfg.Reconcile.TransitionBackoffMax.Std(),
		)
		resetTransitionTimer()
		return nil
	}
	var targets map[int]bool
	full := true
	var lastFull time.Time
	var eventAt time.Time
	for {
		triggerTime := eventAt
		eventAt = time.Time{}
		if !full && !lastFull.IsZero() && time.Since(lastFull) >= fullInterval {
			full = true
			targets = nil
		}
		didFull := full
		passStart := time.Now()
		passCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
		res, err := controller.RunPass(passCtx, cfg, client, runner, localNode, previous, controller.PassOptions{
			Active:    active,
			Now:       passStart,
			Cache:     cache,
			Targets:   targets,
			Full:      full,
			Snapshots: snapStore,
		})
		cancel()
		if didFull {
			lastFull = passStart
		}
		targets = nil
		full = false
		passObs := metrics.PassObservation{Duration: time.Since(passStart), Failed: err != nil}
		if err == nil {
			passObs.ExpectedRoutes = len(res.Evaluation.Desired.StaticRoutes)
			passObs.ActualRoutes = len(res.Current.StaticRoutes)
			passObs.ExpectedPeers = len(res.Evaluation.Desired.Peers)
			passObs.ActualPeers = len(res.Current.Peers)
			for _, dec := range res.Evaluation.Ownership.Decisions {
				metricsRegistry.ObserveDecision(string(dec.Outcome))
				if dec.Outcome == ownership.OutcomeDuplicate {
					passObs.Conflicts++
				}
				if dec.Phase == ownership.PhaseUnknown {
					passObs.Unknown++
				}
			}
			passObs.Drift = len(res.Drift)
			passObs.PeersEstablished = res.PeersEstablished
			passObs.PeersTotal = res.PeersTotal
			passObs.Applied = res.Applied
			passObs.Verified = res.Verified
			passObs.Incomplete = !res.Discovery.Complete
		}
		passObs.QueueDepth = deb.Pending()
		if !triggerTime.IsZero() {
			passObs.EventLatency = time.Since(triggerTime)
		}
		metricsRegistry.ObservePass(passObs)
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
			for _, drift := range res.Drift {
				log.Warn("ip drift",
					"node", localNode, "vmid", drift.VMID, "nic", drift.NIC,
					"applied_ip", drift.AppliedIP.String(), "config_ip", drift.ConfigIP.String(),
					"snapshot_digest", drift.SnapshotDigest, "config_digest", drift.ConfigDigest)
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
			}
			if active && cfg.SourceGuard.Enabled && res.Discovery.Complete {
				taps := make([]sourceguard.TAP, 0)
				for _, vm := range res.Discovery.VMs {
					if vm.Node != localNode {
						continue
					}
					for _, nic := range vm.SortedNICs() {
						if _, ok := cfg.Network(nic.Net.Bridge); !ok {
							continue
						}
						taps = append(taps, sourceguard.TAP{
							Name: events.TAPName(vm.VMID, nic.Index), Bridge: nic.Net.Bridge,
						})
					}
				}
				script := sourceguard.RenderNftables(res.Evaluation.SourceGuard, taps)
				if err := sourceApplier.Apply(ctx, script); err != nil {
					log.Error("source guard apply failed", "error", err)
				} else {
					log.Info("source guard applied", "taps", len(taps))
				}
			}
			previous = res.Evaluation.Ownership.Records
			if res.Discovery.Complete {
				local := map[int]int{}
				for _, vm := range res.Discovery.VMs {
					if vm.Node == localNode && vm.PID > 0 && vm.Status != "stopped" {
						local[vm.VMID] = vm.PID
					}
				}
				qemuWatcher.Sync(local)
			}
			transitions.Update(res.Evaluation.Ownership.Decisions, time.Now())
			resetTransitionTimer()
		}
		if err != nil {
			transitions.Update(nil, time.Now())
			resetTransitionTimer()
		}
		if *once {
			return
		}

		var retryC <-chan time.Time
		if err != nil {
			retryC = time.After(retryDelay)
			retryDelay *= 2
			if retryDelay > retryMax {
				retryDelay = retryMax
			}
		} else {
			retryDelay = retryMin
		}

		// Wait for the next periodic audit or an event-driven trigger. Drain
		// any queued triggers before starting the next pass.
	waitLoop:
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				break waitLoop
			case <-retryC:
				break waitLoop
			case <-reloadCh:
				if err := reloadConfig(); err != nil {
					log.Error("config reload failed; keeping previous config", "error", err)
					continue
				}
				log.Info("config reloaded")
				eventAt = time.Now()
				full = true
				targets = nil
				break waitLoop
			case <-transitionC:
				eventAt = time.Now()
				targets = transitions.Targets()
				full = false
				break waitLoop
			case key, ok := <-deb.C():
				if !ok {
					return
				}
				eventAt = time.Now()
				log.Info("reconcile trigger", "key", key, "overflow", deb.Overflow())
				if deb.Overflow() {
					metricsRegistry.ObserveEvent("queue-overflow")
				}
				if key == 0 || deb.Overflow() {
					full = true
				} else {
					if targets == nil {
						targets = map[int]bool{}
					}
					targets[key] = true
				}
				if deb.Overflow() {
					deb.ClearOverflow()
				}
			drain:
				for {
					select {
					case k, ok := <-deb.C():
						if !ok {
							break drain
						}
						if k == 0 || deb.Overflow() {
							full = true
						} else {
							if targets == nil {
								targets = map[int]bool{}
							}
							targets[k] = true
						}
					default:
						break drain
					}
				}
				if full {
					targets = nil
				}
				break waitLoop
			}
		}
	}
}
