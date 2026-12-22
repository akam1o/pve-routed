package proxmox

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestClientReadOnlyRequests(t *testing.T) {
	var sawAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sawAuth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api2/json/cluster/resources":
			_, _ = w.Write([]byte(`{"data":[{"id":"qemu/101","type":"qemu","vmid":101,"node":"n1","status":"running"}]}`))
		case "/api2/json/nodes/n1/qemu/101/config":
			if r.URL.Query().Get("current") != "1" {
				t.Errorf("current=1 missing: %s", r.URL.RawQuery)
			}
			_, _ = w.Write([]byte(`{"data":{"net0":"virtio=BC:24:11:AA:BB:01,bridge=vmbr_bgp","ipconfig0":"ip=10.66.100.11/32,gw=10.66.100.1"}}`))
		case "/api2/json/nodes/n1/qemu/101/status/current":
			_, _ = w.Write([]byte(`{"data":{"vmid":101,"status":"running","qmpstatus":"running","pid":123,"uptime":99}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	tokenPath := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenPath, []byte("root@pam!pve-routed=secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := NewClient(srv.URL, tokenPath, "")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	res, err := c.ClusterResources(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(res) != 1 || res[0].VMID != 101 {
		t.Fatalf("resources = %+v", res)
	}
	cfg, err := c.VMConfig(ctx, "n1", 101)
	if err != nil {
		t.Fatal(err)
	}
	if cfg["net0"] == nil {
		t.Fatalf("config = %+v", cfg)
	}
	st, err := c.VMStatus(ctx, "n1", 101)
	if err != nil {
		t.Fatal(err)
	}
	if st.PID != 123 || st.Status != "running" {
		t.Fatalf("status = %+v", st)
	}
	if sawAuth != "PVEAPIToken=root@pam!pve-routed=secret" {
		t.Fatalf("Authorization = %q", sawAuth)
	}
}
