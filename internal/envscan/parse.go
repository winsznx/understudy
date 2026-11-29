package envscan

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
)

func parseOSRelease(b []byte) string {
	sc := bufio.NewScanner(bytes.NewReader(b))
	for sc.Scan() {
		k, v, ok := strings.Cut(strings.TrimSpace(sc.Text()), "=")
		if !ok || k != "PRETTY_NAME" {
			continue
		}
		if u, err := strconv.Unquote(v); err == nil {
			return u
		}
		return strings.Trim(v, `'"`)
	}
	return ""
}

// parseLines returns the non-empty trimmed lines, sorted.
func parseLines(b []byte) []string {
	out := []string{}
	for line := range strings.SplitSeq(string(b), "\n") {
		if line = strings.TrimSpace(line); line != "" {
			out = append(out, line)
		}
	}
	slices.Sort(out)
	return out
}

func parseNpm(b []byte) (map[string]string, error) {
	var doc struct {
		Dependencies map[string]struct {
			Version string `json:"version"`
		} `json:"dependencies"`
	}
	if len(bytes.TrimSpace(b)) == 0 {
		return nil, errors.New("no output")
	}
	if err := json.Unmarshal(b, &doc); err != nil {
		return nil, err
	}
	out := make(map[string]string, len(doc.Dependencies))
	for name, dep := range doc.Dependencies {
		out[name] = dep.Version
	}
	return out, nil
}

// parsePipx prefers the main package name over the venv name, because pipx
// lets a venv be renamed with --suffix and only the package can be installed.
func parsePipx(b []byte) ([]string, error) {
	var doc struct {
		Venvs map[string]struct {
			Metadata struct {
				MainPackage struct {
					Package string `json:"package"`
				} `json:"main_package"`
			} `json:"metadata"`
		} `json:"venvs"`
	}
	if err := json.Unmarshal(b, &doc); err != nil {
		return nil, err
	}
	out := make([]string, 0, len(doc.Venvs))
	for venv, v := range doc.Venvs {
		name := v.Metadata.MainPackage.Package
		if name == "" {
			name = venv
		}
		out = append(out, name)
	}
	slices.Sort(out)
	return slices.Compact(out), nil
}

// parseUvTools reads `uv tool list`: a "name vX.Y.Z" line per tool followed
// by "- executable" lines.
func parseUvTools(b []byte) []string {
	out := []string{}
	for line := range strings.SplitSeq(string(b), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 || strings.HasPrefix(fields[0], "-") || !strings.HasPrefix(fields[1], "v") {
			continue
		}
		out = append(out, fields[0])
	}
	slices.Sort(out)
	return out
}

// parseCargo reads `cargo install --list`: unindented "crate vX.Y.Z:" or
// "crate vX.Y.Z (source):" lines, each followed by indented binary names.
// Entries keep the version and source so Diff can tell crates.io installs
// from path and git ones.
func parseCargo(b []byte) []string {
	out := []string{}
	for line := range strings.SplitSeq(string(b), "\n") {
		if line == "" || line[0] == ' ' || line[0] == '\t' {
			continue
		}
		if entry := strings.TrimSuffix(strings.TrimSpace(line), ":"); entry != "" {
			out = append(out, entry)
		}
	}
	slices.Sort(out)
	return out
}
