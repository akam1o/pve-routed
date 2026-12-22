package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/akam1o/pve-routed/internal/config"
	"github.com/akam1o/pve-routed/internal/controller"
	"github.com/akam1o/pve-routed/internal/frr"
	"github.com/akam1o/pve-routed/internal/preflight"
	"github.com/akam1o/pve-routed/internal/proxmox"
	"github.com/akam1o/pve-routed/internal/snapshot"
)

const version = "0.1.0-dev"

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
	case "snapshot":
		err = cmdSnapshot(os.Args[2:])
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
	fmt.Fprintln(os.Stderr, "usage: pve-routedctl <validate|preflight|diff|discover|snapshot|version> [flags]")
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
		fmt.Printf("  bridge=%s gateway=%s fixed_pool=%s accept_ranges=%v\n",
			n.Config.Bridge, n.Gateway, n.FixedPool, n.AcceptRanges)
	}
	return nil
}

func cmdDiff(args []string) error {
	fs := flag.NewFlagSet("diff", flag.ContinueOnError)
	path := fs.String("config", "/etc/pve-routed/config.yaml", "config file")
	currentFile := fs.String("current-file", "", "file containing `vtysh -c 'show running-config'` output")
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
	if *currentFile != "" {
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
