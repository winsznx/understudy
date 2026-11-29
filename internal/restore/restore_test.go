package restore

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/winsznx/understudy/internal/pack"
	"github.com/winsznx/understudy/internal/proto"
	"github.com/winsznx/understudy/internal/saveset"
)

// store is an in-memory Box: pack uploads to it and restore reads from it.
type store struct {
	mu       sync.Mutex
	parts    map[string][]byte
	onUpload func(name string)
}

func (s *store) UploadPart(_ context.Context, name string, data []byte, _ string) (string, error) {
	s.mu.Lock()
	if s.parts == nil {
		s.parts = make(map[string][]byte)
	}
	s.parts[name] = bytes.Clone(data)
	hook := s.onUpload
	s.mu.Unlock()
	if hook != nil {
		hook(name)
	}
	return "box-" + name, nil
}

func (s *store) OpenPart(_ context.Context, name string) (io.ReadCloser, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	data, ok := s.parts[name]
	if !ok {
		return nil, fmt.Errorf("%s: %w", name, fs.ErrNotExist)
	}
	return io.NopCloser(bytes.NewReader(data)), nil
}

// saver runs the helper's save loop against a source tree.
type saver struct {
	t       *testing.T
	set     *saveset.Set
	store   *store
	opt     pack.Options
	prev    *saveset.Index
	idx     proto.SaveIndex
	seq     int64
	baseSeq int64
}

func newSaver(t *testing.T, src string, opt pack.Options) *saver {
	t.Helper()
	set, err := saveset.New(saveset.Config{Home: src, Roots: []string{src}})
	if err != nil {
		t.Fatal(err)
	}
	return &saver{t: t, set: set, store: &store{}, opt: opt}
}

func (s *saver) save(kind proto.SaveKind) *pack.Result {
	s.t.Helper()
	walked, err := s.set.Walk(context.Background(), s.prev)
	if err != nil {
		s.t.Fatal(err)
	}
	s.seq++
	ps := pack.Save{
		Seq:               s.seq,
		Kind:              kind,
		Sprite:            "mason",
		CreatedAt:         time.Now().UTC(),
		Skipped:           walked.Skipped,
		ChangedDuringSave: walked.Changing,
	}
	if kind == proto.SaveBase {
		s.baseSeq = s.seq
		ps.Files = walked.Index.Entries()
	} else {
		d := saveset.Diff(s.prev, walked.Index)
		ps.Files, ps.Deletions = d.Files, d.Deletions
	}
	ps.BaseSeq = s.baseSeq
	res, err := pack.Pack(context.Background(), ps, s.store, s.opt)
	if err != nil {
		s.t.Fatal(err)
	}
	s.prev = walked.Index.Rollback(s.prev, res.ChangedDuringSave())
	s.idx.Saves = append(s.idx.Saves, res.IndexEntry())
	return res
}

type node struct {
	typ   string
	mode  uint32
	sum   string
	link  string
	mtime time.Time
	group string
}

// snapshot describes a tree the way a restore must reproduce it. Hardlinks
// are compared by the first path of their inode.
func snapshot(t *testing.T, root string) map[string]node {
	t.Helper()
	out := make(map[string]node)
	leaders := make(map[uint64]string)
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if p == root {
			return nil
		}
		rel, _ := filepath.Rel(root, p)
		fi, err := d.Info()
		if err != nil {
			return err
		}
		n := node{mode: saveset.UnixMode(fi.Mode()), mtime: fi.ModTime()}
		switch {
		case fi.IsDir():
			n.typ = "dir"
		case fi.Mode()&fs.ModeSymlink != 0:
			n.typ = "symlink"
			n.mode, n.mtime = 0, time.Time{}
			if n.link, err = os.Readlink(p); err != nil {
				return err
			}
		default:
			n.typ = "file"
			data, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			sum := sha256.Sum256(data)
			n.sum = hex.EncodeToString(sum[:])
			ino := fi.Sys().(*syscall.Stat_t).Ino
			if _, ok := leaders[ino]; !ok {
				leaders[ino] = rel
			}
			n.group = leaders[ino]
		}
		out[rel] = n
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func compareTrees(t *testing.T, want, got map[string]node) {
	t.Helper()
	var problems []string
	for rel, w := range want {
		g, ok := got[rel]
		switch {
		case !ok:
			problems = append(problems, "missing "+rel)
		case g.typ != w.typ || g.sum != w.sum || g.link != w.link || g.group != w.group:
			problems = append(problems, fmt.Sprintf("%s: got %+v, want %+v", rel, g, w))
		case g.mode != w.mode:
			problems = append(problems, fmt.Sprintf("%s: mode %o, want %o", rel, g.mode, w.mode))
		case !g.mtime.Equal(w.mtime):
			problems = append(problems, fmt.Sprintf("%s: mtime %v, want %v", rel, g.mtime, w.mtime))
		}
	}
	for rel := range got {
		if _, ok := want[rel]; !ok {
			problems = append(problems, "extra "+rel)
		}
	}
	slices.Sort(problems)
	if len(problems) > 0 {
		t.Fatalf("restored tree differs in %d places:\n%s", len(problems), strings.Join(problems[:min(len(problems), 30)], "\n"))
	}
}

func mkfile(t *testing.T, root, rel string, data []byte, mode os.FileMode) {
	t.Helper()
	p := filepath.Join(root, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, data, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(p, mode); err != nil {
		t.Fatal(err)
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

type tree struct {
	t    *testing.T
	root string
	r    *rand.Rand
}

func (tr *tree) content() []byte {
	if tr.r.IntN(2) == 0 {
		var key [32]byte
		for i := range key {
			key[i] = byte(tr.r.Uint32())
		}
		b := make([]byte, tr.r.IntN(48<<10))
		// ChaCha8.Read never fails.
		_, _ = rand.NewChaCha8(key).Read(b)
		return b
	}
	words := []string{"tide", "lantern", "café", "日本", "🎉", "keeper", "standby", "delta", "\n"}
	var sb strings.Builder
	for range tr.r.IntN(4000) {
		sb.WriteString(words[tr.r.IntN(len(words))])
		sb.WriteByte(' ')
	}
	return []byte(sb.String())
}

var dirs = []string{
	"src", "src/pkg", "docs", "日本語", "日本語/ファイル", "café", "emoji 🎉", "Ελληνικά/βαθύ",
	"olddir", "olddir/sub", "x-dir-to-file",
}

func (tr *tree) build(big bool) {
	t := tr.t
	for _, d := range append(dirs, "empty", "nested/empty/deeper") {
		must(t, os.MkdirAll(filepath.Join(tr.root, d), 0o755))
	}
	modes := []os.FileMode{0o644, 0o600, 0o755, 0o640}
	for i := range 120 {
		d := dirs[tr.r.IntN(len(dirs))]
		mkfile(t, tr.root, filepath.Join(d, fmt.Sprintf("f%03d.txt", i)), tr.content(), modes[tr.r.IntN(len(modes))])
	}
	for _, rel := range []string{"café/naïve résumé.txt", "日本語/ファイル/メモ.md", "emoji 🎉/party 🎈.txt", "spaces in name.txt", "x-file-to-dir", "empty-file"} {
		data := tr.content()
		if rel == "empty-file" {
			data = nil
		}
		mkfile(t, tr.root, rel, data, 0o644)
	}
	mkfile(t, tr.root, "bin/tool", []byte("#!/bin/sh\necho hi\n"), 0o755|os.ModeSetuid)
	must(t, os.Symlink("café/naïve résumé.txt", filepath.Join(tr.root, "link-rel")))
	must(t, os.Symlink("/nonexistent/target", filepath.Join(tr.root, "link-abs")))
	must(t, os.Symlink("日本語", filepath.Join(tr.root, "link-dir")))
	must(t, os.Symlink("../docs", filepath.Join(tr.root, "src", "link-up")))
	mkfile(t, tr.root, "hard-a.txt", []byte("shared inode"), 0o644)
	must(t, os.Link(filepath.Join(tr.root, "hard-a.txt"), filepath.Join(tr.root, "src", "hard-b.txt")))
	must(t, os.Link(filepath.Join(tr.root, "hard-a.txt"), filepath.Join(tr.root, "日本語", "hard-c.txt")))
	if big {
		tr.bigFile("big/huge.bin", 120<<20)
	}
}

func (tr *tree) bigFile(rel string, size int) {
	t := tr.t
	p := filepath.Join(tr.root, rel)
	must(t, os.MkdirAll(filepath.Dir(p), 0o755))
	f, err := os.Create(p)
	must(t, err)
	defer f.Close()
	var key [32]byte
	key[0] = 42
	rng := rand.NewChaCha8(key)
	buf := make([]byte, 1<<20)
	for written := 0; written < size; written += len(buf) {
		// ChaCha8.Read never fails.
		_, _ = rng.Read(buf)
		_, err := f.Write(buf)
		must(t, err)
	}
}

func (tr *tree) files() []string {
	var out []string
	must(tr.t, filepath.WalkDir(tr.root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Type().IsRegular() && !strings.Contains(p, "hard-") && !strings.Contains(p, "huge") {
			out = append(out, p)
		}
		return nil
	}))
	return out
}

func (tr *tree) mutateA() {
	t := tr.t
	files := tr.files()
	tr.r.Shuffle(len(files), func(i, j int) { files[i], files[j] = files[j], files[i] })
	for _, p := range files[:10] {
		must(t, os.WriteFile(p, tr.content(), 0o644))
	}
	for _, p := range files[10:15] {
		if !strings.Contains(p, "olddir") {
			must(t, os.Remove(p))
		}
	}
	must(t, os.Chmod(files[16], 0o600))
	must(t, os.RemoveAll(filepath.Join(tr.root, "olddir")))
	mkfile(t, tr.root, "新しい/ファイル.txt", tr.content(), 0o644)
	mkfile(t, tr.root, "src/new.go", []byte("package src\n"), 0o644)
	must(t, os.Remove(filepath.Join(tr.root, "x-file-to-dir")))
	mkfile(t, tr.root, "x-file-to-dir/inner.txt", tr.content(), 0o644)
	must(t, os.RemoveAll(filepath.Join(tr.root, "x-dir-to-file")))
	mkfile(t, tr.root, "x-dir-to-file", tr.content(), 0o644)
	must(t, os.Remove(filepath.Join(tr.root, "link-rel")))
	must(t, os.Symlink("spaces in name.txt", filepath.Join(tr.root, "link-rel")))
	must(t, os.Link(filepath.Join(tr.root, "hard-a.txt"), filepath.Join(tr.root, "docs", "hard-d.txt")))
	f, err := os.OpenFile(filepath.Join(tr.root, "hard-a.txt"), os.O_WRONLY|os.O_TRUNC, 0)
	must(t, err)
	_, err = f.WriteString("shared inode, second version")
	must(t, err)
	must(t, f.Close())
	must(t, os.Mkdir(filepath.Join(tr.root, "brand-new-empty"), 0o750))
}

func (tr *tree) mutateB() {
	t := tr.t
	must(t, os.Remove(filepath.Join(tr.root, "src", "hard-b.txt")))
	must(t, os.Remove(filepath.Join(tr.root, "link-abs")))
	must(t, os.RemoveAll(filepath.Join(tr.root, "日本語", "ファイル", "メモ.md")))
	must(t, os.WriteFile(filepath.Join(tr.root, "src", "new.go"), []byte("package src\n\nfunc New() {}\n"), 0o644))
	mkfile(t, tr.root, "emoji 🎉/second 🎈.txt", tr.content(), 0o600)
}

func newTree(t *testing.T, seed uint64) *tree {
	return &tree{t: t, root: filepath.Join(t.TempDir(), "src"), r: rand.New(rand.NewPCG(seed, seed))}
}

func restoreTo(t *testing.T, s *saver, dst string, opt Options) (*Result, error) {
	t.Helper()
	opt.Roots = []Root{{From: s.set.Roots()[0], To: dst}}
	return Restore(context.Background(), s.idx, s.store, opt)
}

func TestRoundTrip(t *testing.T) {
	big := !testing.Short()
	tr := newTree(t, 1)
	tr.build(big)
	opt := pack.Options{PartSize: 64 << 10}
	if big {
		opt.PartSize = 0
	}
	s := newSaver(t, tr.root, opt)
	s.save(proto.SaveBase)
	tr.mutateA()
	d2 := s.save(proto.SaveDelta)
	if len(d2.Manifest.Deletions) == 0 {
		t.Fatal("delta has no deletions")
	}
	tr.mutateB()
	s.save(proto.SaveDelta)
	if big {
		found := false
		for _, p := range s.idx.Saves[0].Parts {
			found = found || p.Bytes == pack.DefaultPartSize
		}
		if len(s.idx.Saves[0].Parts) < 8 || !found {
			t.Fatalf("120 MiB base save has %d parts", len(s.idx.Saves[0].Parts))
		}
	}

	dst := filepath.Join(t.TempDir(), "dst")
	var last Progress
	calls := 0
	res, err := restoreTo(t, s, dst, Options{Chown: os.Geteuid() == 0, Progress: func(p Progress) {
		if p.FilesDone < last.FilesDone || p.BytesDone < last.BytesDone {
			t.Errorf("progress went backwards: %+v after %+v", p, last)
		}
		last = p
		calls++
	}})
	if err != nil {
		t.Fatal(err)
	}
	if res.LastSeq != 3 || !slices.Equal(res.Applied, []int64{1, 2, 3}) {
		t.Fatalf("result %+v", res)
	}
	if last.FilesDone != last.FilesTotal || last.BytesDone != last.BytesTotal || calls != res.Files {
		t.Fatalf("final progress %+v after %d calls, %d files", last, calls, res.Files)
	}
	want := snapshot(t, tr.root)
	compareTrees(t, want, snapshot(t, dst))

	again, err := restoreTo(t, s, dst, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if again.Unchanged == 0 {
		t.Fatal("second restore rewrote every file")
	}
	compareTrees(t, want, snapshot(t, dst))
}

func TestRestoreStopsAtGap(t *testing.T) {
	tr := newTree(t, 2)
	tr.build(false)
	s := newSaver(t, tr.root, pack.Options{})
	s.save(proto.SaveBase)
	tr.mutateA()
	s.save(proto.SaveDelta)
	atTwo := snapshot(t, tr.root)
	tr.mutateB()
	s.save(proto.SaveDelta)
	mkfile(t, tr.root, "late.txt", []byte("after the gap"), 0o644)
	s.save(proto.SaveDelta)
	s.idx.Saves = slices.DeleteFunc(s.idx.Saves, func(e proto.IndexEntry) bool { return e.Seq == 3 })

	dst := filepath.Join(t.TempDir(), "dst")
	res, err := restoreTo(t, s, dst, Options{})
	var gap *GapError
	if !errors.As(err, &gap) || gap.LastSeq != 2 || gap.Missing != 3 {
		t.Fatalf("err = %v, want a gap after save 2", err)
	}
	if res == nil || res.LastSeq != 2 {
		t.Fatalf("result %+v", res)
	}
	compareTrees(t, atTwo, snapshot(t, dst))
}

func TestRestoreUntil(t *testing.T) {
	tr := newTree(t, 3)
	tr.build(false)
	s := newSaver(t, tr.root, pack.Options{})
	s.save(proto.SaveBase)
	tr.mutateA()
	s.save(proto.SaveDelta)
	atTwo := snapshot(t, tr.root)
	tr.mutateB()
	s.save(proto.SaveDelta)

	dst := filepath.Join(t.TempDir(), "dst")
	// Chown to the owners already recorded works without root, since the
	// test created every file itself.
	res, err := restoreTo(t, s, dst, Options{Until: 2, Chown: true})
	if err != nil {
		t.Fatal(err)
	}
	if res.LastSeq != 2 {
		t.Fatalf("LastSeq = %d", res.LastSeq)
	}
	compareTrees(t, atTwo, snapshot(t, dst))
}

func TestVerifyOnly(t *testing.T) {
	tr := newTree(t, 4)
	tr.build(false)
	s := newSaver(t, tr.root, pack.Options{PartSize: 32 << 10})
	s.save(proto.SaveBase)
	tr.mutateA()
	s.save(proto.SaveDelta)

	dst := filepath.Join(t.TempDir(), "never-created")
	res, err := restoreTo(t, s, dst, Options{VerifyOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	if res.LastSeq != 2 || res.Files == 0 {
		t.Fatalf("result %+v", res)
	}
	if _, err := os.Lstat(dst); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("verify-only touched the target: %v", err)
	}

	name := s.idx.Saves[1].Parts[0].Name
	s.store.parts[name][10] ^= 0xFF
	if _, err := restoreTo(t, s, dst, Options{VerifyOnly: true}); !errors.Is(err, ErrPartChecksum) {
		t.Fatalf("corrupt part: err = %v", err)
	}
	if _, err := restoreTo(t, s, dst, Options{}); !errors.Is(err, ErrPartChecksum) {
		t.Fatalf("corrupt part: err = %v", err)
	}
}

func TestRestoreSkipsFileChangedWhileStreaming(t *testing.T) {
	tr := newTree(t, 5)
	tr.build(false)
	victim := filepath.Join(tr.root, "big", "victim.bin")
	tr.bigFile("big/victim.bin", 2<<20)
	fi, err := os.Stat(victim)
	must(t, err)
	// An mtime outside the racy window, restored after the rewrite, leaves
	// only the hash to notice the change.
	stamp := fi.ModTime().Add(-time.Hour)
	must(t, os.Chtimes(victim, stamp, stamp))

	s := newSaver(t, tr.root, pack.Options{PartSize: 64 << 10})
	var once sync.Once
	s.store.onUpload = func(string) {
		once.Do(func() {
			f, err := os.OpenFile(victim, os.O_WRONLY, 0)
			if err != nil {
				t.Error(err)
				return
			}
			if _, err := f.WriteAt(bytes.Repeat([]byte{1}, 4096), 2<<20-4096); err != nil {
				t.Error(err)
			}
			f.Close()
			if err := os.Chtimes(victim, stamp, stamp); err != nil {
				t.Error(err)
			}
		})
	}
	first := s.save(proto.SaveBase)
	s.store.onUpload = nil
	if !slices.Contains(first.ChangedDuringSave(), victim) {
		t.Fatalf("ChangedDuringSave = %v", first.ChangedDuringSave())
	}

	dst := filepath.Join(t.TempDir(), "dst")
	res, err := restoreTo(t, s, dst, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(res.ChangedDuringSave, victim) {
		t.Fatalf("result does not report the changed file: %v", res.ChangedDuringSave)
	}
	if _, err := os.Lstat(filepath.Join(dst, "big", "victim.bin")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("half-read file was restored: %v", err)
	}

	// The rollback makes the next save carry the file.
	s.save(proto.SaveDelta)
	if _, err := restoreTo(t, s, dst, Options{}); err != nil {
		t.Fatal(err)
	}
	compareTrees(t, snapshot(t, tr.root), snapshot(t, dst))
}
