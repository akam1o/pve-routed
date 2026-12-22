package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"sort"
	"time"

	"github.com/akam1o/pve-routed/internal/config"
	"github.com/akam1o/pve-routed/internal/controller"
	"github.com/akam1o/pve-routed/internal/frr"
	"github.com/akam1o/pve-routed/internal/ownership"
	"github.com/akam1o/pve-routed/internal/preflight"
	"github.com/akam1o/pve-routed/internal/proxmox"
	"github.com/akam1o/pve-routed/internal/snapshot"
	"github.com/akam1o/pve-routed/internal/state"
)

var version = "0.1.0-dev"

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	var err error
	switch os.Args[1] {
	case "validate":
		err = cmdValidate(os.Args[2:])
	case "diff":
		err = cmdDiff(os.Args[2:])
	case "discover":
		err = cmdDiscover(os.Args[2:])
	case "preflight":
		err = cmdPreflight(os.Args[2:])
	case "phase0":
		err = cmdPhase0(os.Args[2:])
	case "snapshot":
		err = cmdSnapshot(os.Args[2:])
	case "vm":
		err = cmdVM(os.Args[2:])
	case "route":
		err = cmdRoute(os.Args[2:])
	case "peer":
		err = cmdPeer(os.Args[2:])
	case "explain":
		err = cmdExplain(os.Args[2:])
	case "reconcile":
		err = cmdReconcile(os.Args[2:])
	case "withdraw":
		err = cmdWithdraw(os.Args[2:])
	case "watch-links":
		err = cmdWatchLinks(os.Args[2:])
	case "source-guard":
		err = cmdSourceGuard(os.Args[2:])
	case "version":
		fmt.Println("pve-routedctl", version)
	case "help", "-h", "--help":
		usage()
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n", os.Args[1])
		usage()
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: pve-routedctl <validate|preflight|phase0|diff|discover|snapshot|vm|route|peer|explain|reconcile|withdraw|watch-links|source-guard|version> [flags]")
}

func cmdSnapshot(args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: pve-routedctl snapshot <list|clear> [flags]")
	}
	action := args[0]
	fs := flag.NewFlagSet("snapshot "+action, flag.ContinueOnError)
	path := fs.String("config", "/etc/pve-routed/config.yaml", "config file")
	vmid := fs.Int("vmid", 0, "VMID (clear)")
	nic := fs.Int("nic", 0, "NIC index (clear)")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	cfg, err := config.LoadFile(*path)
	if err != nil {
		return err
	}
	store := &snapshot.Store{Dir: cfg.State.SharedDir}
	if !store.Enabled() {
		return fmt.Errorf("state.shared_dir is not configured")
	}
	switch action {
	case "list":
		recs, err := store.List()
		if err != nil {
			return err
		}
		for _, r := range recs {
			fmt.Printf("vmid=%d nic=%d node=%s bridge=%s ip=%s digest=%s updated=%s\n",
				r.VMID, r.NIC, r.Node, r.Bridge, r.IP, r.Digest, r.UpdatedAt.Format(time.RFC3339))
		}
		return nil
	case "clear":
		if *vmid <= 0 {
			return fmt.Errorf("-vmid is required")
		}
		if err := store.Delete(*vmid, *nic); err != nil {
			return err
		}
		fmt.Printf("cleared snapshot vmid=%d nic=%d\n", *vmid, *nic)
		return nil
	default:
		return fmt.Errorf("unknown snapshot action %q", action)
	}
}

func cmdPreflight(args []string) error {
	fs := flag.NewFlagSet("preflight", flag.ContinueOnError)
	path := fs.String("config", "/etc/pve-routed/config.yaml", "config file")
	interfaces := fs.String("interfaces", "/etc/network/interfaces", "main interfaces file")
	interfacesDir := fs.String("interfaces-dir", "/etc/network/interfaces.d", "interfaces.d directory")
	frrConf := fs.String("frr-conf", "/etc/frr/frr.conf", "FRR config file")
	frrLocal := fs.String("frr-local", "/etc/frr/frr.conf.local", "FRR local config file")
	sdnFRR := fs.Bool("sdn-frr", false, "treat PVE SDN FRR as active even without frr.conf.local")
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfg, err := config.LoadFile(*path)
	if err != nil {
		return err
	}
	bridges := make([]string, 0, len(cfg.Networks))
	for _, n := range cfg.Networks {
		bridges = append(bridges, n.Bridge)
	}
	report, err := preflight.AnalyzeHost(preflight.HostOptions{
		Bridges: bridges, InterfacesFile: *interfaces, InterfacesDir: *interfacesDir,
		FRRConf: *frrConf, FRRLocalConf: *frrLocal, SDNFRR: *sdnFRR,
	})
	if err != nil {
		return err
	}
	for _, c := range report.Checks {
		fmt.Printf("[%s] %s: %s\n", c.Severity, c.Name, c.Message)
	}
	if !report.OK() {
		return fmt.Errorf("preflight failed")
	}
	return nil
}

func cmdValidate(args []string) error {
	fs := flag.NewFlagSet("validate", flag.ContinueOnError)
	path := fs.String("config", "/etc/pve-routed/config.yaml", "config file")
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfg, err := config.LoadFile(*path)
	if err != nil {
		return err
	}
	fmt.Printf("config ok: mode=%s networks=%d bgp_peers=%d static_tag=%d\n",
		cfg.Mode, len(cfg.Networks), len(cfg.BGPPeers), cfg.FRR.StaticTag)
	for _, n := range cfg.CompiledNetworks() {
		gateway := "none"
		if n.Gateway.IsValid() {
			gateway = n.Gateway.String()
		}
		fmt.Printf("  bridge=%s gateway=%s fixed_pools=%v accept_ranges=%v\n",
			n.Config.Bridge, gateway, n.FixedPools, n.AcceptRanges)
	}
	return nil
}

func cmdDiff(args []string) error {
	fs := flag.NewFlagSet("diff", flag.ContinueOnError)
	path := fs.String("config", "/etc/pve-routed/config.yaml", "config file")
	currentFile := fs.String("current-file", "", "file containing `vtysh -c 'show running-config'` output")
	readFRR := fs.Bool("read-frr", false, "read the current running-config directly through vtysh")
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfg, err := config.LoadFile(*path)
	if err != nil {
		return err
	}
	client, err := proxmox.NewClient(cfg.Proxmox.Endpoint, cfg.Proxmox.TokenFile, cfg.Proxmox.CAFile)
	if err != nil {
		return err
	}
	localNode, err := controller.ResolveLocalNode(cfg)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	d := controller.Discover(ctx, client, cfg, localNode)
	snapStore := &snapshot.Store{Dir: cfg.State.SharedDir}
	if snapStore.Enabled() {
		var drifts []controller.Drift
		d, drifts, err = controller.ApplySnapshots(cfg, d, snapStore, time.Now(), false)
		if err != nil {
			return err
		}
		for _, drift := range drifts {
			fmt.Fprintf(os.Stderr, "drift: vmid=%d nic=%d applied_ip=%s config_ip=%s\n",
				drift.VMID, drift.NIC, drift.AppliedIP, drift.ConfigIP)
		}
	}
	res := controller.Evaluate(cfg, d, nil, time.Now())
	current := frr.EmptyCurrent()
	if *readFRR {
		runner := &frr.VtyshRunner{Path: cfg.FRR.Vtysh, Timeout: cfg.FRR.Timeout.Std()}
		text, err := runner.ShowRunningConfig(ctx)
		if err != nil {
			return err
		}
		current = frr.ParseRunningConfig(text, cfg)
	} else if *currentFile != "" {
		b, err := os.ReadFile(*currentFile)
		if err != nil {
			return err
		}
		current = frr.ParseRunningConfig(string(b), cfg)
	}
	plan := frr.Diff(current, res.Desired, cfg)
	if !d.Complete {
		fmt.Fprintf(os.Stderr, "warning: inventory incomplete: %v\n", d.Errors)
	}
	for _, line := range plan.Lines {
		fmt.Println(line)
	}
	if len(plan.Lines) == 0 {
		fmt.Fprintln(os.Stderr, "no changes")
	}
	return nil
}

func cmdDiscover(args []string) error {
	fs := flag.NewFlagSet("discover", flag.ContinueOnError)
	path := fs.String("config", "/etc/pve-routed/config.yaml", "config file")
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfg, err := config.LoadFile(*path)
	if err != nil {
		return err
	}
	client, err := proxmox.NewClient(cfg.Proxmox.Endpoint, cfg.Proxmox.TokenFile, cfg.Proxmox.CAFile)
	if err != nil {
		return err
	}
	localNode, err := controller.ResolveLocalNode(cfg)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	d := controller.Discover(ctx, client, cfg, localNode)
	snapStore := &snapshot.Store{Dir: cfg.State.SharedDir}
	var drifts []controller.Drift
	if snapStore.Enabled() {
		var err error
		d, drifts, err = controller.ApplySnapshots(cfg, d, snapStore, time.Now(), false)
		if err != nil {
			return err
		}
	}
	fmt.Printf("node=%s complete=%v vms=%d observations=%d excluded=%d errors=%d\n",
		localNode, d.Complete, len(d.VMs), len(d.Observations), len(d.Excluded), len(d.Errors))
	for _, e := range d.Excluded {
		fmt.Printf("  excluded vmid=%d nic=%d node=%s reason=%s\n", e.VMID, e.NIC, e.Node, e.Reason)
	}
	for _, e := range d.Errors {
		fmt.Println("  error:", e)
	}
	for _, drift := range drifts {
		fmt.Printf("  drift vmid=%d nic=%d applied_ip=%s config_ip=%s\n",
			drift.VMID, drift.NIC, drift.AppliedIP, drift.ConfigIP)
	}
	res := controller.Evaluate(cfg, d, nil, time.Now())
	for _, dec := range res.Ownership.Decisions {
		fmt.Printf("  decision vmid=%d nic=%d ip=%s phase=%s outcome=%s reason=%s\n",
			dec.VMID, dec.NIC, dec.IP, dec.Phase, dec.Outcome, dec.Reason)
	}
	return nil
}

func loadEval(ctx context.Context, path string) (*config.Config, controller.Discovery, []controller.Drift, controller.ReconcileResult, error) {
	cfg, err := config.LoadFile(path)
	if err != nil {
		return nil, controller.Discovery{}, nil, controller.ReconcileResult{}, err
	}
	client, err := proxmox.NewClient(cfg.Proxmox.Endpoint, cfg.Proxmox.TokenFile, cfg.Proxmox.CAFile)
	if err != nil {
		return nil, controller.Discovery{}, nil, controller.ReconcileResult{}, err
	}
	localNode, err := controller.ResolveLocalNode(cfg)
	if err != nil {
		return nil, controller.Discovery{}, nil, controller.ReconcileResult{}, err
	}
	d := controller.Discover(ctx, client, cfg, localNode)
	snapStore := &snapshot.Store{Dir: cfg.State.SharedDir}
	var drifts []controller.Drift
	if snapStore.Enabled() {
		d, drifts, err = controller.ApplySnapshots(cfg, d, snapStore, time.Now(), false)
		if err != nil {
			return nil, controller.Discovery{}, nil, controller.ReconcileResult{}, err
		}
	}
	res := controller.Evaluate(cfg, d, nil, time.Now())
	return cfg, d, drifts, res, nil
}

func cmdVM(args []string) error {
	if len(args) == 0 || args[0] != "list" {
		return fmt.Errorf("usage: pve-routedctl vm list [flags]")
	}
	fs := flag.NewFlagSet("vm list", flag.ContinueOnError)
	path := fs.String("config", "/etc/pve-routed/config.yaml", "config file")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	_, d, drifts, res, err := loadEval(ctx, *path)
	if err != nil {
		return err
	}
	if !d.Complete {
		fmt.Fprintf(os.Stderr, "warning: inventory incomplete: %v\n", d.Errors)
	}
	for _, vm := range d.VMs {
		matched := false
		for _, dec := range res.Ownership.Decisions {
			if dec.VMID != vm.VMID {
				continue
			}
			matched = true
			owner := ""
			if dec.Owner != nil {
				owner = fmt.Sprintf(" owner=%d/%d", dec.Owner.VMID, dec.Owner.NIC)
			}
			fmt.Printf("vmid=%d node=%s name=%s nic=%d ip=%s phase=%s outcome=%s%s reason=%q\n",
				vm.VMID, vm.Node, vm.Name, dec.NIC, dec.IP, dec.Phase, dec.Outcome, owner, dec.Reason)
		}
		if !matched {
			fmt.Printf("vmid=%d node=%s name=%s status=%s outcome=none\n", vm.VMID, vm.Node, vm.Name, vm.Status)
		}
	}
	for _, e := range d.Excluded {
		fmt.Printf("excluded vmid=%d nic=%d node=%s reason=%s\n", e.VMID, e.NIC, e.Node, e.Reason)
	}
	for _, drift := range drifts {
		fmt.Printf("drift vmid=%d nic=%d applied_ip=%s config_ip=%s\n", drift.VMID, drift.NIC, drift.AppliedIP, drift.ConfigIP)
	}
	return nil
}

func cmdRoute(args []string) error {
	if len(args) == 0 || args[0] != "list" {
		return fmt.Errorf("usage: pve-routedctl route list [flags]")
	}
	fs := flag.NewFlagSet("route list", flag.ContinueOnError)
	path := fs.String("config", "/etc/pve-routed/config.yaml", "config file")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	_, _, _, res, err := loadEval(ctx, *path)
	if err != nil {
		return err
	}
	keys := make([]string, 0, len(res.Desired.StaticRoutes))
	for k := range res.Desired.StaticRoutes {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		r := res.Desired.StaticRoutes[k]
		fmt.Printf("prefix=%s bridge=%s tag=%d\n", r.Prefix, r.Bridge, r.Tag)
	}
	return nil
}

func cmdPeer(args []string) error {
	if len(args) == 0 || args[0] != "list" {
		return fmt.Errorf("usage: pve-routedctl peer list [flags]")
	}
	fs := flag.NewFlagSet("peer list", flag.ContinueOnError)
	path := fs.String("config", "/etc/pve-routed/config.yaml", "config file")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	_, _, _, res, err := loadEval(ctx, *path)
	if err != nil {
		return err
	}
	keys := make([]string, 0, len(res.Desired.Peers))
	for k := range res.Desired.Peers {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		p := res.Desired.Peers[k]
		fmt.Printf("peer=%s vmid=%d nic=%d group=%s max_prefix=%d allowed=%v\n",
			p.IP, p.VMID, p.NIC, p.PeerGroup, p.MaximumPrefix, p.AllowedPrefixes)
	}
	return nil
}

func cmdExplain(args []string) error {
	fs := flag.NewFlagSet("explain", flag.ContinueOnError)
	path := fs.String("config", "/etc/pve-routed/config.yaml", "config file")
	vmid := fs.Int("vmid", 0, "VMID to explain")
	readFRR := fs.Bool("read-frr", false, "show current FRR running-config presence")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *vmid <= 0 {
		return fmt.Errorf("-vmid is required")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	cfg, d, drifts, res, err := loadEval(ctx, *path)
	if err != nil {
		return err
	}
	var current frr.Current
	if *readFRR {
		runner := &frr.VtyshRunner{Path: cfg.FRR.Vtysh, Timeout: cfg.FRR.Timeout.Std()}
		text, err := runner.ShowRunningConfig(ctx)
		if err != nil {
			return err
		}
		current = frr.ParseRunningConfig(text, cfg)
	}
	found := false
	for _, dec := range res.Ownership.Decisions {
		if dec.VMID != *vmid {
			continue
		}
		found = true
		fmt.Printf("vmid=%d nic=%d node=%s bridge=%s ip=%s mac=%s\n", dec.VMID, dec.NIC, dec.Node, dec.Bridge, dec.IP, dec.MAC)
		fmt.Printf("  phase=%s outcome=%s reason=%q\n", dec.Phase, dec.Outcome, dec.Reason)
		if dec.Owner != nil {
			fmt.Printf("  owner=vmid=%d nic=%d node=%s mac=%s\n", dec.Owner.VMID, dec.Owner.NIC, dec.Owner.Node, dec.Owner.MAC)
		}
		if r, ok := res.Desired.StaticRoutes[dec.IP.String()]; ok {
			fmt.Printf("  route=prefix=%s bridge=%s tag=%d\n", r.Prefix, r.Bridge, r.Tag)
		} else {
			fmt.Println("  route=none")
		}
		if p, ok := res.Desired.Peers[dec.IP.String()]; ok {
			fmt.Printf("  peer=group=%s max_prefix=%d allowed=%v description=%s\n", p.PeerGroup, p.MaximumPrefix, p.AllowedPrefixes, p.Description)
		} else {
			fmt.Println("  peer=none")
		}
		if *readFRR {
			_, routeOK := current.StaticRoutes[dec.IP.String()]
			_, networkOK := current.Networks[dec.IP.String()]
			_, peerOK := current.Peers[dec.IP.String()]
			fmt.Printf("  current route=%v network=%v peer=%v\n", routeOK, networkOK, peerOK)
		}
	}
	for _, e := range d.Excluded {
		if e.VMID == *vmid {
			found = true
			fmt.Printf("vmid=%d nic=%d excluded=%s\n", e.VMID, e.NIC, e.Reason)
		}
	}
	for _, drift := range drifts {
		if drift.VMID == *vmid {
			found = true
			fmt.Printf("vmid=%d nic=%d drift applied_ip=%s config_ip=%s\n", drift.VMID, drift.NIC, drift.AppliedIP, drift.ConfigIP)
		}
	}
	if !found {
		return fmt.Errorf("no managed observation for vmid %d", *vmid)
	}
	return nil
}

func cmdReconcile(args []string) error {
	fs := flag.NewFlagSet("reconcile", flag.ContinueOnError)
	path := fs.String("config", "/etc/pve-routed/config.yaml", "config file")
	apply := fs.Bool("apply", false, "apply changes (requires mode: active)")
	statePath := fs.String("state", "/var/lib/pve-routed/state.json", "local ownership state file")
	readFRR := fs.Bool("read-frr", false, "read FRR running-config in dry-run mode")
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfg, err := config.LoadFile(*path)
	if err != nil {
		return err
	}
	if *apply && cfg.Mode != "active" {
		return fmt.Errorf("-apply requires mode: active in config")
	}
	if *apply {
		bridges := make([]string, 0, len(cfg.Networks))
		for _, n := range cfg.Networks {
			bridges = append(bridges, n.Bridge)
		}
		report, err := preflight.AnalyzeHost(preflight.HostOptions{Bridges: bridges})
		if err != nil {
			return err
		}
		if !report.OK() {
			for _, c := range report.Checks {
				if c.Severity != preflight.SeverityOK {
					fmt.Printf("[%s] %s: %s\n", c.Severity, c.Name, c.Message)
				}
			}
			return fmt.Errorf("preflight failed")
		}
	}
	client, err := proxmox.NewClient(cfg.Proxmox.Endpoint, cfg.Proxmox.TokenFile, cfg.Proxmox.CAFile)
	if err != nil {
		return err
	}
	localNode, err := controller.ResolveLocalNode(cfg)
	if err != nil {
		return err
	}
	var runner frr.Runner
	if *apply || *readFRR {
		runner = &frr.VtyshRunner{Path: cfg.FRR.Vtysh, Timeout: cfg.FRR.Timeout.Std()}
	}
	previous := map[ownership.RecordKey]ownership.Record{}
	if *apply {
		previous, err = state.Load(*statePath)
		if err != nil {
			return err
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	snapStore := &snapshot.Store{Dir: cfg.State.SharedDir}
	res, err := controller.RunPass(ctx, cfg, client, runner, localNode, previous, controller.PassOptions{
		Active: *apply, Now: time.Now(), Snapshots: snapStore,
	})
	if err != nil {
		return err
	}
	for _, dec := range res.Evaluation.Ownership.Decisions {
		fmt.Printf("decision vmid=%d nic=%d ip=%s phase=%s outcome=%s reason=%q\n",
			dec.VMID, dec.NIC, dec.IP, dec.Phase, dec.Outcome, dec.Reason)
	}
	for _, drift := range res.Drift {
		fmt.Printf("drift vmid=%d nic=%d applied_ip=%s config_ip=%s\n", drift.VMID, drift.NIC, drift.AppliedIP, drift.ConfigIP)
	}
	for _, line := range res.Plan.Lines {
		fmt.Println(line)
	}
	fmt.Printf("applied=%v verified=%v skipped=%q\n", res.Applied, res.Verified, res.SkippedReason)
	if *apply {
		if err := state.Save(*statePath, res.Evaluation.Ownership.Records); err != nil {
			return err
		}
	}
	return nil
}
