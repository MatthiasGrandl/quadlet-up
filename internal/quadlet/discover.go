// Package quadlet handles discovery and metadata of Podman Quadlet source files.
package quadlet

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Source represents a discovered quadlet source file.
//
// Hash captures the content of the source file plus, for `.build` units, the
// content of every file in the resolved build context. That way a Containerfile
// or build-input change shows up as a "changed" source even though the .build
// file itself is untouched — which matches the user's expectation from
// docker compose's --build behavior.
type Source struct {
	Path string
	Name string
	Kind Kind
	Hash string

	// BuildContext is the resolved working directory of a `.build` quadlet
	// (empty for other kinds).
	BuildContext string

	// BuildTags lists the image names produced by a `.build` quadlet via
	// ImageTag= (in source order). Used for cascade-restart matching against
	// `.container` Image= references.
	BuildTags []string

	// ImageRef is the literal Image= value of a `.container` quadlet (empty
	// for other kinds). Used as the lookup key against BuildTags.
	ImageRef string
}

// Kind enumerates the supported quadlet source extensions.
type Kind string

const (
	KindContainer Kind = "container"
	KindVolume    Kind = "volume"
	KindNetwork   Kind = "network"
	KindPod       Kind = "pod"
	KindImage     Kind = "image"
	KindBuild     Kind = "build"
	KindKube      Kind = "kube"
)

// kindByExt maps a file extension (with leading dot) to its Kind.
var kindByExt = map[string]Kind{
	".container": KindContainer,
	".volume":    KindVolume,
	".network":   KindNetwork,
	".pod":       KindPod,
	".image":     KindImage,
	".build":     KindBuild,
	".kube":      KindKube,
}

// SystemSearchPaths returns the search paths used for system-mode quadlets.
func SystemSearchPaths() []string {
	return []string{
		"/etc/containers/systemd",
		"/usr/share/containers/systemd",
	}
}

// UserSearchPaths returns the search paths used for user-mode quadlets.
func UserSearchPaths() ([]string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, fmt.Errorf("resolve home dir: %w", err)
	}
	configHome := os.Getenv("XDG_CONFIG_HOME")
	if configHome == "" {
		configHome = filepath.Join(home, ".config")
	}
	paths := []string{
		filepath.Join(configHome, "containers", "systemd"),
		"/etc/containers/systemd/users",
	}
	if uid := os.Getuid(); uid >= 0 {
		paths = append(paths, fmt.Sprintf("/etc/containers/systemd/users/%d", uid))
	}
	return paths, nil
}

// Discover walks the supplied search paths and returns every quadlet source file
// found, with content hashes attached. Missing paths are silently skipped — that's
// expected, since most systems won't populate every well-known location.
//
// When two search paths contain a file with the same Quadlet identity (name + kind),
// the entry from the first path wins. This mirrors how the upstream Quadlet generator
// resolves precedence (more-specific config dirs come first).
func Discover(searchPaths []string) ([]Source, error) {
	seen := make(map[string]Source)
	order := []string{}

	for _, root := range searchPaths {
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				if errors.Is(err, fs.ErrNotExist) {
					return fs.SkipDir
				}
				return err
			}
			if d.IsDir() {
				return nil
			}
			ext := strings.ToLower(filepath.Ext(d.Name()))
			kind, ok := kindByExt[ext]
			if !ok {
				return nil
			}

			name := strings.TrimSuffix(d.Name(), ext)
			key := identity(name, kind)
			if _, exists := seen[key]; exists {
				return nil // earlier path wins
			}

			src, err := loadSource(path, name, kind)
			if err != nil {
				return fmt.Errorf("load %s: %w", path, err)
			}
			seen[key] = src
			order = append(order, key)
			return nil
		})
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
	}

	out := make([]Source, 0, len(order))
	for _, key := range order {
		out = append(out, seen[key])
	}
	return out, nil
}

// Identity returns a stable key for a Source, used as the primary identifier
// in state files and diff comparisons.
func (s Source) Identity() string {
	return identity(s.Name, s.Kind)
}

func identity(name string, kind Kind) string {
	return string(kind) + ":" + name
}

// loadSource hashes a quadlet source file and (for kinds that need it) the
// supplementary inputs that should invalidate its hash on change.
func loadSource(path, name string, kind Kind) (Source, error) {
	src := Source{Path: path, Name: name, Kind: kind}

	switch kind {
	case KindBuild:
		return loadBuild(src)
	case KindContainer:
		return loadContainer(src)
	default:
		h, err := hashFile(path)
		if err != nil {
			return Source{}, err
		}
		src.Hash = h
		return src, nil
	}
}

func loadBuild(src Source) (Source, error) {
	unit, err := parseUnit(src.Path)
	if err != nil {
		return Source{}, err
	}

	src.BuildTags = unit.All("Build", "ImageTag")
	src.BuildContext = resolveBuildContext(src.Path, unit.Get("Build", "SetWorkingDirectory"))

	h := sha256.New()
	if err := writeFileToHash(h, src.Path); err != nil {
		return Source{}, err
	}
	if src.BuildContext != "" {
		if err := hashBuildContext(h, src.BuildContext); err != nil {
			return Source{}, fmt.Errorf("hash build context %s: %w", src.BuildContext, err)
		}
	}
	src.Hash = hex.EncodeToString(h.Sum(nil))
	return src, nil
}

func loadContainer(src Source) (Source, error) {
	unit, err := parseUnit(src.Path)
	if err != nil {
		return Source{}, err
	}
	src.ImageRef = unit.Get("Container", "Image")

	h, err := hashFile(src.Path)
	if err != nil {
		return Source{}, err
	}
	src.Hash = h
	return src, nil
}

// resolveBuildContext interprets the SetWorkingDirectory= value the way Quadlet
// does for our purposes. Empty / "unit" → directory of the .build file itself.
// Relative paths are joined onto that directory. Absolute paths pass through.
//
// We deliberately don't try to resolve the special "pod" keyword (would require
// cross-unit lookup) — for an MVP we treat it as "use the .build's own dir".
func resolveBuildContext(buildPath, setWD string) string {
	dir := filepath.Dir(buildPath)
	switch {
	case setWD == "" || setWD == "unit" || setWD == "pod":
		return dir
	case filepath.IsAbs(setWD):
		return setWD
	default:
		return filepath.Join(dir, setWD)
	}
}

// hashBuildContext walks root and folds every non-ignored file's relative path
// and content into h, in deterministic (sorted) order so two equivalent trees
// produce the same hash regardless of walk order.
func hashBuildContext(h hash.Hash, root string) error {
	info, err := os.Stat(root)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil // missing context is podman's problem to surface
		}
		return err
	}
	if !info.IsDir() {
		// SetWorkingDirectory pointed at a single file — treat as the only input.
		return writeFileToHash(h, root)
	}

	ig, err := LoadIgnore(root)
	if err != nil {
		return err
	}

	type entry struct {
		rel  string
		full string
	}
	var entries []entry

	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if rel == "." {
			return nil
		}
		if ig.Match(rel) {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			return nil
		}
		entries = append(entries, entry{rel: rel, full: path})
		return nil
	})
	if err != nil {
		return err
	}

	sort.Slice(entries, func(i, j int) bool { return entries[i].rel < entries[j].rel })
	for _, e := range entries {
		// fold relative path so renames/moves are also detected
		_, _ = h.Write([]byte(e.rel))
		_, _ = h.Write([]byte{0})
		if err := writeFileToHash(h, e.full); err != nil {
			return err
		}
	}
	return nil
}

func writeFileToHash(h hash.Hash, path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = io.Copy(h, f)
	return err
}

func hashFile(path string) (string, error) {
	h := sha256.New()
	if err := writeFileToHash(h, path); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
