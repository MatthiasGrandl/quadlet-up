package plan

import (
	"testing"

	"github.com/MatthiasGrandl/quadlet-up/internal/quadlet"
	"github.com/MatthiasGrandl/quadlet-up/internal/state"
)

func TestCompute_BuildCascade(t *testing.T) {
	build := quadlet.Source{
		Name: "myapp", Kind: quadlet.KindBuild, Hash: "build-new",
		BuildTags: []string{"localhost/myapp:latest"},
	}
	dependentByFilename := quadlet.Source{
		Name: "web", Kind: quadlet.KindContainer, Hash: "web-same",
		ImageRef: "myapp.build",
	}
	dependentByTag := quadlet.Source{
		Name: "api", Kind: quadlet.KindContainer, Hash: "api-same",
		ImageRef: "localhost/myapp:latest",
	}
	unrelated := quadlet.Source{
		Name: "cache", Kind: quadlet.KindContainer, Hash: "cache-same",
		ImageRef: "docker.io/redis:7",
	}

	prev := &state.State{Entries: map[string]state.Entry{
		// build hash differs → restart
		"build:myapp": {Hash: "build-old", Unit: "myapp-build.service"},
		// containers unchanged → would be Skip without cascade
		"container:web":   {Hash: "web-same", Unit: "web.service"},
		"container:api":   {Hash: "api-same", Unit: "api.service"},
		"container:cache": {Hash: "cache-same", Unit: "cache.service"},
	}}

	actions := Compute(
		[]quadlet.Source{build, dependentByFilename, dependentByTag, unrelated},
		prev, Options{Prune: true},
	)

	got := map[string]ActionKind{}
	gotReason := map[string]string{}
	for _, a := range actions {
		got[a.Identity] = a.Kind
		gotReason[a.Identity] = a.Reason
	}

	want := map[string]ActionKind{
		"build:myapp":     ActionRestart,
		"container:web":   ActionRestart,
		"container:api":   ActionRestart,
		"container:cache": ActionSkip,
	}
	for id, k := range want {
		if got[id] != k {
			t.Errorf("%s: got %s, want %s", id, got[id], k)
		}
	}
	if gotReason["container:web"] == "" || gotReason["container:api"] == "" {
		t.Errorf("expected cascade reason on web/api, got %q / %q",
			gotReason["container:web"], gotReason["container:api"])
	}
	if gotReason["container:cache"] != "" {
		t.Errorf("unexpected cascade reason on cache: %q", gotReason["container:cache"])
	}
}

func TestCompute_BuildStopDoesNotCascade(t *testing.T) {
	// Removed build (was in prev, not in current) must not promote dependent
	// containers — see cascadeBuildRestarts comment for rationale.
	web := quadlet.Source{
		Name: "web", Kind: quadlet.KindContainer, Hash: "web-same",
		ImageRef: "myapp.build",
	}

	prev := &state.State{Entries: map[string]state.Entry{
		"build:myapp":   {Hash: "build-old", Unit: "myapp-build.service"},
		"container:web": {Hash: "web-same", Unit: "web.service"},
	}}

	actions := Compute([]quadlet.Source{web}, prev, Options{Prune: true})

	for _, a := range actions {
		if a.Identity == "container:web" && a.Kind != ActionSkip {
			t.Errorf("web should remain skipped on build removal, got %s", a.Kind)
		}
		if a.Identity == "build:myapp" && a.Kind != ActionStop {
			t.Errorf("build should be stopped, got %s", a.Kind)
		}
	}
}

func TestCompute_NewBuildCascadesOnFirstRun(t *testing.T) {
	// Build is new (not in prev). A container that already existed and
	// references it should still cascade-restart so it picks up the freshly
	// built image.
	build := quadlet.Source{
		Name: "myapp", Kind: quadlet.KindBuild, Hash: "h",
		BuildTags: []string{"localhost/myapp:latest"},
	}
	web := quadlet.Source{
		Name: "web", Kind: quadlet.KindContainer, Hash: "web-same",
		ImageRef: "myapp.build",
	}
	prev := &state.State{Entries: map[string]state.Entry{
		"container:web": {Hash: "web-same", Unit: "web.service"},
	}}
	actions := Compute([]quadlet.Source{build, web}, prev, Options{Prune: true})
	for _, a := range actions {
		if a.Identity == "container:web" && a.Kind != ActionRestart {
			t.Errorf("web should restart due to new build, got %s", a.Kind)
		}
	}
}

func TestCompute_DriftPromotesFailedToRestart(t *testing.T) {
	src := quadlet.Source{Name: "web", Kind: quadlet.KindContainer, Hash: "h"}
	prev := &state.State{Entries: map[string]state.Entry{
		"container:web": {Hash: "h", Unit: "web.service"},
	}}
	live := LiveStates{
		"web.service": {Loaded: true, Active: false, Failed: true},
	}
	actions := Compute([]quadlet.Source{src}, prev, Options{Prune: true, Live: live})
	if got := actions[0].Kind; got != ActionRestart {
		t.Errorf("expected ActionRestart for failed drift, got %s", got)
	}
	if actions[0].Reason == "" {
		t.Errorf("expected non-empty drift reason")
	}
}

func TestCompute_DriftPromotesInactiveToStart(t *testing.T) {
	src := quadlet.Source{Name: "web", Kind: quadlet.KindContainer, Hash: "h"}
	prev := &state.State{Entries: map[string]state.Entry{
		"container:web": {Hash: "h", Unit: "web.service"},
	}}
	live := LiveStates{
		"web.service": {Loaded: true, Active: false, Failed: false},
	}
	actions := Compute([]quadlet.Source{src}, prev, Options{Prune: true, Live: live})
	if got := actions[0].Kind; got != ActionStart {
		t.Errorf("expected ActionStart for inactive drift, got %s", got)
	}
}

func TestCompute_DriftPromotesUnloadedToStart(t *testing.T) {
	// Generator failed to produce a unit. Promoting to Start surfaces the
	// failure to the user instead of silently skipping.
	src := quadlet.Source{Name: "web", Kind: quadlet.KindContainer, Hash: "h"}
	prev := &state.State{Entries: map[string]state.Entry{
		"container:web": {Hash: "h", Unit: "web.service"},
	}}
	live := LiveStates{
		"web.service": {Loaded: false, Active: false, Failed: false},
	}
	actions := Compute([]quadlet.Source{src}, prev, Options{Prune: true, Live: live})
	if got := actions[0].Kind; got != ActionStart {
		t.Errorf("expected ActionStart for not-loaded drift, got %s", got)
	}
}

func TestCompute_ActiveUnitStaysSkip(t *testing.T) {
	src := quadlet.Source{Name: "web", Kind: quadlet.KindContainer, Hash: "h"}
	prev := &state.State{Entries: map[string]state.Entry{
		"container:web": {Hash: "h", Unit: "web.service"},
	}}
	live := LiveStates{
		"web.service": {Loaded: true, Active: true, Failed: false},
	}
	actions := Compute([]quadlet.Source{src}, prev, Options{Prune: true, Live: live})
	if got := actions[0].Kind; got != ActionSkip {
		t.Errorf("active unit with unchanged source should remain skipped, got %s", got)
	}
}

func TestCompute_NilLiveDisablesDriftDetection(t *testing.T) {
	src := quadlet.Source{Name: "web", Kind: quadlet.KindContainer, Hash: "h"}
	prev := &state.State{Entries: map[string]state.Entry{
		"container:web": {Hash: "h", Unit: "web.service"},
	}}
	actions := Compute([]quadlet.Source{src}, prev, Options{Prune: true})
	if got := actions[0].Kind; got != ActionSkip {
		t.Errorf("nil live state should mean drift-disabled (skip), got %s", got)
	}
}

func TestCompute_BuildExemptFromInactiveDrift(t *testing.T) {
	// Builds are oneshot — inactive after success. Drift detection must NOT
	// promote them, otherwise every apply re-runs every build.
	src := quadlet.Source{Name: "myapp", Kind: quadlet.KindBuild, Hash: "h"}
	prev := &state.State{Entries: map[string]state.Entry{
		"build:myapp": {Hash: "h", Unit: "myapp-build.service"},
	}}
	live := LiveStates{
		"myapp-build.service": {Loaded: true, Active: false, Failed: false},
	}
	actions := Compute([]quadlet.Source{src}, prev, Options{Prune: true, Live: live})
	if got := actions[0].Kind; got != ActionSkip {
		t.Errorf("inactive build should remain skipped, got %s", got)
	}
}

func TestCompute_BuildExemptFromFailedDrift(t *testing.T) {
	// A `failed` build also stays as Skip — re-running a build that already
	// failed at the same hash will just fail again. User can pass --rebuild
	// to force, or fix the source to bump the hash.
	src := quadlet.Source{Name: "myapp", Kind: quadlet.KindBuild, Hash: "h"}
	prev := &state.State{Entries: map[string]state.Entry{
		"build:myapp": {Hash: "h", Unit: "myapp-build.service"},
	}}
	live := LiveStates{
		"myapp-build.service": {Loaded: true, Active: false, Failed: true},
	}
	actions := Compute([]quadlet.Source{src}, prev, Options{Prune: true, Live: live})
	if got := actions[0].Kind; got != ActionSkip {
		t.Errorf("failed build should remain skipped, got %s", got)
	}
}

func TestCompute_ForceRebuildPromotesBuild(t *testing.T) {
	src := quadlet.Source{Name: "myapp", Kind: quadlet.KindBuild, Hash: "h"}
	prev := &state.State{Entries: map[string]state.Entry{
		"build:myapp": {Hash: "h", Unit: "myapp-build.service"},
	}}
	actions := Compute([]quadlet.Source{src}, prev, Options{Prune: true, ForceRebuild: true})
	if got := actions[0].Kind; got != ActionRestart {
		t.Errorf("--rebuild should promote unchanged build to Restart, got %s", got)
	}
	if actions[0].Reason == "" {
		t.Errorf("expected reason on forced rebuild")
	}
}

func TestCompute_ForceRebuildCascadesToContainers(t *testing.T) {
	// Forcing a rebuild should still cascade to dependent containers, just
	// like a hash-driven rebuild does.
	build := quadlet.Source{
		Name: "myapp", Kind: quadlet.KindBuild, Hash: "h",
		BuildTags: []string{"localhost/myapp:latest"},
	}
	web := quadlet.Source{
		Name: "web", Kind: quadlet.KindContainer, Hash: "web-h",
		ImageRef: "myapp.build",
	}
	prev := &state.State{Entries: map[string]state.Entry{
		"build:myapp":   {Hash: "h", Unit: "myapp-build.service"},
		"container:web": {Hash: "web-h", Unit: "web.service"},
	}}
	live := LiveStates{
		"web.service": {Loaded: true, Active: true, Failed: false},
	}
	actions := Compute([]quadlet.Source{build, web}, prev,
		Options{Prune: true, Live: live, ForceRebuild: true})
	got := map[string]ActionKind{}
	for _, a := range actions {
		got[a.Identity] = a.Kind
	}
	if got["build:myapp"] != ActionRestart {
		t.Errorf("build should be ActionRestart, got %s", got["build:myapp"])
	}
	if got["container:web"] != ActionRestart {
		t.Errorf("container should cascade-restart, got %s", got["container:web"])
	}
}

func TestCompute_ForceRebuildDoesNotPromoteContainers(t *testing.T) {
	// --rebuild only promotes builds; an unchanged-and-active container
	// should stay skipped (modulo cascade from a build, which is a separate
	// rule).
	src := quadlet.Source{Name: "web", Kind: quadlet.KindContainer, Hash: "h"}
	prev := &state.State{Entries: map[string]state.Entry{
		"container:web": {Hash: "h", Unit: "web.service"},
	}}
	live := LiveStates{
		"web.service": {Loaded: true, Active: true, Failed: false},
	}
	actions := Compute([]quadlet.Source{src}, prev,
		Options{Prune: true, Live: live, ForceRebuild: true})
	if got := actions[0].Kind; got != ActionSkip {
		t.Errorf("--rebuild should not affect containers, got %s", got)
	}
}
