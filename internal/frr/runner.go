package frr

import (
	"context"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

// Runner executes FRR CLI operations.
type Runner interface {
	ShowRunningConfig(ctx context.Context) (string, error)
	RunConfig(ctx context.Context, lines []string) error
}

// VtyshRunner applies configuration through vtysh without a shell.
type VtyshRunner struct {
	Path    string
	Timeout time.Duration
}

func (v *VtyshRunner) timeout() time.Duration {
	if v.Timeout > 0 {
		return v.Timeout
	}
	return 3 * time.Second
}

func (v *VtyshRunner) exec(ctx context.Context, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, v.timeout())
	defer cancel()
	path := v.Path
	if path == "" {
		path = "/usr/bin/vtysh"
	}
	cmd := exec.CommandContext(ctx, path, args...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return out, fmt.Errorf("vtysh %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return out, nil
}

// ShowRunningConfig reads the current running configuration.
func (v *VtyshRunner) ShowRunningConfig(ctx context.Context) (string, error) {
	out, err := v.exec(ctx, "-c", "show running-config")
	if err != nil {
		return "", err
	}
	return string(out), nil
}

// RunConfig executes configuration lines in order. Lines are split into
// complete vtysh command blocks so router-bgp and route-map context is never
// broken across invocations.
func (v *VtyshRunner) RunConfig(ctx context.Context, lines []string) error {
	for _, block := range SplitBlocks(lines) {
		args := make([]string, 0, 2+2*len(block))
		args = append(args, "-c", "configure terminal")
		for _, line := range block {
			if err := validateLine(line); err != nil {
				return err
			}
			args = append(args, "-c", line)
		}
		if _, err := v.exec(ctx, args...); err != nil {
			return err
		}
	}
	return nil
}

func validateLine(line string) error {
	if strings.TrimSpace(line) == "" {
		return fmt.Errorf("refusing empty vtysh command")
	}
	if strings.ContainsAny(line, "\r\n\x00") {
		return fmt.Errorf("refusing vtysh command containing control characters: %q", line)
	}
	return nil
}

// SplitBlocks groups flat plan lines into complete command blocks.
func SplitBlocks(lines []string) [][]string {
	var blocks [][]string
	var cur []string
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if len(cur) == 0 {
			if strings.HasPrefix(trimmed, "router bgp ") || strings.HasPrefix(trimmed, "route-map ") {
				cur = append(cur, line)
				continue
			}
			blocks = append(blocks, []string{line})
			continue
		}
		cur = append(cur, line)
		if trimmed == "exit" {
			blocks = append(blocks, cur)
			cur = nil
		}
	}
	if len(cur) > 0 {
		blocks = append(blocks, cur)
	}
	return blocks
}
