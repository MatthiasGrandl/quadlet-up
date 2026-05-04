package systemd

import (
	"context"
	"os/exec"
	"strings"
)

// UnitState captures the live runtime state of a systemd unit. We only ask
// for the three fields that meaningfully drive a reconcile decision:
//
//   - LoadState:   loaded / not-found / masked / error
//   - ActiveState: active / inactive / failed / activating / deactivating / reloading
//   - SubState:    free-form "running", "dead", "failed", etc. — kept for
//     diagnostics; we don't branch on it.
type UnitState struct {
	LoadState   string
	ActiveState string
	SubState    string
}

// States batches a single `systemctl show` invocation across all requested
// units. systemctl emits one stanza per unit in the order requested, blank
// line separated, so we parse stanza-by-stanza.
//
// A failing exec yields an empty map and the error — callers should treat
// this as "no live-state info available" and fall back to source-hash-only
// reconciliation.
func (c *Client) States(ctx context.Context, units []string) (map[string]UnitState, error) {
	if len(units) == 0 {
		return nil, nil
	}
	args := append(c.baseArgs(),
		"show",
		"--no-pager",
		"--property=LoadState",
		"--property=ActiveState",
		"--property=SubState",
	)
	args = append(args, units...)

	cmd := exec.CommandContext(ctx, "systemctl", args...)
	out, err := cmd.Output()
	if err != nil {
		return nil, err
	}

	stanzas := strings.Split(strings.TrimRight(string(out), "\n"), "\n\n")
	result := make(map[string]UnitState, len(units))
	for i, stanza := range stanzas {
		if i >= len(units) {
			break
		}
		var st UnitState
		for _, line := range strings.Split(stanza, "\n") {
			k, v, found := strings.Cut(line, "=")
			if !found {
				continue
			}
			switch k {
			case "LoadState":
				st.LoadState = v
			case "ActiveState":
				st.ActiveState = v
			case "SubState":
				st.SubState = v
			}
		}
		result[units[i]] = st
	}
	return result, nil
}
