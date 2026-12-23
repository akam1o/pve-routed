package preflight

import (
	"os"
	"path/filepath"
	"testing"
)

func hasSeverity(checks []Check, name string, sev Severity) bool {
	for _, c := range checks {
		if c.Name == name && c.Severity == sev {
			return true
		}
	}
	return false
}

func TestBridgeInNonSDNFileIsOK(t *testing.T) {
	interfaces := "source /etc/network/interfaces.d/*\n"
	files := map[string]string{
		"/etc/network/interfaces":              interfaces,
		"/etc/network/interfaces.d/pve-routed": "auto vmbr_bgp\niface vmbr_bgp inet static\n    address 10.66.100.1/32\n    bridge_ports none\n",
		"/etc/network/interfaces.d/sdn":        "auto vmbr0v630\niface vmbr0v630\n",
	}
	checks := CheckBridge("vmbr_bgp", interfaces, files)
	if hasSeverity(checks, "bridge-persistent", SeverityError) || hasSeverity(checks, "bridge-not-in-sdn", SeverityError) {
		t.Fatalf("unexpected error: %+v", checks)
	}
	if hasSeverity(checks, "bridge-no-ports", SeverityWarning) {
		t.Fatalf("unexpected warning: %+v", checks)
	}
}

func TestBridgeOnlyInSDNFileFails(t *testing.T) {
	interfaces := "source /etc/network/interfaces.d/*\n"
	files := map[string]string{
		"/etc/network/interfaces":       interfaces,
		"/etc/network/interfaces.d/sdn": "auto vmbr_bgp\niface vmbr_bgp inet static\n",
	}
	checks := CheckBridge("vmbr_bgp", interfaces, files)
	if !hasSeverity(checks, "bridge-not-in-sdn", SeverityError) {
		t.Fatalf("expected SDN error: %+v", checks)
	}
	if !hasSeverity(checks, "bridge-persistent", SeverityError) {
		t.Fatalf("expected missing persistent definition: %+v", checks)
	}
}

func TestBridgeInUnsourcedFileFails(t *testing.T) {
	interfaces := "source /etc/network/interfaces.d/sdn\n"
	files := map[string]string{
		"/etc/network/interfaces":              interfaces,
		"/etc/network/interfaces.d/pve-routed": "auto vmbr_bgp\niface vmbr_bgp inet static\n",
		"/etc/network/interfaces.d/sdn":        "auto vmbr0v630\niface vmbr0v630\n",
	}
	checks := CheckBridge("vmbr_bgp", interfaces, files)
	if !hasSeverity(checks, "bridge-persistent", SeverityError) {
		t.Fatalf("expected unsourced file error: %+v", checks)
	}
}

func TestBridgeWithPhysicalPortsWarns(t *testing.T) {
	interfaces := "source /etc/network/interfaces.d/*\n"
	files := map[string]string{
		"/etc/network/interfaces":              interfaces,
		"/etc/network/interfaces.d/pve-routed": "auto vmbr_bgp\niface vmbr_bgp inet static\n    bridge_ports eth0\n",
	}
	checks := CheckBridge("vmbr_bgp", interfaces, files)
	if !hasSeverity(checks, "bridge-no-ports", SeverityWarning) {
		t.Fatalf("expected bridge_ports warning: %+v", checks)
	}
}

func TestForwardingChecks(t *testing.T) {
	root := t.TempDir()
	write := func(rel, value string) {
		t.Helper()
		p := root + "/" + rel
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(value+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("net/ipv4/ip_forward", "1")
	write("net/ipv4/conf/vmbr_bgp/forwarding", "0")
	checks := CheckForwarding("vmbr_bgp", root)
	if !hasSeverity(checks, "bridge-forwarding", SeverityError) {
		t.Fatalf("expected bridge forwarding error: %+v", checks)
	}
	write("net/ipv4/conf/vmbr_bgp/forwarding", "1")
	checks = CheckForwarding("vmbr_bgp", root)
	if !hasSeverity(checks, "bridge-forwarding", SeverityOK) {
		t.Fatalf("expected bridge forwarding ok: %+v", checks)
	}
	write("net/ipv4/ip_forward", "0")
	checks = CheckForwarding("vmbr_bgp", root)
	if !hasSeverity(checks, "ip-forward", SeverityError) {
		t.Fatalf("expected ip_forward error: %+v", checks)
	}
}

func TestFRRLocalConfig(t *testing.T) {
	checks := CheckFRR("", "router bgp 65101\n", true)
	if !hasSeverity(checks, "frr-config-source", SeverityOK) {
		t.Fatalf("expected ok: %+v", checks)
	}
	checks = CheckFRR("router bgp 65101\n", "", true)
	if !hasSeverity(checks, "frr-config-source", SeverityError) {
		t.Fatalf("expected error: %+v", checks)
	}
	checks = CheckFRR("router bgp 65101\n", "", false)
	if !hasSeverity(checks, "frr-config-source", SeverityWarning) {
		t.Fatalf("expected warning: %+v", checks)
	}
}

func TestReportOK(t *testing.T) {
	r := Report{Checks: []Check{{Severity: SeverityWarning}, {Severity: SeverityOK}}}
	if !r.OK() {
		t.Fatal("warnings must not fail preflight")
	}
	r.Checks = append(r.Checks, Check{Severity: SeverityError})
	if r.OK() {
		t.Fatal("errors must fail preflight")
	}
}
