package quadlet

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDiscover_BuildContextHashChangesWithContainerfile(t *testing.T) {
	// Build a fake quadlet tree, hash it, mutate the Containerfile, hash again,
	// expect the .build source's Hash to differ.
	root := t.TempDir()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	mustWrite := func(p, content string) {
		t.Helper()
		must(os.MkdirAll(filepath.Dir(p), 0o755))
		must(os.WriteFile(p, []byte(content), 0o644))
	}

	mustWrite(filepath.Join(root, "myapp.build"),
		"[Build]\nImageTag=localhost/myapp:latest\nSetWorkingDirectory=ctx\n")
	mustWrite(filepath.Join(root, "ctx", "Containerfile"), "FROM alpine:3\n")
	mustWrite(filepath.Join(root, "ctx", "app.sh"), "#!/bin/sh\necho hi\n")
	mustWrite(filepath.Join(root, "ctx", ".containerignore"), "*.log\nnode_modules\n")
	mustWrite(filepath.Join(root, "ctx", "build.log"), "ignore me\n")
	mustWrite(filepath.Join(root, "ctx", "node_modules", "huge", "x.bin"), "ignored")

	srcs1, err := Discover([]string{root})
	must(err)

	var first Source
	for _, s := range srcs1 {
		if s.Kind == KindBuild {
			first = s
			break
		}
	}
	if first.Hash == "" {
		t.Fatalf(".build source not discovered: %+v", srcs1)
	}

	// Mutate ignored file → hash should NOT change
	mustWrite(filepath.Join(root, "ctx", "build.log"), "different content\n")
	mustWrite(filepath.Join(root, "ctx", "node_modules", "huge", "x.bin"), "still ignored, but different")
	srcs2, err := Discover([]string{root})
	must(err)
	if findBuild(srcs2).Hash != first.Hash {
		t.Errorf("ignored-file mutation changed hash; .containerignore not honored")
	}

	// Mutate Containerfile → hash MUST change
	mustWrite(filepath.Join(root, "ctx", "Containerfile"), "FROM alpine:3.20\n")
	srcs3, err := Discover([]string{root})
	must(err)
	if findBuild(srcs3).Hash == first.Hash {
		t.Errorf("Containerfile mutation did not change hash")
	}
}

func TestDiscover_ContainerImageRef(t *testing.T) {
	root := t.TempDir()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.WriteFile(filepath.Join(root, "web.container"),
		[]byte("[Container]\nImage=myapp.build\n"), 0o644))

	srcs, err := Discover([]string{root})
	must(err)
	if len(srcs) != 1 || srcs[0].ImageRef != "myapp.build" {
		t.Errorf("expected ImageRef=myapp.build, got %+v", srcs)
	}
}

func findBuild(srcs []Source) Source {
	for _, s := range srcs {
		if s.Kind == KindBuild {
			return s
		}
	}
	return Source{}
}
