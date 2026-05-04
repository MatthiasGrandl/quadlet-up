// Package state persists the last-known hash of every applied quadlet so that
// subsequent runs can diff against it.
package state

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/MatthiasGrandl/quadlet-up/internal/quadlet"
)

// Entry records what we knew about a single quadlet source the last time
// `quadlet-up up` succeeded.
type Entry struct {
	Path string        `json:"path"`
	Name string        `json:"name"`
	Kind quadlet.Kind  `json:"kind"`
	Hash string        `json:"hash"`
	Unit string        `json:"unit"`
}

// State is the on-disk representation persisted between invocations.
type State struct {
	Version int              `json:"version"`
	Entries map[string]Entry `json:"entries"`
}

const currentVersion = 1

// Path returns the state file location for the given mode.
func Path(systemMode bool) (string, error) {
	if systemMode {
		return "/var/lib/quadlet-up/state.json", nil
	}
	if dir := os.Getenv("XDG_STATE_HOME"); dir != "" {
		return filepath.Join(dir, "quadlet-up", "state.json"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolve home dir: %w", err)
	}
	return filepath.Join(home, ".local", "state", "quadlet-up", "state.json"), nil
}

// Load reads state from disk. A missing file returns an empty State, not an error
// — first-run is the common case.
func Load(path string) (*State, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return &State{Version: currentVersion, Entries: map[string]Entry{}}, nil
		}
		return nil, err
	}
	var s State
	if err := json.Unmarshal(data, &s); err != nil {
		return nil, fmt.Errorf("parse state %s: %w", path, err)
	}
	if s.Entries == nil {
		s.Entries = map[string]Entry{}
	}
	return &s, nil
}

// Save atomically writes state to disk, creating the parent directory as needed.
func Save(path string, s *State) error {
	if s.Version == 0 {
		s.Version = currentVersion
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// Compose merges the previous state with a new run's outcome to produce the
// next state to persist.
//
// For each source in `current`:
//   - If the identity is in `failed`, keep prev's entry verbatim. The source
//     wasn't successfully applied — recording its current hash would make it
//     look up-to-date on the next run when it's actually broken.
//   - Otherwise record the source's current hash (success, or no-op skip).
//
// For each prev entry whose source is no longer in `current`:
//   - If the identity is in `successfulStops`, drop it (we just stopped it
//     and the source is gone — we no longer track it).
//   - Otherwise keep the entry. This covers (a) attempted stops that failed
//     so we'll retry next run, and (b) drift where pruning was disabled via
//     --no-prune so we'll still try to clean it up the next time prune runs.
func Compose(prev *State, current []quadlet.Source, failed, successfulStops map[string]bool) *State {
	next := &State{Version: currentVersion, Entries: make(map[string]Entry, len(current))}
	if prev == nil {
		prev = &State{Entries: map[string]Entry{}}
	}

	inCurrent := make(map[string]bool, len(current))
	for _, s := range current {
		id := s.Identity()
		inCurrent[id] = true
		if failed[id] {
			if e, ok := prev.Entries[id]; ok {
				next.Entries[id] = e
			}
			continue
		}
		next.Entries[id] = Entry{
			Path: s.Path,
			Name: s.Name,
			Kind: s.Kind,
			Hash: s.Hash,
			Unit: s.UnitName(),
		}
	}

	for id, e := range prev.Entries {
		if inCurrent[id] || successfulStops[id] {
			continue
		}
		next.Entries[id] = e
	}

	return next
}
