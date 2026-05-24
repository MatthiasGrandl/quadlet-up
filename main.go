package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/MatthiasGrandl/quadlet-up/internal/plan"
	"github.com/MatthiasGrandl/quadlet-up/internal/quadlet"
	"github.com/MatthiasGrandl/quadlet-up/internal/state"
	"github.com/MatthiasGrandl/quadlet-up/internal/systemd"
	"github.com/MatthiasGrandl/quadlet-up/internal/ui"
)

const usage = `quadlet-up — declaratively apply podman quadlets

Usage:
  quadlet-up [global flags] <command> [command flags]

Commands:
  up      Reconcile system state with quadlet sources (default)
  diff    Show what 'up' would do, without changing anything
  down    Stop every unit currently tracked in state and clear it

Global flags:
  --user           Operate on per-user systemd (default)
  --system         Operate on system-wide systemd (requires root)

'up' flags:
  --no-prune       Do not stop units whose source files have been removed
  --dry-run        Equivalent to running 'diff'
  --parallel N     Max concurrent systemctl invocations (default 4)
  --rebuild        Force-restart every .build unit (like compose --build)
  --strict         Exit non-zero when any single unit fails (default off)
`

func main() {
	if len(os.Args) < 2 {
		runUp(os.Args[1:])
		return
	}
	switch os.Args[1] {
	case "up":
		runUp(os.Args[2:])
	case "diff":
		runDiff(os.Args[2:])
	case "down":
		runDown(os.Args[2:])
	case "-h", "--help", "help":
		fmt.Print(usage)
	default:
		// allow `quadlet-up --user up` style by treating unknown first arg as flags-for-up
		runUp(os.Args[1:])
	}
}

type globalFlags struct {
	system bool
}

func parseGlobal(fs *flag.FlagSet) *globalFlags {
	g := &globalFlags{}
	_ = fs.Bool("user", false, "operate on per-user systemd (default)") // accepted for symmetry
	fs.BoolVar(&g.system, "system", false, "operate on system-wide systemd (requires root)")
	return g
}

func (g *globalFlags) systemdMode() systemd.Mode {
	if g.system {
		return systemd.System
	}
	return systemd.User
}

func (g *globalFlags) searchPaths() ([]string, error) {
	if g.system {
		return quadlet.SystemSearchPaths(), nil
	}
	return quadlet.UserSearchPaths()
}

func runUp(args []string) {
	fs := flag.NewFlagSet("up", flag.ExitOnError)
	g := parseGlobal(fs)
	noPrune := fs.Bool("no-prune", false, "do not stop units whose source files were removed")
	dryRun := fs.Bool("dry-run", false, "show planned actions without executing them")
	parallel := fs.Int("parallel", 4, "max concurrent systemctl invocations")
	rebuild := fs.Bool("rebuild", false, "force-restart every .build unit even when unchanged")
	strict := fs.Bool("strict", false, "exit non-zero on any unit failure")
	if err := fs.Parse(args); err != nil {
		exitErr(err)
	}

	ctx, cancel := signalCtx()
	defer cancel()

	actions, sources, prev, err := buildPlan(ctx, g, plan.Options{
		Prune:        !*noPrune,
		ForceRebuild: *rebuild,
	})
	if err != nil {
		exitErr(err)
	}

	if *dryRun {
		printPlan(actions)
		return
	}

	if len(actions) == 0 {
		// no actions, but still run daemon-reload to be safe — it's cheap and
		// catches generator changes (e.g. podman version bumps) even when no
		// quadlet sources changed. Do it without the TUI for quietness.
		client := systemd.New(g.systemdMode())
		if err := client.DaemonReload(ctx); err != nil {
			exitErr(err)
		}
		fmt.Println("nothing to do")
		if err := persistState(g, prev, sources, nil, nil); err != nil {
			exitErr(err)
		}
		return
	}

	client := systemd.New(g.systemdMode())
	res, err := ui.Run(ctx, client, actions, ui.Options{Concurrency: *parallel})
	if err != nil {
		exitErr(err)
	}

	failed := map[string]bool{}
	for _, f := range res.Failures {
		failed[f.Action.Identity] = true
	}

	// Persist state from outcome rather than from current sources blindly.
	// Failed units must NOT have their hash refreshed, otherwise the next run
	// would mistake them for "up-to-date" and never retry.
	if err := persistState(g, prev, sources, actions, failed); err != nil {
		exitErr(err)
	}

	// A single unit failure (e.g. a misconfigured .container whose generator
	// produced no service) shouldn't poison the whole apply — the rest of the
	// units were brought up correctly and the user just needs to fix the one
	// that's broken. Pass --strict to opt back into hard-fail behaviour.
	if *strict && res.HasFailures() {
		os.Exit(1)
	}
}

func runDiff(args []string) {
	fs := flag.NewFlagSet("diff", flag.ExitOnError)
	g := parseGlobal(fs)
	noPrune := fs.Bool("no-prune", false, "do not show stop actions for removed sources")
	if err := fs.Parse(args); err != nil {
		exitErr(err)
	}

	ctx, cancel := signalCtx()
	defer cancel()

	actions, _, _, err := buildPlan(ctx, g, plan.Options{Prune: !*noPrune})
	if err != nil {
		exitErr(err)
	}
	printPlan(actions)
}

func runDown(args []string) {
	fs := flag.NewFlagSet("down", flag.ExitOnError)
	g := parseGlobal(fs)
	if err := fs.Parse(args); err != nil {
		exitErr(err)
	}

	ctx, cancel := signalCtx()
	defer cancel()

	statePath, err := state.Path(g.system)
	if err != nil {
		exitErr(err)
	}
	prev, err := state.Load(statePath)
	if err != nil {
		exitErr(err)
	}

	actions := make([]plan.Action, 0, len(prev.Entries))
	for id, entry := range prev.Entries {
		actions = append(actions, plan.Action{
			Identity: id,
			Unit:     entry.Unit,
			Kind:     plan.ActionStop,
		})
	}
	if len(actions) == 0 {
		fmt.Println("no tracked units")
		return
	}

	client := systemd.New(g.systemdMode())
	_, err = ui.Run(ctx, client, actions, ui.Options{Concurrency: 4})
	if err != nil {
		exitErr(err)
	}

	// Wipe state — even partial: any unit that failed to stop is still tracked
	// nowhere we control, so the user will need to investigate manually.
	empty := &state.State{}
	if err := state.Save(statePath, empty); err != nil {
		exitErr(err)
	}
}

// buildPlan does the discovery + diff + state-load dance shared by up/diff.
func buildPlan(ctx context.Context, g *globalFlags, opts plan.Options) ([]plan.Action, []quadlet.Source, *state.State, error) {
	paths, err := g.searchPaths()
	if err != nil {
		return nil, nil, nil, err
	}
	sources, err := quadlet.Discover(paths)
	if err != nil {
		return nil, nil, nil, err
	}
	statePath, err := state.Path(g.system)
	if err != nil {
		return nil, nil, nil, err
	}
	prev, err := state.Load(statePath)
	if err != nil {
		return nil, nil, nil, err
	}
	if opts.Live == nil {
		opts.Live = fetchLiveStates(ctx, g, sources)
	}
	return plan.Compute(sources, prev, opts), sources, prev, nil
}

// fetchLiveStates queries systemd for each source's unit state. A failure
// here is non-fatal: we warn to stderr and fall back to pure source-hash
// diffing (drift detection disabled). We use a short timeout so a wedged
// systemd doesn't stall the apply.
func fetchLiveStates(ctx context.Context, g *globalFlags, sources []quadlet.Source) plan.LiveStates {
	if len(sources) == 0 {
		return nil
	}
	units := make([]string, 0, len(sources))
	for _, s := range sources {
		units = append(units, s.UnitName())
	}
	queryCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	raw, err := systemd.New(g.systemdMode()).States(queryCtx, units)
	if err != nil {
		fmt.Fprintf(os.Stderr,
			"quadlet-up: warning: drift detection unavailable (systemctl show failed: %v)\n", err)
		return nil
	}
	// Pre-populate every requested unit with an empty (= not-loaded) state
	// so a unit that's somehow missing from `systemctl show`'s output still
	// gets a defined drift outcome rather than silently being skipped.
	out := make(plan.LiveStates, len(units))
	for _, u := range units {
		out[u] = plan.LiveState{}
	}
	for u, st := range raw {
		out[u] = plan.LiveState{
			Loaded: st.LoadState == "loaded",
			Active: st.ActiveState == "active" || st.ActiveState == "activating" || st.ActiveState == "reloading",
			Failed: st.ActiveState == "failed",
		}
	}
	return out
}

func persistState(
	g *globalFlags,
	prev *state.State,
	sources []quadlet.Source,
	actions []plan.Action,
	failed map[string]bool,
) error {
	statePath, err := state.Path(g.system)
	if err != nil {
		return err
	}
	successfulStops := map[string]bool{}
	for _, a := range actions {
		if a.Kind == plan.ActionStop && !failed[a.Identity] {
			successfulStops[a.Identity] = true
		}
	}
	return state.Save(statePath, state.Compose(prev, sources, failed, successfulStops))
}

func printPlan(actions []plan.Action) {
	if len(actions) == 0 {
		fmt.Println("nothing to do")
		return
	}
	for _, a := range actions {
		fmt.Printf("  %-10s %s\n", a.Kind.String(), a.Unit)
	}
}

func signalCtx() (context.Context, context.CancelFunc) {
	return signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
}

func exitErr(err error) {
	if err == nil {
		return
	}
	if errors.Is(err, context.Canceled) {
		os.Exit(130)
	}
	fmt.Fprintln(os.Stderr, "quadlet-up:", err)
	os.Exit(1)
}
