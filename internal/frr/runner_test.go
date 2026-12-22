package frr

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSplitBlocks(t *testing.T) {
	lines := []string{
		"ip route 10.66.100.21/32 vmbr_bgp tag 42000",
		"router bgp 65101",
		"address-family ipv4 unicast",
		"network 10.66.100.21/32",
		"exit-address-family",
		"exit",
		"route-map PVER-201-0 permit 10",
		"match ip address prefix-list PVER-201-0",
		"exit",
		"no ip prefix-list PVER-201-0",
	}
	blocks := SplitBlocks(lines)
	if len(blocks) != 4 {
		t.Fatalf("blocks = %d: %#v", len(blocks), blocks)
	}
	if len(blocks[1]) != 5 || blocks[1][0] != "router bgp 65101" {
		t.Fatalf("router block = %#v", blocks[1])
	}
	if len(blocks[2]) != 3 {
		t.Fatalf("route-map block = %#v", blocks[2])
	}
}

func TestVtyshRunner(t *testing.T) {
	dir := t.TempDir()
	argsFile := filepath.Join(dir, "args")
	script := filepath.Join(dir, "vtysh")
	body := "#!/bin/sh\n" +
		"printf '%s\\n' \"$@\" >> " + shellQuote(argsFile) + "\n" +
		"if [ \"$1\" = \"-c\" ] && [ \"$2\" = \"show running-config\" ]; then echo running; fi\n"
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	r := &VtyshRunner{Path: script, Timeout: 10 * time.Second}
	out, err := r.ShowRunningConfig(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "running") {
		t.Fatalf("output = %q", out)
	}
	if err := r.RunConfig(context.Background(), []string{
		"router bgp 65101",
		"neighbor 10.66.100.21 peer-group PVE-VM",
		"exit",
		"ip route 10.66.100.21/32 vmbr_bgp tag 42000",
	}); err != nil {
		t.Fatal(err)
	}
	args, err := os.ReadFile(argsFile)
	if err != nil {
		t.Fatal(err)
	}
	s := string(args)
	if !strings.Contains(s, "configure terminal") || !strings.Contains(s, "neighbor 10.66.100.21 peer-group PVE-VM") {
		t.Fatalf("args = %s", s)
	}
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'"
}
