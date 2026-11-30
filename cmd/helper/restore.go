package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/winsznx/understudy/internal/box"
	"github.com/winsznx/understudy/internal/envscan"
	"github.com/winsznx/understudy/internal/proto"
	"github.com/winsznx/understudy/internal/restore"
)

// restoreResult is what the keeper reads back from --result-file.
type restoreResult struct {
	RestoredSeq  int64        `json:"restored_seq"`
	Files        int          `json:"files"`
	Bytes        int64        `json:"bytes"`
	GapAfter     int64        `json:"gap_after"`
	Error        string       `json:"error"`
	Differences  []difference `json:"differences,omitempty"`
	ReposMatched int          `json:"repos_matched"`
	Finished     time.Time    `json:"finished"`
}

type difference struct {
	Path string `json:"path"`
	What string `json:"what"`
}

// writeJSONFile writes atomically, so the keeper's poll never reads half a
// file.
func writeJSONFile(p string, v any) {
	if p == "" {
		return
	}
	b, err := json.Marshal(v)
	if err != nil {
		return
	}
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return
	}
	_ = os.Rename(tmp, p)
}

func cmdRestore(ctx context.Context, log *slog.Logger, args []string) error {
	fs := flag.NewFlagSet("restore", flag.ContinueOnError)
	dir := fs.String("sprite-dir", "", "the Sprite's Box folder, for example /Understudy/mason__a04a04b4")
	until := fs.Int64("until", 0, "stop after this save number")
	verifyOnly := fs.Bool("verify-only", false, "check every part and file without writing")
	verify := fs.Bool("verify", false, "after restoring, compare repos with the last recorded state (rehearsals)")
	progressFile := fs.String("progress-file", "", "write progress JSON here")
	resultFile := fs.String("result-file", "", "write the result JSON here")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *dir == "" {
		return errors.New("--sprite-dir is required")
	}
	release := holdAwake(ctx, log, "understudy-restore")
	defer release()
	res := restoreResult{}
	err := doRestore(ctx, log, *dir, *until, *verifyOnly, *verify, *progressFile, &res)
	res.Finished = time.Now().UTC()
	if err != nil {
		res.Error = plainError(err)
	}
	writeJSONFile(*resultFile, res)
	if *resultFile == "" {
		_ = json.NewEncoder(os.Stdout).Encode(res)
	}
	return err
}

func doRestore(ctx context.Context, log *slog.Logger, dir string, until int64, verifyOnly, verify bool, progressFile string, res *restoreResult) error {
	root := strings.Split(strings.Trim(dir, "/"), "/")[0]
	_, bx, err := connect(ctx, root)
	if err != nil {
		return err
	}
	item, err := bx.FindPath(ctx, path.Join(dir, "index.json"))
	if err != nil {
		return fmt.Errorf("reading index.json from Box: %w", err)
	}
	rc, err := bx.Download(ctx, item.ID)
	if err != nil {
		return err
	}
	var idx proto.SaveIndex
	err = json.NewDecoder(rc).Decode(&idx)
	rc.Close()
	if err != nil {
		return fmt.Errorf("index.json: %w", err)
	}

	lastWrite := time.Time{}
	r, rerr := restore.Restore(ctx, idx, boxSource{box: bx, folder: dir}, restore.Options{
		Until: until, VerifyOnly: verifyOnly, Chown: os.Geteuid() == 0,
		Progress: func(p restore.Progress) {
			if time.Since(lastWrite) < time.Second && p.FilesDone != p.FilesTotal {
				return
			}
			lastWrite = time.Now()
			writeJSONFile(progressFile, map[string]any{
				"files_done": p.FilesDone, "files_total": p.FilesTotal, "bytes_done": p.BytesDone, "bytes_total": p.BytesTotal, "seq": p.Seq,
			})
		},
	})
	if r != nil {
		res.RestoredSeq, res.Files = r.LastSeq, r.Files
		for _, e := range idx.Saves {
			if e.Seq <= r.LastSeq {
				res.Bytes += e.Bytes
			}
		}
	}
	var gap *restore.GapError
	if errors.As(rerr, &gap) {
		res.GapAfter = gap.Missing
		log.Warn("restore stopped at a gap", "last", gap.LastSeq)
	} else if rerr != nil {
		return rerr
	}
	if verify && !verifyOnly {
		var savedAt time.Time
		for _, e := range idx.Saves {
			if e.Seq == res.RestoredSeq {
				savedAt = e.CreatedAt
			}
		}
		res.Differences, res.ReposMatched = compareRepos(ctx, bx, dir, savedAt)
	}
	return nil
}

// compareRepos checks each repo's HEAD and working tree against the newest
// environment manifest, which records `git log -1` and a hash of
// `git status --porcelain` (9.7).
func compareRepos(ctx context.Context, bx *box.Client, dir string, savedAt time.Time) ([]difference, int) {
	m, err := latestManifest(ctx, bx, dir)
	if err != nil {
		return []difference{{Path: path.Join(dir, "env"), What: "no environment manifest to compare repos with: " + err.Error()}}, 0
	}
	// A manifest older than the save describes the repos before the save's
	// changes, so comparing would report the owner's own new commits as
	// differences (seen live on 2026-11-30). Files were already checked
	// by SHA-256 during the restore; repos are compared only when the
	// record is at least as new as the save.
	if m.CapturedAt.Before(savedAt) {
		return nil, 0
	}
	var diffs []difference
	matched := 0
	for _, repo := range m.Repos {
		head, err := gitOut(ctx, repo.Path, "rev-parse", "HEAD")
		if err != nil {
			diffs = append(diffs, difference{Path: repo.Path, What: "not a git repo after restore"})
			continue
		}
		ok := true
		if strings.TrimSpace(head) != repo.Head {
			diffs = append(diffs, difference{Path: repo.Path, What: "git log -1 differs"})
			ok = false
		}
		if repo.Status != "" {
			st, err := gitOut(ctx, repo.Path, "--no-optional-locks", "status", "--porcelain")
			sum := sha256.Sum256([]byte(st))
			if err != nil || hex.EncodeToString(sum[:]) != repo.Status {
				diffs = append(diffs, difference{Path: repo.Path, What: "git status --porcelain differs"})
				ok = false
			}
		}
		if ok {
			matched++
		}
	}
	return diffs, matched
}

func gitOut(ctx context.Context, dir string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
	var out bytes.Buffer
	cmd.Stdout = &out
	err := cmd.Run()
	return out.String(), err
}

func latestManifest(ctx context.Context, bx *box.Client, dir string) (proto.EnvManifest, error) {
	var m proto.EnvManifest
	folder, err := bx.FindPath(ctx, path.Join(dir, "env"))
	if err != nil {
		return m, err
	}
	items, err := bx.ListFolder(ctx, folder.ID)
	if err != nil {
		return m, err
	}
	sort.Slice(items, func(i, j int) bool { return items[i].Name < items[j].Name })
	for i := len(items) - 1; i >= 0; i-- {
		if !strings.HasPrefix(items[i].Name, "manifest-") {
			continue
		}
		rc, err := bx.Download(ctx, items[i].ID)
		if err != nil {
			return m, err
		}
		err = json.NewDecoder(rc).Decode(&m)
		rc.Close()
		return m, err
	}
	return m, errors.New("no manifest saved yet")
}

// cmdRebuild starts the F9 AC6 lockfile rebuilds. Without --foreground it
// re-runs itself in a new session and returns, so the keeper's exec call
// doesn't wait for npm.
func cmdRebuild(ctx context.Context, log *slog.Logger, args []string) error {
	fs := flag.NewFlagSet("rebuild", flag.ContinueOnError)
	fg := fs.Bool("foreground", false, "run in the foreground")
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfg, _ := loadConfig(false)
	logPath := filepath.Join(cfg.Home, ".understudy", "rebuild.log")
	if !*fg {
		self, err := os.Executable()
		if err != nil {
			return err
		}
		f, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			return err
		}
		defer f.Close()
		cmd := exec.Command(self, "rebuild", "--foreground")
		cmd.Stdout, cmd.Stderr = f, f
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		if err := cmd.Start(); err != nil {
			return err
		}
		plan := envscan.RebuildPlan(cfg.Home, rebuildOptions())
		var names []string
		for _, r := range plan {
			names = append(names, fmt.Sprintf("%s (%s)", filepath.Join(r.Dir, rebuiltFolder(r.Lockfile)), strings.Join(r.Commands[len(r.Commands)-1], " ")))
		}
		if names == nil {
			names = []string{}
		}
		return json.NewEncoder(os.Stdout).Encode(names)
	}
	release := holdAwake(ctx, log, "understudy-rebuild")
	defer release()
	for _, r := range envscan.RebuildPlan(cfg.Home, rebuildOptions()) {
		for _, argv := range r.Commands {
			log.Info("rebuilding", "dir", r.Dir, "cmd", argv)
			c := exec.CommandContext(ctx, argv[0], argv[1:]...)
			c.Dir, c.Stdout, c.Stderr = r.Dir, os.Stdout, os.Stderr
			if err := c.Run(); err != nil {
				log.Warn("rebuild failed", "dir", r.Dir, "cmd", argv, "err", err)
				break
			}
		}
	}
	return nil
}

// rebuiltFolder names the folder a lockfile's rebuild recreates, for the
// board's "node_modules (npm ci)" line.
func rebuiltFolder(lockfile string) string {
	switch filepath.Base(lockfile) {
	case "uv.lock", "requirements.txt":
		return ".venv"
	}
	return "node_modules"
}

// rebuildOptions tells the rebuild plan which folders were never saved.
// Virtualenvs are on the default skip list, so after a restore a
// requirements.txt project has no .venv on disk to show it needs one.
func rebuildOptions() envscan.RebuildOptions {
	home := "/home/sprite"
	if cfg, err := loadConfig(false); err == nil {
		home = cfg.Home
	}
	return envscan.RebuildOptions{Skip: func(p string, isDir bool) bool {
		// Hidden folders at the top of home hold tools and caches (the
		// preinstalled agents keep lockfiles there), not the owner's projects.
		if isDir && filepath.Dir(p) == home && strings.HasPrefix(filepath.Base(p), ".") {
			return true
		}
		return envscan.DefaultSkip(p, isDir)
	}, WasSkipped: func(p string) bool {
		switch filepath.Base(p) {
		case ".venv", "venv":
			return true
		}
		return false
	}}
}
