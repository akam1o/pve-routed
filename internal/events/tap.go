package events

import (
	"fmt"
	"regexp"
	"strconv"
)

const DefaultTAPPattern = `^tap([0-9]+)i([0-9]+)$`

// TAP identifies a VM TAP device.
type TAP struct {
	Name string
	VMID int
	NIC  int
}

// ParseTAPName parses a TAP name using a pattern with two capture groups
// (VMID and NIC). An empty pattern uses DefaultTAPPattern.
func ParseTAPName(name, pattern string) (TAP, bool, error) {
	if pattern == "" {
		pattern = DefaultTAPPattern
	}
	re, err := regexp.Compile(pattern)
	if err != nil {
		return TAP{}, false, fmt.Errorf("invalid tap pattern %q: %w", pattern, err)
	}
	m := re.FindStringSubmatch(name)
	if m == nil || len(m) < 3 {
		return TAP{}, false, nil
	}
	vmid, err := strconv.Atoi(m[1])
	if err != nil || vmid <= 0 {
		return TAP{}, false, nil
	}
	nic, err := strconv.Atoi(m[2])
	if err != nil || nic < 0 {
		return TAP{}, false, nil
	}
	return TAP{Name: name, VMID: vmid, NIC: nic}, true, nil
}

// TAPName returns the conventional Proxmox TAP name.
func TAPName(vmid, nic int) string {
	return fmt.Sprintf("tap%di%d", vmid, nic)
}
