// Package plan computes the set of systemctl actions required to bring the
// running system in line with the discovered quadlet sources.
package plan

import (
	"sort"
	"strings"

	"github.com/MatthiasGrandl/quadlet-up/internal/quadlet"
	"github.com/MatthiasGrandl/quadlet-up/internal/state"
)

// ActionKind enumerates the operations Apply can perform.
type ActionKind int

const (
	ActionStart ActionKind = iota
	ActionRestart
	ActionStop
	ActionSkip // unchanged; surfaced for visibility, not executed
)

func (a ActionKind) String() string {
	switch a {
	case ActionStart:
		return "start"
	case ActionRestart:
		return "restart"
	case ActionStop:
		return "stop"
	case ActionSkip:
		return "up-to-date"
	}
	return "?"
}

// Action represents one unit's intended state transition.
type Action struct {
	Identity string
	Unit     string
	Kind     ActionKind

	// Reason is set on cascade- or drift-promoted actions so the UI can label
	// them ("build dep", "drifted: failed", etc.) instead of presenting an
	// unexplained restart/start.
	Reason string
}

// LiveState records the runtime state of a single unit. Empty values mean
// "we don't know" — callers may pass a nil/empty LiveStates map to disable
// drift detection (e.g. when systemctl show failed at the call site).
type LiveState struct {
	Loaded bool // LoadState == "loaded"
	Active bool // ActiveState in {active, activating, reloading}
	Failed bool // ActiveState == "failed"
}

// LiveStates indexes LiveState by unit name (e.g. "foo.service").
type LiveStates map[string]LiveState

// Options controls Compute's diffing behaviour.
type Options struct {
	// Prune controls whether sources missing from disk produce Stop actions
	// for their previously-tracked units.
	Prune bool

	// Live, when non-nil, enables drift detection: long-running units whose
	// hash matches but whose runtime state has drifted (failed, inactive,
	// not-loaded) are promoted to restart/start.
	Live LiveStates

	// ForceRebuild forces every `.build` whose source is otherwise
	// up-to-date to Restart anyway, mirroring `docker compose up --build`.
	// Cascade still applies — dependent containers will follow.
	ForceRebuild bool
}

// Compute diffs the desired state (from sources) against the previous state
// and returns an ordered action list. Order: stops first (drains removed
// dependencies), then restarts, then starts, then skips. Within each bucket
// entries are sorted by identity for stable display.
//
// If opts.Prune is false, removed sources do not produce stop actions; the
// caller will see those entries simply disappear from the next saved state.
//
// Build dependencies cascade: when a `.build` is new or changed (or forced
// via opts.ForceRebuild), every `.container` whose Image= references that
// build's identity (foo.build) or any of its declared ImageTag= values is
// promoted from `up-to-date` to `restart`. This mirrors compose's "rebuild
// propagates to consumers" UX.
//
// Drift detection: when a long-running source is unchanged but the running
// unit has drifted (failed, inactive, or unloaded — e.g. someone deployed
// quadlets outside of quadlet-up and the unit died), we promote the skip to
// a restart (failed) or start (inactive/not-loaded). Oneshot kinds (build,
// image, volume, network) are exempt — they go inactive after success by
// design.
func Compute(sources []quadlet.Source, prev *state.State, opts Options) []Action {
	current := make(map[string]quadlet.Source, len(sources))
	for _, s := range sources {
		current[s.Identity()] = s
	}

	actions := make(map[string]Action, len(current))
	for id, src := range current {
		entry, existed := prev.Entries[id]
		unit := src.UnitName()
		switch {
		case !existed:
			actions[id] = Action{Identity: id, Unit: unit, Kind: ActionStart}
		case entry.Hash != src.Hash:
			actions[id] = Action{Identity: id, Unit: unit, Kind: ActionRestart}
		case opts.ForceRebuild && src.Kind == quadlet.KindBuild:
			actions[id] = Action{Identity: id, Unit: unit, Kind: ActionRestart, Reason: "forced (--rebuild)"}
		case src.Kind.LongRunning():
			actions[id] = driftAdjusted(id, unit, opts.Live)
		default:
			actions[id] = Action{Identity: id, Unit: unit, Kind: ActionSkip}
		}
	}

	if opts.Prune {
		for id, entry := range prev.Entries {
			if _, stillThere := current[id]; stillThere {
				continue
			}
			actions[id] = Action{Identity: id, Unit: entry.Unit, Kind: ActionStop}
		}
	}

	cascadeBuildRestarts(actions, current)

	var stops, restarts, starts, skips []Action
	for _, a := range actions {
		switch a.Kind {
		case ActionStop:
			stops = append(stops, a)
		case ActionRestart:
			restarts = append(restarts, a)
		case ActionStart:
			starts = append(starts, a)
		case ActionSkip:
			skips = append(skips, a)
		}
	}
	sortByIdentity(stops)
	sortByIdentity(restarts)
	sortByIdentity(starts)
	sortByIdentity(skips)

	out := make([]Action, 0, len(stops)+len(restarts)+len(starts)+len(skips))
	out = append(out, stops...)
	out = append(out, restarts...)
	out = append(out, starts...)
	out = append(out, skips...)
	return out
}

// driftAdjusted decides what to do for a source whose hash hasn't changed:
// either Skip (it's running fine) or promote to Start/Restart if the unit
// has drifted from a clean active state since we last applied.
//
// A nil `live` map means "live-state detection is disabled" — return Skip
// and trust the source hash. A non-nil map with the unit missing means
// "we asked systemd about this unit and it had no entry", which we treat
// as not-loaded (and try to start, so the failure surfaces visibly).
func driftAdjusted(id, unit string, live LiveStates) Action {
	a := Action{Identity: id, Unit: unit, Kind: ActionSkip}
	if live == nil {
		return a
	}
	ls := live[unit] // zero value if absent → caught by !ls.Loaded
	switch {
	case ls.Failed:
		a.Kind = ActionRestart
		a.Reason = "drifted: failed"
	case !ls.Loaded:
		// Quadlet generator likely couldn't produce a unit, or systemd
		// reported nothing for it. Try to start it anyway so the failure
		// surfaces in the apply output rather than being silently glossed
		// over.
		a.Kind = ActionStart
		a.Reason = "drifted: unit not loaded"
	case !ls.Active:
		a.Kind = ActionStart
		a.Reason = "drifted: inactive"
	}
	return a
}

// cascadeBuildRestarts promotes container actions from Skip → Restart when a
// build they depend on is being (re)built. We don't cascade on Stop: removing
// a build's source file shouldn't yank dependent containers — they'll fail
// next time they try to pull the image, and the user can fix manually. That's
// less surprising than auto-stopping unrelated containers.
func cascadeBuildRestarts(actions map[string]Action, current map[string]quadlet.Source) {
	dependents := buildDependents(current)
	for id, a := range actions {
		if !strings.HasPrefix(id, "build:") {
			continue
		}
		if a.Kind != ActionStart && a.Kind != ActionRestart {
			continue
		}
		for _, depID := range dependents[id] {
			da, ok := actions[depID]
			if !ok || da.Kind != ActionSkip {
				continue
			}
			da.Kind = ActionRestart
			da.Reason = "build dep " + strings.TrimPrefix(id, "build:")
			actions[depID] = da
		}
	}
}

// buildDependents indexes which containers depend on which build, by matching
// each `.container`'s Image= against either the `foo.build` filename form or
// any of the build's declared ImageTag= values. We also try the common
// `localhost/<tag>` prefix that podman applies to locally-built images.
func buildDependents(current map[string]quadlet.Source) map[string][]string {
	// imageRef → build identity
	tagToBuild := map[string]string{}
	for id, src := range current {
		if src.Kind != quadlet.KindBuild {
			continue
		}
		// foo.build → matches Image=foo.build
		tagToBuild[src.Name+".build"] = id
		for _, tag := range src.BuildTags {
			tagToBuild[tag] = id
			if !strings.Contains(tag, "/") {
				tagToBuild["localhost/"+tag] = id
			}
		}
	}

	out := map[string][]string{}
	for id, src := range current {
		if src.Kind != quadlet.KindContainer || src.ImageRef == "" {
			continue
		}
		if buildID, ok := tagToBuild[src.ImageRef]; ok {
			out[buildID] = append(out[buildID], id)
		}
	}
	return out
}

func sortByIdentity(a []Action) {
	sort.Slice(a, func(i, j int) bool { return a[i].Identity < a[j].Identity })
}
