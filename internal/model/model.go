package model

import (
	"net/netip"
	"strings"
)

// NetConfig is the parsed form of a Proxmox netN value.
type NetConfig struct {
	MAC      string
	Bridge   string
	LinkDown bool
	Model    string
}

// IPConfig is the parsed form of a Proxmox ipconfigN value.
type IPConfig struct {
	IP        netip.Addr
	PrefixLen int
	Gateway   netip.Addr
	HasIP     bool
	DHCP      bool
	HasGW     bool
}

// NIC joins netN and ipconfigN by index.
type NIC struct {
	Index int
	Net   NetConfig
	IP    IPConfig

	// ExcludeReason is non-empty when this NIC is intentionally not managed.
	ExcludeReason string
}

// VM is the subset of Proxmox VM configuration and runtime state needed by
// pve-routed.
type VM struct {
	VMID      int
	Node      string
	Name      string
	Tags      []string
	Lock      string
	Digest    string
	Template  bool
	CICustom  string
	Status    string
	QMPStatus string
	PID       int
	Uptime    int64
	NICs      map[int]NIC
}

// HasTag reports whether the VM has the given Proxmox tag.
func (v VM) HasTag(tag string) bool {
	for _, t := range v.Tags {
		if t == tag {
			return true
		}
	}
	return false
}

// SortedNICs returns NICs ordered by index.
func (v VM) SortedNICs() []NIC {
	idx := make([]int, 0, len(v.NICs))
	for i := range v.NICs {
		idx = append(idx, i)
	}
	// small maps: simple insertion sort avoids importing sort just for this
	for i := 1; i < len(idx); i++ {
		for j := i; j > 0 && idx[j] < idx[j-1]; j-- {
			idx[j], idx[j-1] = idx[j-1], idx[j]
		}
	}
	out := make([]NIC, 0, len(idx))
	for _, i := range idx {
		out = append(out, v.NICs[i])
	}
	return out
}

// NormalizeMAC returns a lower-case, colon-separated MAC address.
func NormalizeMAC(s string) string {
	s = strings.TrimSpace(strings.ToLower(s))
	s = strings.ReplaceAll(s, "-", ":")
	return s
}
