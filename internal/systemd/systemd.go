// Package systemd is a thin wrapper around the systemctl CLI. We shell out
// rather than using sd-bus directly to keep the binary statically buildable
// and avoid dragging in cgo / libsystemd.
package systemd

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"strings"
)

// Mode selects between system-wide and per-user systemd.
type Mode int

const (
	System Mode = iota
	User
)

// Client invokes systemctl in the chosen mode.
type Client struct {
	Mode Mode
}

// New returns a Client for the given mode.
func New(mode Mode) *Client { return &Client{Mode: mode} }

func (c *Client) baseArgs() []string {
	if c.Mode == User {
		return []string{"--user"}
	}
	return nil
}

// run executes systemctl with the given subcommand and args, returning combined output.
func (c *Client) run(ctx context.Context, args ...string) (string, error) {
	full := append(c.baseArgs(), args...)
	cmd := exec.CommandContext(ctx, "systemctl", full...)
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	err := cmd.Run()
	return out.String(), err
}

// DaemonReload re-runs all systemd generators (which is what regenerates units
// from quadlet source files) and reloads unit definitions.
func (c *Client) DaemonReload(ctx context.Context) error {
	out, err := c.run(ctx, "daemon-reload")
	if err != nil {
		return fmt.Errorf("systemctl daemon-reload: %w: %s", err, strings.TrimSpace(out))
	}
	return nil
}

// Start brings a unit up. Already-active units are a no-op.
func (c *Client) Start(ctx context.Context, unit string) error {
	out, err := c.run(ctx, "start", unit)
	if err != nil {
		return fmt.Errorf("systemctl start %s: %w: %s", unit, err, strings.TrimSpace(out))
	}
	return nil
}

// Restart performs a stop+start cycle of the given unit.
func (c *Client) Restart(ctx context.Context, unit string) error {
	out, err := c.run(ctx, "restart", unit)
	if err != nil {
		return fmt.Errorf("systemctl restart %s: %w: %s", unit, err, strings.TrimSpace(out))
	}
	return nil
}

// Stop deactivates a unit. Inactive units are a no-op.
func (c *Client) Stop(ctx context.Context, unit string) error {
	out, err := c.run(ctx, "stop", unit)
	if err != nil {
		return fmt.Errorf("systemctl stop %s: %w: %s", unit, err, strings.TrimSpace(out))
	}
	return nil
}

// IsActive reports whether the unit is currently active. Errors from systemctl
// (including inactive/unknown units) are folded into a false result.
func (c *Client) IsActive(ctx context.Context, unit string) bool {
	out, _ := c.run(ctx, "is-active", unit)
	return strings.TrimSpace(out) == "active"
}
