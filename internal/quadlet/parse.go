package quadlet

import (
	"bufio"
	"os"
	"strings"
)

// Unit is a parsed systemd-style unit file: section → key → values.
// A repeated key (e.g. multiple ImageTag= lines) collects all its values.
type Unit map[string]map[string][]string

// Get returns the first value of a key in a section, or "" if absent.
func (u Unit) Get(section, key string) string {
	values := u[section][key]
	if len(values) == 0 {
		return ""
	}
	return values[0]
}

// All returns every value for a key in a section, in source order.
func (u Unit) All(section, key string) []string {
	return u[section][key]
}

// parseUnit reads a unit-file at path with a permissive INI parser. Continuation
// lines and quoted values aren't supported (the keys we care about — paths, image
// names, tags — never use them in practice).
func parseUnit(path string) (Unit, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	out := Unit{}
	var section string
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			section = line[1 : len(line)-1]
			if _, ok := out[section]; !ok {
				out[section] = map[string][]string{}
			}
			continue
		}
		if section == "" {
			continue
		}
		eq := strings.IndexByte(line, '=')
		if eq < 0 {
			continue
		}
		k := strings.TrimSpace(line[:eq])
		v := strings.TrimSpace(line[eq+1:])
		out[section][k] = append(out[section][k], v)
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	return out, nil
}
