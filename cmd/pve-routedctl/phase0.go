package main

import (
	"flag"
	"fmt"
	"os"
	"strings"

	"github.com/akam1o/pve-routed/internal/config"
	"github.com/akam1o/pve-routed/internal/preflight"
)

func cmdPhase0(args []string) error {
	fs := flag.NewFlagSet("phase0", flag.ContinueOnError)
	path := fs.String("config", "/etc/pve-routed/config.yaml", "config file")
	interfaces := fs.String("interfaces", "/etc/network/interfaces", "main interfaces file")
	interfacesDir := fs.String("interfaces-dir", "/etc/network/interfaces.d", "interfaces.d directory")
	frrConf := fs.String("frr-conf", "/etc/frr/frr.conf", "FRR config file")
	frrLocal := fs.String("frr-local", "/etc/frr/frr.conf.local", "FRR local config file")
	qemuRunDir := fs.String("qemu-run-dir", "/run/qemu-server", "PVE QMP runtime directory")
	qmeventd := fs.String("qmeventd-socket", "/var/run/qmeventd.sock", "qmeventd socket")
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfg, err := config.LoadFile(*path)
	if err != nil {
		return err
	}
	fmt.Printf("config: mode=%s networks=%d bgp_peers=%d qemu_source=%s qmp_socket=%q\n",
		cfg.Mode, len(cfg.Networks), len(cfg.BGPPeers), cfg.Events.QEMUSource, cfg.Events.QMPSocket)
	bridges := make([]string, 0, len(cfg.Networks))
	for _, n := range cfg.Networks {
		bridges = append(bridges, n.Bridge)
	}
	report, err := preflight.AnalyzeHost(preflight.HostOptions{
		Bridges: bridges, InterfacesFile: *interfaces, InterfacesDir: *interfacesDir,
		FRRConf: *frrConf, FRRLocalConf: *frrLocal,
	})
	if err != nil {
		return err
	}
	for _, c := range report.Checks {
		fmt.Printf("preflight [%s] %s: %s\n", c.Severity, c.Name, c.Message)
	}

	if _, err := os.Stat("/usr/bin/vtysh"); err == nil {
		fmt.Println("frr: /usr/bin/vtysh present")
	} else {
		fmt.Println("frr: /usr/bin/vtysh not found")
	}
	entries, err := os.ReadDir(*qemuRunDir)
	qmpCount := 0
	if err != nil {
		fmt.Printf("qmp: cannot read %s: %v\n", *qemuRunDir, err)
	} else {
		for _, e := range entries {
			if strings.HasSuffix(e.Name(), ".qmp") {
				qmpCount++
			}
		}
		fmt.Printf("qmp: %d socket(s) under %s\n", qmpCount, *qemuRunDir)
	}
	if _, err := os.Stat(*qmeventd); err == nil {
		fmt.Printf("qmeventd: %s present\n", *qmeventd)
	} else {
		fmt.Printf("qmeventd: %s not present\n", *qmeventd)
	}
	fmt.Println("qmp-policy: do not share /run/qemu-server/<vmid>.qmp with PVE; use pidfd fallback unless an independent event path is verified")
	if cfg.Events.QMPSocket != "" {
		fmt.Printf("qmp-policy: qmp_socket is explicitly configured: %s\n", cfg.Events.QMPSocket)
	} else {
		fmt.Println("qmp-policy: qmp_socket is empty; qemu_source=auto uses pidfd")
	}
	if !report.OK() {
		return fmt.Errorf("phase0 checks contain errors")
	}
	return nil
}
