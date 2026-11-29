package saveset

import (
	"encoding/json"
	"fmt"
	"io"
	"path/filepath"
	"strings"

	"github.com/winsznx/understudy/internal/proto"
)

const indexVersion = 1

// Entry is one saved path: the manifest entry plus what the walk needs to
// tell whether the file changed without reading it again.
type Entry struct {
	proto.FileEntry
	// SrcSize is the file's size on disk. It differs from Size when a
	// Transform rewrites the bytes.
	SrcSize   int64     `json:"src_size"`
	Transform Transform `json:"transform,omitempty"`
	// Redacted holds the pattern names removed from the saved bytes.
	Redacted []string `json:"redacted,omitempty"`
	// Racy marks a file modified so shortly before it was hashed that a write
	// in the same timestamp tick could leave size and mtime unchanged, so the
	// next walk hashes it again instead of trusting them.
	Racy bool `json:"racy,omitempty"`
}

// Index maps every saved path to its last known state, in walk order. Walk
// order matters: a directory comes before its contents and a hardlink's
// target before the link, which is the order restore must apply them in.
type Index struct {
	entries []Entry
	pos     map[string]int
}

// NewIndex builds an index from entries in walk order.
func NewIndex(entries []Entry) *Index {
	ix := &Index{pos: make(map[string]int, len(entries))}
	for _, e := range entries {
		ix.add(e)
	}
	return ix
}

func (ix *Index) add(e Entry) {
	if i, ok := ix.pos[e.Path]; ok {
		ix.entries[i] = e
		return
	}
	ix.pos[e.Path] = len(ix.entries)
	ix.entries = append(ix.entries, e)
}

// Len returns the number of entries. A nil index is empty.
func (ix *Index) Len() int {
	if ix == nil {
		return 0
	}
	return len(ix.entries)
}

// Entries returns the entries in walk order. The slice is shared with the
// index and must not be modified.
func (ix *Index) Entries() []Entry {
	if ix == nil {
		return nil
	}
	return ix.entries
}

// Get returns the entry for path.
func (ix *Index) Get(path string) (Entry, bool) {
	if ix == nil {
		return Entry{}, false
	}
	i, ok := ix.pos[path]
	if !ok {
		return Entry{}, false
	}
	return ix.entries[i], true
}

// subtree returns the entries strictly below dir, which walk order keeps
// contiguous after dir itself.
func (ix *Index) subtree(dir string) []Entry {
	if ix == nil {
		return nil
	}
	i, ok := ix.pos[dir]
	if !ok {
		return nil
	}
	prefix := dir + string(filepath.Separator)
	j := i + 1
	for j < len(ix.entries) && strings.HasPrefix(ix.entries[j].Path, prefix) {
		j++
	}
	return ix.entries[i+1 : j]
}

// Rollback returns a copy of ix in which each of paths has the state it had
// in prev, or is absent if prev did not have it. The caller uses it for
// files a save left out as changed during save, so the next Diff picks them
// up again (F4 AC7).
func (ix *Index) Rollback(prev *Index, paths []string) *Index {
	drop := make(map[string]bool, len(paths))
	for _, p := range paths {
		drop[p] = true
	}
	out := &Index{pos: make(map[string]int, ix.Len())}
	for _, e := range ix.Entries() {
		if !drop[e.Path] {
			out.add(e)
			continue
		}
		if old, ok := prev.Get(e.Path); ok {
			out.add(old)
		}
	}
	return out
}

// Save writes the index as JSON. The caller chooses where and when: during a
// disk stall the in-memory index is the only one, and nothing in this
// package writes to disk.
func (ix *Index) Save(w io.Writer) error {
	return json.NewEncoder(w).Encode(indexFile{Version: indexVersion, Entries: ix.Entries()})
}

// LoadIndex reads an index written by Save.
func LoadIndex(r io.Reader) (*Index, error) {
	var f indexFile
	if err := json.NewDecoder(r).Decode(&f); err != nil {
		return nil, fmt.Errorf("read index: %w", err)
	}
	if f.Version != indexVersion {
		return nil, fmt.Errorf("index version %d, want %d", f.Version, indexVersion)
	}
	return NewIndex(f.Entries), nil
}

// IndexPath is where the helper keeps the index for home.
func IndexPath(home string) string {
	return filepath.Join(home, ".understudy", "index.json")
}

type indexFile struct {
	Version int     `json:"version"`
	Entries []Entry `json:"entries"`
}

// Changes is what a delta save holds.
type Changes struct {
	// Files are new and changed entries in walk order.
	Files []Entry
	// Deletions are paths gone since prev. A deleted folder is listed once,
	// without its contents.
	Deletions []string
}

// Empty reports whether nothing changed.
func (c Changes) Empty() bool { return len(c.Files) == 0 && len(c.Deletions) == 0 }

// Diff compares a fresh walk with the previous index. With a nil prev every
// entry is new, which is what a base save holds.
func Diff(prev, cur *Index) Changes {
	var c Changes
	changedFiles := make(map[string]bool)
	for _, e := range cur.Entries() {
		old, ok := prev.Get(e.Path)
		changed := !ok || !sameEntry(old, e)
		// A changed target is restored by rename, which gives it a new inode,
		// so its hardlinks must be saved again to be linked to it.
		if e.Type == proto.TypeHardlink && changedFiles[e.Link] {
			changed = true
		}
		if !changed {
			continue
		}
		if e.Type == proto.TypeFile {
			changedFiles[e.Path] = true
		}
		c.Files = append(c.Files, e)
	}
	var lastDir string
	for _, e := range prev.Entries() {
		if _, ok := cur.Get(e.Path); ok {
			continue
		}
		if lastDir != "" && strings.HasPrefix(e.Path, lastDir+string(filepath.Separator)) {
			continue
		}
		c.Deletions = append(c.Deletions, e.Path)
		if e.Type == proto.TypeDir {
			lastDir = e.Path
		}
	}
	return c
}

func sameEntry(a, b Entry) bool {
	return a.Type == b.Type &&
		a.Size == b.Size &&
		a.Mode == b.Mode &&
		a.MTime.Equal(b.MTime) &&
		a.SHA256 == b.SHA256 &&
		a.Link == b.Link &&
		a.UID == b.UID &&
		a.GID == b.GID
}
