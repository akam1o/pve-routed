package events

import (
	"bufio"
	"context"
	"encoding/json"
	"net"
	"path/filepath"
	"testing"
	"time"
)

func TestQMPClient(t *testing.T) {
	dir := t.TempDir()
	sock := filepath.Join(dir, "qmp.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	done := make(chan struct{})
	go func() {
		defer close(done)
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		_, _ = conn.Write([]byte(`{"QMP":{"version":{"qemu":{"major":11,"minor":1,"micro":3}}}}` + "\n"))
		sc := bufio.NewScanner(conn)
		for sc.Scan() {
			var req map[string]any
			if err := json.Unmarshal(sc.Bytes(), &req); err != nil {
				return
			}
			id := req["id"]
			exec, _ := req["execute"].(string)
			switch exec {
			case "qmp_capabilities":
				b, _ := json.Marshal(map[string]any{"return": map[string]any{}, "id": id})
				_, _ = conn.Write(append(b, '\n'))
			case "query-status":
				b, _ := json.Marshal(map[string]any{"return": map[string]any{"status": "running"}, "id": id})
				_, _ = conn.Write(append(b, '\n'))
				_, _ = conn.Write([]byte(`{"event":"RESUME","data":{}}` + "\n"))
			}
		}
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	c, err := DialQMP(ctx, sock)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if err := c.Capabilities(ctx); err != nil {
		t.Fatal(err)
	}
	st, err := c.QueryStatus(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if st != "running" {
		t.Fatalf("status = %q", st)
	}
	select {
	case ev := <-c.Events():
		if ev.Name != "RESUME" {
			t.Fatalf("event = %+v", ev)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for QMP event")
	}
}
