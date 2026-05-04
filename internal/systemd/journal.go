package systemd

import (
	"bufio"
	"context"
	"io"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

// Tail starts `journalctl -fu <unit>` in the background and returns a channel
// of new log lines. The channel closes when ctx is cancelled or journalctl
// exits. We use --output=cat so we get the raw message text without timestamps
// or the [unit pid]: prefix — that's what we want to surface inline.
//
// We don't surface a separate stderr stream: journalctl's diagnostic noise
// (e.g. "no entries") rarely helps and clutters the UI.
func (c *Client) Tail(ctx context.Context, unit string) (<-chan string, error) {
	args := append(c.baseArgs(), "-fu", unit, "-n", "0", "--output=cat")
	cmd := exec.CommandContext(ctx, "journalctl", args...)

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	cmd.Stderr = io.Discard
	if err := cmd.Start(); err != nil {
		return nil, err
	}

	// Buffer of 16 keeps a slow consumer from stalling journalctl outright.
	// If we genuinely fall behind, the producer blocks until we drain — fine
	// for a status display, since journalctl itself buffers in its pipe and
	// the kernel buffers behind that.
	ch := make(chan string, 16)
	go func() {
		defer close(ch)
		sc := bufio.NewScanner(stdout)
		// Default Scanner buffer (64K) is plenty for log lines, but raise the
		// max in case someone logs a giant blob.
		sc.Buffer(make([]byte, 64*1024), 1<<20)
		for sc.Scan() {
			select {
			case ch <- sc.Text():
			case <-ctx.Done():
				return
			}
		}
	}()
	return ch, nil
}

// Recent fetches the last n journal lines for unit, scoped to entries since
// the given timestamp (zero = no since-bound). Used to give the user the
// context they'd otherwise have to ssh in and run `journalctl -xeu <unit>`
// to see when a unit fails.
func (c *Client) Recent(ctx context.Context, unit string, since time.Time, n int) ([]string, error) {
	args := append(c.baseArgs(),
		"-u", unit,
		"--no-pager",
		"--output=cat",
		"-n", strconv.Itoa(n),
	)
	if !since.IsZero() {
		// Subtract a small grace window — the unit's first log line may
		// timestamp slightly before our wall-clock "step started" mark.
		args = append(args, "--since",
			since.Add(-2*time.Second).Format("2006-01-02 15:04:05"))
	}
	cmd := exec.CommandContext(ctx, "journalctl", args...)
	out, err := cmd.Output()
	if err != nil {
		return nil, err
	}
	trimmed := strings.TrimRight(string(out), "\n")
	if trimmed == "" {
		return nil, nil
	}
	return strings.Split(trimmed, "\n"), nil
}
