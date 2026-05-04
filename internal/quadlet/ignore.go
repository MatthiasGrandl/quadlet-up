package quadlet

import (
	"bufio"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// Ignore is a minimal .containerignore / .dockerignore matcher. We don't aim
// for full spec parity (that file format has decades of edge cases). What we
// implement, and why:
//
//   - one pattern per line, leading "#" comments, blank lines skipped
//   - "!pattern" negates a previous match (later patterns win)
//   - filepath.Match against (a) basename, (b) full relative path
//   - any literal path component equal to the pattern (catches "node_modules"
//     anywhere in the tree)
//
// "**" globstars are NOT supported. We accept that as a tradeoff for simplicity:
// users who need globstar will see slightly larger context hashes, but builds
// still happen correctly — only change-detection accuracy is affected.
type Ignore struct {
	patterns []ignorePattern
}

type ignorePattern struct {
	pattern string
	negate  bool
}

// LoadIgnore reads .containerignore (or .dockerignore as fallback) from the
// build context root. A missing file returns a zero-value Ignore.
func LoadIgnore(root string) (*Ignore, error) {
	for _, name := range []string{".containerignore", ".dockerignore"} {
		path := filepath.Join(root, name)
		f, err := os.Open(path)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			return nil, err
		}
		defer f.Close()

		var ig Ignore
		sc := bufio.NewScanner(f)
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			if line == "" || strings.HasPrefix(line, "#") {
				continue
			}
			p := ignorePattern{pattern: line}
			if strings.HasPrefix(line, "!") {
				p.pattern = strings.TrimPrefix(line, "!")
				p.negate = true
			}
			p.pattern = strings.TrimSuffix(p.pattern, "/")
			ig.patterns = append(ig.patterns, p)
		}
		if err := sc.Err(); err != nil {
			return nil, err
		}
		return &ig, nil
	}
	return &Ignore{}, nil
}

// Match returns true if the relative path (forward-slash, no leading slash)
// should be ignored.
func (ig *Ignore) Match(rel string) bool {
	if ig == nil || len(ig.patterns) == 0 {
		return false
	}
	matched := false
	for _, p := range ig.patterns {
		if patternMatches(p.pattern, rel) {
			if p.negate {
				matched = false
			} else {
				matched = true
			}
		}
	}
	return matched
}

func patternMatches(pattern, rel string) bool {
	base := filepath.Base(rel)
	if ok, _ := filepath.Match(pattern, base); ok {
		return true
	}
	if ok, _ := filepath.Match(pattern, rel); ok {
		return true
	}
	for _, seg := range strings.Split(rel, "/") {
		if seg == pattern {
			return true
		}
	}
	return false
}
