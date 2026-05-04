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
		prev, true,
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

	actions := Compute([]quadlet.Source{web}, prev, true)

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
	actions := Compute([]quadlet.Source{build, web}, prev, true)
	for _, a := range actions {
		if a.Identity == "container:web" && a.Kind != ActionRestart {
			t.Errorf("web should restart due to new build, got %s", a.Kind)
		}
	}
}
