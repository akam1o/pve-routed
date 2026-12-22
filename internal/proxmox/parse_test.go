package proxmox

import "testing"

func TestParseNetOrderIndependent(t *testing.T) {
	n, err := ParseNet("bridge=vmbr_bgp,link_down=1,virtio=BC:24:11:AA:BB:01,mtu=1500")
	if err != nil {
		t.Fatal(err)
	}
	if n.Bridge != "vmbr_bgp" || !n.LinkDown || n.MAC != "bc:24:11:aa:bb:01" || n.Model != "virtio" {
		t.Fatalf("unexpected net: %+v", n)
	}
}

func TestParseNetOtherModel(t *testing.T) {
	n, err := ParseNet("e1000=BC:24:11:AA:BB:02,bridge=vmbr_bgp,firewall=1")
	if err != nil {
		t.Fatal(err)
	}
	if n.Model != "e1000" || n.MAC != "bc:24:11:aa:bb:02" || n.Bridge != "vmbr_bgp" {
		t.Fatalf("unexpected net: %+v", n)
	}
}

func TestParseIPConfig(t *testing.T) {
	ip, err := ParseIPConfig("gw=10.66.100.1,ip=10.66.100.11/32,ip6=auto")
	if err != nil {
		t.Fatal(err)
	}
	if !ip.HasIP || ip.IP.String() != "10.66.100.11" || ip.PrefixLen != 32 || !ip.HasGW || ip.Gateway.String() != "10.66.100.1" {
		t.Fatalf("unexpected ipconfig: %+v", ip)
	}
	dhcp, err := ParseIPConfig("ip=dhcp")
	if err != nil {
		t.Fatal(err)
	}
	if !dhcp.DHCP || dhcp.HasIP {
		t.Fatalf("unexpected dhcp: %+v", dhcp)
	}
}

func TestParseVMJoinsNICIndexesAndReasons(t *testing.T) {
	raw := map[string]any{
		"net0":      "virtio=BC:24:11:AA:BB:01,bridge=vmbr_bgp",
		"ipconfig0": "ip=10.66.100.11/32,gw=10.66.100.1",
		"net1":      "virtio=BC:24:11:AA:BB:02,bridge=vmbr_bgp,link_down=1",
		"ipconfig1": "ip=10.66.100.12/32,gw=10.66.100.1",
		"net2":      "virtio=BC:24:11:AA:BB:03,bridge=vmbr_bgp",
		"ipconfig2": "ip=dhcp",
		"net3":      "virtio=BC:24:11:AA:BB:04,bridge=vmbr_bgp",
		"ipconfig3": "ip=10.66.100.13/24,gw=10.66.100.1",
		"tags":      "bgp-peer;prod",
		"digest":    "abc",
	}
	vm, err := ParseVM(101, "gc2-mgmt-0003", raw, Status{Status: "running", QMPStatus: "running", PID: 123, Uptime: 50})
	if err != nil {
		t.Fatal(err)
	}
	if len(vm.NICs) != 4 {
		t.Fatalf("nics = %d", len(vm.NICs))
	}
	if vm.NICs[0].ExcludeReason != "" {
		t.Fatalf("nic0 excluded: %s", vm.NICs[0].ExcludeReason)
	}
	if vm.NICs[1].ExcludeReason != "link_down=1" {
		t.Fatalf("nic1 reason = %q", vm.NICs[1].ExcludeReason)
	}
	if vm.NICs[2].ExcludeReason != "dhcp" {
		t.Fatalf("nic2 reason = %q", vm.NICs[2].ExcludeReason)
	}
	if vm.NICs[3].ExcludeReason != "prefix /24 is not /32" {
		t.Fatalf("nic3 reason = %q", vm.NICs[3].ExcludeReason)
	}
	if !vm.HasTag("bgp-peer") || !vm.HasTag("prod") {
		t.Fatalf("tags = %v", vm.Tags)
	}
}

func TestCICustomNetworkOverride(t *testing.T) {
	if !CICustomOverridesNetwork("user=local:snippets/user.yaml,network=local:snippets/network.yaml") {
		t.Fatal("expected override")
	}
	if CICustomOverridesNetwork("user=local:snippets/user.yaml") {
		t.Fatal("unexpected override")
	}
	vm, err := ParseVM(101, "n1", map[string]any{
		"net0":      "virtio=BC:24:11:AA:BB:01,bridge=vmbr_bgp",
		"ipconfig0": "ip=10.66.100.11/32",
		"cicustom":  "network=local:snippets/network.yaml",
	}, Status{Status: "running"})
	if err != nil {
		t.Fatal(err)
	}
	if vm.NICs[0].ExcludeReason != "cicustom network override" {
		t.Fatalf("reason = %q", vm.NICs[0].ExcludeReason)
	}
}
