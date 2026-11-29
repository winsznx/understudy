package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// Setting returns a keeper setting, or ErrNotFound.
func (s *Store) Setting(ctx context.Context, key string) (string, error) {
	var v string
	err := s.db.QueryRowContext(ctx, `SELECT value FROM setting WHERE key = ?`, key).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return "", fmt.Errorf("setting %q: %w", key, ErrNotFound)
	}
	return v, err
}

// SetSetting creates or replaces a keeper setting.
func (s *Store) SetSetting(ctx context.Context, key, value string) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO setting (key, value, updated_at) VALUES (?, ?, ?)
		ON CONFLICT (key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`,
		key, value, formatTime(s.now()))
	return err
}

// Settings returns every keeper setting.
func (s *Store) Settings(ctx context.Context) (map[string]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT key, value FROM setting`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			return nil, err
		}
		out[k] = v
	}
	return out, rows.Err()
}

// SpriteState is the board card state of a watched Sprite (15.1, 10.3).
type SpriteState string

// Card states, as stored in watched_sprite.state.
const (
	StateSettingUp       SpriteState = "setting_up"
	StateProtected       SpriteState = "protected"
	StateLate            SpriteState = "late"
	StateEvaluating      SpriteState = "evaluating"
	StateBusy            SpriteState = "busy"
	StateAsking          SpriteState = "asking"
	StateSteppingIn      SpriteState = "stepping_in"
	StateMoved           SpriteState = "moved"
	StatePlatformTrouble SpriteState = "platform_trouble"
	StateHelperStopped   SpriteState = "helper_stopped"
	StateAttention       SpriteState = "attention"
	StateRetired         SpriteState = "retired"
)

func (st SpriteState) valid() bool {
	switch st {
	case StateSettingUp, StateProtected, StateLate, StateEvaluating, StateBusy, StateAsking,
		StateSteppingIn, StateMoved, StatePlatformTrouble, StateHelperStopped, StateAttention, StateRetired:
		return true
	}
	return false
}

// StandbyState is the state of a watched Sprite's standby.
type StandbyState string

// Standby states, as stored in watched_sprite.standby_state.
const (
	StandbyNone       StandbyState = "none"
	StandbyBuilding   StandbyState = "building"
	StandbyAsleep     StandbyState = "asleep"
	StandbyRefreshing StandbyState = "refreshing"
	StandbyBroken     StandbyState = "broken"
)

// RehearseMode is how often a Sprite is rehearsed.
type RehearseMode string

// Rehearsal schedules.
const (
	RehearseDailyIfUsed RehearseMode = "daily_if_used"
	RehearseWeekly      RehearseMode = "weekly"
	RehearseManual      RehearseMode = "manual"
)

// WatchedSprite is one row of watched_sprite. Zero values stand for NULL:
// an empty string, a zero time, or a zero ID.
type WatchedSprite struct {
	ID            int64
	Name          string
	SpriteID      string
	Org           string
	Labels        []string
	StandbyName   string
	StandbyState  StandbyState
	State         SpriteState
	StateSince    time.Time
	AutoStepIn    bool
	SaveIntervalS int
	SkipPaths     []string
	Rehearse      RehearseMode
	HMACKeyEnc    []byte
	URLAuth       string
	ReplacedBy    int64
	BoxFolderID   string
	CreatedAt     time.Time
	RetiredAt     time.Time

	// Cache of the last accepted heartbeat.
	LastBootID      string
	LastSeq         int64
	LastHeartbeatAt time.Time
}

// NewWatchedSprite is what Watch needs. Zero SaveIntervalS and Rehearse take
// the schema defaults.
type NewWatchedSprite struct {
	Name          string
	SpriteID      string
	Org           string
	Labels        []string
	HMACKeyEnc    []byte
	URLAuth       string
	AutoStepIn    bool
	SaveIntervalS int
	SkipPaths     []string
	Rehearse      RehearseMode
}

const spriteColumns = `id, name, sprite_id, org, labels_json, standby_name, standby_state, state, state_since,
	auto_step_in, save_interval_s, skip_paths_json, rehearse, hmac_key_enc, url_auth, replaced_by,
	box_folder_id, created_at, retired_at, last_boot_id, last_seq, last_heartbeat_at`

type rowScanner interface{ Scan(...any) error }

func scanSprite(r rowScanner) (WatchedSprite, error) {
	var (
		w                                         WatchedSprite
		labels, skip                              string
		standbyName, urlAuth, boxFolder, lastBoot sql.NullString
		stateSince, retired, lastHB               sql.NullString
		created                                   string
		replacedBy, lastSeq                       sql.NullInt64
		auto                                      int
	)
	err := r.Scan(&w.ID, &w.Name, &w.SpriteID, &w.Org, &labels, &standbyName, &w.StandbyState, &w.State, &stateSince,
		&auto, &w.SaveIntervalS, &skip, &w.Rehearse, &w.HMACKeyEnc, &urlAuth, &replacedBy,
		&boxFolder, &created, &retired, &lastBoot, &lastSeq, &lastHB)
	if err != nil {
		return w, err
	}
	w.AutoStepIn = auto != 0
	w.StandbyName = standbyName.String
	w.URLAuth = urlAuth.String
	w.BoxFolderID = boxFolder.String
	w.LastBootID = lastBoot.String
	w.LastSeq = lastSeq.Int64
	w.ReplacedBy = replacedBy.Int64
	if err := unmarshalJSON(labels, &w.Labels); err != nil {
		return w, err
	}
	if err := unmarshalJSON(skip, &w.SkipPaths); err != nil {
		return w, err
	}
	if w.CreatedAt, err = parseTime(created); err != nil {
		return w, err
	}
	if w.StateSince, err = parseNullTime(stateSince); err != nil {
		return w, err
	}
	if w.RetiredAt, err = parseNullTime(retired); err != nil {
		return w, err
	}
	if w.LastHeartbeatAt, err = parseNullTime(lastHB); err != nil {
		return w, err
	}
	return w, nil
}

// Watch adds a Sprite in state setting_up. A name already watched (even a
// retired one, since names are unique in 15.1) returns ErrExists.
func (s *Store) Watch(ctx context.Context, n NewWatchedSprite) (WatchedSprite, error) {
	if n.Labels == nil {
		n.Labels = []string{}
	}
	if n.SkipPaths == nil {
		n.SkipPaths = []string{}
	}
	if n.SaveIntervalS == 0 {
		n.SaveIntervalS = 30
	}
	if n.Rehearse == "" {
		n.Rehearse = RehearseDailyIfUsed
	}
	labels, err := marshalJSON(n.Labels)
	if err != nil {
		return WatchedSprite{}, err
	}
	skip, err := marshalJSON(n.SkipPaths)
	if err != nil {
		return WatchedSprite{}, err
	}
	now := formatTime(s.now())
	res, err := s.db.ExecContext(ctx, `INSERT INTO watched_sprite
		(name, sprite_id, org, labels_json, auto_step_in, save_interval_s, skip_paths_json, rehearse, hmac_key_enc, url_auth, created_at, state_since)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		n.Name, n.SpriteID, n.Org, labels, boolInt(n.AutoStepIn), n.SaveIntervalS, skip, string(n.Rehearse),
		n.HMACKeyEnc, nullString(n.URLAuth), now, now)
	if isUniqueViolation(err) {
		return WatchedSprite{}, fmt.Errorf("watch %s: %w", n.Name, ErrExists)
	}
	if err != nil {
		return WatchedSprite{}, fmt.Errorf("watch %s: %w", n.Name, err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return WatchedSprite{}, err
	}
	return s.WatchedSprite(ctx, id)
}

// WatchedSprite returns a watched Sprite by row ID.
func (s *Store) WatchedSprite(ctx context.Context, id int64) (WatchedSprite, error) {
	w, err := scanSprite(s.db.QueryRowContext(ctx, `SELECT `+spriteColumns+` FROM watched_sprite WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return w, fmt.Errorf("watched sprite %d: %w", id, ErrNotFound)
	}
	return w, err
}

// WatchedSpriteByName returns a watched Sprite by its Sprite name, which is
// how helpers identify themselves (X-Understudy-Sprite).
func (s *Store) WatchedSpriteByName(ctx context.Context, name string) (WatchedSprite, error) {
	w, err := scanSprite(s.db.QueryRowContext(ctx, `SELECT `+spriteColumns+` FROM watched_sprite WHERE name = ?`, name))
	if errors.Is(err, sql.ErrNoRows) {
		return w, fmt.Errorf("watched sprite %q: %w", name, ErrNotFound)
	}
	return w, err
}

// ListWatchedSprites returns watched Sprites in creation order, without
// retired ones unless includeRetired is set.
func (s *Store) ListWatchedSprites(ctx context.Context, includeRetired bool) ([]WatchedSprite, error) {
	q := `SELECT ` + spriteColumns + ` FROM watched_sprite`
	if !includeRetired {
		q += ` WHERE state != 'retired'`
	}
	rows, err := s.db.QueryContext(ctx, q+` ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []WatchedSprite
	for rows.Next() {
		w, err := scanSprite(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, w)
	}
	return out, rows.Err()
}

// SpriteSettings are the per-Sprite options the owner edits.
type SpriteSettings struct {
	AutoStepIn    bool
	SaveIntervalS int
	SkipPaths     []string
	Rehearse      RehearseMode
}

// UpdateSpriteSettings replaces the owner-editable options. The schema
// rejects a save interval outside 15–300 s.
func (s *Store) UpdateSpriteSettings(ctx context.Context, id int64, set SpriteSettings) error {
	if set.SkipPaths == nil {
		set.SkipPaths = []string{}
	}
	skip, err := marshalJSON(set.SkipPaths)
	if err != nil {
		return err
	}
	res, err := s.db.ExecContext(ctx, `UPDATE watched_sprite SET auto_step_in = ?, save_interval_s = ?, skip_paths_json = ?, rehearse = ? WHERE id = ?`,
		boolInt(set.AutoStepIn), set.SaveIntervalS, skip, string(set.Rehearse), id)
	if err != nil {
		return fmt.Errorf("update settings of sprite %d: %w", id, err)
	}
	return expectOne(res, fmt.Sprintf("update settings of sprite %d", id))
}

// SetStandby records the standby's name and state.
func (s *Store) SetStandby(ctx context.Context, id int64, name string, state StandbyState) error {
	res, err := s.db.ExecContext(ctx, `UPDATE watched_sprite SET standby_name = ?, standby_state = ? WHERE id = ?`,
		nullString(name), string(state), id)
	if err != nil {
		return err
	}
	return expectOne(res, fmt.Sprintf("set standby of sprite %d", id))
}

// SetBoxFolder records the Box folder that holds the Sprite's saves.
func (s *Store) SetBoxFolder(ctx context.Context, id int64, folderID string) error {
	res, err := s.db.ExecContext(ctx, `UPDATE watched_sprite SET box_folder_id = ? WHERE id = ?`, nullString(folderID), id)
	if err != nil {
		return err
	}
	return expectOne(res, fmt.Sprintf("set box folder of sprite %d", id))
}

// SetURLAuth records the Sprite's URL auth (sprite|public).
func (s *Store) SetURLAuth(ctx context.Context, id int64, urlAuth string) error {
	res, err := s.db.ExecContext(ctx, `UPDATE watched_sprite SET url_auth = ? WHERE id = ?`, nullString(urlAuth), id)
	if err != nil {
		return err
	}
	return expectOne(res, fmt.Sprintf("set url auth of sprite %d", id))
}

// SetHMACKey replaces the Sprite's encrypted helper key, as restore-keeper
// does when it re-keys every helper.
func (s *Store) SetHMACKey(ctx context.Context, id int64, keyEnc []byte) error {
	res, err := s.db.ExecContext(ctx, `UPDATE watched_sprite SET hmac_key_enc = ? WHERE id = ?`, keyEnc, id)
	if err != nil {
		return err
	}
	return expectOne(res, fmt.Sprintf("set hmac key of sprite %d", id))
}

// SetState moves a Sprite's card to state. Retired is final, so a retired
// Sprite returns ErrRetired, and retiring goes through Retire.
func (s *Store) SetState(ctx context.Context, id int64, to SpriteState) error {
	return s.transition(ctx, id, nil, to)
}

// TransitionState moves the card from one state to another only if it is
// still in from, so two loops racing on the same Sprite can't both win.
// Otherwise it returns ErrStateConflict.
func (s *Store) TransitionState(ctx context.Context, id int64, from, to SpriteState) error {
	return s.transition(ctx, id, &from, to)
}

func (s *Store) transition(ctx context.Context, id int64, from *SpriteState, to SpriteState) error {
	if !to.valid() || to == StateRetired {
		return fmt.Errorf("store: can't set state %q; retire through Retire", to)
	}
	return s.tx(ctx, func(tx *sql.Tx) error {
		var cur SpriteState
		err := tx.QueryRowContext(ctx, `SELECT state FROM watched_sprite WHERE id = ?`, id).Scan(&cur)
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("sprite %d: %w", id, ErrNotFound)
		}
		if err != nil {
			return err
		}
		if cur == StateRetired {
			return fmt.Errorf("sprite %d: %w", id, ErrRetired)
		}
		if from != nil && cur != *from {
			return fmt.Errorf("sprite %d is %s, not %s: %w", id, cur, *from, ErrStateConflict)
		}
		if cur == to {
			return nil
		}
		_, err = tx.ExecContext(ctx, `UPDATE watched_sprite SET state = ?, state_since = ? WHERE id = ?`,
			string(to), formatTime(s.now()), id)
		return err
	})
}

// Retire stops watching a Sprite. Its saves, decisions and step-ins stay,
// because the incident page and Box still refer to them. replacedBy is the
// Sprite that took over after a step-in, or 0.
func (s *Store) Retire(ctx context.Context, id, replacedBy int64) error {
	now := formatTime(s.now())
	res, err := s.db.ExecContext(ctx, `UPDATE watched_sprite SET state = 'retired', state_since = ?, retired_at = ?, replaced_by = ?
		WHERE id = ? AND state != 'retired'`, now, now, nullID(replacedBy), id)
	if err != nil {
		return fmt.Errorf("retire sprite %d: %w", id, err)
	}
	n, err := rowsAffected(res)
	if err != nil {
		return err
	}
	if n == 0 {
		if _, err := s.WatchedSprite(ctx, id); err != nil {
			return err
		}
		return fmt.Errorf("sprite %d: %w", id, ErrRetired)
	}
	return nil
}

// ArchiveName frees a retired Sprite's name for a new watch by renaming the
// row to <name>~<id>. History stays linked by ID, and the name column keeps
// its UNIQUE constraint.
func (s *Store) ArchiveName(ctx context.Context, id int64) error {
	res, err := s.db.ExecContext(ctx, `UPDATE watched_sprite SET name = name || '~' || id WHERE id = ? AND state = 'retired' AND instr(name, '~') = 0`, id)
	if err != nil {
		return fmt.Errorf("archive sprite %d: %w", id, err)
	}
	return expectOne(res, fmt.Sprintf("retired sprite %d", id))
}

// DeleteWatchedSprite removes a Sprite that has no history yet, such as one
// whose setup failed before the first heartbeat. Anything with heartbeats,
// saves or decisions is retired instead; the foreign keys refuse the delete.
func (s *Store) DeleteWatchedSprite(ctx context.Context, id int64) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM watched_sprite WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("delete sprite %d: %w", id, err)
	}
	return expectOne(res, fmt.Sprintf("delete sprite %d", id))
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
