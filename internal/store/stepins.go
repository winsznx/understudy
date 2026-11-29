package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// StepName is a step of the step-in state machine (15.6), as stored in
// stepin.state while that step runs.
type StepName string

// Steps in order, then the two final states.
const (
	StepConfirm           StepName = "confirm"
	StepLastCheckpointOld StepName = "last_checkpoint_old"
	StepWakeStandby       StepName = "wake_standby"
	StepRestoreFiles      StepName = "restore_files"
	StepPackages          StepName = "packages"
	StepServices          StepName = "services"
	StepSessions          StepName = "sessions"
	StepCheckpointNew     StepName = "checkpoint_new"
	StepRebuildsStarted   StepName = "rebuilds_started"
	StepNotify            StepName = "notify"
	StepReport            StepName = "report"
	StepWatchNew          StepName = "watch_new"

	StepInDone   StepName = "done"
	StepInFailed StepName = "failed"
)

// StepOrder is the 15.6 sequence.
var StepOrder = []StepName{
	StepConfirm, StepLastCheckpointOld, StepWakeStandby, StepRestoreFiles, StepPackages, StepServices,
	StepSessions, StepCheckpointNew, StepRebuildsStarted, StepNotify, StepReport, StepWatchNew,
}

// Final reports whether the step-in has stopped for good.
func (n StepName) Final() bool { return n == StepInDone || n == StepInFailed }

// StepInTrigger says who started a step-in.
type StepInTrigger string

// Triggers.
const (
	TriggerAuto   StepInTrigger = "auto"
	TriggerAsked  StepInTrigger = "asked"
	TriggerManual StepInTrigger = "manual"
)

// StepStatus is the status of one step in steps_json.
type StepStatus string

// Step statuses.
const (
	StepRunning StepStatus = "running"
	StepOK      StepStatus = "ok"
	StepFailed  StepStatus = "failed"
	StepSkipped StepStatus = "skipped"
)

// StepRecord is one entry of stepin.steps_json.
type StepRecord struct {
	Name       StepName   `json:"name"`
	Status     StepStatus `json:"status"`
	StartedAt  time.Time  `json:"started_at"`
	FinishedAt time.Time  `json:"finished_at,omitzero"`
	Detail     string     `json:"detail,omitempty"`
}

// StepIn is one row of stepin. Zero values stand for NULL.
type StepIn struct {
	ID                   int64
	OldSpriteID          int64
	NewName              string
	DecisionID           int64
	Trigger              StepInTrigger
	State                StepName
	Steps                []StepRecord
	RestoredSeq          int64
	HasRestoredSeq       bool
	FilesRestored        int64
	FilesPendingEstimate int64
	StartedAt            time.Time
	FinishedAt           time.Time
	Error                string
}

// NewStepIn is what StartStepIn needs.
type NewStepIn struct {
	OldSpriteID int64
	NewName     string
	DecisionID  int64
	Trigger     StepInTrigger
}

const stepInColumns = `id, old_sprite_id, new_name, decision_id, trigger, state, steps_json, restored_seq, files_restored,
	files_pending_estimate, started_at, finished_at, error`

func scanStepIn(r rowScanner) (StepIn, error) {
	var (
		st                          StepIn
		decisionID, restored        sql.NullInt64
		filesRestored, filesPending sql.NullInt64
		trigger, state, steps       string
		started                     string
		finished, errMsg            sql.NullString
	)
	err := r.Scan(&st.ID, &st.OldSpriteID, &st.NewName, &decisionID, &trigger, &state, &steps, &restored, &filesRestored,
		&filesPending, &started, &finished, &errMsg)
	if err != nil {
		return st, err
	}
	st.DecisionID = decisionID.Int64
	st.Trigger, st.State = StepInTrigger(trigger), StepName(state)
	st.RestoredSeq, st.HasRestoredSeq = restored.Int64, restored.Valid
	st.FilesRestored, st.FilesPendingEstimate = filesRestored.Int64, filesPending.Int64
	st.Error = errMsg.String
	if st.StartedAt, err = parseTime(started); err != nil {
		return st, err
	}
	if st.FinishedAt, err = parseNullTime(finished); err != nil {
		return st, err
	}
	return st, unmarshalJSON(steps, &st.Steps)
}

// StartStepIn creates a step-in at its first step. If one is already running
// for the same Sprite, the one_active_stepin index refuses the insert and
// this returns ErrStepInRunning (E14), however the two requests raced.
func (s *Store) StartStepIn(ctx context.Context, n NewStepIn) (StepIn, error) {
	res, err := s.db.ExecContext(ctx, `INSERT INTO stepin (old_sprite_id, new_name, decision_id, trigger, state, steps_json, started_at)
		VALUES (?, ?, ?, ?, ?, '[]', ?)`,
		n.OldSpriteID, n.NewName, nullID(n.DecisionID), string(n.Trigger), string(StepConfirm), formatTime(s.now()))
	if isUniqueViolation(err) {
		return StepIn{}, fmt.Errorf("sprite %d: %w", n.OldSpriteID, ErrStepInRunning)
	}
	if err != nil {
		return StepIn{}, fmt.Errorf("start step-in: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return StepIn{}, err
	}
	return s.StepIn(ctx, id)
}

// StepIn returns one step-in.
func (s *Store) StepIn(ctx context.Context, id int64) (StepIn, error) {
	st, err := scanStepIn(s.db.QueryRowContext(ctx, `SELECT `+stepInColumns+` FROM stepin WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return st, fmt.Errorf("step-in %d: %w", id, ErrNotFound)
	}
	return st, err
}

// ActiveStepIn returns the running step-in for a Sprite, or ErrNotFound.
func (s *Store) ActiveStepIn(ctx context.Context, oldSpriteID int64) (StepIn, error) {
	st, err := scanStepIn(s.db.QueryRowContext(ctx, `SELECT `+stepInColumns+` FROM stepin
		WHERE old_sprite_id = ? AND state NOT IN ('done', 'failed')`, oldSpriteID))
	if errors.Is(err, sql.ErrNoRows) {
		return st, fmt.Errorf("active step-in of sprite %d: %w", oldSpriteID, ErrNotFound)
	}
	return st, err
}

// UnfinishedStepIns returns every step-in not yet done or failed, oldest
// first, for the keeper to resume after a restart (E15).
func (s *Store) UnfinishedStepIns(ctx context.Context) ([]StepIn, error) {
	return s.listStepIns(ctx, `WHERE state NOT IN ('done', 'failed') ORDER BY started_at, id`)
}

// ListStepIns returns a Sprite's step-ins, newest first.
func (s *Store) ListStepIns(ctx context.Context, oldSpriteID int64) ([]StepIn, error) {
	return s.listStepIns(ctx, `WHERE old_sprite_id = ? ORDER BY started_at DESC, id DESC`, oldSpriteID)
}

func (s *Store) listStepIns(ctx context.Context, where string, args ...any) ([]StepIn, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+stepInColumns+` FROM stepin `+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []StepIn
	for rows.Next() {
		st, err := scanStepIn(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, st)
	}
	return out, rows.Err()
}

// StepInSteps reads the current state and steps_json of a step-in.
func (s *Store) StepInSteps(ctx context.Context, id int64) (StepName, []StepRecord, error) {
	var state, steps string
	err := s.db.QueryRowContext(ctx, `SELECT state, steps_json FROM stepin WHERE id = ?`, id).Scan(&state, &steps)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil, fmt.Errorf("step-in %d: %w", id, ErrNotFound)
	}
	if err != nil {
		return "", nil, err
	}
	var recs []StepRecord
	return StepName(state), recs, unmarshalJSON(steps, &recs)
}

// WriteStepInSteps replaces the state and steps_json of a running step-in.
// A finished step-in returns ErrStateConflict, so a late writer can't
// reopen it.
func (s *Store) WriteStepInSteps(ctx context.Context, id int64, state StepName, steps []StepRecord) error {
	return s.tx(ctx, func(tx *sql.Tx) error { return s.writeSteps(ctx, tx, id, state, steps) })
}

func (s *Store) writeSteps(ctx context.Context, tx *sql.Tx, id int64, state StepName, steps []StepRecord) error {
	if steps == nil {
		steps = []StepRecord{}
	}
	body, err := marshalJSON(steps)
	if err != nil {
		return err
	}
	finished := sql.NullString{}
	if state.Final() {
		finished = nullTime(s.now())
	}
	res, err := tx.ExecContext(ctx, `UPDATE stepin SET state = ?, steps_json = ?, finished_at = COALESCE(?, finished_at)
		WHERE id = ? AND state NOT IN ('done', 'failed')`, string(state), body, finished, id)
	if err != nil {
		return err
	}
	n, err := rowsAffected(res)
	if err != nil {
		return err
	}
	if n == 0 {
		return s.stepInMissingOrFinished(ctx, tx, id)
	}
	return nil
}

func (s *Store) stepInMissingOrFinished(ctx context.Context, tx *sql.Tx, id int64) error {
	var state string
	err := tx.QueryRowContext(ctx, `SELECT state FROM stepin WHERE id = ?`, id).Scan(&state)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("step-in %d: %w", id, ErrNotFound)
	}
	if err != nil {
		return err
	}
	return fmt.Errorf("step-in %d is %s: %w", id, state, ErrStateConflict)
}

// BeginStep persists that a step is starting, before it runs (15.6). On a
// resumed step-in the step's earlier record is restarted rather than
// duplicated.
func (s *Store) BeginStep(ctx context.Context, id int64, name StepName) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		steps, err := stepsInTx(ctx, tx, id)
		if err != nil {
			return err
		}
		rec := StepRecord{Name: name, Status: StepRunning, StartedAt: s.now().UTC()}
		if i := stepIndex(steps, name); i >= 0 {
			steps[i] = rec
		} else {
			steps = append(steps, rec)
		}
		return s.writeSteps(ctx, tx, id, name, steps)
	})
}

// EndStep persists how a step ended, after it ran (15.6). The step-in stays
// at that step until the next BeginStep or FinishStepIn.
func (s *Store) EndStep(ctx context.Context, id int64, name StepName, status StepStatus, detail string) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		var state string
		if err := tx.QueryRowContext(ctx, `SELECT state FROM stepin WHERE id = ?`, id).Scan(&state); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return fmt.Errorf("step-in %d: %w", id, ErrNotFound)
			}
			return err
		}
		steps, err := stepsInTx(ctx, tx, id)
		if err != nil {
			return err
		}
		i := stepIndex(steps, name)
		if i < 0 {
			return fmt.Errorf("step-in %d never began %s: %w", id, name, ErrStateConflict)
		}
		steps[i].Status, steps[i].FinishedAt, steps[i].Detail = status, s.now().UTC(), detail
		return s.writeSteps(ctx, tx, id, StepName(state), steps)
	})
}

// FinishStepIn closes a step-in as done or failed. errMsg is kept for a
// failed one.
func (s *Store) FinishStepIn(ctx context.Context, id int64, final StepName, errMsg string) error {
	if !final.Final() {
		return fmt.Errorf("store: %q is not a final step-in state", final)
	}
	return s.tx(ctx, func(tx *sql.Tx) error {
		steps, err := stepsInTx(ctx, tx, id)
		if err != nil {
			return err
		}
		if err := s.writeSteps(ctx, tx, id, final, steps); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE stepin SET error = ? WHERE id = ?`, nullString(errMsg), id)
		return err
	})
}

// SetStepInRestore records what restore_files achieved.
func (s *Store) SetStepInRestore(ctx context.Context, id, restoredSeq, filesRestored, filesPendingEstimate int64) error {
	res, err := s.db.ExecContext(ctx, `UPDATE stepin SET restored_seq = ?, files_restored = ?, files_pending_estimate = ? WHERE id = ?`,
		restoredSeq, filesRestored, filesPendingEstimate, id)
	if err != nil {
		return err
	}
	return expectOne(res, fmt.Sprintf("step-in %d", id))
}

func stepsInTx(ctx context.Context, tx *sql.Tx, id int64) ([]StepRecord, error) {
	var body string
	err := tx.QueryRowContext(ctx, `SELECT steps_json FROM stepin WHERE id = ?`, id).Scan(&body)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("step-in %d: %w", id, ErrNotFound)
	}
	if err != nil {
		return nil, err
	}
	var steps []StepRecord
	return steps, unmarshalJSON(body, &steps)
}

func stepIndex(steps []StepRecord, name StepName) int {
	for i, r := range steps {
		if r.Name == name {
			return i
		}
	}
	return -1
}
