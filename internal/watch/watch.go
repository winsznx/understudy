// Package watch tracks which files in the save set changed since the last
// save, so a delta save reads only those (PRD 14.3, V-22, E21).
//
// Live events come from fsnotify. When the kernel runs out of inotify
// watches, the subtree that couldn't be watched falls back to a size and
// mtime comparison every ScanEvery. The caller also gets a tick every
// RescanEvery for a full walk, which catches anything both paths miss.
package watch

import (
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/fsnotify/fsnotify"
)

// Intervals from PRD 14.3 and E21.
const (
	DefaultScanEvery   = 60 * time.Second
	DefaultRescanEvery = 5 * time.Minute
	// DefaultMaxPending caps the pending set so a burst of changes (an
	// unskipped dependency install) can't push the helper past its memory
	// budget. Past the cap the caller is told to do a full rescan instead.
	DefaultMaxPending = 50_000
)

// ScanModeLine is the board copy shown while any subtree is in scan mode.
const ScanModeLine = "Some folders are checked every 60 s instead of live (too many folders)"

// SkipFunc reports whether a path is outside the save set. A skipped
// directory is neither watched nor descended into.
type SkipFunc func(path string, isDir bool) bool

// Options configure a Watcher. Roots must be absolute.
type Options struct {
	Roots       []string
	Skip        SkipFunc
	ScanEvery   time.Duration
	RescanEvery time.Duration
	MaxPending  int
	// ProcRoot is where /proc is mounted, for max_user_watches. Empty means
	// /proc.
	ProcRoot string
	Logger   *slog.Logger
}

type fileStat struct {
	size  int64
	mtime int64
	mode  fs.FileMode
}

type snapshot map[string]fileStat

// Watcher collects changed paths. Run must be running for live events to be
// collected; the accessors are safe from any goroutine.
type Watcher struct {
	opts       Options
	log        *slog.Logger
	fs         *fsnotify.Watcher
	add        func(path string) error
	rescan     *time.Ticker
	maxWatches int64

	mu        sync.Mutex
	dirs      map[string]struct{}
	pending   map[string]struct{}
	overflow  bool
	scanRoots map[string]snapshot
}

// New watches every directory under opts.Roots that Skip allows. It returns
// once the initial watches are in place.
func New(opts Options) (*Watcher, error) {
	fsw, err := fsnotify.NewWatcher()
	if err != nil {
		return nil, err
	}
	return newWatcher(opts, fsw, fsw.Add), nil
}

func newWatcher(opts Options, fsw *fsnotify.Watcher, add func(string) error) *Watcher {
	if opts.ScanEvery <= 0 {
		opts.ScanEvery = DefaultScanEvery
	}
	if opts.RescanEvery <= 0 {
		opts.RescanEvery = DefaultRescanEvery
	}
	if opts.MaxPending <= 0 {
		opts.MaxPending = DefaultMaxPending
	}
	if opts.ProcRoot == "" {
		opts.ProcRoot = "/proc"
	}
	if opts.Skip == nil {
		opts.Skip = func(string, bool) bool { return false }
	}
	w := &Watcher{
		opts:      opts,
		log:       opts.Logger,
		fs:        fsw,
		add:       add,
		rescan:    time.NewTicker(opts.RescanEvery),
		dirs:      make(map[string]struct{}),
		pending:   make(map[string]struct{}),
		scanRoots: make(map[string]snapshot),
	}
	if w.log == nil {
		w.log = slog.New(slog.DiscardHandler)
	}
	if n, err := ReadMaxUserWatches(opts.ProcRoot); err == nil {
		w.maxWatches = n
	}
	for _, root := range opts.Roots {
		w.addTree(filepath.Clean(root), false)
	}
	return w
}

// Close stops watching. Run returns soon after.
func (w *Watcher) Close() error {
	w.rescan.Stop()
	return w.fs.Close()
}

// Rescans ticks every RescanEvery. The caller walks the save set on each
// tick; the channel holds one tick, so a slow walk skips ticks rather than
// queueing them.
func (w *Watcher) Rescans() <-chan time.Time { return w.rescan.C }

// MaxUserWatches is the kernel's inotify watch limit, or 0 when unknown.
func (w *Watcher) MaxUserWatches() int64 { return w.maxWatches }

// WatchCount is the number of folders watched live, to compare with
// MaxUserWatches.
func (w *Watcher) WatchCount() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return len(w.dirs)
}

// Pending is the heartbeat's pending_files: the number of changed paths not
// yet drained. After an overflow it reports MaxPending, a lower bound.
func (w *Watcher) Pending() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.overflow {
		return w.opts.MaxPending
	}
	return len(w.pending)
}

// Drain returns the changed paths, sorted, and clears the set. overflow
// means events were lost (the pending cap or the kernel queue) and the
// caller must fall back to a full rescan.
func (w *Watcher) Drain() (paths []string, overflow bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	paths = make([]string, 0, len(w.pending))
	for p := range w.pending {
		paths = append(paths, p)
	}
	slices.Sort(paths)
	overflow = w.overflow
	w.pending = make(map[string]struct{})
	w.overflow = false
	return paths, overflow
}

// ScanMode reports whether any subtree is checked by polling.
func (w *Watcher) ScanMode() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return len(w.scanRoots) > 0
}

// ScanModeRoots lists the subtrees checked by polling, sorted.
func (w *Watcher) ScanModeRoots() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	roots := make([]string, 0, len(w.scanRoots))
	for r := range w.scanRoots {
		roots = append(roots, r)
	}
	slices.Sort(roots)
	return roots
}

// Run collects events and polls scan-mode subtrees until ctx is done or the
// watcher is closed.
func (w *Watcher) Run(ctx context.Context) error {
	scan := time.NewTicker(w.opts.ScanEvery)
	defer scan.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case ev, ok := <-w.fs.Events:
			if !ok {
				return nil
			}
			w.handle(ev)
		case err, ok := <-w.fs.Errors:
			if !ok {
				return nil
			}
			if errors.Is(err, fsnotify.ErrEventOverflow) {
				w.setOverflow()
				continue
			}
			w.log.Warn("watch error", "err", err)
		case <-scan.C:
			w.scan()
		}
	}
}

func (w *Watcher) handle(ev fsnotify.Event) {
	p := ev.Name
	w.mu.Lock()
	_, isDir := w.dirs[p]
	w.mu.Unlock()
	if ev.Has(fsnotify.Create) {
		if fi, err := os.Lstat(p); err == nil {
			isDir = fi.IsDir()
		}
	}
	if w.opts.Skip(p, isDir) {
		return
	}
	w.mark(p)
	switch {
	case ev.Has(fsnotify.Create) && isDir:
		// Files can land in a new directory before its watch exists, so
		// everything already inside counts as changed.
		w.addTree(p, true)
	case ev.Has(fsnotify.Remove) || ev.Has(fsnotify.Rename):
		if isDir {
			w.forgetDir(p)
		}
	}
}

// addTree watches dir and every allowed directory below it. A subtree whose
// watch fails with ENOSPC switches to scan mode instead of failing the walk.
func (w *Watcher) addTree(dir string, markFiles bool) {
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if d != nil && d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if p != dir && w.opts.Skip(p, d.IsDir()) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if markFiles && p != dir {
			w.mark(p)
		}
		if !d.IsDir() {
			return nil
		}
		if w.inScanRoot(p) {
			return filepath.SkipDir
		}
		if err := w.add(p); err != nil {
			if errors.Is(err, syscall.ENOSPC) {
				w.enterScanMode(p)
			} else if !errors.Is(err, fs.ErrNotExist) {
				w.log.Warn("cannot watch folder", "path", p, "err", err)
			}
			return filepath.SkipDir
		}
		w.mu.Lock()
		w.dirs[p] = struct{}{}
		w.mu.Unlock()
		return nil
	})
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		w.log.Warn("walk failed", "path", dir, "err", err)
	}
}

func (w *Watcher) forgetDir(dir string) {
	prefix := dir + string(filepath.Separator)
	w.mu.Lock()
	defer w.mu.Unlock()
	for d := range w.dirs {
		if d == dir || strings.HasPrefix(d, prefix) {
			delete(w.dirs, d)
		}
	}
}

func (w *Watcher) inScanRoot(p string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	_, ok := w.scanRoots[p]
	return ok
}

func (w *Watcher) enterScanMode(dir string) {
	snap := w.stat(dir)
	w.mu.Lock()
	w.scanRoots[dir] = snap
	w.mu.Unlock()
	w.log.Warn("inotify watch limit reached; polling folder", "path", dir, "max_user_watches", w.maxWatches)
}

// scan compares each scan-mode subtree with its last snapshot. A root that
// has disappeared is reported once and dropped.
func (w *Watcher) scan() {
	w.mu.Lock()
	roots := make([]string, 0, len(w.scanRoots))
	for r := range w.scanRoots {
		roots = append(roots, r)
	}
	w.mu.Unlock()

	for _, root := range roots {
		next := w.stat(root)
		w.mu.Lock()
		prev := w.scanRoots[root]
		for p, st := range next {
			if old, ok := prev[p]; !ok || old != st {
				w.markLocked(p)
			}
		}
		for p := range prev {
			if _, ok := next[p]; !ok {
				w.markLocked(p)
			}
		}
		if _, ok := next[root]; ok {
			w.scanRoots[root] = next
		} else {
			delete(w.scanRoots, root)
		}
		w.mu.Unlock()
	}
}

func (w *Watcher) stat(root string) snapshot {
	snap := make(snapshot)
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if d != nil && d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if p != root && w.opts.Skip(p, d.IsDir()) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		fi, err := d.Info()
		if err != nil {
			return nil
		}
		snap[p] = fileStat{size: fi.Size(), mtime: fi.ModTime().UnixNano(), mode: fi.Mode()}
		return nil
	})
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		w.log.Warn("scan failed", "path", root, "err", err)
	}
	return snap
}

func (w *Watcher) mark(p string) {
	w.mu.Lock()
	w.markLocked(p)
	w.mu.Unlock()
}

func (w *Watcher) markLocked(p string) {
	if w.overflow {
		return
	}
	if len(w.pending) >= w.opts.MaxPending {
		w.overflow = true
		w.pending = make(map[string]struct{})
		return
	}
	w.pending[p] = struct{}{}
}

func (w *Watcher) setOverflow() {
	w.mu.Lock()
	w.overflow = true
	w.pending = make(map[string]struct{})
	w.mu.Unlock()
}

// ReadMaxUserWatches reads <procRoot>/sys/fs/inotify/max_user_watches.
func ReadMaxUserWatches(procRoot string) (int64, error) {
	b, err := os.ReadFile(filepath.Join(procRoot, "sys", "fs", "inotify", "max_user_watches"))
	if err != nil {
		return 0, err
	}
	return strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64)
}
