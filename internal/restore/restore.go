// Package restore rebuilds a Sprite's files from its saves (F9 AC2): the
// newest base save, then every delta in sequence, stopping at a gap. Every
// part is checked against its SHA-256 before it is decompressed and every
// file against the manifest before it replaces anything on disk.
//
// All writes go through os.Root, so no tar entry, deletion or symlink in a
// save can reach outside the restore roots.
package restore

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/klauspost/compress/zstd"

	"github.com/winsznx/understudy/internal/pack"
	"github.com/winsznx/understudy/internal/proto"
	"github.com/winsznx/understudy/internal/saveset"
)

// Source fetches one part of a save by its name in the index.
type Source interface {
	OpenPart(ctx context.Context, name string) (io.ReadCloser, error)
}

// Root maps a save-set root to the folder it is restored into. On a standby
// From and To are the same path; tests restore into a temporary folder.
type Root struct {
	From string
	To   string
}

// Options control a restore.
type Options struct {
	// Roots are the only places a save may write to. Nil means the default
	// save-set roots, each restored in place.
	Roots []Root
	// Until stops after this sequence number. Zero means the newest save.
	Until int64
	// VerifyOnly checks every part and every file without writing.
	VerifyOnly bool
	// Chown sets each path's owner from the manifest. It is on regardless
	// when the restore runs as root (E20).
	Chown bool
	// Progress, if set, is called after each entry.
	Progress func(Progress)
}

// Progress is how far a restore has got, for the board's "restoring files
// (1,204 of 1,904)".
type Progress struct {
	Seq        int64
	FilesDone  int
	FilesTotal int
	BytesDone  int64
	BytesTotal int64
}

// Result describes what a restore did, including when it stopped early.
type Result struct {
	// LastSeq is the last save applied in full; zero if none was.
	LastSeq int64
	Applied []int64
	// Files counts the manifest entries applied or verified.
	Files int
	// Unchanged counts files already on disk with the right SHA-256, which
	// were left in place.
	Unchanged int
	// ChangedDuringSave lists files the applied saves left out because they
	// changed while being saved.
	ChangedDuringSave []string
}

var (
	// ErrUnsafePath rejects a tar entry, link target or deletion that
	// contains "..", or lies outside the restore roots.
	ErrUnsafePath = errors.New("unsafe path")
	// ErrPartChecksum means a part's bytes don't match its SHA-256.
	ErrPartChecksum = errors.New("part does not match its SHA-256")
	// ErrFileChecksum means a file's bytes don't match its manifest SHA-256.
	ErrFileChecksum = errors.New("file does not match its SHA-256")
)

// Restore applies the saves of idx that Plan selects. When the sequence has
// a gap it applies the saves before it and returns their Result with a
// *GapError, which the caller shows instead of failing (E17). After any
// other error, Result says how far the restore got; running it again is
// safe, because files that already match are left alone (15.6).
func Restore(ctx context.Context, idx proto.SaveIndex, src Source, opt Options) (*Result, error) {
	plan, gap, err := Plan(idx, opt.Until)
	if err != nil {
		return nil, err
	}
	r, err := newRestorer(opt, plan)
	if err != nil {
		return nil, err
	}
	defer r.close()
	for _, s := range plan {
		if err := r.apply(ctx, src, s); err != nil {
			return &r.res, fmt.Errorf("save #%d: %w", s.Seq, err)
		}
		r.res.LastSeq = s.Seq
		r.res.Applied = append(r.res.Applied, s.Seq)
	}
	if err := r.finish(); err != nil {
		return &r.res, err
	}
	if gap != nil {
		return &r.res, gap
	}
	return &r.res, nil
}

type mappedRoot struct {
	from string
	to   string
	dir  *os.Root
}

// loc is a path inside one restore root.
type loc struct {
	root int
	rel  string
}

type restorer struct {
	opt    Options
	chown  bool
	roots  []mappedRoot
	res    Result
	buf    []byte
	tmpN   int
	dirs   map[loc]proto.FileEntry
	dirSeq []loc
	// touched holds the mtime a folder had before the restore first changed
	// its contents, so folders no save mentions keep their time.
	touched map[loc]time.Time

	filesDone  int
	filesTotal int
	bytesDone  int64
	bytesTotal int64
}

func newRestorer(opt Options, plan []proto.IndexEntry) (*restorer, error) {
	r := &restorer{
		opt:     opt,
		chown:   opt.Chown || os.Geteuid() == 0,
		buf:     make([]byte, 64<<10),
		dirs:    make(map[loc]proto.FileEntry),
		touched: make(map[loc]time.Time),
	}
	roots := opt.Roots
	if roots == nil {
		for _, p := range saveset.DefaultRoots(saveset.DefaultHome) {
			roots = append(roots, Root{From: p, To: p})
		}
	}
	for _, rt := range roots {
		if !path.IsAbs(rt.From) || !filepath.IsAbs(rt.To) {
			r.close()
			return nil, fmt.Errorf("restore root %q -> %q must be absolute", rt.From, rt.To)
		}
		m := mappedRoot{from: path.Clean(rt.From), to: filepath.Clean(rt.To)}
		if !opt.VerifyOnly {
			if err := os.MkdirAll(m.to, 0o755); err != nil {
				r.close()
				return nil, err
			}
			dir, err := os.OpenRoot(m.to)
			if err != nil {
				r.close()
				return nil, err
			}
			m.dir = dir
		}
		r.roots = append(r.roots, m)
	}
	for _, s := range plan {
		r.filesTotal += s.Files
		for _, p := range s.Parts {
			r.bytesTotal += p.Bytes
		}
	}
	return r, nil
}

func (r *restorer) close() {
	for _, m := range r.roots {
		if m.dir != nil {
			m.dir.Close()
		}
	}
}

func (r *restorer) progress(seq int64) {
	if r.opt.Progress == nil {
		return
	}
	r.opt.Progress(Progress{
		Seq:        seq,
		FilesDone:  r.filesDone,
		FilesTotal: r.filesTotal,
		BytesDone:  r.bytesDone,
		BytesTotal: r.bytesTotal,
	})
}

// locate checks a path from a save and finds its restore root. It returns
// the cleaned absolute path the manifest is keyed by.
func (r *restorer) locate(name string) (string, loc, error) {
	if name == "" || strings.ContainsRune(name, 0) {
		return "", loc{}, fmt.Errorf("%w: %q", ErrUnsafePath, name)
	}
	p := name
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	if slices.Contains(strings.Split(p, "/"), "..") {
		return "", loc{}, fmt.Errorf("%w: %q has a .. element", ErrUnsafePath, name)
	}
	p = path.Clean(p)
	for i, m := range r.roots {
		if rel, ok := strings.CutPrefix(p, m.from+"/"); ok {
			return p, loc{root: i, rel: filepath.FromSlash(rel)}, nil
		}
	}
	return "", loc{}, fmt.Errorf("%w: %q is outside the restore roots", ErrUnsafePath, name)
}

func (r *restorer) dir(l loc) *os.Root { return r.roots[l.root].dir }

func parentOf(l loc) loc { return loc{root: l.root, rel: filepath.Dir(l.rel)} }

// touch records a folder's mtime before the restore first changes it.
func (r *restorer) touch(dir loc) {
	if _, ok := r.touched[dir]; ok {
		return
	}
	if fi, err := r.dir(dir).Lstat(dir.rel); err == nil && fi.IsDir() {
		r.touched[dir] = fi.ModTime()
	}
}

func (r *restorer) ensureParent(l loc) error {
	parent := parentOf(l)
	if parent.rel == "." {
		return nil
	}
	if fi, err := r.dir(parent).Lstat(parent.rel); err == nil && fi.IsDir() {
		return nil
	}
	r.touch(parentOf(parent))
	return r.dir(parent).MkdirAll(parent.rel, 0o700)
}

// removeExisting clears whatever is at l so another type can take its place.
func (r *restorer) removeExisting(l loc) error {
	r.touch(parentOf(l))
	return r.dir(l).RemoveAll(l.rel)
}

func (r *restorer) apply(ctx context.Context, src Source, s proto.IndexEntry) error {
	pr := &partReader{ctx: ctx, src: src, parts: s.Parts, onPart: func(n int64) { r.bytesDone += n }}
	dec, err := zstd.NewReader(pr, zstd.WithDecoderConcurrency(1), zstd.WithDecoderLowmem(true))
	if err != nil {
		return err
	}
	defer dec.Close()
	tr := tar.NewReader(dec)

	hdr, err := tr.Next()
	if err != nil {
		return fmt.Errorf("read manifest: %w", err)
	}
	if hdr.Name != pack.ManifestName {
		return fmt.Errorf("first entry is %q, want %s", hdr.Name, pack.ManifestName)
	}
	var m proto.SaveManifest
	if err := json.NewDecoder(tr).Decode(&m); err != nil {
		return fmt.Errorf("read manifest: %w", err)
	}
	if m.Seq != s.Seq {
		return fmt.Errorf("manifest is for save #%d", m.Seq)
	}
	r.filesTotal += len(m.Files) - s.Files

	paths := make([]string, len(m.Files))
	byPath := make(map[string]int, len(m.Files))
	for i, f := range m.Files {
		p, _, err := r.locate(f.Path)
		if err != nil {
			return err
		}
		if f.Type == proto.TypeHardlink {
			if _, _, err := r.locate(f.Link); err != nil {
				return err
			}
		}
		paths[i] = p
		byPath[p] = i
	}
	for _, d := range m.Deletions {
		_, l, err := r.locate(d)
		if err != nil {
			return err
		}
		if r.opt.VerifyOnly {
			continue
		}
		if err := r.removeExisting(l); err != nil && !errors.Is(err, syscall.ENOTDIR) {
			return fmt.Errorf("delete %s: %w", d, err)
		}
	}

	seen := make(map[string]bool, len(m.Files))
	var mismatched []string
	var final *proto.SaveManifest
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		if hdr.Name == pack.FinalManifestName {
			final = &proto.SaveManifest{}
			if err := json.NewDecoder(tr).Decode(final); err != nil {
				return fmt.Errorf("read final manifest: %w", err)
			}
			continue
		}
		p, l, err := r.locate(hdr.Name)
		if err != nil {
			return err
		}
		i, ok := byPath[p]
		if !ok {
			return fmt.Errorf("tar entry %s is not in the manifest", p)
		}
		if seen[p] {
			return fmt.Errorf("tar entry %s appears twice", p)
		}
		seen[p] = true
		fe := m.Files[i]
		if err := checkHeader(hdr, fe); err != nil {
			return fmt.Errorf("%s: %w", p, err)
		}
		ok, err = r.entry(tr, fe, l)
		if err != nil {
			return fmt.Errorf("%s: %w", p, err)
		}
		if !ok {
			mismatched = append(mismatched, p)
		}
		r.filesDone++
		r.res.Files++
		r.progress(s.Seq)
	}
	// Read to the end of the stream so every part is fetched and checked,
	// even one that holds only the end of the compressed data.
	if _, err := io.CopyBuffer(io.Discard, dec, r.buf); err != nil {
		return err
	}

	changed := m.ChangedDuringSave
	if final != nil {
		if final.Seq != m.Seq {
			return fmt.Errorf("final manifest is for save #%d", final.Seq)
		}
		changed = final.ChangedDuringSave
	}
	left := make(map[string]bool, len(changed))
	for _, c := range changed {
		left[path.Clean("/"+strings.TrimPrefix(c, "/"))] = true
	}
	for _, p := range mismatched {
		if !left[p] {
			return fmt.Errorf("%s: %w", p, ErrFileChecksum)
		}
	}
	for _, p := range paths {
		if !seen[p] && !left[p] {
			return fmt.Errorf("%s is in the manifest but not in the save", p)
		}
	}
	r.res.ChangedDuringSave = append(r.res.ChangedDuringSave, changed...)
	return nil
}

var tarTypes = map[proto.FileType]byte{
	proto.TypeFile:     tar.TypeReg,
	proto.TypeDir:      tar.TypeDir,
	proto.TypeSymlink:  tar.TypeSymlink,
	proto.TypeHardlink: tar.TypeLink,
}

func checkHeader(hdr *tar.Header, fe proto.FileEntry) error {
	flag, ok := tarTypes[fe.Type]
	if !ok {
		return fmt.Errorf("unknown type %q", fe.Type)
	}
	if hdr.Typeflag != flag {
		return fmt.Errorf("tar type %q does not match manifest type %s", hdr.Typeflag, fe.Type)
	}
	switch fe.Type {
	case proto.TypeFile:
		if hdr.Size != fe.Size {
			return fmt.Errorf("tar size %d does not match manifest size %d", hdr.Size, fe.Size)
		}
	case proto.TypeSymlink:
		if hdr.Linkname != fe.Link {
			return errors.New("symlink target does not match the manifest")
		}
	case proto.TypeHardlink:
		if path.Clean("/"+strings.TrimPrefix(hdr.Linkname, "/")) != path.Clean(fe.Link) {
			return errors.New("hardlink target does not match the manifest")
		}
	}
	return nil
}

// entry applies one tar entry. It reports false when a file's bytes don't
// match the manifest; the caller decides whether the save explains that.
func (r *restorer) entry(tr io.Reader, fe proto.FileEntry, l loc) (bool, error) {
	if fe.Type == proto.TypeFile {
		return r.file(tr, fe, l)
	}
	if r.opt.VerifyOnly {
		return true, nil
	}
	switch fe.Type {
	case proto.TypeDir:
		return true, r.mkdir(fe, l)
	case proto.TypeSymlink:
		return true, r.symlink(fe, l)
	default:
		return true, r.hardlink(fe, l)
	}
}

func (r *restorer) file(tr io.Reader, fe proto.FileEntry, l loc) (bool, error) {
	if r.opt.VerifyOnly {
		h := sha256.New()
		if _, err := io.CopyBuffer(h, tr, r.buf); err != nil {
			return false, err
		}
		return hex.EncodeToString(h.Sum(nil)) == fe.SHA256, nil
	}
	root := r.dir(l)
	if fi, err := root.Lstat(l.rel); err == nil && fi.Mode().IsRegular() && fi.Size() == fe.Size {
		if sum, err := r.hashFile(root, l.rel); err == nil && sum == fe.SHA256 {
			r.res.Unchanged++
			return true, r.setMeta(root, l.rel, fe)
		}
	}
	if err := r.ensureParent(l); err != nil {
		return false, err
	}
	r.touch(parentOf(l))
	tmp, f, err := r.createTemp(root, filepath.Dir(l.rel))
	if err != nil {
		return false, err
	}
	h := sha256.New()
	_, err = io.CopyBuffer(io.MultiWriter(f, h), tr, r.buf)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil && hex.EncodeToString(h.Sum(nil)) != fe.SHA256 {
		return false, removeTemp(root, tmp)
	}
	if err == nil {
		err = r.setMeta(root, tmp, fe)
	}
	if err == nil {
		if fi, lerr := root.Lstat(l.rel); lerr == nil && fi.IsDir() {
			err = root.RemoveAll(l.rel)
		}
	}
	if err == nil {
		err = root.Rename(tmp, l.rel)
	}
	if err != nil {
		return false, errors.Join(err, removeTemp(root, tmp))
	}
	return true, nil
}

func removeTemp(root *os.Root, tmp string) error {
	if err := root.Remove(tmp); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

func (r *restorer) hashFile(root *os.Root, rel string) (string, error) {
	f, err := root.Open(rel)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.CopyBuffer(h, f, r.buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// createTemp makes a new file next to its final name, so the rename that
// puts it in place stays on one filesystem and is atomic.
func (r *restorer) createTemp(root *os.Root, dir string) (string, *os.File, error) {
	for range 100 {
		r.tmpN++
		name := filepath.Join(dir, fmt.Sprintf(".understudy-restore-%d", r.tmpN))
		f, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if errors.Is(err, fs.ErrExist) {
			continue
		}
		return name, f, err
	}
	return "", nil, fmt.Errorf("no free temporary name in %s", dir)
}

// setMeta applies owner, then mode, then times: chown clears setuid and
// setgid bits, and chmod would not change the mtime but writes would.
func (r *restorer) setMeta(root *os.Root, rel string, fe proto.FileEntry) error {
	if r.chown {
		if err := root.Lchown(rel, fe.UID, fe.GID); err != nil {
			return err
		}
	}
	if err := root.Chmod(rel, saveset.FileMode(fe.Mode)); err != nil {
		return err
	}
	return root.Chtimes(rel, time.Time{}, fe.MTime)
}

// mkdir creates the folder now and leaves its mode and times to finish, so
// a read-only folder can still be filled by the saves that follow.
func (r *restorer) mkdir(fe proto.FileEntry, l loc) error {
	root := r.dir(l)
	fi, err := root.Lstat(l.rel)
	switch {
	case err == nil && fi.IsDir():
	case err == nil:
		if err := r.removeExisting(l); err != nil {
			return err
		}
		fallthrough
	case errors.Is(err, fs.ErrNotExist):
		if err := r.ensureParent(l); err != nil {
			return err
		}
		r.touch(parentOf(l))
		if err := root.Mkdir(l.rel, 0o700); err != nil {
			return err
		}
	default:
		return err
	}
	if _, ok := r.dirs[l]; !ok {
		r.dirSeq = append(r.dirSeq, l)
	}
	r.dirs[l] = fe
	return nil
}

func (r *restorer) symlink(fe proto.FileEntry, l loc) error {
	root := r.dir(l)
	fi, err := root.Lstat(l.rel)
	switch {
	case err == nil && fi.Mode()&fs.ModeSymlink != 0:
		if target, rerr := root.Readlink(l.rel); rerr == nil && target == fe.Link {
			return r.lchown(root, l.rel, fe)
		}
		fallthrough
	case err == nil:
		if err := r.removeExisting(l); err != nil {
			return err
		}
	case errors.Is(err, fs.ErrNotExist):
		if err := r.ensureParent(l); err != nil {
			return err
		}
	default:
		return err
	}
	r.touch(parentOf(l))
	if err := root.Symlink(fe.Link, l.rel); err != nil {
		return err
	}
	return r.lchown(root, l.rel, fe)
}

func (r *restorer) lchown(root *os.Root, rel string, fe proto.FileEntry) error {
	if !r.chown {
		return nil
	}
	return root.Lchown(rel, fe.UID, fe.GID)
}

func (r *restorer) hardlink(fe proto.FileEntry, l loc) error {
	_, target, err := r.locate(fe.Link)
	if err != nil {
		return err
	}
	if target.root != l.root {
		return fmt.Errorf("hardlink to %s crosses restore roots", fe.Link)
	}
	root := r.dir(l)
	tfi, err := root.Lstat(target.rel)
	if err != nil {
		return fmt.Errorf("hardlink target: %w", err)
	}
	fi, err := root.Lstat(l.rel)
	switch {
	case err == nil && os.SameFile(fi, tfi):
		return nil
	case err == nil:
		if err := r.removeExisting(l); err != nil {
			return err
		}
	case errors.Is(err, fs.ErrNotExist):
		if err := r.ensureParent(l); err != nil {
			return err
		}
	default:
		return err
	}
	r.touch(parentOf(l))
	return root.Link(target.rel, l.rel)
}

// finish applies folder owners, modes and times last, after every write
// into those folders is done. A path that a later save turned into
// something other than a folder, or deleted, is left alone.
func (r *restorer) finish() error {
	if r.opt.VerifyOnly {
		return nil
	}
	isDir := func(l loc) bool {
		fi, err := r.dir(l).Lstat(l.rel)
		return err == nil && fi.IsDir()
	}
	for _, l := range r.dirSeq {
		if !isDir(l) {
			continue
		}
		if err := r.setMeta(r.dir(l), l.rel, r.dirs[l]); err != nil {
			return fmt.Errorf("folder %s: %w", l.rel, err)
		}
	}
	for l, mtime := range r.touched {
		if _, ok := r.dirs[l]; ok || !isDir(l) {
			continue
		}
		if err := r.dir(l).Chtimes(l.rel, time.Time{}, mtime); err != nil {
			return fmt.Errorf("folder %s: %w", l.rel, err)
		}
	}
	return nil
}

// partReader joins a save's parts into one stream. Each part is read whole
// and checked before any of its bytes are passed on, so a corrupt part is
// never decompressed; only one part is held at a time.
type partReader struct {
	ctx    context.Context
	src    Source
	parts  []proto.Part
	next   int
	data   []byte
	cur    bytes.Reader
	onPart func(int64)
}

func (p *partReader) Read(b []byte) (int, error) {
	for p.cur.Len() == 0 {
		if p.next == len(p.parts) {
			return 0, io.EOF
		}
		if err := p.load(p.parts[p.next]); err != nil {
			return 0, err
		}
		p.next++
	}
	return p.cur.Read(b)
}

func (p *partReader) load(part proto.Part) error {
	if part.Bytes <= 0 || part.Bytes > proto.PartSize {
		return fmt.Errorf("part %s: size %d outside 1..%d", part.Name, part.Bytes, proto.PartSize)
	}
	rc, err := p.src.OpenPart(p.ctx, part.Name)
	if err != nil {
		return fmt.Errorf("part %s: %w", part.Name, err)
	}
	defer rc.Close()
	if int64(cap(p.data)) < part.Bytes {
		p.data = make([]byte, part.Bytes)
	}
	p.data = p.data[:part.Bytes]
	if _, err := io.ReadFull(rc, p.data); err != nil {
		return fmt.Errorf("part %s: %w", part.Name, err)
	}
	var one [1]byte
	switch _, err := io.ReadFull(rc, one[:]); {
	case err == nil:
		return fmt.Errorf("part %s is longer than %d bytes", part.Name, part.Bytes)
	case !errors.Is(err, io.EOF):
		return fmt.Errorf("part %s: %w", part.Name, err)
	}
	sum := sha256.Sum256(p.data)
	if hex.EncodeToString(sum[:]) != part.SHA256 {
		return fmt.Errorf("part %s: %w", part.Name, ErrPartChecksum)
	}
	p.cur.Reset(p.data)
	p.onPart(part.Bytes)
	return nil
}
