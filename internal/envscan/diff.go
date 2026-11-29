package envscan

import (
	"crypto/sha256"
	"encoding/hex"
	"regexp"
	"slices"
	"strings"

	"github.com/winsznx/understudy/internal/proto"
)

// Manager names a package manager.
type Manager string

const (
	Apt   Manager = "apt"
	Npm   Manager = "npm"
	Pipx  Manager = "pipx"
	Uv    Manager = "uv"
	Cargo Manager = "cargo"
)

// Install is what one manager must add on the standby. Each command is an
// argv slice for exec, never a shell string.
type Install struct {
	Manager  Manager
	Packages []string
	Commands [][]string
}

// Rejected is a package that won't be installed. Names come from the watched
// Sprite, which may be compromised, so anything outside a conservative
// pattern is dropped and shown to the owner instead.
type Rejected struct {
	Manager Manager
	Name    string
	Reason  string
}

// InstallPlan is the package step of a step-in (F9 AC3).
type InstallPlan struct {
	Installs []Install
	Rejected []Rejected
}

const reasonBadName = "name has characters Understudy won't pass to a package manager"

// Each pattern starts with an alphanumeric, so no name can be read as an
// option, and none allow a path separator outside an npm scope.
var (
	aptName     = regexp.MustCompile(`^[a-z0-9][a-z0-9+.-]{0,127}(:[a-z0-9][a-z0-9-]{0,31})?$`)
	npmName     = regexp.MustCompile(`^(@[a-z0-9][a-z0-9._~-]{0,213}/)?[a-z0-9][a-z0-9._~-]{0,213}$`)
	npmVersion  = regexp.MustCompile(`^[0-9][0-9A-Za-z.+-]{0,63}$`)
	pythonName  = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9._-]{0,127}[A-Za-z0-9])?$`)
	crateName   = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_-]{0,63}$`)
	crateVerTag = regexp.MustCompile(`^v[0-9][0-9A-Za-z.+-]{0,63}$`)
)

// Diff returns what to install on a machine described by have so it matches
// want. Packages already present are left alone; npm packages at another
// version are installed at want's version.
func Diff(want, have proto.EnvManifest) InstallPlan {
	var plan InstallPlan
	reject := func(m Manager, name, reason string) {
		plan.Rejected = append(plan.Rejected, Rejected{Manager: m, Name: name, Reason: reason})
	}

	haveApt := setOf(have.AptManual)
	var apt []string
	for _, p := range sorted(want.AptManual) {
		switch {
		case haveApt[p]:
		case !aptName.MatchString(p):
			reject(Apt, p, reasonBadName)
		default:
			apt = append(apt, p)
		}
	}
	if len(apt) > 0 {
		plan.Installs = append(plan.Installs, Install{
			Manager:  Apt,
			Packages: apt,
			Commands: [][]string{append([]string{"sudo", "apt-get", "install", "-y"}, apt...)},
		})
	}

	npm := Install{Manager: Npm}
	for _, name := range sortedKeys(want.NpmGlobal) {
		ver := want.NpmGlobal[name]
		if hv, ok := have.NpmGlobal[name]; ok && hv == ver {
			continue
		}
		if !npmName.MatchString(name) || (ver != "" && !npmVersion.MatchString(ver)) {
			reject(Npm, name+"@"+ver, reasonBadName)
			continue
		}
		spec := name
		if ver != "" {
			spec += "@" + ver
		}
		npm.Packages = append(npm.Packages, spec)
		npm.Commands = append(npm.Commands, []string{"npm", "install", "-g", spec})
	}
	if len(npm.Packages) > 0 {
		plan.Installs = append(plan.Installs, npm)
	}

	for _, m := range []struct {
		manager Manager
		want    []string
		have    []string
		cmd     []string
	}{
		{Pipx, want.Pipx, have.Pipx, []string{"pipx", "install"}},
		{Uv, want.UvTools, have.UvTools, []string{"uv", "tool", "install"}},
	} {
		inst := Install{Manager: m.manager}
		haveSet := setOf(m.have)
		for _, name := range sorted(m.want) {
			switch {
			case haveSet[name]:
			case !pythonName.MatchString(name):
				reject(m.manager, name, reasonBadName)
			default:
				inst.Packages = append(inst.Packages, name)
				inst.Commands = append(inst.Commands, append(slices.Clone(m.cmd), name))
			}
		}
		if len(inst.Packages) > 0 {
			plan.Installs = append(plan.Installs, inst)
		}
	}

	haveCrates := map[string]bool{}
	for _, e := range have.CargoInstalled {
		if f := strings.Fields(e); len(f) > 0 {
			haveCrates[f[0]] = true
		}
	}
	cargo := Install{Manager: Cargo}
	for _, entry := range sorted(want.CargoInstalled) {
		f := strings.Fields(entry)
		switch {
		case len(f) == 0 || haveCrates[f[0]]:
		case len(f) != 2 || !crateVerTag.MatchString(f[1]):
			// `cargo install <name>` would fetch whatever crates.io has
			// under that name, not the local or git source.
			reject(Cargo, entry, "installed from a path or git, not crates.io")
		case !crateName.MatchString(f[0]):
			reject(Cargo, entry, reasonBadName)
		default:
			cargo.Packages = append(cargo.Packages, f[0])
			cargo.Commands = append(cargo.Commands, []string{"cargo", "install", f[0]})
		}
	}
	if len(cargo.Packages) > 0 {
		plan.Installs = append(plan.Installs, cargo)
	}
	return plan
}

// PackagesHash is a stable digest of the package lists. When it changes, the
// helper sends a manifest without waiting for the 10 minute timer (9.3).
// Order within a list doesn't matter; services, crontab and repos don't count.
func PackagesHash(m proto.EnvManifest) string {
	h := sha256.New()
	section := func(name string, items []string) {
		h.Write([]byte(name))
		h.Write([]byte{0})
		for _, it := range items {
			h.Write([]byte(it))
			h.Write([]byte{0})
		}
		h.Write([]byte{1})
	}
	npm := make([]string, 0, len(m.NpmGlobal))
	for _, name := range sortedKeys(m.NpmGlobal) {
		npm = append(npm, name+"@"+m.NpmGlobal[name])
	}
	section(string(Apt), sorted(m.AptManual))
	section(string(Npm), npm)
	section(string(Pipx), sorted(m.Pipx))
	section(string(Uv), sorted(m.UvTools))
	section(string(Cargo), sorted(m.CargoInstalled))
	return hex.EncodeToString(h.Sum(nil))
}

func setOf(items []string) map[string]bool {
	s := make(map[string]bool, len(items))
	for _, it := range items {
		s[it] = true
	}
	return s
}

func sorted(items []string) []string {
	out := slices.Clone(items)
	slices.Sort(out)
	return slices.Compact(out)
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}
