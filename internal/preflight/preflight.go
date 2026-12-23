package preflight

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

type Severity string

const (
	SeverityOK      Severity = "ok"
	SeverityWarning Severity = "warning"
	SeverityError   Severity = "error"
)

type Check struct {
	Name     string   `json:"name"`
	OK       bool     `json:"ok"`
	Severity Severity `json:"severity"`
	Message  string   `json:"message"`
}

type Report struct {
	Checks []Check `json:"checks"`
}

// OK reports whether there are no error-severity checks.
func (r Report) OK() bool {
	for _, c := range r.Checks {
		if c.Severity == SeverityError {
			return false
		}
	}
	return true
}

type HostOptions struct {
	Bridges        []string
	InterfacesFile string
	InterfacesDir  string
	FRRConf        string
	FRRLocalConf   string
	ProcSys        string
	SDNFRR         bool
}

// AnalyzeHost reads host network and FRR files and returns preflight checks.
func AnalyzeHost(opts HostOptions) (Report, error) {
	if opts.InterfacesFile == "" {
		opts.InterfacesFile = "/etc/network/interfaces"
	}
	if opts.InterfacesDir == "" {
		opts.InterfacesDir = "/etc/network/interfaces.d"
	}
	if opts.FRRConf == "" {
		opts.FRRConf = "/etc/frr/frr.conf"
	}
	if opts.FRRLocalConf == "" {
		opts.FRRLocalConf = "/etc/frr/frr.conf.local"
	}
	if opts.ProcSys == "" {
		opts.ProcSys = "/proc/sys"
	}
	var report Report
	interfaces, err := os.ReadFile(opts.InterfacesFile)
	if err != nil {
		return report, fmt.Errorf("read %s: %w", opts.InterfacesFile, err)
	}
	files := map[string]string{opts.InterfacesFile: string(interfaces)}
	entries, err := os.ReadDir(opts.InterfacesDir)
	if err != nil {
		if !os.IsNotExist(err) {
			return report, fmt.Errorf("read %s: %w", opts.InterfacesDir, err)
		}
	} else {
		for _, e := range entries {
			if e.IsDir() {
				continue
			}
			p := filepath.Join(opts.InterfacesDir, e.Name())
			b, err := os.ReadFile(p)
			if err != nil {
				return report, fmt.Errorf("read %s: %w", p, err)
			}
			files[p] = string(b)
		}
	}
	for _, bridge := range opts.Bridges {
		report.Checks = append(report.Checks, CheckBridge(bridge, string(interfaces), files)...)
		report.Checks = append(report.Checks, CheckForwarding(bridge, opts.ProcSys)...)
	}
	frrConf, _ := os.ReadFile(opts.FRRConf)
	frrLocal, localErr := os.ReadFile(opts.FRRLocalConf)
	sdnFRR := opts.SDNFRR || localErr == nil
	report.Checks = append(report.Checks, CheckFRR(string(frrConf), string(frrLocal), sdnFRR)...)
	return report, nil
}

// CheckBridge verifies that bridge is persistently defined outside the
// SDN-managed file and has no physical ports.
func CheckBridge(bridge, interfaces string, files map[string]string) []Check {
	var checks []Check
	add := func(name string, sev Severity, msg string) {
		checks = append(checks, Check{Name: name, OK: sev == SeverityOK, Severity: sev, Message: msg})
	}

	// The main interfaces file must include interfaces.d (wildcard or explicit
	// source of the file that defines the bridge).
	wildcard := false
	explicitSources := map[string]bool{}
	for _, line := range strings.Split(interfaces, "\n") {
		t := strings.TrimSpace(line)
		if strings.HasPrefix(t, "#") {
			continue
		}
		f := strings.Fields(t)
		if len(f) < 2 || (f[0] != "source" && f[0] != "source-directory") {
			continue
		}
		target := f[1]
		if strings.HasSuffix(target, "/*") || (f[0] == "source-directory" && target == "/etc/network/interfaces.d") {
			wildcard = true
			continue
		}
		explicitSources[target] = true
	}

	autoRe := regexp.MustCompile(`(?m)^\s*auto\s+` + regexp.QuoteMeta(bridge) + `(?:\s|$)`)
	sdnRe := regexp.MustCompile(`(?m)^\s*iface\s+` + regexp.QuoteMeta(bridge) + `\s+`)

	paths := make([]string, 0, len(files))
	for p := range files {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	foundSafe := false
	foundAuto := false
	foundSDN := false
	safeFile := ""
	var ports string
	for _, p := range paths {
		content := files[p]
		if !sdnRe.MatchString(content) {
			continue
		}
		if filepath.Base(p) == "sdn" {
			foundSDN = true
			continue
		}
		// The main file is always read; other files must be sourced.
		isMain := p == "/etc/network/interfaces"
		if !isMain && !wildcard && !explicitSources[p] {
			continue
		}
		foundSafe = true
		safeFile = p
		if autoRe.MatchString(content) {
			foundAuto = true
		}
		if v, ok := ifaceOption(content, bridge, "bridge_ports"); ok {
			ports = v
		}
	}
	if wildcard || len(explicitSources) > 0 {
		add("interfaces-source", SeverityOK, "/etc/network/interfaces sources /etc/network/interfaces.d")
	} else {
		add("interfaces-source", SeverityError, "/etc/network/interfaces does not source /etc/network/interfaces.d")
	}
	if foundSDN {
		add("bridge-not-in-sdn", SeverityError,
			fmt.Sprintf("%s is defined in /etc/network/interfaces.d/sdn, which PVE SDN rewrites; move it to another file under /etc/network/interfaces.d/", bridge))
	}
	if foundSafe {
		add("bridge-persistent", SeverityOK,
			fmt.Sprintf("%s is persistently defined in %s outside the SDN-managed file", bridge, safeFile))
	} else {
		add("bridge-persistent", SeverityError,
			fmt.Sprintf("%s is not persistently defined outside /etc/network/interfaces.d/sdn", bridge))
	}
	if foundSafe && !foundAuto {
		add("bridge-auto", SeverityWarning, fmt.Sprintf("%s has no 'auto %s' stanza; it may not come up on boot", bridge, bridge))
	} else if foundSafe {
		add("bridge-auto", SeverityOK, fmt.Sprintf("%s is marked auto", bridge))
	}
	if foundSafe {
		ports = strings.TrimSpace(ports)
		if ports == "" || ports == "none" {
			add("bridge-no-ports", SeverityOK, fmt.Sprintf("%s has no physical ports", bridge))
		} else {
			add("bridge-no-ports", SeverityWarning,
				fmt.Sprintf("%s has bridge_ports %q; it should be isolated per host and not connected across hosts", bridge, ports))
		}
	}
	return checks
}

func ifaceOption(content, iface, key string) (string, bool) {
	lines := strings.Split(content, "\n")
	inBlock := false
	for _, line := range lines {
		t := strings.TrimSpace(line)
		if t == "" || strings.HasPrefix(t, "#") {
			continue
		}
		if strings.HasPrefix(t, "iface ") {
			f := strings.Fields(t)
			inBlock = len(f) >= 2 && f[1] == iface
			continue
		}
		if inBlock && (strings.HasPrefix(t, "auto ") || strings.HasPrefix(t, "source ")) {
			inBlock = false
			continue
		}
		if !inBlock {
			continue
		}
		f := strings.Fields(t)
		if len(f) >= 2 && f[0] == key {
			return strings.Join(f[1:], " "), true
		}
	}
	return "", false
}

// CheckForwarding verifies that IPv4 forwarding is enabled globally and on the
// VM bridge. Setting net.ipv4.ip_forward=1 does not update existing interfaces,
// so a bridge created before sysctl runs can remain at forwarding=0 and drop
// guest return traffic.
func CheckForwarding(bridge, procSys string) []Check {
	var checks []Check
	add := func(name string, sev Severity, msg string) {
		checks = append(checks, Check{Name: name, OK: sev == SeverityOK, Severity: sev, Message: msg})
	}
	read := func(rel string) (string, error) {
		b, err := os.ReadFile(filepath.Join(procSys, rel))
		if err != nil {
			return "", err
		}
		return strings.TrimSpace(string(b)), nil
	}
	ipForward, err := read("net/ipv4/ip_forward")
	if err != nil {
		add("ip-forward", SeverityWarning, fmt.Sprintf("cannot read net.ipv4.ip_forward: %v", err))
	} else if ipForward != "1" {
		add("ip-forward", SeverityError,
			fmt.Sprintf("net.ipv4.ip_forward is %q; set it to 1", ipForward))
	} else {
		add("ip-forward", SeverityOK, "net.ipv4.ip_forward is enabled")
	}
	bridgeForward, err := read("net/ipv4/conf/" + bridge + "/forwarding")
	if err != nil {
		add("bridge-forwarding", SeverityWarning,
			fmt.Sprintf("cannot read net.ipv4.conf.%s.forwarding: %v", bridge, err))
	} else if bridgeForward != "1" {
		add("bridge-forwarding", SeverityError,
			fmt.Sprintf("net.ipv4.conf.%s.forwarding is %q; set it to 1 (net.ipv4.ip_forward=1 does not update existing interfaces)", bridge, bridgeForward))
	} else {
		add("bridge-forwarding", SeverityOK,
			fmt.Sprintf("net.ipv4.conf.%s.forwarding is enabled", bridge))
	}
	return checks
}

// CheckFRR verifies that the Ansible-managed base FRR configuration will
// survive PVE SDN apply.
func CheckFRR(frrConf, frrLocalConf string, sdnFRR bool) []Check {
	var checks []Check
	add := func(name string, sev Severity, msg string) {
		checks = append(checks, Check{Name: name, OK: sev == SeverityOK, Severity: sev, Message: msg})
	}
	if strings.TrimSpace(frrLocalConf) != "" {
		add("frr-config-source", SeverityOK,
			"/etc/frr/frr.conf.local exists; PVE SDN merges it into generated /etc/frr/frr.conf")
		if !strings.Contains(frrLocalConf, "router bgp") {
			add("frr-local-bgp", SeverityWarning,
				"/etc/frr/frr.conf.local does not contain 'router bgp'; verify the base configuration")
		}
		return checks
	}
	if sdnFRR {
		add("frr-config-source", SeverityError,
			"PVE SDN FRR is active but /etc/frr/frr.conf.local is missing; SDN apply will overwrite /etc/frr/frr.conf")
	} else {
		add("frr-config-source", SeverityWarning,
			"/etc/frr/frr.conf.local is missing; if PVE SDN FRR features are enabled later, SDN apply will regenerate /etc/frr/frr.conf")
	}
	if !strings.Contains(frrConf, "router bgp") {
		add("frr-base-bgp", SeverityWarning, "/etc/frr/frr.conf does not contain 'router bgp'")
	} else {
		add("frr-base-bgp", SeverityOK, "/etc/frr/frr.conf contains 'router bgp'")
	}
	return checks
}
