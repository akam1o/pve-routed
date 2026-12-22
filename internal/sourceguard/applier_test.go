package sourceguard

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestNftApplier(t *testing.T) {
	dir := t.TempDir()
	outFile := filepath.Join(dir, "script")
	script := filepath.Join(dir, "nft")
	body := "#!/bin/sh\ncat > " + shellQuote(outFile) + "\n"
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	a := &NftApplier{Path: script, Timeout: 2 * time.Second}
	in := "table inet pve_routed\n"
	if err := a.Apply(context.Background(), in); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(outFile)
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != in {
		t.Fatalf("script = %q", b)
	}
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'"
}
