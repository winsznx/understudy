package envscan

import (
	"io/fs"
	"path/filepath"
	"slices"
)

// Rebuild is one background job on the new Sprite: run Commands in order,
// each as argv, with Dir as the working directory.
type Rebuild struct {
	Dir      string
	Lockfile string
	Commands [][]string
}

// RebuildOptions tune RebuildPlan. The zero value is usable.
type RebuildOptions struct {
	// Skip keeps the walk out of folders; nil means DefaultSkip.
	Skip SkipFunc
	// WasSkipped reports whether path was a folder left out of the saves.
	// The .venv a requirements.txt project needs is never restored, so the
	// restored tree alone can't show it existed.
	WasSkipped func(path string) bool
	MaxDepth   int
}

// jsLockfiles are in F9 AC6 order; a folder with more than one gets only the
// first, since running two installers into one node_modules fights.
var jsLockfiles = []struct {
	name string
	cmd  []string
}{
	{"package-lock.json", []string{"npm", "ci"}},
	{"pnpm-lock.yaml", []string{"pnpm", "install", "--frozen-lockfile"}},
	{"yarn.lock", []string{"yarn", "install", "--immutable"}},
}

var rebuildMarkers = map[string]bool{
	"package-lock.json": true, "pnpm-lock.yaml": true, "yarn.lock": true,
	"uv.lock": true, "requirements.txt": true, ".venv": true,
}

// RebuildPlan finds lockfiles under root, a restored tree, and returns the
// F9 AC6 rebuild for each project folder, sorted by folder.
func RebuildPlan(root string, opts RebuildOptions) []Rebuild {
	skip := opts.Skip
	if skip == nil {
		skip = DefaultSkip
	}
	depth := opts.MaxDepth
	if depth <= 0 {
		depth = DefaultMaxDepth
	}

	found := map[string]map[string]bool{}
	walkLimited(root, depth, func(p string, d fs.DirEntry) bool {
		if name := d.Name(); rebuildMarkers[name] && p != root {
			dir := filepath.Dir(p)
			if found[dir] == nil {
				found[dir] = map[string]bool{}
			}
			found[dir][name] = true
		}
		if !d.IsDir() || p == root {
			return true
		}
		return d.Name() != ".git" && !skip(p, true)
	})

	dirs := make([]string, 0, len(found))
	for dir := range found {
		dirs = append(dirs, dir)
	}
	slices.Sort(dirs)

	var plan []Rebuild
	for _, dir := range dirs {
		names := found[dir]
		for _, lf := range jsLockfiles {
			if names[lf.name] {
				plan = append(plan, Rebuild{Dir: dir, Lockfile: lf.name, Commands: [][]string{slices.Clone(lf.cmd)}})
				break
			}
		}
		venv := filepath.Join(dir, ".venv")
		switch {
		case names["uv.lock"]:
			plan = append(plan, Rebuild{Dir: dir, Lockfile: "uv.lock", Commands: [][]string{{"uv", "sync"}}})
		case names["requirements.txt"] && (names[".venv"] || (opts.WasSkipped != nil && opts.WasSkipped(venv))):
			plan = append(plan, Rebuild{
				Dir:      dir,
				Lockfile: "requirements.txt",
				Commands: [][]string{
					{"python3", "-m", "venv", ".venv"},
					{".venv/bin/pip", "install", "-r", "requirements.txt"},
				},
			})
		}
	}
	return plan
}
