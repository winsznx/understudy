package envscan

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/winsznx/understudy/internal/proto"
)

type result struct {
	out string
	err error
}

// fakeRunner answers by the command line joined with spaces. A command it
// doesn't know fails the way a missing binary would.
type fakeRunner struct {
	mu      sync.Mutex
	answers map[string]result
	hang    map[string]bool
	calls   []string
}

func (f *fakeRunner) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	line := strings.Join(append([]string{name}, args...), " ")
	f.mu.Lock()
	f.calls = append(f.calls, line)
	r, ok := f.answers[line]
	hang := f.hang[line]
	f.mu.Unlock()
	if hang {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	if !ok {
		return nil, errors.New(name + ": executable file not found in $PATH")
	}
	return []byte(r.out), r.err
}

const (
	osRelease = `PRETTY_NAME="Ubuntu 26.04 LTS"
NAME="Ubuntu"
VERSION_ID="26.04"
`
	aptOut  = "ripgrep\njq\nbuild-essential\n"
	npmOut  = `{"version":"0.0.0","name":"lib","dependencies":{"pnpm":{"version":"9.12.0","overridden":false},"@anthropic-ai/claude-code":{"version":"2.1.0"}}}`
	pipxOut = `{"pipx_spec_version":"0.1","venvs":{"httpie":{"metadata":{"main_package":{"package":"httpie","package_version":"3.2.4"}}},"black-dev":{"metadata":{"main_package":{"package":"black","package_version":"24.1.0"}}}}}`
	uvOut   = `ruff v0.6.9
- ruff
black v24.1.0
- black
- blackd
`
	cargoOut = `cargo-watch v8.5.2:
    cargo-watch
ripgrep v14.1.0:
    rg
mytool v0.1.0 (/home/sprite/src/mytool):
    mytool
`
)

func baseAnswers() map[string]result {
	return map[string]result{
		"cat /etc/os-release":        {out: osRelease},
		"uname -m":                   {out: "x86_64\n"},
		"apt-mark showmanual":        {out: aptOut},
		"npm ls -g --depth=0 --json": {out: npmOut},
		"pipx list --json":           {out: pipxOut},
		"uv tool list":               {out: uvOut},
		"cargo install --list":       {out: cargoOut},
		"crontab -l":                 {out: "*/5 * * * * /home/sprite/bin/sync\n"},
		"sudo -n true":               {},
	}
}

func mkdirs(t *testing.T, paths ...string) {
	t.Helper()
	for _, p := range paths {
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatal(err)
		}
	}
}

func touch(t *testing.T, paths ...string) {
	t.Helper()
	for _, p := range paths {
		mkdirs(t, filepath.Dir(p))
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestScan(t *testing.T) {
	home := t.TempDir()
	app := filepath.Join(home, "app")
	worktree := filepath.Join(home, "wt")
	mkdirs(t,
		filepath.Join(app, ".git"),
		filepath.Join(home, "node_modules", "dep", ".git"),
		filepath.Join(home, "a", "b", "c", "d", "e", "f", "too-deep", ".git"),
	)
	touch(t, filepath.Join(worktree, ".git"))

	ans := baseAnswers()
	ans["git -C "+app+" symbolic-ref --short -q HEAD"] = result{out: "main\n"}
	ans["git -C "+app+" rev-parse -q --verify HEAD"] = result{out: "abc123\n"}
	ans["git -C "+app+" rev-list --count @{upstream}..HEAD"] = result{out: "3\n"}
	ans["git --no-optional-locks -C "+app+" status --porcelain"] = result{out: " M main.go\n?? notes.txt\n"}
	ans["git --no-optional-locks -C "+worktree+" status --porcelain"] = result{out: ""}

	at := time.Date(2026, 11, 28, 13, 50, 0, 0, time.UTC)
	s := &Scanner{Runner: &fakeRunner{answers: ans}, Home: home, Now: func() time.Time { return at }}
	port := 3000
	m, err := s.Scan(context.Background(), Input{
		Version: 7,
		URLAuth: "sprite",
		Services: []proto.ServiceSpec{
			{Name: "web", Cmd: "npm", Args: []string{"start"}, HTTPPort: &port},
			{Name: proto.HelperServiceName, Cmd: "/home/sprite/.understudy/understudy-helper", Args: []string{"run"}},
		},
	})
	if err != nil {
		t.Fatalf("Scan: %v", err)
	}

	if m.Version != 7 || !m.CapturedAt.Equal(at) || m.URLAuth != "sprite" {
		t.Errorf("header fields: %+v", m)
	}
	if m.OSRelease != "Ubuntu 26.04 LTS" || m.Arch != "x86_64" {
		t.Errorf("os/arch = %q %q", m.OSRelease, m.Arch)
	}
	if want := []string{"build-essential", "jq", "ripgrep"}; !reflect.DeepEqual(m.AptManual, want) {
		t.Errorf("apt = %v", m.AptManual)
	}
	if want := map[string]string{"pnpm": "9.12.0", "@anthropic-ai/claude-code": "2.1.0"}; !reflect.DeepEqual(m.NpmGlobal, want) {
		t.Errorf("npm = %v", m.NpmGlobal)
	}
	if want := []string{"black", "httpie"}; !reflect.DeepEqual(m.Pipx, want) {
		t.Errorf("pipx = %v", m.Pipx)
	}
	if want := []string{"black", "ruff"}; !reflect.DeepEqual(m.UvTools, want) {
		t.Errorf("uv = %v", m.UvTools)
	}
	if want := []string{"cargo-watch v8.5.2", "mytool v0.1.0 (/home/sprite/src/mytool)", "ripgrep v14.1.0"}; !reflect.DeepEqual(m.CargoInstalled, want) {
		t.Errorf("cargo = %v", m.CargoInstalled)
	}
	if m.Crontab != "*/5 * * * * /home/sprite/bin/sync\n" || !m.Sudo {
		t.Errorf("crontab %q sudo %v", m.Crontab, m.Sudo)
	}
	if len(m.Services) != 1 || m.Services[0].Name != "web" {
		t.Errorf("services = %+v", m.Services)
	}

	if len(m.Repos) != 2 {
		t.Fatalf("repos = %+v, want app and wt only", m.Repos)
	}
	r := m.Repos[0]
	if r.Path != app || r.Branch != "main" || r.Head != "abc123" || r.Ahead != 3 || r.Dirty != 2 {
		t.Errorf("app repo = %+v", r)
	}
	if !regexp.MustCompile(`^[0-9a-f]{64}$`).MatchString(r.Status) {
		t.Errorf("status hash %q", r.Status)
	}
	if w := m.Repos[1]; w.Path != worktree || w.Branch != "" || w.Head != "" || w.Ahead != 0 || w.Dirty != 0 {
		t.Errorf("worktree repo = %+v", w)
	}
}

func TestScanFailuresStayInTheirField(t *testing.T) {
	ans := baseAnswers()
	delete(ans, "pipx list --json")
	ans["npm ls -g --depth=0 --json"] = result{err: errors.New("npm: exit status 1")}
	ans["crontab -l"] = result{err: errors.New("crontab: exit status 1: no crontab for sprite")}
	ans["sudo -n true"] = result{err: errors.New("sudo: a password is required")}
	runner := &fakeRunner{answers: ans, hang: map[string]bool{"uv tool list": true}}

	s := &Scanner{Runner: runner, Home: t.TempDir(), Timeout: 50 * time.Millisecond}
	m, err := s.Scan(context.Background(), Input{})
	if err == nil {
		t.Fatal("want the failures reported")
	}
	for _, label := range []string{"npm", "pipx", "uv"} {
		if !strings.Contains(err.Error(), label+":") {
			t.Errorf("error %q doesn't name %s", err, label)
		}
	}
	if strings.Contains(err.Error(), "crontab") || strings.Contains(err.Error(), "sudo") {
		t.Errorf("an absent crontab or sudo isn't a failure: %v", err)
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("timeout not surfaced: %v", err)
	}
	if len(m.NpmGlobal) != 0 || len(m.Pipx) != 0 || len(m.UvTools) != 0 || m.Crontab != "" || m.Sudo {
		t.Errorf("failed fields not empty: %+v", m)
	}
	if m.Pipx == nil || m.UvTools == nil || m.NpmGlobal == nil {
		t.Error("empty lists should encode as [] and {}, not null")
	}
	if m.Arch != "x86_64" || len(m.AptManual) != 3 || len(m.CargoInstalled) != 3 {
		t.Errorf("working fields lost: %+v", m)
	}
}

func TestNpmWarningsStillParse(t *testing.T) {
	ans := baseAnswers()
	ans["npm ls -g --depth=0 --json"] = result{out: npmOut, err: errors.New("npm: exit status 1: npm ERR! extraneous")}
	m, err := (&Scanner{Runner: &fakeRunner{answers: ans}}).Scan(context.Background(), Input{})
	if err != nil {
		t.Fatalf("Scan: %v", err)
	}
	if m.NpmGlobal["pnpm"] != "9.12.0" {
		t.Fatalf("npm = %v", m.NpmGlobal)
	}
}

func TestRepoStateWithRealGit(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	home := t.TempDir()
	repo := filepath.Join(home, "proj")
	mkdirs(t, repo)
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", repo, "-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false"}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	git("init", "-q", "-b", "trunk")
	touch(t, filepath.Join(repo, "a.txt"))
	git("add", "a.txt")
	git("commit", "-q", "-m", "first")
	if err := os.WriteFile(filepath.Join(repo, "a.txt"), []byte("changed"), 0o644); err != nil {
		t.Fatal(err)
	}
	touch(t, filepath.Join(repo, "b.txt"))

	s := &Scanner{Runner: ExecRunner{}, Home: home}
	st, err := s.repoState(context.Background(), repo)
	if err != nil {
		t.Fatalf("repoState: %v", err)
	}
	if st.Branch != "trunk" || len(st.Head) != 40 || st.Ahead != 0 || st.Dirty != 2 || len(st.Status) != 64 {
		t.Fatalf("state = %+v", st)
	}
}

func TestExecRunnerCarriesStderr(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh")
	}
	_, err := ExecRunner{}.Run(context.Background(), "sh", "-c", "echo 'no crontab for sprite' >&2; exit 1")
	if err == nil || !strings.Contains(err.Error(), "no crontab for sprite") {
		t.Fatalf("err = %v", err)
	}
}

func TestParsers(t *testing.T) {
	if got := parseOSRelease([]byte("NAME=Debian\nPRETTY_NAME='Debian 13'\n")); got != "Debian 13" {
		t.Errorf("single-quoted PRETTY_NAME = %q", got)
	}
	if got := parseOSRelease([]byte("NAME=x\n")); got != "" {
		t.Errorf("missing PRETTY_NAME = %q", got)
	}
	if got := parseUvTools([]byte("No tools installed\n")); len(got) != 0 {
		t.Errorf("uv empty = %v", got)
	}
	if _, err := parsePipx([]byte("not json")); err == nil {
		t.Error("pipx garbage accepted")
	}
	if _, err := parseNpm(nil); err == nil {
		t.Error("npm empty output accepted")
	}
}

func TestDiff(t *testing.T) {
	want := proto.EnvManifest{
		AptManual:      []string{"ripgrep", "jq", "libc6:i386", "evil;rm", "--force-yes"},
		NpmGlobal:      map[string]string{"pnpm": "9.12.0", "@scope/tool": "1.0.0", "same": "1.0.0", "bad name": "1", "x": "$(id)"},
		Pipx:           []string{"httpie", "-e.", "black"},
		UvTools:        []string{"ruff", "../escape"},
		CargoInstalled: []string{"cargo-watch v8.5.2", "ripgrep v14.1.0", "mytool v0.1.0 (/home/sprite/src/mytool)"},
	}
	have := proto.EnvManifest{
		AptManual:      []string{"jq"},
		NpmGlobal:      map[string]string{"pnpm": "8.0.0", "same": "1.0.0"},
		Pipx:           []string{"black"},
		CargoInstalled: []string{"ripgrep v13.0.0"},
	}
	plan := Diff(want, have)

	wantInstalls := []Install{
		{Apt, []string{"libc6:i386", "ripgrep"}, [][]string{{"sudo", "apt-get", "install", "-y", "libc6:i386", "ripgrep"}}},
		{Npm, []string{"@scope/tool@1.0.0", "pnpm@9.12.0"}, [][]string{{"npm", "install", "-g", "@scope/tool@1.0.0"}, {"npm", "install", "-g", "pnpm@9.12.0"}}},
		{Pipx, []string{"httpie"}, [][]string{{"pipx", "install", "httpie"}}},
		{Uv, []string{"ruff"}, [][]string{{"uv", "tool", "install", "ruff"}}},
		{Cargo, []string{"cargo-watch"}, [][]string{{"cargo", "install", "cargo-watch"}}},
	}
	if !reflect.DeepEqual(plan.Installs, wantInstalls) {
		t.Fatalf("installs:\n got %+v\nwant %+v", plan.Installs, wantInstalls)
	}

	rejected := map[string]Manager{}
	for _, r := range plan.Rejected {
		rejected[r.Name] = r.Manager
	}
	wantRejected := map[string]Manager{
		"--force-yes": Apt, "evil;rm": Apt,
		"bad name@1": Npm, "x@$(id)": Npm,
		"-e.":       Pipx,
		"../escape": Uv,
		"mytool v0.1.0 (/home/sprite/src/mytool)": Cargo,
	}
	if !reflect.DeepEqual(rejected, wantRejected) {
		t.Fatalf("rejected = %v, want %v", rejected, wantRejected)
	}

	if p := Diff(want, want); len(p.Installs) != 0 {
		t.Fatalf("identical manifests need installs: %+v", p.Installs)
	}
}

func TestPackagesHash(t *testing.T) {
	a := proto.EnvManifest{
		AptManual: []string{"jq", "ripgrep"},
		NpmGlobal: map[string]string{"pnpm": "9", "tsx": "4"},
		Pipx:      []string{"httpie"},
	}
	b := a
	b.AptManual = []string{"ripgrep", "jq"}
	b.Crontab = "* * * * * x"
	b.Services = []proto.ServiceSpec{{Name: "web"}}
	b.Repos = []proto.RepoState{{Path: "/x"}}
	if PackagesHash(a) != PackagesHash(b) {
		t.Fatal("hash depends on order or on non-package fields")
	}

	c := a
	c.NpmGlobal = map[string]string{"pnpm": "10", "tsx": "4"}
	if PackagesHash(a) == PackagesHash(c) {
		t.Fatal("npm version change not detected")
	}
	d := a
	d.Pipx = nil
	d.UvTools = []string{"httpie"}
	if PackagesHash(a) == PackagesHash(d) {
		t.Fatal("moving a package between managers not detected")
	}
}

func TestRebuildPlan(t *testing.T) {
	root := t.TempDir()
	touch(t,
		filepath.Join(root, "web", "package-lock.json"),
		filepath.Join(root, "web", "yarn.lock"),
		filepath.Join(root, "web", "node_modules", "dep", "package-lock.json"),
		filepath.Join(root, "mono", "pkgs", "ui", "pnpm-lock.yaml"),
		filepath.Join(root, "berry", "yarn.lock"),
		filepath.Join(root, "api", "uv.lock"),
		filepath.Join(root, "api", "requirements.txt"),
		filepath.Join(root, "flask", "requirements.txt"),
		filepath.Join(root, "flask", ".venv", "pyvenv.cfg"),
		filepath.Join(root, "restored", "requirements.txt"),
		filepath.Join(root, "plain", "requirements.txt"),
		filepath.Join(root, "proj", ".git", "package-lock.json"),
	)
	skipped := filepath.Join(root, "restored", ".venv")
	plan := RebuildPlan(root, RebuildOptions{WasSkipped: func(p string) bool { return p == skipped }})

	venv := [][]string{{"python3", "-m", "venv", ".venv"}, {".venv/bin/pip", "install", "-r", "requirements.txt"}}
	want := []Rebuild{
		{filepath.Join(root, "api"), "uv.lock", [][]string{{"uv", "sync"}}},
		{filepath.Join(root, "berry"), "yarn.lock", [][]string{{"yarn", "install", "--immutable"}}},
		{filepath.Join(root, "flask"), "requirements.txt", venv},
		{filepath.Join(root, "mono", "pkgs", "ui"), "pnpm-lock.yaml", [][]string{{"pnpm", "install", "--frozen-lockfile"}}},
		{filepath.Join(root, "restored"), "requirements.txt", venv},
		{filepath.Join(root, "web"), "package-lock.json", [][]string{{"npm", "ci"}}},
	}
	if !reflect.DeepEqual(plan, want) {
		t.Fatalf("plan:\n got %+v\nwant %+v", plan, want)
	}
}
