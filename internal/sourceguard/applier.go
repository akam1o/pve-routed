package sourceguard

import (
	"context"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

// Applier applies an nftables script to the host.
type Applier interface {
	Apply(ctx context.Context, script string) error
}

// NftApplier runs `nft -f -` without a shell.
type NftApplier struct {
	Path    string
	Timeout time.Duration
}

func (a *NftApplier) Apply(ctx context.Context, script string) error {
	if strings.TrimSpace(script) == "" {
		return nil
	}
	timeout := a.Timeout
	if timeout <= 0 {
		timeout = 3 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	path := a.Path
	if path == "" {
		path = "/usr/sbin/nft"
	}
	cmd := exec.CommandContext(ctx, path, "-f", "-")
	cmd.Stdin = strings.NewReader(script)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("nft -f -: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}
