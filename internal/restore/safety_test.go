package restore

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"

	"github.com/winsznx/understudy/internal/pack"
	"github.com/winsznx/understudy/internal/proto"
)

const home = "/home/sprite"

type crafted struct {
	hdr  tar.Header
	data string
}

func fileSum(data string) string {
	sum := sha256.Sum256([]byte(data))
	return hex.EncodeToString(sum[:])
}

// craft builds a one-part base save by hand, the way a hostile or corrupt
// archive could look, with a correct part checksum.
func craft(t *testing.T, st *store, m proto.SaveManifest, entries []crafted) proto.SaveIndex {
	t.Helper()
	var buf bytes.Buffer
	zw, err := zstd.NewWriter(&buf)
	must(t, err)
	tw := tar.NewWriter(zw)
	mj, err := json.Marshal(m)
	must(t, err)
	must(t, tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: pack.ManifestName, Size: int64(len(mj)), Mode: 0o600}))
	_, err = tw.Write(mj)
	must(t, err)
	for _, e := range entries {
		h := e.hdr
		if h.Typeflag == tar.TypeReg {
			h.Size = int64(len(e.data))
		}
		if h.Mode == 0 {
			h.Mode = 0o644
		}
		must(t, tw.WriteHeader(&h))
		_, err := tw.Write([]byte(e.data))
		must(t, err)
	}
	must(t, tw.Close())
	must(t, zw.Close())
	name := pack.PartName(proto.SaveBase, m.Seq, 1, 1)
	st.parts = map[string][]byte{name: buf.Bytes()}
	sum := sha256.Sum256(buf.Bytes())
	return proto.SaveIndex{Saves: []proto.IndexEntry{{
		Seq:   m.Seq,
		Kind:  proto.SaveBase,
		Files: len(m.Files),
		Parts: []proto.Part{{Name: name, Bytes: int64(buf.Len()), SHA256: hex.EncodeToString(sum[:])}},
	}}}
}

func manifest(files []proto.FileEntry, deletions ...string) proto.SaveManifest {
	return proto.SaveManifest{Seq: 1, Kind: proto.SaveBase, Files: files, Deletions: deletions}
}

func fileEntry(path, data string) proto.FileEntry {
	return proto.FileEntry{Path: path, Type: proto.TypeFile, Size: int64(len(data)), Mode: 0o644, MTime: time.Unix(1, 0), SHA256: fileSum(data)}
}

// sandbox returns a restore target and a sibling folder outside it that no
// restore may touch.
func sandbox(t *testing.T) (dst, outside string) {
	t.Helper()
	parent := t.TempDir()
	dst, outside = filepath.Join(parent, "dst"), filepath.Join(parent, "outside")
	must(t, os.MkdirAll(dst, 0o755))
	must(t, os.MkdirAll(outside, 0o755))
	return dst, outside
}

func assertEmpty(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	must(t, err)
	if len(entries) != 0 {
		t.Fatalf("%s was written to: %v", dir, entries)
	}
}

func runRestore(t *testing.T, idx proto.SaveIndex, st *store, dst string, verify bool) error {
	t.Helper()
	_, err := Restore(context.Background(), idx, st, Options{Roots: []Root{{From: home, To: dst}}, VerifyOnly: verify})
	return err
}

func TestRestoreRejectsUnsafePaths(t *testing.T) {
	escape := func(outside string) string { return home + "/../../" + filepath.Base(outside) + "/x" }
	cases := map[string]func(outside string) (proto.SaveManifest, []crafted){
		"dotdot in manifest and tar": func(outside string) (proto.SaveManifest, []crafted) {
			return manifest([]proto.FileEntry{fileEntry(escape(outside), "pwned")}),
				[]crafted{{tar.Header{Typeflag: tar.TypeReg, Name: escape(outside)}, "pwned"}}
		},
		"relative dotdot tar name": func(outside string) (proto.SaveManifest, []crafted) {
			return manifest([]proto.FileEntry{fileEntry(home+"/ok.txt", "pwned")}),
				[]crafted{{tar.Header{Typeflag: tar.TypeReg, Name: "home/sprite/../../../outside/x"}, "pwned"}}
		},
		"absolute outside roots": func(string) (proto.SaveManifest, []crafted) {
			return manifest([]proto.FileEntry{fileEntry("/etc/passwd", "root::0:0")}),
				[]crafted{{tar.Header{Typeflag: tar.TypeReg, Name: "etc/passwd"}, "root::0:0"}}
		},
		"sibling prefix of a root": func(string) (proto.SaveManifest, []crafted) {
			return manifest([]proto.FileEntry{fileEntry("/home/sprite-evil/x", "x")}),
				[]crafted{{tar.Header{Typeflag: tar.TypeReg, Name: "home/sprite-evil/x"}, "x"}}
		},
		"deletion with dotdot": func(outside string) (proto.SaveManifest, []crafted) {
			return manifest(nil, home+"/../"+filepath.Base(outside)), nil
		},
		"deletion of the root": func(string) (proto.SaveManifest, []crafted) {
			return manifest(nil, home), nil
		},
		"hardlink to outside": func(string) (proto.SaveManifest, []crafted) {
			return manifest([]proto.FileEntry{{Path: home + "/shadow", Type: proto.TypeHardlink, Link: "/etc/shadow"}}),
				[]crafted{{tar.Header{Typeflag: tar.TypeLink, Name: "home/sprite/shadow", Linkname: "etc/shadow"}, ""}}
		},
	}
	for name, build := range cases {
		t.Run(name, func(t *testing.T) {
			dst, outside := sandbox(t)
			m, entries := build(outside)
			st := &store{}
			idx := craft(t, st, m, entries)
			for _, verify := range []bool{true, false} {
				if err := runRestore(t, idx, st, dst, verify); !errors.Is(err, ErrUnsafePath) {
					t.Fatalf("verify=%v: err = %v, want ErrUnsafePath", verify, err)
				}
			}
			assertEmpty(t, outside)
			assertEmpty(t, dst)
		})
	}
}

func TestRestoreRefusesToWriteThroughSymlinks(t *testing.T) {
	for name, target := range map[string]func(outside string) string{
		"absolute": func(outside string) string { return outside },
		"relative": func(string) string { return "../outside" },
	} {
		t.Run(name, func(t *testing.T) {
			dst, outside := sandbox(t)
			link := target(outside)
			files := []proto.FileEntry{
				{Path: home + "/link", Type: proto.TypeSymlink, Link: link, MTime: time.Unix(1, 0)},
				fileEntry(home+"/link/pwned", "pwned"),
			}
			st := &store{}
			idx := craft(t, st, manifest(files), []crafted{
				{tar.Header{Typeflag: tar.TypeSymlink, Name: "home/sprite/link", Linkname: link}, ""},
				{tar.Header{Typeflag: tar.TypeReg, Name: "home/sprite/link/pwned"}, "pwned"},
			})
			if err := runRestore(t, idx, st, dst, false); err == nil {
				t.Fatal("restore wrote through a symlink")
			}
			assertEmpty(t, outside)
		})
	}
}

func TestRestoreRejectsMismatchedFiles(t *testing.T) {
	dst, _ := sandbox(t)
	fe := fileEntry(home+"/app/main.go", "package main")
	st := &store{}
	idx := craft(t, st, manifest([]proto.FileEntry{fe}), []crafted{
		{tar.Header{Typeflag: tar.TypeReg, Name: "home/sprite/app/main.go"}, "package evil"},
	})
	for _, verify := range []bool{true, false} {
		if err := runRestore(t, idx, st, dst, verify); !errors.Is(err, ErrFileChecksum) {
			t.Fatalf("verify=%v: err = %v, want ErrFileChecksum", verify, err)
		}
	}
	entries, err := os.ReadDir(filepath.Join(dst, "app"))
	must(t, err)
	if len(entries) != 0 {
		t.Fatalf("mismatched file or its temporary copy left behind: %v", entries)
	}
}

func TestRestoreRejectsEntriesOutsideTheManifest(t *testing.T) {
	dst, _ := sandbox(t)
	st := &store{}
	idx := craft(t, st, manifest(nil), []crafted{
		{tar.Header{Typeflag: tar.TypeReg, Name: "home/sprite/extra.txt"}, "smuggled"},
	})
	if err := runRestore(t, idx, st, dst, false); err == nil {
		t.Fatal("entry outside the manifest accepted")
	}
	assertEmpty(t, dst)
}

func TestRestoreRequiresEveryManifestFile(t *testing.T) {
	dst, _ := sandbox(t)
	st := &store{}
	idx := craft(t, st, manifest([]proto.FileEntry{fileEntry(home+"/a.txt", "a")}), nil)
	if err := runRestore(t, idx, st, dst, false); err == nil {
		t.Fatal("save missing a manifest file accepted")
	}
}

func TestRestoreRejectsMissingOrOversizedPart(t *testing.T) {
	dst, _ := sandbox(t)
	st := &store{}
	idx := craft(t, st, manifest(nil), nil)
	idx.Saves[0].Parts[0].Bytes = proto.PartSize + 1
	if err := runRestore(t, idx, st, dst, false); err == nil {
		t.Fatal("oversized part accepted")
	}
	idx = craft(t, st, manifest(nil), nil)
	st.parts = nil
	if err := runRestore(t, idx, st, dst, false); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing part: err = %v", err)
	}
}
