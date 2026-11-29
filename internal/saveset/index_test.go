package saveset

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func paths(es []Entry) []string {
	out := make([]string, len(es))
	for i, e := range es {
		out[i] = e.Path
	}
	return out
}

func TestDiff(t *testing.T) {
	home := t.TempDir()
	write(t, home, "keep.txt", "same")
	write(t, home, "edit.txt", "v1")
	write(t, home, "gone.txt", "x")
	write(t, home, "olddir/a.txt", "a")
	write(t, home, "olddir/sub/b.txt", "b")
	write(t, home, "mode.sh", "#!/bin/sh")
	s := newSet(t, home, nil)
	prev := walk(t, s, nil).Index

	if d := Diff(nil, prev); len(d.Files) != prev.Len() || len(d.Deletions) != 0 {
		t.Fatalf("Diff(nil) = %d files %d deletions, want everything", len(d.Files), len(d.Deletions))
	}

	write(t, home, "edit.txt", "v2 longer")
	if err := os.Remove(filepath.Join(home, "gone.txt")); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(home, "olddir")); err != nil {
		t.Fatal(err)
	}
	write(t, home, "new/n.txt", "n")
	if err := os.Chmod(filepath.Join(home, "mode.sh"), 0o755); err != nil {
		t.Fatal(err)
	}
	cur := walk(t, s, prev).Index
	d := Diff(prev, cur)

	at := func(rels ...string) []string {
		out := make([]string, len(rels))
		for i, r := range rels {
			out[i] = filepath.Join(home, r)
		}
		return out
	}
	changed := paths(d.Files)
	for _, want := range at("edit.txt", "mode.sh", "new", "new/n.txt") {
		if !slices.Contains(changed, want) {
			t.Errorf("changes miss %s (got %v)", want, changed)
		}
	}
	if slices.Contains(changed, filepath.Join(home, "keep.txt")) {
		t.Error("unchanged file listed as changed")
	}
	slices.Sort(d.Deletions)
	if want := at("gone.txt", "olddir"); !slices.Equal(d.Deletions, want) {
		t.Errorf("deletions = %v, want %v", d.Deletions, want)
	}
	if !Diff(cur, cur).Empty() {
		t.Error("diff of an index with itself is not empty")
	}
}

func TestDiffResavesHardlinksOfChangedTarget(t *testing.T) {
	home := t.TempDir()
	a := write(t, home, "a.txt", "v1")
	b := filepath.Join(home, "b.txt")
	if err := os.Link(a, b); err != nil {
		t.Fatal(err)
	}
	s := newSet(t, home, nil)
	prev := walk(t, s, nil).Index
	write(t, home, "a.txt", "v2!")
	d := Diff(prev, walk(t, s, prev).Index)
	if got := paths(d.Files); !slices.Equal(got, []string{a, b}) {
		t.Fatalf("changes = %v, want target then link", got)
	}
}

func TestIndexSaveLoadAndRollback(t *testing.T) {
	home := t.TempDir()
	write(t, home, "a.txt", "a")
	write(t, home, "dir/b.txt", "b")
	s := newSet(t, home, nil)
	prev := walk(t, s, nil).Index

	var buf bytes.Buffer
	if err := prev.Save(&buf); err != nil {
		t.Fatal(err)
	}
	loaded, err := LoadIndex(&buf)
	if err != nil {
		t.Fatal(err)
	}
	if d := Diff(prev, loaded); !d.Empty() {
		t.Fatalf("index changed in a save/load round trip: %+v", d)
	}
	if !slices.Equal(paths(loaded.Entries()), paths(prev.Entries())) {
		t.Fatal("walk order lost")
	}
	if _, err := LoadIndex(bytes.NewBufferString(`{"version":99,"entries":[]}`)); err == nil {
		t.Fatal("unknown version accepted")
	}

	write(t, home, "a.txt", "changed")
	write(t, home, "c.txt", "new")
	cur := walk(t, s, prev).Index
	a, c := filepath.Join(home, "a.txt"), filepath.Join(home, "c.txt")
	rolled := cur.Rollback(prev, []string{a, c})
	if _, ok := rolled.Get(c); ok {
		t.Error("new file kept after rollback")
	}
	ra, _ := rolled.Get(a)
	pa, _ := prev.Get(a)
	if ra.SHA256 != pa.SHA256 {
		t.Error("changed file not rolled back")
	}
	d := Diff(rolled, cur)
	if got := paths(d.Files); !slices.Contains(got, a) || !slices.Contains(got, c) {
		t.Fatalf("rolled-back files not picked up by the next diff: %v", got)
	}
	if cur.Len() != rolled.Len()+1 {
		t.Fatalf("rollback changed %d entries", cur.Len()-rolled.Len())
	}
}

func TestModeRoundTrip(t *testing.T) {
	for _, u := range []uint32{0o644, 0o755, 0o600, 0o4755, 0o2750, 0o1777} {
		if got := UnixMode(FileMode(u)); got != u {
			t.Errorf("UnixMode(FileMode(%o)) = %o", u, got)
		}
	}
}
