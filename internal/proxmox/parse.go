package proxmox

import (
	"fmt"
	"net/netip"
	"regexp"
	"strconv"
	"strings"

	"github.com/akam1o/pve-routed/internal/model"
)

var (
	netKeyRe = regexp.MustCompile(`^net([0-9]+)$`)
	ipKeyRe  = regexp.MustCompile(`^ipconfig([0-9]+)$`)
	macRe    = regexp.MustCompile(`^[0-9a-fA-F]{2}(:[0-9a-fA-F]{2}){5}$`)
)

// ParseNet parses a Proxmox netN value. Options may appear in any order.
func ParseNet(raw string) (model.NetConfig, error) {
	var out model.NetConfig
	for _, part := range strings.Split(raw, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		kv := strings.SplitN(part, "=", 2)
		if len(kv) != 2 {
			return out, fmt.Errorf("invalid net option %q", part)
		}
		key := strings.TrimSpace(kv[0])
		val := strings.TrimSpace(kv[1])
		switch key {
		case "bridge":
			out.Bridge = val
		case "link_down":
			out.LinkDown = val == "1" || strings.EqualFold(val, "true")
		default:
			// The NIC model is the key whose value is a MAC address, e.g.
			// virtio=BC:24:11:AA:BB:01. This also handles e1000, vmxnet3, etc.
			if macRe.MatchString(val) {
				out.Model = key
				out.MAC = model.NormalizeMAC(val)
			}
		}
	}
	if out.MAC == "" {
		return out, fmt.Errorf("net value has no MAC/model option: %q", raw)
	}
	if out.Bridge == "" {
		return out, fmt.Errorf("net value has no bridge option: %q", raw)
	}
	return out, nil
}

// ParseIPConfig parses a Proxmox ipconfigN value.
func ParseIPConfig(raw string) (model.IPConfig, error) {
	var out model.IPConfig
	for _, part := range strings.Split(raw, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		kv := strings.SplitN(part, "=", 2)
		if len(kv) != 2 {
			return out, fmt.Errorf("invalid ipconfig option %q", part)
		}
		key := strings.TrimSpace(kv[0])
		val := strings.TrimSpace(kv[1])
		switch key {
		case "ip":
			if strings.EqualFold(val, "dhcp") {
				out.DHCP = true
				continue
			}
			if val == "" {
				continue
			}
			if strings.Contains(val, "/") {
				p, err := netip.ParsePrefix(val)
				if err != nil || !p.Addr().Is4() {
					return out, fmt.Errorf("invalid ip value %q", val)
				}
				out.IP = p.Addr()
				out.PrefixLen = p.Bits()
			} else {
				a, err := netip.ParseAddr(val)
				if err != nil || !a.Is4() {
					return out, fmt.Errorf("invalid ip value %q", val)
				}
				out.IP = a
				out.PrefixLen = 32
			}
			out.HasIP = true
		case "gw":
			if val == "" {
				continue
			}
			a, err := netip.ParseAddr(val)
			if err != nil || !a.Is4() {
				return out, fmt.Errorf("invalid gw value %q", val)
			}
			out.Gateway = a
			out.HasGW = true
		}
	}
	return out, nil
}

// ParseTags parses Proxmox tags. PVE uses semicolons, but commas are accepted
// as well for hand-written fixtures.
func ParseTags(raw string) []string {
	seen := map[string]bool{}
	var out []string
	for _, part := range strings.FieldsFunc(raw, func(r rune) bool { return r == ';' || r == ',' }) {
		t := strings.TrimSpace(part)
		if t == "" || seen[t] {
			continue
		}
		seen[t] = true
		out = append(out, t)
	}
	return out
}

// CICustomOverridesNetwork reports whether cicustom replaces the network
// config snippet.
func CICustomOverridesNetwork(raw string) bool {
	for _, part := range strings.Split(raw, ",") {
		kv := strings.SplitN(strings.TrimSpace(part), "=", 2)
		if len(kv) == 2 && strings.TrimSpace(kv[0]) == "network" && strings.TrimSpace(kv[1]) != "" {
			return true
		}
	}
	return false
}

// Status is the subset of /nodes/{node}/qemu/{vmid}/status/current used here.
type Status struct {
	VMID      int    `json:"vmid"`
	Status    string `json:"status"`
	QMPStatus string `json:"qmpstatus"`
	PID       int    `json:"pid"`
	Uptime    int64  `json:"uptime"`
	Name      string `json:"name"`
	Lock      string `json:"lock"`
}

// ParseVM combines a config API response and a status API response.
func ParseVM(vmid int, node string, raw map[string]any, status Status) (model.VM, error) {
	vm := model.VM{
		VMID:      vmid,
		Node:      node,
		Name:      stringValue(raw["name"]),
		Tags:      ParseTags(stringValue(raw["tags"])),
		Lock:      stringValue(raw["lock"]),
		Digest:    stringValue(raw["digest"]),
		Template:  boolValue(raw["template"]),
		CICustom:  stringValue(raw["cicustom"]),
		Status:    status.Status,
		QMPStatus: status.QMPStatus,
		PID:       status.PID,
		Uptime:    status.Uptime,
		NICs:      map[int]model.NIC{},
	}
	if vm.Name == "" {
		vm.Name = status.Name
	}
	if vm.Lock == "" {
		vm.Lock = status.Lock
	}

	netIndices := map[int]bool{}
	ipIndices := map[int]bool{}
	for k := range raw {
		if m := netKeyRe.FindStringSubmatch(k); m != nil {
			if n, err := strconv.Atoi(m[1]); err == nil {
				netIndices[n] = true
			}
		}
		if m := ipKeyRe.FindStringSubmatch(k); m != nil {
			if n, err := strconv.Atoi(m[1]); err == nil {
				ipIndices[n] = true
			}
		}
	}
	for n := range ipIndices {
		if !netIndices[n] {
			netIndices[n] = true
		}
	}

	all := make([]int, 0, len(netIndices))
	for n := range netIndices {
		all = append(all, n)
	}
	for i := 1; i < len(all); i++ {
		for j := i; j > 0 && all[j] < all[j-1]; j-- {
			all[j], all[j-1] = all[j-1], all[j]
		}
	}

	for _, n := range all {
		nic := model.NIC{Index: n}
		rawNet := stringValue(raw[fmt.Sprintf("net%d", n)])
		if rawNet != "" {
			nc, err := ParseNet(rawNet)
			if err != nil {
				nic.ExcludeReason = "invalid net config: " + err.Error()
			} else {
				nic.Net = nc
			}
		} else {
			nic.ExcludeReason = "missing net config"
		}
		rawIP := stringValue(raw[fmt.Sprintf("ipconfig%d", n)])
		if rawIP != "" {
			ic, err := ParseIPConfig(rawIP)
			if err != nil {
				nic.ExcludeReason = "invalid ipconfig: " + err.Error()
			} else {
				nic.IP = ic
			}
		}
		if nic.ExcludeReason == "" {
			nic.ExcludeReason = excludeReason(vm, nic)
		}
		vm.NICs[n] = nic
	}
	return vm, nil
}

func excludeReason(vm model.VM, nic model.NIC) string {
	if vm.Template {
		return "template"
	}
	if CICustomOverridesNetwork(vm.CICustom) {
		return "cicustom network override"
	}
	if nic.Net.LinkDown {
		return "link_down=1"
	}
	if !nic.IP.HasIP && nic.IP.DHCP {
		return "dhcp"
	}
	if !nic.IP.HasIP {
		return "no fixed ip"
	}
	if nic.IP.PrefixLen != 32 {
		return fmt.Sprintf("prefix /%d is not /32", nic.IP.PrefixLen)
	}
	return ""
}

func stringValue(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case jsonNumber:
		return x.String()
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	case int:
		return strconv.Itoa(x)
	case int64:
		return strconv.FormatInt(x, 10)
	case nil:
		return ""
	default:
		return fmt.Sprint(x)
	}
}

// jsonNumber avoids importing encoding/json just for this interface.
type jsonNumber interface{ String() string }

func boolValue(v any) bool {
	switch x := v.(type) {
	case bool:
		return x
	case string:
		return x == "1" || strings.EqualFold(x, "true")
	case float64:
		return x != 0
	case int:
		return x != 0
	default:
		return false
	}
}
