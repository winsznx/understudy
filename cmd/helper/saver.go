package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"sync"
	"time"

	"github.com/winsznx/understudy/internal/beat"
	"github.com/winsznx/understudy/internal/box"
	"github.com/winsznx/understudy/internal/pack"
	"github.com/winsznx/understudy/internal/proto"
	"github.com/winsznx/understudy/internal/retention"
	"github.com/winsznx/understudy/internal/saveset"
)

// saver owns the save chain: what was last saved, the Box index, and which
// kind the next save must be.
type saver struct {
	cfg    helperConfig
	set    *saveset.Set
	box    *box.Client
	keeper *beat.Client
	log    *slog.Logger

	mu         sync.Mutex
	prev       *saveset.Index
	index      proto.SaveIndex
	awakeSince time.Duration
	lastSave   *time.Time
	progress   *proto.SaveProgress
	gapPending bool
	folderIDs  map[string]string
	// unreported holds save records the keeper hasn't acknowledged. Posts
	// can fail right after a warm resume, before the network is back; a
	// lost record would leave the keeper thinking there's no save.
	unreported  []proto.SaveRecord
	saveRunning sync.Mutex
}

func newSaver(cfg helperConfig, set *saveset.Set, bx *box.Client, kc *beat.Client, log *slog.Logger) *saver {
	return &saver{cfg: cfg, set: set, box: bx, keeper: kc, log: log, folderIDs: map[string]string{}}
}

// load reads index.json from Box, which is the source of truth for sequence
// numbers, and the local file index if it matches the newest save. Without
// a matching local index the next save is a base save.
func (s *saver) load(ctx context.Context) error {
	item, err := s.box.FindPath(ctx, path.Join(s.cfg.BoxFolder, "index.json"))
	switch {
	case errors.Is(err, box.ErrNotFound):
		s.index = proto.SaveIndex{Sprite: s.cfg.Sprite, SpriteID: s.cfg.SpriteID}
	case err != nil:
		return fmt.Errorf("reading index.json from Box: %w", err)
	default:
		rc, err := s.box.Download(ctx, item.ID)
		if err != nil {
			return err
		}
		defer rc.Close()
		if err := json.NewDecoder(rc).Decode(&s.index); err != nil {
			return fmt.Errorf("index.json: %w", err)
		}
	}
	// Re-announce the newest save: a record lost before a restart would
	// otherwise leave the keeper with no save at all. The keeper ignores
	// records it already has.
	if last := s.lastEntry(); last != nil {
		s.unreported = append(s.unreported, proto.SaveRecord{
			Seq: last.Seq, Kind: last.Kind, BaseSeq: last.BaseSeq, StartedAt: last.CreatedAt,
			FinishedAt: last.CreatedAt, Files: last.Files, Bytes: last.Bytes, Parts: last.Parts,
		})
	}
	f, err := os.Open(saveset.IndexPath(s.cfg.Home))
	if err != nil {
		return nil
	}
	defer f.Close()
	idx, err := saveset.LoadIndex(f)
	if err != nil {
		return nil
	}
	if last := s.lastEntry(); last != nil && s.localSeq() == last.Seq {
		s.prev = idx
		s.lastSave = &last.CreatedAt
	}
	return nil
}

func (s *saver) lastEntry() *proto.IndexEntry {
	if len(s.index.Saves) == 0 {
		return nil
	}
	return &s.index.Saves[len(s.index.Saves)-1]
}

func (s *saver) localSeq() int64 {
	b, err := os.ReadFile(filepath.Join(s.cfg.Home, ".understudy", "index.seq"))
	if err != nil {
		return -1
	}
	var n int64
	_, _ = fmt.Sscan(string(b), &n)
	return n
}

func (s *saver) status() proto.SaveStatus {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := proto.SaveStatus{LastAt: s.lastSave, Progress: s.progress}
	if last := s.lastEntry(); last != nil {
		st.LastSeq = last.Seq
	}
	return st
}

// nextKind picks base or delta (F4 AC5, E17).
func (s *saver) nextKind(emergency bool) proto.SaveKind {
	if s.prev == nil || s.gapPending {
		return proto.SaveBase
	}
	var saves []retention.Save
	for _, e := range s.index.Saves {
		saves = append(saves, retention.Save{Seq: e.Seq, Kind: e.Kind, BaseSeq: e.BaseSeq, Status: retention.Complete, Bytes: e.Bytes})
	}
	if retention.MustBase(saves) || retention.BaseDue(s.awakeSince, retention.DeltaBytesSinceBase(saves)) {
		return proto.SaveBase
	}
	if emergency {
		return proto.SaveEmergency
	}
	return proto.SaveDelta
}

// awake records awake time between saves, for "a new base every 6 h of
// awake time": wall time across a sleep doesn't count.
func (s *saver) awake(d time.Duration) {
	s.mu.Lock()
	s.awakeSince += d
	s.mu.Unlock()
}

// save runs one save. It never writes to the watched Sprite's disk until
// the upload has finished, so it works while disk writes are stalled.
func (s *saver) save(ctx context.Context, emergency bool) error {
	s.saveRunning.Lock()
	defer s.saveRunning.Unlock()

	started := time.Now().UTC()
	walk, err := s.set.Walk(ctx, s.prev)
	if err != nil {
		return err
	}
	kind := s.nextKind(emergency)
	var files []saveset.Entry
	var deletions []string
	if kind == proto.SaveBase {
		files = walk.Index.Entries()
	} else {
		ch := saveset.Diff(s.prev, walk.Index)
		if ch.Empty() {
			return nil
		}
		files, deletions = ch.Files, ch.Deletions
	}

	seq := int64(1)
	baseSeq := int64(1)
	if last := s.lastEntry(); last != nil {
		seq = last.Seq + 1
		baseSeq = last.BaseSeq
	}
	if kind == proto.SaveBase {
		baseSeq = seq
	}
	if kind == proto.SaveBase {
		var total int64
		for _, f := range files {
			total += f.SrcSize
		}
		s.mu.Lock()
		s.progress = &proto.SaveProgress{FilesTotal: len(files), BytesTotal: total}
		s.mu.Unlock()
	}

	up := &uploader{s: s, ctx: ctx, kind: kind, files: len(files)}
	res, err := pack.Pack(ctx, pack.Save{
		Seq: seq, BaseSeq: baseSeq, Kind: kind, Sprite: s.cfg.Sprite, CreatedAt: started,
		Files: files, Deletions: deletions, Skipped: walk.Skipped, ChangedDuringSave: walk.Changing,
	}, up, pack.Options{})
	s.mu.Lock()
	s.progress = nil
	s.mu.Unlock()
	if err != nil {
		s.reportFailure(ctx, seq, kind, started, err)
		return err
	}

	entry := res.IndexEntry()
	s.mu.Lock()
	s.index.Saves = append(s.index.Saves, entry)
	s.index.UpdatedAt = time.Now().UTC()
	s.index.Sprite, s.index.SpriteID = s.cfg.Sprite, s.cfg.SpriteID
	snapshot := s.index
	s.mu.Unlock()

	if err := s.putIndex(ctx, snapshot); err != nil {
		s.mu.Lock()
		s.gapPending = true
		s.mu.Unlock()
		s.reportFailure(ctx, seq, kind, started, fmt.Errorf("updating index.json: %w", err))
		return err
	}

	next := walk.Index.Rollback(s.prev, res.ChangedDuringSave())
	finished := time.Now().UTC()
	s.mu.Lock()
	s.prev = next
	s.lastSave = &finished
	s.gapPending = false
	if kind == proto.SaveBase {
		s.awakeSince = 0
	}
	s.mu.Unlock()

	var redacted []proto.Skipped
	for _, f := range files {
		if len(f.Redacted) > 0 {
			redacted = append(redacted, proto.Skipped{Path: f.Path, Reason: "removed " + saveset.SecretReason(f.Redacted)})
		}
	}
	rec := proto.SaveRecord{
		Seq: seq, Kind: kind, BaseSeq: baseSeq, StartedAt: started, FinishedAt: finished,
		Files: len(files), Bytes: res.Bytes, Parts: res.Parts, Skipped: walk.Skipped, Redacted: redacted,
	}
	if err := s.keeper.PostSave(ctx, rec); err != nil {
		s.log.Warn("telling the keeper about a save failed; will retry", "seq", seq, "err", err)
		s.mu.Lock()
		s.unreported = append(s.unreported, rec)
		s.mu.Unlock()
	}
	if !emergency {
		s.writeLocalIndex(next, seq)
	}
	return nil
}

// flushUnreported resends save records the keeper missed, oldest first,
// and stops at the first that still fails.
func (s *saver) flushUnreported(ctx context.Context) {
	s.mu.Lock()
	pending := append([]proto.SaveRecord(nil), s.unreported...)
	s.mu.Unlock()
	sent := 0
	for _, rec := range pending {
		if err := s.keeper.PostSave(ctx, rec); err != nil {
			break
		}
		sent++
	}
	if sent == 0 {
		return
	}
	s.mu.Lock()
	s.unreported = s.unreported[sent:]
	s.mu.Unlock()
	s.log.Info("resent save records the keeper had missed", "count", sent)
}

func (s *saver) reportFailure(ctx context.Context, seq int64, kind proto.SaveKind, started time.Time, err error) {
	s.log.Warn("save failed", "seq", seq, "kind", kind, "err", err)
	rec := proto.SaveRecord{Seq: seq, Kind: kind, StartedAt: started, FinishedAt: time.Now().UTC(), Error: plainError(err)}
	if perr := s.keeper.PostSave(ctx, rec); perr != nil {
		s.log.Warn("telling the keeper about a failed save failed", "err", perr)
	}
}

func plainError(err error) string {
	type plainer interface{ Plain() string }
	var p plainer
	if errors.As(err, &p) {
		return p.Plain()
	}
	return err.Error()
}

func (s *saver) putIndex(ctx context.Context, idx proto.SaveIndex) error {
	data, err := json.MarshalIndent(idx, "", "  ")
	if err != nil {
		return err
	}
	folder, err := s.folder(ctx, s.cfg.BoxFolder)
	if err != nil {
		return err
	}
	_, err = s.box.Put(ctx, folder, "index.json", data)
	return err
}

func (s *saver) folder(ctx context.Context, p string) (string, error) {
	s.mu.Lock()
	id, ok := s.folderIDs[p]
	s.mu.Unlock()
	if ok {
		return id, nil
	}
	id, err := s.box.EnsureFolderPath(ctx, p)
	if err != nil {
		return "", err
	}
	s.mu.Lock()
	s.folderIDs[p] = id
	s.mu.Unlock()
	return id, nil
}

// writeLocalIndex saves the file index in a goroutine with a deadline, so a
// stalled disk delays only the next quick check, never a save.
func (s *saver) writeLocalIndex(idx *saveset.Index, seq int64) {
	go func() {
		dir := filepath.Join(s.cfg.Home, ".understudy")
		var buf bytes.Buffer
		if err := idx.Save(&buf); err != nil {
			return
		}
		tmp := saveset.IndexPath(s.cfg.Home) + ".tmp"
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return
		}
		if err := os.WriteFile(tmp, buf.Bytes(), 0o600); err != nil {
			return
		}
		if err := os.Rename(tmp, saveset.IndexPath(s.cfg.Home)); err != nil {
			return
		}
		_ = os.WriteFile(filepath.Join(dir, "index.seq"), []byte(fmt.Sprint(seq)), 0o600)
	}()
}

// uploader puts parts into saves/ in Box, creating base-NNN/ or NNN/
// subfolders for split saves.
type uploader struct {
	s     *saver
	ctx   context.Context
	kind  proto.SaveKind
	files int
}

func (u *uploader) UploadPart(ctx context.Context, name string, data []byte, sum string) (string, error) {
	full := savesPath(u.s.cfg.BoxFolder, name)
	folder, err := u.s.folder(ctx, path.Dir(full))
	if err != nil {
		return "", err
	}
	item, err := u.s.box.Put(ctx, folder, path.Base(full), data)
	if err != nil {
		return "", err
	}
	if u.kind == proto.SaveBase {
		u.s.mu.Lock()
		if u.s.progress != nil {
			u.s.progress.BytesDone += int64(len(data))
			if u.s.progress.BytesTotal > 0 {
				u.s.progress.FilesDone = int(int64(u.s.progress.FilesTotal) * u.s.progress.BytesDone / max(u.s.progress.BytesTotal, 1))
				u.s.progress.FilesDone = min(u.s.progress.FilesDone, u.s.progress.FilesTotal)
			}
		}
		u.s.mu.Unlock()
	}
	return item.ID, nil
}

// boxSource reads save parts from Box for restore.
type boxSource struct {
	box    *box.Client
	folder string
}

func (b boxSource) OpenPart(ctx context.Context, name string) (io.ReadCloser, error) {
	item, err := b.box.FindPath(ctx, savesPath(b.folder, name))
	if err != nil {
		return nil, fmt.Errorf("finding %s in Box: %w", name, err)
	}
	return b.box.Download(ctx, item.ID)
}
