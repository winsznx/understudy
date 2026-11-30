package saveset

import (
	"context"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/winsznx/understudy/internal/proto"
)

// old is a fixed mtime well outside the racy window, so the walk may trust
// size and mtime for files the test does not touch.
var old = time.Date(2026, 1, 2, 3, 4, 5, 6, time.UTC)

func write(t *testing.T, root, rel, content string) string {
	t.Helper()
	p := filepath.Join(root, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(p, old, old); err != nil {
		t.Fatal(err)
	}
	return p
}

func newSet(t *testing.T, home string, mod func(*Config)) *Set {
	t.Helper()
	cfg := Config{Home: home, Roots: []string{home}}
	if mod != nil {
		mod(&cfg)
	}
	s, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func walk(t *testing.T, s *Set, prev *Index) *WalkResult {
	t.Helper()
	res, err := s.Walk(context.Background(), prev)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func reasons(res *WalkResult) map[string]string {
	m := make(map[string]string, len(res.Skipped))
	for _, s := range res.Skipped {
		m[s.Path] = s.Reason
	}
	return m
}

func TestNeverCopyListCannotBeShortened(t *testing.T) {
	home := t.TempDir()
	list := DefaultNeverCopy(home)
	for i := range list {
		list[i] = "/nowhere"
	}
	if got := DefaultNeverCopy(home); slices.Contains(got, "/nowhere") {
		t.Fatal("changing the returned list changed the defaults")
	}

	for _, rel := range neverCopyHome {
		write(t, home, filepath.Join(rel, "inner"), "x")
	}
	write(t, home, "app/main.go", "package main")
	s := newSet(t, home, func(c *Config) {
		c.NeverCopy = nil
		c.AllowPaths = []string{"~/.ssh", "~/.codex", "~"}
	})
	if got := s.NeverCopy(); len(got) < len(neverCopyHome)+len(neverCopyAbs) {
		t.Fatalf("NeverCopy has %d paths, want at least %d", len(got), len(neverCopyHome)+len(neverCopyAbs))
	}
	for _, want := range DefaultNeverCopy(home) {
		if !slices.Contains(s.NeverCopy(), want) {
			t.Errorf("never-copy list lost %s", want)
		}
	}
	res := walk(t, s, nil)
	r := reasons(res)
	for _, rel := range neverCopyHome {
		p := filepath.Join(home, rel)
		if r[p] != ReasonNeverCopy {
			t.Errorf("%s: reason %q, want %q", rel, r[p], ReasonNeverCopy)
		}
	}
	for _, e := range res.Index.Entries() {
		if underAny(e.Path, DefaultNeverCopy(home)) {
			t.Errorf("never-copy path saved: %s", e.Path)
		}
	}
	if _, ok := res.Index.Get(filepath.Join(home, "app/main.go")); !ok {
		t.Error("ordinary file not saved")
	}
}

func TestNeverCopyIncludesAgentCredentialsAndSprite(t *testing.T) {
	list := DefaultNeverCopy("/home/sprite")
	for _, want := range []string{
		"/home/sprite/.ssh", "/home/sprite/.gnupg", "/home/sprite/.aws", "/home/sprite/.config/gcloud",
		"/home/sprite/.docker/config.json", "/home/sprite/.netrc", "/home/sprite/.git-credentials",
		"/home/sprite/.config/gh/hosts.yml", "/home/sprite/.claude/.credentials.json", "/home/sprite/.codex/auth.json",
		"/home/sprite/.gemini/oauth_creds.json", "/home/sprite/.gemini/google_accounts.json",
		"/home/sprite/.config/cursor/auth.json", "/home/sprite/.cursor/auth.json",
		"/home/sprite/.grok/auth.json", "/home/sprite/.config/grok/auth.json", "/home/sprite/.pi/auth.json",
		"/home/sprite/.antigravity/auth.json", "/home/sprite/.config/antigravity/auth.json",
		"/.sprite",
	} {
		if !slices.Contains(list, want) {
			t.Errorf("never-copy list is missing %s", want)
		}
	}
}

func TestWalkAppliesRules(t *testing.T) {
	home := t.TempDir()
	files := map[string]string{
		"app/.env":                    "A=1",
		"app/.env.local":              "A=1",
		"app/.env.example":            "A=",
		"app/certs/server.pem":        "x",
		"app/tls.key":                 "x",
		"backup/id_rsa.old":           "x",
		"backup/id_ed25519":           "x",
		"app/node_modules/x/index.js": "x",
		"app/__pycache__/m.pyc":       "x",
		"app/.venv/bin/python":        "x",
		"rust/target/debug/app":       "x",
		"target/.git/HEAD":            "ref: refs/heads/main",
		"target/src/main.rs":          "fn main() {}",
		"web/package.json":            `{"scripts":{"build":"vite build"}}`,
		"web/dist/index.js":           "x",
		"lib/package.json":            `{"scripts":{"test":"jest"}}`,
		"lib/dist/index.js":           "x",
		"docs/dist/guide.md":          "x",
		".cache/pip/x":                "x",
		".npm/_cacache/x":             "x",
		".cargo/registry/x":           "x",
		".cargo/bin/tool":             "x",
		".rustup/toolchains/x":        "x",
		".local/share/uv/x":           "x",
		".local/share/other/x":        "x",
		"app/.git/objects/ab/cdef":    "x",
		"app/.git/node_modules/x":     "x",
		"big/data.bin":                "x",
		".understudy/index.json":      "{}",
		"app/main.go":                 "package main",
	}
	for rel, c := range files {
		write(t, home, rel, c)
	}
	s := newSet(t, home, func(c *Config) { c.SkipPaths = []string{"~/big"} })
	res := walk(t, s, nil)
	r := reasons(res)
	at := func(rel string) string { return filepath.Join(home, rel) }

	wantSkip := map[string]string{
		"app/.env":             ReasonNeverCopy,
		"app/.env.local":       ReasonNeverCopy,
		"app/certs/server.pem": ReasonNeverCopy,
		"app/tls.key":          ReasonNeverCopy,
		"backup/id_rsa.old":    ReasonNeverCopy,
		"backup/id_ed25519":    ReasonNeverCopy,
		".understudy":          ReasonNeverCopy,
		"app/node_modules":     ReasonSkipFolder,
		"app/__pycache__":      ReasonSkipFolder,
		"app/.venv":            ReasonSkipFolder,
		"rust/target":          ReasonSkipFolder,
		"web/dist":             ReasonSkipFolder,
		".cache":               ReasonSkipFolder,
		".npm":                 ReasonSkipFolder,
		".cargo/registry":      ReasonSkipFolder,
		".rustup":              ReasonSkipFolder,
		".local/share/uv":      ReasonSkipFolder,
		"big":                  ReasonSkipFolder,
	}
	for rel, want := range wantSkip {
		if got := r[at(rel)]; got != want {
			t.Errorf("%s: reason %q, want %q", rel, got, want)
		}
	}
	for _, rel := range []string{
		"app/.env.example", "app/main.go", "target/src/main.rs", "target/.git/HEAD",
		"lib/dist/index.js", "docs/dist/guide.md", ".cargo/bin/tool", ".local/share/other/x",
		"app/.git/objects/ab/cdef", "app/.git/node_modules/x",
	} {
		if _, ok := res.Index.Get(at(rel)); !ok {
			t.Errorf("%s was not saved", rel)
		}
	}
}

func TestWalkSecretScanner(t *testing.T) {
	home := t.TempDir()
	write(t, home, "app/config.go", `const token = "`+sampleGHP+`"`)
	write(t, home, "app/allowed/fixture.txt", sampleAWS)
	write(t, home, "app/plain.txt", "nothing here")
	big := strings.Repeat("x", ScanLimit) + sampleAWS
	write(t, home, "data/big.txt", big)

	s := newSet(t, home, func(c *Config) { c.AllowPaths = []string{"~/app/allowed"} })
	res := walk(t, s, nil)
	r := reasons(res)
	if got := r[filepath.Join(home, "app/config.go")]; got != "secret pattern: GitHub token" {
		t.Errorf("reason = %q", got)
	}
	for _, sk := range res.Skipped {
		if strings.Contains(sk.Reason, sampleGHP) {
			t.Fatal("skip reason carries the secret")
		}
	}
	for _, rel := range []string{"app/allowed/fixture.txt", "app/plain.txt", "data/big.txt"} {
		if _, ok := res.Index.Get(filepath.Join(home, rel)); !ok {
			t.Errorf("%s was not saved", rel)
		}
	}
}

func TestWalkRedactsTranscripts(t *testing.T) {
	home := t.TempDir()
	line := mustJSON(t, map[string]string{"text": "key " + sampleAnthropic})
	claude := write(t, home, ".claude/projects/-home-sprite-app/0b1c.jsonl", line+"\n")
	codex := write(t, home, ".codex/sessions/2026/11/28/rollout.jsonl", line+"\n")
	notTranscript := write(t, home, "app/notes.jsonl", line+"\n")
	write(t, home, ".claude.json", `{"projects":{},"oauthAccount":{"x":1}}`)

	res := walk(t, newSet(t, home, nil), nil)
	for _, p := range []string{claude, codex} {
		e, ok := res.Index.Get(p)
		if !ok {
			t.Fatalf("%s not saved", p)
		}
		if e.Transform != TransformRedactJSONL || !slices.Equal(e.Redacted, []string{"anthropic_key"}) {
			t.Errorf("%s: transform %q redacted %v", p, e.Transform, e.Redacted)
		}
		if e.Size == e.SrcSize {
			t.Errorf("%s: redacted size equals source size", p)
		}
	}
	if got := reasons(res)[notTranscript]; got != "secret pattern: Anthropic key" {
		t.Errorf("jsonl outside transcript folders: reason %q", got)
	}
	cj, ok := res.Index.Get(filepath.Join(home, ".claude.json"))
	if !ok || cj.Transform != TransformClaudeJSON {
		t.Fatalf("~/.claude.json: %+v %v", cj, ok)
	}
}

func TestWalkSkipsSocketsFIFOsAndDevices(t *testing.T) {
	home := t.TempDir()
	write(t, home, "keep.txt", "x")
	if err := syscall.Mkfifo(filepath.Join(home, "pipe"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Unix socket paths are limited to about 100 bytes, so bind relative to
	// the temporary folder.
	t.Chdir(home)
	ln, err := net.Listen("unix", "sock")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	res := walk(t, newSet(t, home, nil), nil)
	r := reasons(res)
	if got := r[filepath.Join(home, "pipe")]; got != ReasonFIFO {
		t.Errorf("fifo reason %q", got)
	}
	if got := r[filepath.Join(home, "sock")]; got != ReasonSocket {
		t.Errorf("socket reason %q", got)
	}
	if res.Index.Len() != 1 {
		t.Errorf("index has %d entries, want 1", res.Index.Len())
	}

	for mode, want := range map[fs.FileMode]string{
		fs.ModeDevice | fs.ModeCharDevice | 0o666: ReasonDevice,
		fs.ModeDevice | 0o660:                     ReasonDevice,
		fs.ModeSocket | 0o755:                     ReasonSocket,
		fs.ModeNamedPipe | 0o644:                  ReasonFIFO,
		fs.ModeIrregular:                          ReasonDevice,
	} {
		if typ, reason := classify(mode); typ != "" || reason != want {
			t.Errorf("classify(%v) = %q %q, want %q", mode, typ, reason, want)
		}
	}
}

func TestWalkSymlinksAndHardlinks(t *testing.T) {
	home := t.TempDir()
	a := write(t, home, "a.txt", "shared")
	b := filepath.Join(home, "sub", "b.txt")
	if err := os.MkdirAll(filepath.Dir(b), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(a, b); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("a.txt", filepath.Join(home, "rel")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/does/not/exist", filepath.Join(home, "dangling")); err != nil {
		t.Fatal(err)
	}
	res := walk(t, newSet(t, home, nil), nil)

	ea, _ := res.Index.Get(a)
	eb, _ := res.Index.Get(b)
	if ea.Type != proto.TypeFile || eb.Type != proto.TypeHardlink || eb.Link != a {
		t.Fatalf("a=%+v b=%+v", ea.FileEntry, eb.FileEntry)
	}
	for name, target := range map[string]string{"rel": "a.txt", "dangling": "/does/not/exist"} {
		e, _ := res.Index.Get(filepath.Join(home, name))
		if e.Type != proto.TypeSymlink || e.Link != target {
			t.Errorf("%s: %+v", name, e.FileEntry)
		}
	}
	if _, ok := res.Index.Get(filepath.Join(home, "sub")); !ok {
		t.Error("folder entry missing")
	}
}

func TestWalkReusesHashWhenSizeAndMTimeMatch(t *testing.T) {
	home := t.TempDir()
	p := write(t, home, "f.txt", "aaaa")
	s := newSet(t, home, nil)
	first := walk(t, s, nil).Index
	e1, _ := first.Get(p)
	if e1.Racy {
		t.Fatal("file with an old mtime marked racy")
	}

	write(t, home, "f.txt", "bbbb")
	reused, _ := walk(t, s, first).Index.Get(p)
	if reused.SHA256 != e1.SHA256 {
		t.Fatal("walk re-read a file whose size and mtime did not change")
	}
	fresh, _ := walk(t, s, nil).Index.Get(p)
	if fresh.SHA256 == e1.SHA256 {
		t.Fatal("walk without prev did not read the file")
	}
}

func TestWalkRehashesRacyFiles(t *testing.T) {
	home := t.TempDir()
	p := filepath.Join(home, "f.txt")
	if err := os.WriteFile(p, []byte("aaaa"), 0o644); err != nil {
		t.Fatal(err)
	}
	s := newSet(t, home, nil)
	first := walk(t, s, nil).Index
	e1, _ := first.Get(p)
	if !e1.Racy {
		t.Fatal("just-written file not marked racy")
	}
	fi, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("bbbb"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(p, fi.ModTime(), fi.ModTime()); err != nil {
		t.Fatal(err)
	}
	e2, _ := walk(t, s, first).Index.Get(p)
	if e2.SHA256 == e1.SHA256 {
		t.Fatal("racy entry trusted on size and mtime")
	}
}

func TestWalkKeepsPreviousStateOfUnreadableFolders(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads folders regardless of mode")
	}
	home := t.TempDir()
	write(t, home, "locked/a.txt", "a")
	write(t, home, "locked/deep/b.txt", "b")
	s := newSet(t, home, nil)
	first := walk(t, s, nil).Index

	locked := filepath.Join(home, "locked")
	if err := os.Chmod(locked, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(locked, 0o755) })
	res := walk(t, s, first)
	if got := reasons(res)[locked]; got != ReasonUnreadable {
		t.Errorf("reason %q", got)
	}
	if d := Diff(first, res.Index); len(d.Deletions) != 0 {
		t.Fatalf("unreadable folder produced deletions %v", d.Deletions)
	}
	if _, ok := res.Index.Get(filepath.Join(locked, "deep", "b.txt")); !ok {
		t.Fatal("entries below the unreadable folder were dropped")
	}
}

func TestNewRejectsBadConfig(t *testing.T) {
	for name, cfg := range map[string]Config{
		"relative home":  {Home: "home/sprite"},
		"relative root":  {Home: "/h", Roots: []string{"usr/local"}},
		"nested roots":   {Home: "/h", Roots: []string{"/h", "/h/app"}},
		"relative skip":  {Home: "/h", Roots: []string{"/h"}, SkipPaths: []string{"big"}},
		"relative allow": {Home: "/h", Roots: []string{"/h"}, AllowPaths: []string{"x"}},
	} {
		if _, err := New(cfg); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	s, err := New(Config{})
	if err != nil {
		t.Fatal(err)
	}
	if s.Home() != DefaultHome || !slices.Equal(s.Roots(), DefaultRoots(DefaultHome)) {
		t.Fatalf("defaults: home %s roots %v", s.Home(), s.Roots())
	}
}

func TestPreinstalledAgentsAreNotSaved(t *testing.T) {
	home := t.TempDir()
	for _, f := range []string{
		".local/share/claude/versions/2.1.319", ".local/share/cursor-agent/versions/x/cursor-agent",
		".codex/packages/standalone/current/bin/codex", ".grok/downloads/grok.tgz", ".local/bin/agy",
		".local/bin/muse-bin-1.4.14-R7309.1", ".codex/sessions/2026/11/30/rollout.jsonl", ".local/bin/myscript",
	} {
		full := filepath.Join(home, f)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte("{}\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(filepath.Join(home, ".local/share/claude/versions/2.1.319"), filepath.Join(home, ".local/bin/claude")); err != nil {
		t.Fatal(err)
	}
	set, err := New(Config{Home: home, Roots: []string{home}})
	if err != nil {
		t.Fatal(err)
	}
	res, err := set.Walk(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	saved := map[string]bool{}
	for _, e := range res.Index.Entries() {
		saved[e.Path] = true
	}
	for _, f := range []string{".local/share/claude/versions/2.1.319", ".local/bin/agy", ".local/bin/muse-bin-1.4.14-R7309.1", ".local/bin/claude", ".grok/downloads/grok.tgz"} {
		if saved[filepath.Join(home, f)] {
			t.Errorf("%s is preinstalled on every Sprite and shouldn't be saved", f)
		}
	}
	for _, f := range []string{".codex/sessions/2026/11/30/rollout.jsonl", ".local/bin/myscript"} {
		if !saved[filepath.Join(home, f)] {
			t.Errorf("%s belongs to the owner and must be saved", f)
		}
	}
}
