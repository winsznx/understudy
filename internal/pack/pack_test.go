package pack

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"

	"github.com/winsznx/understudy/internal/proto"
	"github.com/winsznx/understudy/internal/saveset"
)

var old = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

type memUploader struct {
	mu       sync.Mutex
	names    []string
	parts    map[string][]byte
	maxPart  int
	onUpload func(n int)
	fail     error
}

func (m *memUploader) UploadPart(_ context.Context, name string, data []byte, sum string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.fail != nil {
		return "", m.fail
	}
	if got := sha256.Sum256(data); hex.EncodeToString(got[:]) != sum {
		return "", errors.New("sha256 passed to UploadPart does not match data")
	}
	if m.parts == nil {
		m.parts = make(map[string][]byte)
	}
	m.names = append(m.names, name)
	m.parts[name] = bytes.Clone(data)
	m.maxPart = max(m.maxPart, len(data))
	if m.onUpload != nil {
		m.onUpload(len(m.names))
	}
	return "box-" + name, nil
}

type tarEntry struct {
	hdr  *tar.Header
	data []byte
}

func readStream(t *testing.T, up *memUploader, parts []proto.Part) []tarEntry {
	t.Helper()
	var all bytes.Buffer
	for _, p := range parts {
		all.Write(up.parts[p.Name])
	}
	dec, err := zstd.NewReader(&all)
	if err != nil {
		t.Fatal(err)
	}
	defer dec.Close()
	tr := tar.NewReader(dec)
	var out []tarEntry
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return out
		}
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(tr)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, tarEntry{hdr, data})
	}
}

func randomBytes(seed uint64, n int) []byte {
	var key [32]byte
	key[0] = byte(seed)
	b := make([]byte, n)
	// ChaCha8.Read never fails.
	_, _ = rand.NewChaCha8(key).Read(b)
	return b
}

func writeFile(t *testing.T, root, rel string, data []byte) string {
	t.Helper()
	p := filepath.Join(root, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, data, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(p, old, old); err != nil {
		t.Fatal(err)
	}
	return p
}

func walkSave(t *testing.T, home string, kind proto.SaveKind, seq int64) Save {
	t.Helper()
	s, err := saveset.New(saveset.Config{Home: home, Roots: []string{home}})
	if err != nil {
		t.Fatal(err)
	}
	res, err := s.Walk(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	return Save{
		Seq:       seq,
		Kind:      kind,
		Sprite:    "mason",
		CreatedAt: old,
		Files:     res.Index.Entries(),
		Skipped:   res.Skipped,
	}
}

func TestPartNames(t *testing.T) {
	cases := []struct {
		kind proto.SaveKind
		seq  int64
		n    int
		want []string
	}{
		{proto.SaveBase, 1, 1, []string{"base-00000001/part-001.tar.zst"}},
		{proto.SaveBase, 12, 2, []string{"base-00000012/part-001.tar.zst", "base-00000012/part-002.tar.zst"}},
		{proto.SaveDelta, 2, 1, []string{"00000002.tar.zst"}},
		{proto.SaveDelta, 213, 3, []string{"00000213/part-001.tar.zst", "00000213/part-002.tar.zst", "00000213/part-003.tar.zst"}},
		{proto.SaveEmergency, 99999999, 1, []string{"99999999.tar.zst"}},
	}
	for _, c := range cases {
		if got := PartNames(c.kind, c.seq, c.n); !slices.Equal(got, c.want) {
			t.Errorf("PartNames(%s, %d, %d) = %v, want %v", c.kind, c.seq, c.n, got, c.want)
		}
	}
}

func TestPackSplitsIntoNamedVerifiedParts(t *testing.T) {
	home := t.TempDir()
	big := randomBytes(1, 3<<20)
	writeFile(t, home, "data/big.bin", big)
	writeFile(t, home, "a.txt", []byte("hello"))
	s := walkSave(t, home, proto.SaveDelta, 7)

	up := &memUploader{}
	const partSize = 256 << 10
	res, err := Pack(context.Background(), s, up, Options{PartSize: partSize})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Parts) < 2 {
		t.Fatalf("%d parts, want a split", len(res.Parts))
	}
	if want := PartNames(proto.SaveDelta, 7, len(res.Parts)); !slices.Equal(up.names, want) {
		t.Fatalf("uploaded %v, want %v", up.names, want)
	}
	if up.maxPart > partSize {
		t.Fatalf("a part has %d bytes, over %d", up.maxPart, partSize)
	}
	var total int64
	for _, p := range res.Parts {
		data := up.parts[p.Name]
		sum := sha256.Sum256(data)
		if p.SHA256 != hex.EncodeToString(sum[:]) || p.Bytes != int64(len(data)) || p.BoxFileID != "box-"+p.Name {
			t.Errorf("part %s recorded as %+v", p.Name, p)
		}
		total += p.Bytes
	}
	if res.Bytes != total {
		t.Errorf("Bytes = %d, want %d", res.Bytes, total)
	}

	entries := readStream(t, up, res.Parts)
	if entries[0].hdr.Name != ManifestName {
		t.Fatalf("first entry is %s", entries[0].hdr.Name)
	}
	var m proto.SaveManifest
	if err := json.Unmarshal(entries[0].data, &m); err != nil {
		t.Fatal(err)
	}
	if m.Seq != 7 || m.Kind != proto.SaveDelta || m.Sprite != "mason" || len(m.Files) != len(s.Files) {
		t.Fatalf("manifest %+v", m)
	}
	for _, e := range entries {
		if e.hdr.Name == TarName(filepath.Join(home, "data/big.bin")) && !bytes.Equal(e.data, big) {
			t.Fatal("file spanning parts came back different")
		}
	}
	ie := res.IndexEntry()
	if ie.Seq != 7 || ie.Files != len(m.Files) || ie.Bytes != total || len(ie.Parts) != len(res.Parts) {
		t.Fatalf("index entry %+v", ie)
	}
}

func TestPackSmallDeltaIsOnePart(t *testing.T) {
	home := t.TempDir()
	writeFile(t, home, "a.txt", []byte("hello"))
	up := &memUploader{}
	res, err := Pack(context.Background(), walkSave(t, home, proto.SaveDelta, 2), up, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(up.names, []string{"00000002.tar.zst"}) || len(res.Parts) != 1 {
		t.Fatalf("parts %v", up.names)
	}

	up = &memUploader{}
	if _, err := Pack(context.Background(), walkSave(t, home, proto.SaveBase, 1), up, Options{}); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(up.names, []string{"base-00000001/part-001.tar.zst"}) {
		t.Fatalf("base parts %v", up.names)
	}
}

func TestPackRejectsBadOptions(t *testing.T) {
	s := Save{Seq: 1, Kind: proto.SaveBase}
	for name, c := range map[string]struct {
		s   Save
		opt Options
	}{
		"part too big":  {s, Options{PartSize: proto.PartSize + 1}},
		"negative part": {s, Options{PartSize: -1}},
		"unknown kind":  {Save{Seq: 1, Kind: "full"}, Options{}},
		"zero seq":      {Save{Kind: proto.SaveBase}, Options{}},
	} {
		if _, err := Pack(context.Background(), c.s, &memUploader{}, c.opt); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestPackLeavesOutFilesChangedSinceTheWalk(t *testing.T) {
	home := t.TempDir()
	a := writeFile(t, home, "a.txt", []byte("v1"))
	b := filepath.Join(home, "b.txt")
	if err := os.Link(a, b); err != nil {
		t.Fatal(err)
	}
	writeFile(t, home, "c.txt", []byte("stable"))
	s := walkSave(t, home, proto.SaveDelta, 3)
	s.ChangedDuringSave = []string{"/seed/from/walk"}
	writeFile(t, home, "a.txt", []byte("v2 is longer"))

	up := &memUploader{}
	res, err := Pack(context.Background(), s, up, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"/seed/from/walk", a, b}; !slices.Equal(res.ChangedDuringSave(), want) {
		t.Fatalf("ChangedDuringSave = %v, want %v", res.ChangedDuringSave(), want)
	}
	for _, e := range readStream(t, up, res.Parts) {
		if e.hdr.Name == FinalManifestName {
			t.Fatal("changes found before the manifest need no final manifest")
		}
		if e.hdr.Name == TarName(a) || e.hdr.Name == TarName(b) {
			t.Fatalf("%s is in the stream", e.hdr.Name)
		}
	}
	for _, f := range res.Manifest.Files {
		if f.Path == a || f.Path == b {
			t.Fatalf("%s is in the manifest", f.Path)
		}
	}
}

func TestPackRecordsFileChangedWhileStreaming(t *testing.T) {
	home := t.TempDir()
	victim := writeFile(t, home, "big.bin", randomBytes(2, 4<<20))
	writeFile(t, home, "z.txt", []byte("after"))
	s := walkSave(t, home, proto.SaveBase, 1)

	up := &memUploader{onUpload: func(n int) {
		if n != 1 {
			return
		}
		// Rewrite the end of the file while it is being read, keeping its
		// size and mtime: only the hash can tell.
		f, err := os.OpenFile(victim, os.O_WRONLY, 0)
		if err != nil {
			t.Error(err)
			return
		}
		if _, err := f.WriteAt(bytes.Repeat([]byte{0xAA}, 4096), 4<<20-4096); err != nil {
			t.Error(err)
		}
		f.Close()
		if err := os.Chtimes(victim, old, old); err != nil {
			t.Error(err)
		}
	}}
	res, err := Pack(context.Background(), s, up, Options{PartSize: 128 << 10})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(res.ChangedDuringSave(), []string{victim}) {
		t.Fatalf("ChangedDuringSave = %v", res.ChangedDuringSave())
	}
	entries := readStream(t, up, res.Parts)
	if entries[0].hdr.Name != ManifestName {
		t.Fatal("manifest is not first")
	}
	last := entries[len(entries)-1]
	if last.hdr.Name != FinalManifestName {
		t.Fatalf("last entry is %s, want %s", last.hdr.Name, FinalManifestName)
	}
	var first, final proto.SaveManifest
	if err := json.Unmarshal(entries[0].data, &first); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(last.data, &final); err != nil {
		t.Fatal(err)
	}
	if len(first.ChangedDuringSave) != 0 || !slices.Equal(final.ChangedDuringSave, []string{victim}) {
		t.Fatalf("first %v final %v", first.ChangedDuringSave, final.ChangedDuringSave)
	}
	if len(final.Files) != len(first.Files)-1 {
		t.Fatalf("final manifest has %d files, first %d", len(final.Files), len(first.Files))
	}
}

func TestPackRateLimit(t *testing.T) {
	home := t.TempDir()
	writeFile(t, home, "f.bin", randomBytes(3, 1<<20))
	start := time.Now()
	if _, err := Pack(context.Background(), walkSave(t, home, proto.SaveDelta, 2), &memUploader{}, Options{BytesPerSecond: 4 << 20}); err != nil {
		t.Fatal(err)
	}
	if el := time.Since(start); el < 200*time.Millisecond {
		t.Fatalf("1 MiB at 4 MiB/s took %v", el)
	}
}

func TestPackStopsOnUploadError(t *testing.T) {
	home := t.TempDir()
	writeFile(t, home, "f.bin", randomBytes(4, 1<<20))
	boom := errors.New("box said 507")
	_, err := Pack(context.Background(), walkSave(t, home, proto.SaveBase, 1), &memUploader{fail: boom}, Options{PartSize: 64 << 10})
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v", err)
	}
}

func TestPackStopsWhenCancelled(t *testing.T) {
	home := t.TempDir()
	writeFile(t, home, "f.bin", randomBytes(5, 1<<20))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := Pack(ctx, walkSave(t, home, proto.SaveBase, 1), &memUploader{}, Options{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
}
