// Package pack streams a save to Box: tar, then zstd at level 3, then a
// splitter that cuts the compressed stream into parts and hands each one to
// an Uploader (F4). Nothing is written to the Sprite's disk, so a save works
// while the disk has stopped completing writes (F4 AC4, F10). Memory stays
// bounded by one part buffer, the zstd window and a small copy buffer.
//
// The first tar entry is manifest.json. When a file changes after the
// manifest has been written, its tar entry can't be taken back, so the
// stream ends with manifest-final.json: the same manifest with that file
// moved from Files to ChangedDuringSave. Restore applies the final manifest.
package pack

import (
	"archive/tar"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/klauspost/compress/zstd"

	"github.com/winsznx/understudy/internal/proto"
	"github.com/winsznx/understudy/internal/saveset"
)

const (
	// ManifestName is the first entry of every save's tar stream.
	ManifestName = "manifest.json"
	// FinalManifestName is the last entry of a save in which a file changed
	// after manifest.json was written. It supersedes manifest.json.
	FinalManifestName = "manifest-final.json"
	// DefaultPartSize is the part size when Options.PartSize is zero.
	DefaultPartSize = 16 << 20
)

// Uploader stores one part. data is only valid during the call. A save that
// fails and is retried with the same sequence number sends the same names
// again, so UploadPart must replace an existing part of that name.
type Uploader interface {
	UploadPart(ctx context.Context, name string, data []byte, sha256hex string) (boxFileID string, err error)
}

// Options tune a save.
type Options struct {
	// PartSize is the largest part, at most proto.PartSize. Zero means
	// DefaultPartSize.
	PartSize int64
	// BytesPerSecond caps how fast files are read, to keep the Sprite
	// responsive during a huge first save (E28). Zero means no cap. The
	// caller sets nice and ionice on the process itself.
	BytesPerSecond int64
}

// Save is what to pack.
type Save struct {
	Seq       int64
	BaseSeq   int64
	Kind      proto.SaveKind
	Sprite    string
	CreatedAt time.Time
	// Files are the entries to save, in walk order.
	Files     []saveset.Entry
	Deletions []string
	Skipped   []proto.Skipped
	// ChangedDuringSave seeds the manifest's list, usually with the walk's
	// Changing paths.
	ChangedDuringSave []string
}

// Result describes an uploaded save.
type Result struct {
	// Manifest is the manifest restore applies: manifest-final.json when the
	// stream has one, manifest.json otherwise.
	Manifest proto.SaveManifest
	Parts    []proto.Part
	// Bytes is the total size of the parts.
	Bytes int64
}

// ChangedDuringSave lists the files left out of this save because they
// changed while it was built. The caller rolls them back in the new index
// (saveset.Index.Rollback) so the next save tries them again (F4 AC7).
func (r *Result) ChangedDuringSave() []string { return r.Manifest.ChangedDuringSave }

// IndexEntry returns the save's entry for index.json.
func (r *Result) IndexEntry() proto.IndexEntry {
	m := r.Manifest
	return proto.IndexEntry{
		Seq:       m.Seq,
		Kind:      m.Kind,
		BaseSeq:   m.BaseSeq,
		CreatedAt: m.CreatedAt,
		Files:     len(m.Files),
		Bytes:     r.Bytes,
		Parts:     r.Parts,
	}
}

// TarName is the tar entry name for an absolute path: the path without its
// leading slash, as tar itself stores absolute paths.
func TarName(path string) string { return strings.TrimPrefix(path, "/") }

// Pack builds the save's tar stream, compresses and splits it, and uploads
// every part through up, in order.
func Pack(ctx context.Context, s Save, up Uploader, opt Options) (_ *Result, err error) {
	partSize := opt.PartSize
	if partSize == 0 {
		partSize = DefaultPartSize
	}
	if partSize < 0 || partSize > proto.PartSize {
		return nil, fmt.Errorf("part size %d outside 1..%d", partSize, proto.PartSize)
	}
	switch s.Kind {
	case proto.SaveBase, proto.SaveDelta, proto.SaveEmergency:
	default:
		return nil, fmt.Errorf("unknown save kind %q", s.Kind)
	}
	if s.Seq <= 0 {
		return nil, fmt.Errorf("sequence %d is not positive", s.Seq)
	}

	m, dropped := prepare(s)
	sp := &splitter{ctx: ctx, up: up, kind: s.Kind, seq: s.Seq, size: int(partSize)}
	zw, err := zstd.NewWriter(sp,
		zstd.WithEncoderLevel(zstd.SpeedDefault),
		zstd.WithEncoderConcurrency(1),
		zstd.WithLowerEncoderMem(true))
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			sp.err = errAborted
			// The splitter refuses further writes, so this only frees the
			// encoder; its error is the one just set.
			_ = zw.Close()
		}
	}()
	tw := tar.NewWriter(zw)
	p := &packer{
		ctx:  ctx,
		tw:   tw,
		buf:  make([]byte, 32<<10),
		late: make(map[string]bool),
		lim:  newLimiter(opt.BytesPerSecond),
	}
	if err := writeJSON(tw, ManifestName, s.CreatedAt, &m); err != nil {
		return nil, err
	}
	for _, e := range s.Files {
		if dropped[e.Path] {
			continue
		}
		if err := p.entry(e); err != nil {
			return nil, fmt.Errorf("pack %s: %w", e.Path, err)
		}
	}
	final := m
	if len(p.lateOrder) > 0 {
		final = withLate(m, p.lateOrder)
		if err := writeJSON(tw, FinalManifestName, s.CreatedAt, &final); err != nil {
			return nil, err
		}
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	if err := sp.close(); err != nil {
		return nil, err
	}
	return &Result{Manifest: final, Parts: sp.parts, Bytes: sp.total}, nil
}

var errAborted = errors.New("save aborted")

// prepare finds files that changed since the walk, which a cheap stat
// catches before the manifest is written, and builds the manifest without
// them. It returns the paths to leave out rather than a filtered copy of
// Files, which for a base save of a large home folder is tens of megabytes.
func prepare(s Save) (proto.SaveManifest, map[string]bool) {
	changed := make(map[string]bool, len(s.ChangedDuringSave))
	order := slices.Clone(s.ChangedDuringSave)
	for _, p := range order {
		changed[p] = true
	}
	m := proto.SaveManifest{
		Seq:       s.Seq,
		BaseSeq:   s.BaseSeq,
		Kind:      s.Kind,
		Sprite:    s.Sprite,
		CreatedAt: s.CreatedAt,
		Files:     make([]proto.FileEntry, 0, len(s.Files)),
		Deletions: nonNil(s.Deletions),
		Skipped:   nonNil(s.Skipped),
	}
	for _, e := range s.Files {
		if changed[e.Path] {
			continue
		}
		drop := false
		switch e.Type {
		case proto.TypeFile:
			drop = !unchangedOnDisk(e)
		case proto.TypeHardlink:
			drop = changed[e.Link]
		}
		if drop {
			changed[e.Path] = true
			order = append(order, e.Path)
			continue
		}
		m.Files = append(m.Files, e.FileEntry)
		if len(e.Redacted) > 0 {
			m.Redacted = append(m.Redacted, proto.Skipped{Path: e.Path, Reason: saveset.SecretReason(e.Redacted)})
		}
	}
	m.ChangedDuringSave = nonNil(order)
	return m, changed
}

func unchangedOnDisk(e saveset.Entry) bool {
	fi, err := os.Lstat(e.Path)
	return err == nil && fi.Mode().IsRegular() && fi.Size() == e.SrcSize && fi.ModTime().Equal(e.MTime)
}

func nonNil[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}

func withLate(m proto.SaveManifest, late []string) proto.SaveManifest {
	drop := make(map[string]bool, len(late))
	for _, p := range late {
		drop[p] = true
	}
	out := m
	out.Files = slices.DeleteFunc(slices.Clone(m.Files), func(f proto.FileEntry) bool { return drop[f.Path] })
	out.Redacted = slices.DeleteFunc(slices.Clone(m.Redacted), func(r proto.Skipped) bool { return drop[r.Path] })
	out.ChangedDuringSave = append(slices.Clone(m.ChangedDuringSave), late...)
	return out
}

// writeJSON encodes v twice, once to size the tar header and once into the
// stream, so a manifest of a large tree is never held as one byte slice.
func writeJSON(tw *tar.Writer, name string, mtime time.Time, v any) error {
	var n countWriter
	if err := json.NewEncoder(&n).Encode(v); err != nil {
		return err
	}
	hdr := &tar.Header{
		Typeflag: tar.TypeReg,
		Name:     name,
		Mode:     0o600,
		Size:     int64(n),
		ModTime:  mtime,
		Format:   tar.FormatPAX,
	}
	if err := tw.WriteHeader(hdr); err != nil {
		return err
	}
	return json.NewEncoder(tw).Encode(v)
}

type countWriter int64

func (c *countWriter) Write(p []byte) (int, error) {
	*c += countWriter(len(p))
	return len(p), nil
}

func header(e saveset.Entry) *tar.Header {
	h := &tar.Header{
		Name:    TarName(e.Path),
		Mode:    int64(e.Mode),
		ModTime: e.MTime,
		Uid:     e.UID,
		Gid:     e.GID,
		Format:  tar.FormatPAX,
	}
	switch e.Type {
	case proto.TypeDir:
		h.Typeflag = tar.TypeDir
		h.Name += "/"
	case proto.TypeSymlink:
		h.Typeflag = tar.TypeSymlink
		h.Linkname = e.Link
	case proto.TypeHardlink:
		h.Typeflag = tar.TypeLink
		h.Linkname = TarName(e.Link)
	default:
		h.Typeflag = tar.TypeReg
		h.Size = e.Size
	}
	return h
}

type packer struct {
	ctx       context.Context
	tw        *tar.Writer
	buf       []byte
	zeros     []byte
	late      map[string]bool
	lateOrder []string
	lim       *limiter
}

func (p *packer) markLate(path string) {
	p.late[path] = true
	p.lateOrder = append(p.lateOrder, path)
}

func (p *packer) entry(e saveset.Entry) error {
	switch e.Type {
	case proto.TypeDir, proto.TypeSymlink:
		return p.tw.WriteHeader(header(e))
	case proto.TypeHardlink:
		if p.late[e.Link] {
			p.markLate(e.Path)
			return nil
		}
		return p.tw.WriteHeader(header(e))
	case proto.TypeFile:
		return p.file(e)
	}
	return fmt.Errorf("unknown entry type %q", e.Type)
}

// file streams one regular file into the tar. A file that changed since the
// walk is marked late rather than failing the save; only errors from the
// output side (compression, upload, cancellation) are returned.
func (p *packer) file(e saveset.Entry) error {
	f, err := os.Open(e.Path)
	if err != nil {
		p.markLate(e.Path)
		return nil
	}
	defer f.Close()
	before, err := f.Stat()
	if err != nil || before.Size() != e.SrcSize || !before.ModTime().Equal(e.MTime) {
		p.markLate(e.Path)
		return nil
	}
	if err := p.tw.WriteHeader(header(e)); err != nil {
		return err
	}
	src := saveset.Content(e.Transform, &limitedReader{ctx: p.ctx, r: f, l: p.lim})
	h := sha256.New()
	var n int64
	var srcErr error
	for n < e.Size {
		if err := p.ctx.Err(); err != nil {
			return err
		}
		want := min(int64(len(p.buf)), e.Size-n)
		k, rerr := src.Read(p.buf[:want])
		if k > 0 {
			h.Write(p.buf[:k])
			if _, err := p.tw.Write(p.buf[:k]); err != nil {
				return err
			}
			n += int64(k)
		}
		if rerr != nil {
			if err := p.ctx.Err(); err != nil {
				return err
			}
			srcErr = rerr
			break
		}
	}
	ok := n == e.Size && (srcErr == nil || errors.Is(srcErr, io.EOF))
	if n < e.Size {
		if err := p.pad(e.Size - n); err != nil {
			return err
		}
	}
	if ok {
		var one [1]byte
		_, extra := io.ReadFull(src, one[:])
		ok = errors.Is(extra, io.EOF)
	}
	after, err := f.Stat()
	ok = ok && err == nil && after.Size() == before.Size() && after.ModTime().Equal(before.ModTime()) &&
		hex.EncodeToString(h.Sum(nil)) == e.SHA256
	if !ok {
		p.markLate(e.Path)
	}
	return nil
}

// pad fills the rest of a tar entry whose file shrank while it was read. The
// entry is marked late, so restore never applies these bytes.
func (p *packer) pad(n int64) error {
	if p.zeros == nil {
		p.zeros = make([]byte, len(p.buf))
	}
	for n > 0 {
		k := min(n, int64(len(p.zeros)))
		if _, err := p.tw.Write(p.zeros[:k]); err != nil {
			return err
		}
		n -= k
	}
	return nil
}

// splitter cuts the compressed stream into parts and uploads each as soon as
// it is full and more data follows. Holding back a full buffer until then is
// what tells a single-part delta (00000002.tar.zst) from a split one.
type splitter struct {
	ctx   context.Context
	up    Uploader
	kind  proto.SaveKind
	seq   int64
	size  int
	buf   []byte
	parts []proto.Part
	total int64
	err   error
}

func (s *splitter) Write(p []byte) (int, error) {
	if s.err != nil {
		return 0, s.err
	}
	written := 0
	for len(p) > 0 {
		if len(s.buf) == s.size {
			if err := s.flush(false); err != nil {
				s.err = err
				return written, err
			}
		}
		k := min(s.size-len(s.buf), len(p))
		s.grow(k)
		s.buf = append(s.buf, p[:k]...)
		p = p[k:]
		written += k
	}
	return written, nil
}

// grow makes room for k more bytes without ever holding more than one part,
// and without reserving a whole part for a small delta.
func (s *splitter) grow(k int) {
	need := len(s.buf) + k
	if need <= cap(s.buf) {
		return
	}
	c := min(max(2*cap(s.buf), need, 64<<10), s.size)
	nb := make([]byte, len(s.buf), c)
	copy(nb, s.buf)
	s.buf = nb
}

func (s *splitter) flush(last bool) error {
	n := len(s.parts) + 1
	var name string
	if last {
		name = PartName(s.kind, s.seq, n, n)
	} else {
		// At least one more part follows this one.
		name = PartName(s.kind, s.seq, n, n+1)
	}
	sum := sha256.Sum256(s.buf)
	hexSum := hex.EncodeToString(sum[:])
	id, err := s.up.UploadPart(s.ctx, name, s.buf, hexSum)
	if err != nil {
		return fmt.Errorf("upload %s: %w", name, err)
	}
	s.parts = append(s.parts, proto.Part{BoxFileID: id, Name: name, Bytes: int64(len(s.buf)), SHA256: hexSum})
	s.total += int64(len(s.buf))
	s.buf = s.buf[:0]
	return nil
}

func (s *splitter) close() error {
	if s.err != nil {
		return s.err
	}
	if len(s.buf) > 0 || len(s.parts) == 0 {
		return s.flush(true)
	}
	return nil
}

// limiter paces file reads to a byte rate over the whole save.
type limiter struct {
	rate  int64
	start time.Time
	n     int64
}

func newLimiter(rate int64) *limiter {
	if rate <= 0 {
		return nil
	}
	return &limiter{rate: rate, start: time.Now()}
}

func (l *limiter) wait(ctx context.Context, n int) error {
	if l == nil {
		return nil
	}
	l.n += int64(n)
	due := l.start.Add(time.Duration(float64(l.n) / float64(l.rate) * float64(time.Second)))
	d := time.Until(due)
	if d <= 0 {
		return nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

type limitedReader struct {
	ctx context.Context
	r   io.Reader
	l   *limiter
}

func (r *limitedReader) Read(p []byte) (int, error) {
	n, err := r.r.Read(p)
	if n > 0 {
		if werr := r.l.wait(r.ctx, n); werr != nil {
			return n, werr
		}
	}
	return n, err
}
