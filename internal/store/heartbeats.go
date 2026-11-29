package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/winsznx/understudy/internal/proto"
)

// HeartbeatRetention is how long heartbeat rows are kept (15.1).
const HeartbeatRetention = 24 * time.Hour

// Heartbeat rejections (16.2). Each one means the request is a replay or a
// confused helper, never a reason to change a card's state.
var (
	ErrHeartbeatReplay  = errors.New("store: heartbeat seq is not newer than the last accepted one")
	ErrHeartbeatBootSeq = errors.New("store: a new boot_id must start at seq 1")
	ErrHeartbeatOldBoot = errors.New("store: heartbeat from a boot_id that was already replaced")
	ErrHeartbeatNoBoot  = errors.New("store: heartbeat has no boot_id")
)

// HeartbeatRecord is one accepted heartbeat.
type HeartbeatRecord struct {
	SpriteID   int64
	BootID     string
	Seq        int64
	SentAt     time.Time
	ReceivedAt time.Time
	Payload    proto.Heartbeat
}

// AcceptHeartbeat stores a heartbeat that already passed HMAC verification,
// enforcing 16.2's sequence rules: within one boot_id, seq must grow; a new
// boot_id (a helper restart) must start at seq 1; a replaced boot_id still in
// the 24 h history is refused, and anything older is already outside the
// 300 s signature window. The check and the insert share one write
// transaction, so two concurrent copies of the same request can't both pass.
func (s *Store) AcceptHeartbeat(ctx context.Context, spriteID int64, hb proto.Heartbeat) (HeartbeatRecord, error) {
	if hb.BootID == "" {
		return HeartbeatRecord{}, ErrHeartbeatNoBoot
	}
	payload, err := marshalJSON(hb)
	if err != nil {
		return HeartbeatRecord{}, err
	}
	rec := HeartbeatRecord{
		SpriteID:   spriteID,
		BootID:     hb.BootID,
		Seq:        hb.Seq,
		SentAt:     hb.SentAt.UTC(),
		ReceivedAt: s.now().UTC(),
		Payload:    hb,
	}
	err = s.tx(ctx, func(tx *sql.Tx) error {
		var (
			state    SpriteState
			lastBoot sql.NullString
			lastSeq  sql.NullInt64
		)
		err := tx.QueryRowContext(ctx, `SELECT state, last_boot_id, last_seq FROM watched_sprite WHERE id = ?`, spriteID).
			Scan(&state, &lastBoot, &lastSeq)
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("sprite %d: %w", spriteID, ErrNotFound)
		}
		if err != nil {
			return err
		}
		if state == StateRetired {
			return fmt.Errorf("sprite %d: %w", spriteID, ErrRetired)
		}
		if lastBoot.Valid && lastBoot.String == hb.BootID {
			if hb.Seq <= lastSeq.Int64 {
				return fmt.Errorf("seq %d after %d: %w", hb.Seq, lastSeq.Int64, ErrHeartbeatReplay)
			}
		} else {
			// A new boot normally starts at seq 1, but its first POST can
			// time out after the helper has counted it, so any positive seq
			// opens a boot the keeper hasn't seen. Old boots stay closed below,
			// and the 300 s signature window bounds replays.
			if hb.Seq < 1 {
				return fmt.Errorf("boot %s seq %d: %w", hb.BootID, hb.Seq, ErrHeartbeatBootSeq)
			}
			var seen int
			err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM heartbeat WHERE sprite_id = ? AND boot_id = ?)`,
				spriteID, hb.BootID).Scan(&seen)
			if err != nil {
				return err
			}
			if seen != 0 {
				return fmt.Errorf("boot %s: %w", hb.BootID, ErrHeartbeatOldBoot)
			}
		}
		received := formatTime(rec.ReceivedAt)
		if _, err := tx.ExecContext(ctx, `INSERT INTO heartbeat (sprite_id, boot_id, seq, sent_at, received_at, payload_json)
			VALUES (?, ?, ?, ?, ?, ?)`, spriteID, hb.BootID, hb.Seq, formatTime(rec.SentAt), received, payload); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE watched_sprite SET last_boot_id = ?, last_seq = ?, last_heartbeat_at = ?, last_heartbeat_json = ?
			WHERE id = ?`, hb.BootID, hb.Seq, received, payload, spriteID)
		return err
	})
	if err != nil {
		return HeartbeatRecord{}, err
	}
	return rec, nil
}

// LastHeartbeat returns the newest accepted heartbeat from the cache on
// watched_sprite, which survives the 24 h prune. ErrNotFound means the
// helper has never reported.
func (s *Store) LastHeartbeat(ctx context.Context, spriteID int64) (HeartbeatRecord, error) {
	var (
		boot, at, payload sql.NullString
		seq               sql.NullInt64
	)
	err := s.db.QueryRowContext(ctx, `SELECT last_boot_id, last_seq, last_heartbeat_at, last_heartbeat_json FROM watched_sprite WHERE id = ?`,
		spriteID).Scan(&boot, &seq, &at, &payload)
	if errors.Is(err, sql.ErrNoRows) {
		return HeartbeatRecord{}, fmt.Errorf("sprite %d: %w", spriteID, ErrNotFound)
	}
	if err != nil {
		return HeartbeatRecord{}, err
	}
	if !payload.Valid {
		return HeartbeatRecord{}, fmt.Errorf("heartbeat of sprite %d: %w", spriteID, ErrNotFound)
	}
	rec := HeartbeatRecord{SpriteID: spriteID, BootID: boot.String, Seq: seq.Int64}
	if err := unmarshalJSON(payload.String, &rec.Payload); err != nil {
		return rec, err
	}
	rec.SentAt = rec.Payload.SentAt.UTC()
	if rec.ReceivedAt, err = parseNullTime(at); err != nil {
		return rec, err
	}
	return rec, nil
}

// RecentHeartbeats returns up to n heartbeats, newest received first. Jev's
// state carries the last six.
func (s *Store) RecentHeartbeats(ctx context.Context, spriteID int64, n int) ([]HeartbeatRecord, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT boot_id, seq, sent_at, received_at, payload_json FROM heartbeat
		WHERE sprite_id = ? ORDER BY received_at DESC, rowid DESC LIMIT ?`, spriteID, n)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []HeartbeatRecord
	for rows.Next() {
		rec := HeartbeatRecord{SpriteID: spriteID}
		var sent, received, payload string
		if err := rows.Scan(&rec.BootID, &rec.Seq, &sent, &received, &payload); err != nil {
			return nil, err
		}
		if rec.SentAt, err = parseTime(sent); err != nil {
			return nil, err
		}
		if rec.ReceivedAt, err = parseTime(received); err != nil {
			return nil, err
		}
		if err := unmarshalJSON(payload, &rec.Payload); err != nil {
			return nil, err
		}
		out = append(out, rec)
	}
	return out, rows.Err()
}

// PruneHeartbeats deletes heartbeats received more than HeartbeatRetention
// ago and returns how many went.
func (s *Store) PruneHeartbeats(ctx context.Context) (int64, error) {
	res, err := s.db.ExecContext(ctx, `DELETE FROM heartbeat WHERE received_at < ?`, formatTime(s.now().Add(-HeartbeatRetention)))
	if err != nil {
		return 0, err
	}
	return rowsAffected(res)
}
