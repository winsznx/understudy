package watch

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/fsnotify/fsnotify"
)

func mkfile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func tempRoot(t *testing.T) string {
	t.Helper()
	// macOS hands out /var/folders/..., a symlink to /private/var; events
	// use the resolved path the kernel sees.
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return root
}

func (w *Watcher) isWatched(dir string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	_, ok := w.dirs[dir]
	return ok
}

func skipNodeModules(p string, isDir bool) bool {
	return isDir && filepath.Base(p) == "node_modules"
}

func startWatcher(t *testing.T, opts Options) *Watcher {
	t.Helper()
	w, err := New(opts)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		if err := w.Run(ctx); err != nil && ctx.Err() == nil {
			t.Errorf("Run: %v", err)
		}
		close(done)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
		if err := w.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	})
	return w
}

// waitFor drains until every wanted path has been seen at least once.
func waitFor(t *testing.T, w *Watcher, want ...string) []string {
	t.Helper()
	seen := map[string]bool{}
	var all []string
	deadline := time.Now().Add(5 * time.Second)
	for {
		paths, _ := w.Drain()
		for _, p := range paths {
			seen[p] = true
			all = append(all, p)
		}
		missing := slices.DeleteFunc(slices.Clone(want), func(p string) bool { return seen[p] })
		if len(missing) == 0 {
			return all
		}
		if time.Now().After(deadline) {
			t.Fatalf("never saw %v; saw %v", missing, all)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestCreateModifyDelete(t *testing.T) {
	root := tempRoot(t)
	existing := filepath.Join(root, "app", "main.go")
	mkfile(t, existing, "package main")
	w := startWatcher(t, Options{Roots: []string{root}})

	created := filepath.Join(root, "app", "new.txt")
	mkfile(t, created, "hi")
	waitFor(t, w, created)

	mkfile(t, existing, "package main // edited")
	waitFor(t, w, existing)

	if err := os.Remove(created); err != nil {
		t.Fatal(err)
	}
	waitFor(t, w, created)

	gone := filepath.Join(root, "app")
	if err := os.RemoveAll(gone); err != nil {
		t.Fatal(err)
	}
	waitFor(t, w, gone)
	if w.isWatched(gone) {
		t.Error("removed folder still tracked as watched")
	}
}

func TestSkipPredicate(t *testing.T) {
	root := tempRoot(t)
	mkfile(t, filepath.Join(root, "node_modules", "left-pad", "index.js"), "x")
	w := startWatcher(t, Options{Roots: []string{root}, Skip: skipNodeModules})

	if w.isWatched(filepath.Join(root, "node_modules")) || w.isWatched(filepath.Join(root, "node_modules", "left-pad")) {
		t.Fatal("skipped folder watched")
	}
	if w.WatchCount() != 1 {
		t.Fatalf("WatchCount = %d, want only the root", w.WatchCount())
	}

	mkfile(t, filepath.Join(root, "node_modules", "left-pad", "index.js"), "y")
	if err := os.Mkdir(filepath.Join(root, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, "sub", "node_modules"), 0o755); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(root, "marker")
	mkfile(t, marker, "m")
	for _, p := range waitFor(t, w, marker) {
		if strings.Contains(p, "node_modules") {
			t.Fatalf("skipped path reported: %s", p)
		}
	}
}

func TestNewSubdirIsWatched(t *testing.T) {
	root := tempRoot(t)
	w := startWatcher(t, Options{Roots: []string{root}})

	sub := filepath.Join(root, "proj", "deep")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	waitFor(t, w, filepath.Join(root, "proj"))
	time.Sleep(50 * time.Millisecond)

	f := filepath.Join(sub, "later.txt")
	mkfile(t, f, "written after the folder appeared")
	waitFor(t, w, f)
}

func enospcUnder(fsw *fsnotify.Watcher, limited string) func(string) error {
	return func(p string) error {
		if p == limited || strings.HasPrefix(p, limited+string(filepath.Separator)) {
			return fmt.Errorf("%q: %w", p, syscall.ENOSPC)
		}
		return fsw.Add(p)
	}
}

func TestScanModeFallback(t *testing.T) {
	root := tempRoot(t)
	big := filepath.Join(root, "big")
	inside := filepath.Join(big, "a", "file.txt")
	mkfile(t, inside, "v1")
	mkfile(t, filepath.Join(root, "small", "ok.txt"), "x")

	fsw, err := fsnotify.NewWatcher()
	if err != nil {
		t.Fatal(err)
	}
	w := newWatcher(Options{Roots: []string{root}}, fsw, enospcUnder(fsw, big))
	t.Cleanup(func() { w.Close() })

	if !w.ScanMode() {
		t.Fatal("ENOSPC did not switch to scan mode")
	}
	if got := w.ScanModeRoots(); !slices.Equal(got, []string{big}) {
		t.Fatalf("scan roots = %v, want [%s]", got, big)
	}
	if !w.isWatched(filepath.Join(root, "small")) {
		t.Fatal("folders outside the limited subtree should still be watched")
	}

	w.scan()
	if paths, _ := w.Drain(); len(paths) != 0 {
		t.Fatalf("unchanged subtree reported %v", paths)
	}

	mkfile(t, inside, "version two")
	added := filepath.Join(big, "b", "new.txt")
	mkfile(t, added, "n")
	w.scan()
	paths, _ := w.Drain()
	for _, want := range []string{inside, added, filepath.Join(big, "b")} {
		if !slices.Contains(paths, want) {
			t.Fatalf("scan missed %s; got %v", want, paths)
		}
	}

	if err := os.Remove(inside); err != nil {
		t.Fatal(err)
	}
	w.scan()
	if paths, _ := w.Drain(); !slices.Contains(paths, inside) {
		t.Fatalf("scan missed deletion; got %v", paths)
	}

	if err := os.RemoveAll(big); err != nil {
		t.Fatal(err)
	}
	w.scan()
	if w.ScanMode() {
		t.Fatal("a deleted scan root should leave scan mode")
	}
}

func TestScanModeRunsOnSchedule(t *testing.T) {
	root := tempRoot(t)
	big := filepath.Join(root, "big")
	f := filepath.Join(big, "f.txt")
	mkfile(t, f, "1")

	fsw, err := fsnotify.NewWatcher()
	if err != nil {
		t.Fatal(err)
	}
	w := newWatcher(Options{Roots: []string{root}, ScanEvery: 20 * time.Millisecond}, fsw, enospcUnder(fsw, big))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { w.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done; w.Close() })

	mkfile(t, f, "22")
	waitFor(t, w, f)
}

func TestNewDirHittingLimitEntersScanMode(t *testing.T) {
	root := tempRoot(t)
	limited := filepath.Join(root, "many")
	fsw, err := fsnotify.NewWatcher()
	if err != nil {
		t.Fatal(err)
	}
	w := newWatcher(Options{Roots: []string{root}}, fsw, enospcUnder(fsw, limited))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { w.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done; w.Close() })

	if w.ScanMode() {
		t.Fatal("scan mode before any limit was hit")
	}
	if err := os.Mkdir(limited, 0o755); err != nil {
		t.Fatal(err)
	}
	waitFor(t, w, limited)
	deadline := time.Now().Add(5 * time.Second)
	for !w.ScanMode() {
		if time.Now().After(deadline) {
			t.Fatal("new folder past the limit never entered scan mode")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestPendingOverflow(t *testing.T) {
	root := tempRoot(t)
	w := startWatcher(t, Options{Roots: []string{root}, MaxPending: 3})
	for i := range 10 {
		w.mark(filepath.Join(root, fmt.Sprint(i)))
	}
	if n := w.Pending(); n != 3 {
		t.Fatalf("Pending after overflow = %d, want the cap", n)
	}
	paths, overflow := w.Drain()
	if !overflow || len(paths) != 0 {
		t.Fatalf("Drain = %v, %v; want empty and overflow", paths, overflow)
	}
	if _, overflow := w.Drain(); overflow {
		t.Fatal("overflow not cleared by Drain")
	}
}

func TestRescanTicks(t *testing.T) {
	root := tempRoot(t)
	w := startWatcher(t, Options{Roots: []string{root}, RescanEvery: 10 * time.Millisecond})
	select {
	case <-w.Rescans():
	case <-time.After(5 * time.Second):
		t.Fatal("no rescan tick")
	}
}

func TestMaxUserWatches(t *testing.T) {
	proc := t.TempDir()
	mkfile(t, filepath.Join(proc, "sys", "fs", "inotify", "max_user_watches"), "8192\n")
	n, err := ReadMaxUserWatches(proc)
	if err != nil || n != 8192 {
		t.Fatalf("ReadMaxUserWatches = %d, %v", n, err)
	}

	w := startWatcher(t, Options{Roots: []string{tempRoot(t)}, ProcRoot: proc})
	if w.MaxUserWatches() != 8192 {
		t.Fatalf("MaxUserWatches = %d", w.MaxUserWatches())
	}
	w2 := startWatcher(t, Options{Roots: []string{tempRoot(t)}, ProcRoot: filepath.Join(proc, "missing")})
	if w2.MaxUserWatches() != 0 {
		t.Fatalf("missing file should read as unknown, got %d", w2.MaxUserWatches())
	}
}
