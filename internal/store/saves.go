package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/winsznx/understudy/internal/proto"
	"github.com/winsznx/understudy/internal/retention"
)

// Save is one row of the save table.
type Save struct {
	SpriteID   int64
	Seq        int64
	Kind       proto.SaveKind
	BaseSeq    int64
	StartedAt  time.Time
	FinishedAt time.Time
	Files      int
	Bytes      int64
	Parts      []proto.Part
	Skipped    []proto.Skipped
	Status     retention.Status
}

func (sv Save) retention() retention.Save {
	return retention.Save{Seq: sv.Seq, Kind: sv.Kind, BaseSeq: sv.BaseSeq, Status: sv.Status, Bytes: sv.Bytes}
}

const saveColumns = `sprite_id, seq, kind, base_seq, started_at, finished_at, files, bytes, parts_json, skipped_json, status`

func scanSave(r rowScanner) (Save, error) {
	var (
		sv             Save
		started        string
		finished       sql.NullString
		parts, skipped string
		kind, status   string
	)
	if err := r.Scan(&sv.SpriteID, &sv.Seq, &kind, &sv.BaseSeq, &started, &finished, &sv.Files, &sv.Bytes, &parts, &skipped, &status); err != nil {
		return sv, err
	}
	sv.Kind = proto.SaveKind(kind)
	sv.Status = retention.Status(status)
	var err error
	if sv.StartedAt, err = parseTime(started); err != nil {
		return sv, err
	}
	if sv.FinishedAt, err = parseNullTime(finished); err != nil {
		return sv, err
	}
	if err := unmarshalJSON(parts, &sv.Parts); err != nil {
		return sv, err
	}
	if err := unmarshalJSON(skipped, &sv.Skipped); err != nil {
		return sv, err
	}
	return sv, nil
}

func encodeSaveLists(sv Save) (parts, skipped string, err error) {
	if sv.Parts == nil {
		sv.Parts = []proto.Part{}
	}
	if sv.Skipped == nil {
		sv.Skipped = []proto.Skipped{}
	}
	if parts, err = marshalJSON(sv.Parts); err != nil {
		return "", "", err
	}
	skipped, err = marshalJSON(sv.Skipped)
	return parts, skipped, err
}

// InsertSave records a save. A seq the Sprite already has returns ErrExists.
func (s *Store) InsertSave(ctx context.Context, sv Save) error {
	parts, skipped, err := encodeSaveLists(sv)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO save (`+saveColumns+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		sv.SpriteID, sv.Seq, string(sv.Kind), sv.BaseSeq, formatTime(sv.StartedAt), nullTime(sv.FinishedAt),
		sv.Files, sv.Bytes, parts, skipped, string(sv.Status))
	if isUniqueViolation(err) {
		return fmt.Errorf("save %d of sprite %d: %w", sv.Seq, sv.SpriteID, ErrExists)
	}
	return err
}

// UpdateSave replaces the mutable fields of an existing save: finish time,
// counts, parts, skipped list and status.
func (s *Store) UpdateSave(ctx context.Context, sv Save) error {
	parts, skipped, err := encodeSaveLists(sv)
	if err != nil {
		return err
	}
	res, err := s.db.ExecContext(ctx, `UPDATE save SET finished_at = ?, files = ?, bytes = ?, parts_json = ?, skipped_json = ?, status = ?
		WHERE sprite_id = ? AND seq = ?`,
		nullTime(sv.FinishedAt), sv.Files, sv.Bytes, parts, skipped, string(sv.Status), sv.SpriteID, sv.Seq)
	if err != nil {
		return err
	}
	return expectOne(res, fmt.Sprintf("save %d of sprite %d", sv.Seq, sv.SpriteID))
}

// MarkSavesPruned sets status pruned on the given seqs, after their Box
// files were deleted. The rows stay so gaps stay explainable.
func (s *Store) MarkSavesPruned(ctx context.Context, spriteID int64, seqs []int64) error {
	if len(seqs) == 0 {
		return nil
	}
	args := make([]any, 0, len(seqs)+1)
	args = append(args, spriteID)
	for _, q := range seqs {
		args = append(args, q)
	}
	_, err := s.db.ExecContext(ctx, `UPDATE save SET status = 'pruned' WHERE sprite_id = ? AND seq IN (?`+
		strings.Repeat(",?", len(seqs)-1)+`)`, args...)
	return err
}

// Save returns one save.
func (s *Store) Save(ctx context.Context, spriteID, seq int64) (Save, error) {
	sv, err := scanSave(s.db.QueryRowContext(ctx, `SELECT `+saveColumns+` FROM save WHERE sprite_id = ? AND seq = ?`, spriteID, seq))
	if errors.Is(err, sql.ErrNoRows) {
		return sv, fmt.Errorf("save %d of sprite %d: %w", seq, spriteID, ErrNotFound)
	}
	return sv, err
}

// ListSaves returns every save of a Sprite, ascending by seq.
func (s *Store) ListSaves(ctx context.Context, spriteID int64) ([]Save, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+saveColumns+` FROM save WHERE sprite_id = ? ORDER BY seq`, spriteID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Save
	for rows.Next() {
		sv, err := scanSave(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, sv)
	}
	return out, rows.Err()
}

// LatestCompleteSave returns the newest complete save of any kind, or
// ErrNotFound. Its absence is the "no save yet" veto.
func (s *Store) LatestCompleteSave(ctx context.Context, spriteID int64) (Save, error) {
	sv, err := scanSave(s.db.QueryRowContext(ctx, `SELECT `+saveColumns+` FROM save
		WHERE sprite_id = ? AND status = 'complete' ORDER BY seq DESC LIMIT 1`, spriteID))
	if errors.Is(err, sql.ErrNoRows) {
		return sv, fmt.Errorf("complete save of sprite %d: %w", spriteID, ErrNotFound)
	}
	return sv, err
}

// HasCompleteSave reports whether the Sprite has at least one complete save.
func (s *Store) HasCompleteSave(ctx context.Context, spriteID int64) (bool, error) {
	var ok int
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM save WHERE sprite_id = ? AND status = 'complete')`, spriteID).Scan(&ok)
	return ok != 0, err
}

// RetentionSaves returns the Sprite's saves in the form package retention
// takes.
func (s *Store) RetentionSaves(ctx context.Context, spriteID int64) ([]retention.Save, error) {
	saves, err := s.ListSaves(ctx, spriteID)
	if err != nil {
		return nil, err
	}
	out := make([]retention.Save, len(saves))
	for i, sv := range saves {
		out[i] = sv.retention()
	}
	return out, nil
}

// SaveGaps returns the gaps in the Sprite's save history (E17).
func (s *Store) SaveGaps(ctx context.Context, spriteID int64) ([]retention.Gap, error) {
	saves, err := s.RetentionSaves(ctx, spriteID)
	if err != nil {
		return nil, err
	}
	return retention.Gaps(saves), nil
}

// EnvManifest is one stored environment manifest.
type EnvManifest struct {
	SpriteID   int64
	Version    int64
	CapturedAt time.Time
	Manifest   proto.EnvManifest
}

// InsertEnvManifest stores a manifest under its own version. A version the
// Sprite already has returns ErrExists.
func (s *Store) InsertEnvManifest(ctx context.Context, spriteID int64, m proto.EnvManifest) error {
	body, err := marshalJSON(m)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO env_manifest (sprite_id, version, captured_at, manifest_json) VALUES (?, ?, ?, ?)`,
		spriteID, m.Version, formatTime(m.CapturedAt), body)
	if isUniqueViolation(err) {
		return fmt.Errorf("env manifest %d of sprite %d: %w", m.Version, spriteID, ErrExists)
	}
	return err
}

// LatestEnvManifest returns the newest manifest, or ErrNotFound.
func (s *Store) LatestEnvManifest(ctx context.Context, spriteID int64) (EnvManifest, error) {
	return s.envManifest(ctx, `SELECT sprite_id, version, captured_at, manifest_json FROM env_manifest
		WHERE sprite_id = ? ORDER BY version DESC LIMIT 1`, spriteID)
}

// EnvManifestVersion returns one manifest version, or ErrNotFound.
func (s *Store) EnvManifestVersion(ctx context.Context, spriteID, version int64) (EnvManifest, error) {
	return s.envManifest(ctx, `SELECT sprite_id, version, captured_at, manifest_json FROM env_manifest
		WHERE sprite_id = ? AND version = ?`, spriteID, version)
}

func (s *Store) envManifest(ctx context.Context, q string, args ...any) (EnvManifest, error) {
	var (
		m        EnvManifest
		captured string
		body     string
	)
	err := s.db.QueryRowContext(ctx, q, args...).Scan(&m.SpriteID, &m.Version, &captured, &body)
	if errors.Is(err, sql.ErrNoRows) {
		return m, fmt.Errorf("env manifest: %w", ErrNotFound)
	}
	if err != nil {
		return m, err
	}
	if m.CapturedAt, err = parseTime(captured); err != nil {
		return m, err
	}
	return m, unmarshalJSON(body, &m.Manifest)
}
