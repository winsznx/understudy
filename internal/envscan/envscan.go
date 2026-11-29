// Package envscan captures the parts of a Sprite that live outside the saved
// files: installed packages, services, crontab, sudo and git repo states
// (PRD 15.4). It also works out what the standby must install to match
// (F9 AC3) and which folders to rebuild after a restore (F9 AC6).
package envscan

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/winsznx/understudy/internal/proto"
)

const (
	// DefaultTimeout bounds each command. npm and pipx are slow on a cold
	// cache; anything longer is treated as a failed field.
	DefaultTimeout = 30 * time.Second
	// DefaultMaxDepth limits the search for repos and lockfiles below the
	// starting folder.
	DefaultMaxDepth = 6
)

// Runner runs one command without a shell and returns its stdout.
type Runner interface {
	Run(ctx context.Context, name string, args ...string) ([]byte, error)
}

// ExecRunner runs real commands.
type ExecRunner struct{}

// Run returns stdout. On failure the error carries the start of stderr,
// which is how "no crontab for sprite" is told apart from a real failure.
func (ExecRunner) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	// A child that ignores the kill can hold the pipes open; don't wait on
	// it past this.
	cmd.WaitDelay = 2 * time.Second
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		msg := strings.TrimSpace(stderr.String())
		if len(msg) > 512 {
			msg = msg[:512]
		}
		if msg != "" {
			return out, fmt.Errorf("%s: %w: %s", name, err, msg)
		}
		return out, fmt.Errorf("%s: %w", name, err)
	}
	return out, nil
}

// SkipFunc reports whether a path is left out of the search. It has the
// same shape as the save set's predicate so the helper can pass that one.
type SkipFunc func(path string, isDir bool) bool

// defaultSkipNames are folders that are rebuilt or cached (PRD 15.3) and
// never hold a project worth finding.
var defaultSkipNames = map[string]bool{
	"node_modules": true, ".venv": true, "venv": true, "__pycache__": true,
	"target": true, ".next": true, ".cache": true, ".npm": true, ".rustup": true,
}

var defaultSkipSuffixes = []string{
	string(filepath.Separator) + filepath.Join(".cargo", "registry"),
	string(filepath.Separator) + filepath.Join(".local", "share", "uv"),
}

// DefaultSkip skips the PRD 15.3 default skip folders. The helper should
// pass the save set's own predicate when it has one, so the two can't drift.
func DefaultSkip(path string, isDir bool) bool {
	if !isDir {
		return false
	}
	if defaultSkipNames[filepath.Base(path)] {
		return true
	}
	for _, s := range defaultSkipSuffixes {
		if strings.HasSuffix(path, s) {
			return true
		}
	}
	return false
}

// Scanner builds environment manifests.
type Scanner struct {
	// Runner defaults to ExecRunner.
	Runner Runner
	// Home is searched for git repos.
	Home     string
	Skip     SkipFunc
	Timeout  time.Duration
	MaxDepth int
	Now      func() time.Time
}

// Input is what the helper knows without running anything.
type Input struct {
	Version int64
	// Services come from the keeper or the local services API. The
	// understudy service itself is dropped.
	Services []proto.ServiceSpec
	URLAuth  string
}

// Scan always returns a usable manifest. A command that fails or times out
// leaves only its own field empty, and the returned error lists each one.
func (s *Scanner) Scan(ctx context.Context, in Input) (proto.EnvManifest, error) {
	now := time.Now
	if s.Now != nil {
		now = s.Now
	}
	m := proto.EnvManifest{
		Version:    in.Version,
		CapturedAt: now().UTC(),
		URLAuth:    in.URLAuth,
		Services:   []proto.ServiceSpec{},
		Repos:      []proto.RepoState{},
	}
	for _, svc := range in.Services {
		if svc.Name != proto.HelperServiceName {
			m.Services = append(m.Services, svc)
		}
	}

	var errs []error
	field := func(label string, parse func([]byte) error, name string, args ...string) {
		out, err := s.run(ctx, name, args...)
		if err == nil {
			err = parse(out)
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", label, err))
		}
	}

	field("os-release", func(b []byte) error {
		m.OSRelease = parseOSRelease(b)
		return nil
	}, "cat", "/etc/os-release")
	field("uname", func(b []byte) error {
		m.Arch = strings.TrimSpace(string(b))
		return nil
	}, "uname", "-m")
	field("apt", func(b []byte) error {
		m.AptManual = parseLines(b)
		return nil
	}, "apt-mark", "showmanual")
	var npmErr error
	if m.NpmGlobal, npmErr = s.npm(ctx); npmErr != nil {
		errs = append(errs, fmt.Errorf("npm: %w", npmErr))
	}
	field("pipx", func(b []byte) (err error) {
		m.Pipx, err = parsePipx(b)
		return err
	}, "pipx", "list", "--json")
	field("uv", func(b []byte) error {
		m.UvTools = parseUvTools(b)
		return nil
	}, "uv", "tool", "list")
	field("cargo", func(b []byte) error {
		m.CargoInstalled = parseCargo(b)
		return nil
	}, "cargo", "install", "--list")

	if out, err := s.run(ctx, "crontab", "-l"); err == nil {
		m.Crontab = string(out)
	} else if !strings.Contains(err.Error(), "no crontab") {
		errs = append(errs, fmt.Errorf("crontab: %w", err))
	}

	_, err := s.run(ctx, "sudo", "-n", "true")
	m.Sudo = err == nil

	for _, repo := range s.findRepos() {
		st, err := s.repoState(ctx, repo)
		m.Repos = append(m.Repos, st)
		if err != nil {
			errs = append(errs, fmt.Errorf("repo %s: %w", repo, err))
		}
	}

	if m.AptManual == nil {
		m.AptManual = []string{}
	}
	if m.Pipx == nil {
		m.Pipx = []string{}
	}
	if m.UvTools == nil {
		m.UvTools = []string{}
	}
	if m.CargoInstalled == nil {
		m.CargoInstalled = []string{}
	}
	return m, errors.Join(errs...)
}

// npm exits non-zero for warnings such as extraneous packages while still
// printing the full list, so a parseable body wins over the exit status.
func (s *Scanner) npm(ctx context.Context) (map[string]string, error) {
	out, runErr := s.run(ctx, "npm", "ls", "-g", "--depth=0", "--json")
	pkgs, parseErr := parseNpm(out)
	if parseErr == nil {
		return pkgs, nil
	}
	if runErr != nil {
		return map[string]string{}, runErr
	}
	return map[string]string{}, parseErr
}

func (s *Scanner) run(ctx context.Context, name string, args ...string) ([]byte, error) {
	timeout := s.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var runner Runner = ExecRunner{}
	if s.Runner != nil {
		runner = s.Runner
	}
	out, err := runner.Run(ctx, name, args...)
	if err == nil && ctx.Err() != nil {
		err = ctx.Err()
	}
	return out, err
}

func (s *Scanner) skip() SkipFunc {
	if s.Skip != nil {
		return s.Skip
	}
	return DefaultSkip
}

func (s *Scanner) maxDepth() int {
	if s.MaxDepth > 0 {
		return s.MaxDepth
	}
	return DefaultMaxDepth
}

// findRepos returns the working trees under Home, found by their .git entry.
// A .git file counts too: worktrees and submodules use one.
func (s *Scanner) findRepos() []string {
	if s.Home == "" {
		return nil
	}
	var repos []string
	skip := s.skip()
	walkLimited(s.Home, s.maxDepth(), func(p string, d fs.DirEntry) bool {
		if d.Name() == ".git" {
			repos = append(repos, filepath.Dir(p))
			return false
		}
		return !(d.IsDir() && p != s.Home && skip(p, true))
	})
	slices.Sort(repos)
	return repos
}

// walkLimited visits entries up to maxDepth levels below root. visit returns
// false to stop descending into a directory.
func walkLimited(root string, maxDepth int, visit func(p string, d fs.DirEntry) bool) {
	root = filepath.Clean(root)
	sep := string(filepath.Separator)
	// Unreadable folders and entries that vanish mid-walk are left out;
	// the walk is a best-effort survey, not an inventory.
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if d != nil && d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if p != root {
			depth := strings.Count(strings.TrimPrefix(p, root+sep), sep) + 1
			if depth > maxDepth {
				if d.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
		}
		if !visit(p, d) && d.IsDir() {
			return filepath.SkipDir
		}
		return nil
	})
}

// repoState records what the rehearsal compares (PRD 9.7). Only a failed
// status is an error: an unborn branch has no HEAD and a branch without an
// upstream has nothing to be ahead of.
func (s *Scanner) repoState(ctx context.Context, path string) (proto.RepoState, error) {
	st := proto.RepoState{Path: path}
	if out, err := s.run(ctx, "git", "-C", path, "symbolic-ref", "--short", "-q", "HEAD"); err == nil {
		st.Branch = strings.TrimSpace(string(out))
	}
	if out, err := s.run(ctx, "git", "-C", path, "rev-parse", "-q", "--verify", "HEAD"); err == nil {
		st.Head = strings.TrimSpace(string(out))
	}
	if out, err := s.run(ctx, "git", "-C", path, "rev-list", "--count", "@{upstream}..HEAD"); err == nil {
		if n, err := strconv.Atoi(strings.TrimSpace(string(out))); err == nil {
			st.Ahead = n
		}
	}
	// --no-optional-locks keeps status from rewriting the index, which
	// would be a write on a disk that may be failing.
	out, err := s.run(ctx, "git", "--no-optional-locks", "-C", path, "status", "--porcelain")
	if err != nil {
		return st, err
	}
	st.Dirty = len(parseLines(out))
	sum := sha256.Sum256(out)
	st.Status = hex.EncodeToString(sum[:])
	return st, nil
}
