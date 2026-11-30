// Package saveset decides what a save holds (PRD 15.3, F5): it walks the
// save-set roots, applies the never-copy list and the skip folders, scans
// files for secrets, redacts agent transcripts, and keeps an index of every
// saved path so a delta save can hold only what changed.
//
// Nothing here writes to disk. The walk only reads, so it keeps working
// while the Sprite's disk has stopped completing writes (F10).
package saveset

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/winsznx/understudy/internal/proto"
)

// DefaultHome is the Sprite user's home folder (V-8).
const DefaultHome = "/home/sprite"

// racyWindow covers coarse filesystem timestamps: Linux stamps mtimes from
// a clock that ticks every few milliseconds.
const racyWindow = 2 * time.Second

// DefaultRoots returns the save-set roots of 15.3 for home.
func DefaultRoots(home string) []string {
	return []string{home, "/usr/local", "/etc/apt/sources.list.d", "/etc/apt/keyrings"}
}

// Config is the owner-adjustable part of the save set. Paths may be absolute
// or start with "~/" for the home folder.
type Config struct {
	// Home is the home folder the never-copy list is relative to.
	// Empty means DefaultHome.
	Home string
	// Roots are the folders that are walked. Nil means DefaultRoots(Home).
	Roots []string
	// NeverCopy adds paths to the never-copy list. The defaults can't be
	// removed.
	NeverCopy []string
	// SkipPaths adds the owner's skip folders and files.
	SkipPaths []string
	// AllowPaths are files or folders the secret scanner leaves alone, for
	// false positives on real source files (E26). They don't override the
	// never-copy list, and transcripts under them are still redacted.
	AllowPaths []string
}

// Set is a configured save set. A Set runs one Walk at a time.
type Set struct {
	home           string
	roots          []string
	neverCopy      []string
	skip           []string
	allow          []string
	skipHome       []string
	claudeJSON     string
	transcriptDirs []string
}

// New checks cfg and builds a Set.
func New(cfg Config) (*Set, error) {
	home := cfg.Home
	if home == "" {
		home = DefaultHome
	}
	if !filepath.IsAbs(home) {
		return nil, fmt.Errorf("home %q is not absolute", home)
	}
	home = filepath.Clean(home)
	s := &Set{
		home:           home,
		claudeJSON:     filepath.Join(home, ".claude.json"),
		transcriptDirs: []string{filepath.Join(home, ".claude", "projects"), filepath.Join(home, ".codex", "sessions")},
	}
	roots := cfg.Roots
	if roots == nil {
		roots = DefaultRoots(home)
	}
	var err error
	if s.roots, err = s.expandAll("root", roots); err != nil {
		return nil, err
	}
	for i, a := range s.roots {
		for _, b := range s.roots[i+1:] {
			if underOrAt(a, b) || underOrAt(b, a) {
				return nil, fmt.Errorf("roots %s and %s overlap", a, b)
			}
		}
	}
	extra, err := s.expandAll("never-copy path", cfg.NeverCopy)
	if err != nil {
		return nil, err
	}
	s.neverCopy = append(DefaultNeverCopy(home), extra...)
	if s.skip, err = s.expandAll("skip path", cfg.SkipPaths); err != nil {
		return nil, err
	}
	if s.allow, err = s.expandAll("allow path", cfg.AllowPaths); err != nil {
		return nil, err
	}
	for _, p := range skipFolderHome {
		s.skipHome = append(s.skipHome, filepath.Join(home, p))
	}
	return s, nil
}

func (s *Set) expandAll(what string, paths []string) ([]string, error) {
	out := make([]string, 0, len(paths))
	for _, p := range paths {
		switch {
		case p == "~":
			p = s.home
		case strings.HasPrefix(p, "~/"):
			p = filepath.Join(s.home, p[2:])
		}
		if !filepath.IsAbs(p) {
			return nil, fmt.Errorf("%s %q is not absolute", what, p)
		}
		out = append(out, filepath.Clean(p))
	}
	return out, nil
}

// Home returns the home folder.
func (s *Set) Home() string { return s.home }

// Roots returns the folders the walk covers.
func (s *Set) Roots() []string { return slices.Clone(s.roots) }

// NeverCopy returns the effective never-copy paths: the defaults followed by
// the owner's additions.
func (s *Set) NeverCopy() []string { return slices.Clone(s.neverCopy) }

func (s *Set) defaultSkip(p, name string) bool {
	if insideGit(p) {
		return false
	}
	if slices.Contains(s.skipHome, p) {
		return true
	}
	if name == "dist" {
		return hasBuildScript(filepath.Dir(p)) && !isRepo(p)
	}
	return skipFolderNames[name] && !isRepo(p)
}

func (s *Set) transformFor(p string) Transform {
	if p == s.claudeJSON {
		return TransformClaudeJSON
	}
	if strings.HasSuffix(p, ".jsonl") && underAny(p, s.transcriptDirs) {
		return TransformRedactJSONL
	}
	return TransformNone
}

// WalkResult is one pass over the save set.
type WalkResult struct {
	// Index holds every path that is saved.
	Index *Index
	// Skipped lists what was deliberately left out, with the board's reason.
	Skipped []proto.Skipped
	// Changing lists files that changed while they were read. The index
	// keeps their previous state, so the next walk tries them again.
	Changing []string
}

// Walk reads the save set. prev is the index of the last save, or nil; a
// file whose size, mtime and transform match prev is not read again.
//
// A folder or file that can't be read keeps its entries from prev and is
// listed as unreadable, so a transient read error during a disk stall never
// turns into deletions in the save.
func (s *Set) Walk(ctx context.Context, prev *Index) (*WalkResult, error) {
	w := &walker{set: s, prev: prev, idx: NewIndex(nil)}
	for _, root := range s.roots {
		if err := w.walkRoot(ctx, root); err != nil {
			return nil, err
		}
	}
	return &WalkResult{Index: w.idx, Skipped: w.skipped, Changing: w.changing}, nil
}

type walker struct {
	set      *Set
	prev     *Index
	idx      *Index
	skipped  []proto.Skipped
	changing []string
	buf      bytes.Buffer
}

func (w *walker) walkRoot(ctx context.Context, root string) error {
	if _, err := os.Lstat(root); errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	// Hardlinks are only recognised within one root, so a link and its
	// target always restore into the same folder tree.
	links := make(map[inode]string)
	return filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if cerr := ctx.Err(); cerr != nil {
			return cerr
		}
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			w.keepPrev(p, ReasonUnreadable)
			return nil
		}
		if p == root {
			return nil
		}
		return w.visit(p, d, links)
	})
}

func (w *walker) skip(p, reason string) {
	w.skipped = append(w.skipped, proto.Skipped{Path: p, Reason: reason})
}

// keepPrev lists p as skipped and carries p and everything below it over
// from prev, as if unchanged.
func (w *walker) keepPrev(p, reason string) {
	w.skip(p, reason)
	if e, ok := w.prev.Get(p); ok {
		w.idx.add(e)
		for _, c := range w.prev.subtree(p) {
			w.idx.add(c)
		}
		return
	}
	prefix := p + string(filepath.Separator)
	for _, e := range w.prev.Entries() {
		if strings.HasPrefix(e.Path, prefix) {
			w.idx.add(e)
		}
	}
}

// preinstalledBin reports a versioned launcher in ~/.local/bin that comes
// with every Sprite.
func (s *Set) preinstalledBin(p, name string) bool {
	if filepath.Dir(p) != filepath.Join(s.home, ".local", "bin") {
		return false
	}
	for _, pre := range preinstalledBinPrefixes {
		if strings.HasPrefix(name, pre) {
			return true
		}
	}
	return false
}

func skipDir(isDir bool) error {
	if isDir {
		return filepath.SkipDir
	}
	return nil
}

func (w *walker) visit(p string, d fs.DirEntry, links map[inode]string) error {
	isDir := d.IsDir()
	if underAny(p, w.set.neverCopy) || isNeverCopyName(d.Name()) {
		w.skip(p, ReasonNeverCopy)
		return skipDir(isDir)
	}
	if underAny(p, w.set.skip) || (isDir && w.set.defaultSkip(p, d.Name())) || (!isDir && slices.Contains(w.set.skipHome, p)) || w.set.preinstalledBin(p, d.Name()) {
		w.skip(p, ReasonSkipFolder)
		return skipDir(isDir)
	}
	info, err := d.Info()
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		w.keepPrev(p, ReasonUnreadable)
		return skipDir(isDir)
	}
	own := ownershipOf(info)
	e := Entry{FileEntry: proto.FileEntry{
		Path:  p,
		Mode:  UnixMode(info.Mode()),
		MTime: info.ModTime().UTC(),
		UID:   own.uid,
		GID:   own.gid,
	}}
	typ, reason := classify(info.Mode())
	switch {
	case reason != "":
		w.skip(p, reason)
		return nil
	case typ == proto.TypeDir:
		e.Type = proto.TypeDir
	case typ == proto.TypeSymlink:
		target, err := os.Readlink(p)
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			w.keepPrev(p, ReasonUnreadable)
			return nil
		}
		e.Type = proto.TypeSymlink
		e.Link = target
	default:
		w.regular(e, info, own, links)
		return nil
	}
	w.idx.add(e)
	return nil
}

// classify returns the entry type for mode, or the reason it is not saved
// (E19).
func classify(mode fs.FileMode) (proto.FileType, string) {
	switch {
	case mode.IsRegular():
		return proto.TypeFile, ""
	case mode.IsDir():
		return proto.TypeDir, ""
	case mode&fs.ModeSymlink != 0:
		return proto.TypeSymlink, ""
	case mode&fs.ModeSocket != 0:
		return "", ReasonSocket
	case mode&fs.ModeNamedPipe != 0:
		return "", ReasonFIFO
	}
	return "", ReasonDevice
}

func (w *walker) regular(e Entry, info fs.FileInfo, own ownership, links map[inode]string) {
	p := e.Path
	if own.nlink > 1 {
		if target, ok := links[own.id]; ok {
			e.Type = proto.TypeHardlink
			e.Link = target
			w.idx.add(e)
			return
		}
	}
	e.Type = proto.TypeFile
	e.SrcSize = info.Size()
	e.Transform = w.set.transformFor(p)
	if old, ok := w.prev.Get(p); ok && old.Type == proto.TypeFile && !old.Racy && old.SrcSize == e.SrcSize &&
		old.MTime.Equal(e.MTime) && old.Transform == e.Transform {
		e.Size, e.SHA256, e.Redacted = old.Size, old.SHA256, old.Redacted
	} else {
		res, err := w.read(p, e.Transform, !underAny(p, w.set.allow))
		switch {
		case errors.Is(err, fs.ErrNotExist):
			return
		case errors.Is(err, ErrTooLong):
			w.keepPrev(p, ReasonTooLong)
			return
		case err != nil:
			w.keepPrev(p, ReasonUnreadable)
			return
		}
		if res.changed {
			w.changing = append(w.changing, p)
			if old, ok := w.prev.Get(p); ok {
				w.idx.add(old)
			}
			return
		}
		if len(res.secrets) > 0 {
			w.skip(p, SecretReason(res.secrets))
			return
		}
		e.Size, e.SHA256, e.Redacted, e.Racy = res.size, res.sum, res.redacted, res.racy
	}
	if own.nlink > 1 {
		links[own.id] = p
	}
	w.idx.add(e)
}

type readResult struct {
	size     int64
	sum      string
	redacted []string
	secrets  []string
	changed  bool
	racy     bool
}

// read hashes the bytes a save would store for p, scanning them for secrets
// when scan is set and the file is small enough.
func (w *walker) read(p string, t Transform, scan bool) (readResult, error) {
	var res readResult
	f, err := os.Open(p)
	if err != nil {
		return res, err
	}
	defer f.Close()
	before, err := f.Stat()
	if err != nil {
		return res, err
	}
	h := sha256.New()
	switch {
	case t != TransformNone:
		cr := Content(t, f)
		if res.size, err = io.Copy(h, cr); err != nil {
			return res, err
		}
		res.redacted = cr.Redacted()
	case scan && before.Size() <= ScanLimit:
		w.buf.Reset()
		if _, err := w.buf.ReadFrom(io.LimitReader(f, ScanLimit+1)); err != nil {
			return res, err
		}
		data := w.buf.Bytes()
		if len(data) <= ScanLimit {
			res.secrets = Scan(data)
		}
		h.Write(data)
		rest, err := io.Copy(h, f)
		if err != nil {
			return res, err
		}
		res.size = int64(len(data)) + rest
	default:
		if res.size, err = io.Copy(h, f); err != nil {
			return res, err
		}
	}
	after, err := f.Stat()
	if err != nil {
		return res, err
	}
	res.changed = before.Size() != after.Size() || !before.ModTime().Equal(after.ModTime()) ||
		(t == TransformNone && res.size != before.Size())
	res.sum = hex.EncodeToString(h.Sum(nil))
	res.racy = time.Since(after.ModTime()) < racyWindow
	return res, nil
}
