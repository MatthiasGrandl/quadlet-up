package state

import (
	"testing"

	"github.com/MatthiasGrandl/quadlet-up/internal/quadlet"
)

func mkSource(name string, kind quadlet.Kind, hash string) quadlet.Source {
	return quadlet.Source{Name: name, Kind: kind, Hash: hash, Path: "/p/" + name}
}

func TestCompose_FailedRestartKeepsPrev(t *testing.T) {
	prev := &State{Entries: map[string]Entry{
		"container:web": {Hash: "v1", Unit: "web.service"},
	}}
	current := []quadlet.Source{mkSource("web", quadlet.KindContainer, "v2")}
	failed := map[string]bool{"container:web": true}

	next := Compose(prev, current, failed, nil)

	if got := next.Entries["container:web"].Hash; got != "v1" {
		t.Errorf("failed restart should keep prev hash, got %q", got)
	}
}

func TestCompose_FailedStartOmits(t *testing.T) {
	prev := &State{Entries: map[string]Entry{}}
	current := []quadlet.Source{mkSource("new", quadlet.KindContainer, "h")}
	failed := map[string]bool{"container:new": true}

	next := Compose(prev, current, failed, nil)

	if _, ok := next.Entries["container:new"]; ok {
		t.Errorf("new+failed should be omitted so it shows as new again next run")
	}
}

func TestCompose_SuccessfulRestartUpdates(t *testing.T) {
	prev := &State{Entries: map[string]Entry{
		"container:web": {Hash: "v1", Unit: "web.service"},
	}}
	current := []quadlet.Source{mkSource("web", quadlet.KindContainer, "v2")}

	next := Compose(prev, current, nil, nil)

	if got := next.Entries["container:web"].Hash; got != "v2" {
		t.Errorf("success should refresh to current hash, got %q", got)
	}
}

func TestCompose_SuccessfulStopDrops(t *testing.T) {
	prev := &State{Entries: map[string]Entry{
		"container:obsolete": {Hash: "h", Unit: "obsolete.service"},
	}}
	successfulStops := map[string]bool{"container:obsolete": true}

	next := Compose(prev, nil, nil, successfulStops)

	if _, ok := next.Entries["container:obsolete"]; ok {
		t.Errorf("successful stop should drop prev entry")
	}
}

func TestCompose_FailedStopKeepsForRetry(t *testing.T) {
	prev := &State{Entries: map[string]Entry{
		"container:obsolete": {Hash: "h", Unit: "obsolete.service"},
	}}
	failed := map[string]bool{"container:obsolete": true}

	next := Compose(prev, nil, failed, nil)

	if _, ok := next.Entries["container:obsolete"]; !ok {
		t.Errorf("failed stop should keep prev so we retry next run")
	}
}

func TestCompose_NoPruneKeepsDrift(t *testing.T) {
	// User ran with --no-prune: source removed but no stop attempted.
	// We keep the entry so a later prune-enabled run can clean it up.
	prev := &State{Entries: map[string]Entry{
		"container:obsolete": {Hash: "h", Unit: "obsolete.service"},
	}}

	next := Compose(prev, nil, nil, nil)

	if _, ok := next.Entries["container:obsolete"]; !ok {
		t.Errorf("--no-prune should keep prev entry as drift")
	}
}

func TestCompose_SkipRefreshes(t *testing.T) {
	// up-to-date source: not in failed/successfulStops; refreshes to its
	// current (=prev) hash, which is a no-op for the file content.
	prev := &State{Entries: map[string]Entry{
		"container:web": {Hash: "h", Unit: "web.service"},
	}}
	current := []quadlet.Source{mkSource("web", quadlet.KindContainer, "h")}

	next := Compose(prev, current, nil, nil)

	if got := next.Entries["container:web"].Hash; got != "h" {
		t.Errorf("up-to-date should keep hash, got %q", got)
	}
}
