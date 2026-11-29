package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// RehearsalStatus is rehearsal.status.
type RehearsalStatus string

// Rehearsal statuses.
const (
	RehearsalRunning     RehearsalStatus = "running"
	RehearsalPassed      RehearsalStatus = "passed"
	RehearsalDifferences RehearsalStatus = "differences"
	RehearsalFailed      RehearsalStatus = "failed"
)

// Difference is one file a rehearsal restored differently from the source.
type Difference struct {
	Path   string `json:"path"`
	Reason string `json:"reason"`
}

// Rehearsal is one row of rehearsal.
type Rehearsal struct {
	ID             int64
	SpriteID       int64
	DrillName      string
	RestoredSeq    int64
	HasRestoredSeq bool
	StartedAt      time.Time
	FinishedAt     time.Time
	Duration       time.Duration
	Differences    []Difference
	DrillDeleted   bool
	Status         RehearsalStatus
}

// StartRehearsal records a rehearsal starting on drill Sprite drillName.
func (s *Store) StartRehearsal(ctx context.Context, spriteID int64, drillName string) (int64, error) {
	res, err := s.db.ExecContext(ctx, `INSERT INTO rehearsal (sprite_id, drill_name, started_at, status) VALUES (?, ?, ?, 'running')`,
		spriteID, drillName, formatTime(s.now()))
	if err != nil {
		return 0, fmt.Errorf("start rehearsal: %w", err)
	}
	return res.LastInsertId()
}

// FinishRehearsal records a rehearsal's result. Duration runs from the
// recorded start to now.
func (s *Store) FinishRehearsal(ctx context.Context, id int64, status RehearsalStatus, restoredSeq int64, diffs []Difference) error {
	if status == RehearsalRunning {
		return fmt.Errorf("store: finish rehearsal %d with status running", id)
	}
	if diffs == nil {
		diffs = []Difference{}
	}
	body, err := marshalJSON(diffs)
	if err != nil {
		return err
	}
	return s.tx(ctx, func(tx *sql.Tx) error {
		var started string
		err := tx.QueryRowContext(ctx, `SELECT started_at FROM rehearsal WHERE id = ?`, id).Scan(&started)
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("rehearsal %d: %w", id, ErrNotFound)
		}
		if err != nil {
			return err
		}
		start, err := parseTime(started)
		if err != nil {
			return err
		}
		now := s.now()
		_, err = tx.ExecContext(ctx, `UPDATE rehearsal SET status = ?, restored_seq = ?, differences_json = ?, finished_at = ?, duration_ms = ?
			WHERE id = ?`, string(status), nullInt(restoredSeq, restoredSeq > 0), body, formatTime(now), now.Sub(start).Milliseconds(), id)
		return err
	})
}

// MarkDrillDeleted records that the rehearsal's drill Sprite was destroyed.
func (s *Store) MarkDrillDeleted(ctx context.Context, id int64) error {
	res, err := s.db.ExecContext(ctx, `UPDATE rehearsal SET deleted = 1 WHERE id = ?`, id)
	if err != nil {
		return err
	}
	return expectOne(res, fmt.Sprintf("rehearsal %d", id))
}

const rehearsalColumns = `id, sprite_id, drill_name, restored_seq, started_at, finished_at, duration_ms, differences_json, deleted, status`

func scanRehearsal(r rowScanner) (Rehearsal, error) {
	var (
		rh                 Rehearsal
		restored, duration sql.NullInt64
		started            string
		finished, diffs    sql.NullString
		deleted            int
		status             string
	)
	if err := r.Scan(&rh.ID, &rh.SpriteID, &rh.DrillName, &restored, &started, &finished, &duration, &diffs, &deleted, &status); err != nil {
		return rh, err
	}
	rh.RestoredSeq, rh.HasRestoredSeq = restored.Int64, restored.Valid
	rh.Duration = time.Duration(duration.Int64) * time.Millisecond
	rh.DrillDeleted = deleted != 0
	rh.Status = RehearsalStatus(status)
	var err error
	if rh.StartedAt, err = parseTime(started); err != nil {
		return rh, err
	}
	if rh.FinishedAt, err = parseNullTime(finished); err != nil {
		return rh, err
	}
	if diffs.Valid {
		return rh, unmarshalJSON(diffs.String, &rh.Differences)
	}
	return rh, nil
}

// Rehearsal returns one rehearsal.
func (s *Store) Rehearsal(ctx context.Context, id int64) (Rehearsal, error) {
	rh, err := scanRehearsal(s.db.QueryRowContext(ctx, `SELECT `+rehearsalColumns+` FROM rehearsal WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return rh, fmt.Errorf("rehearsal %d: %w", id, ErrNotFound)
	}
	return rh, err
}

// RecentRehearsals returns up to n rehearsals of a Sprite, newest first.
func (s *Store) RecentRehearsals(ctx context.Context, spriteID int64, n int) ([]Rehearsal, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+rehearsalColumns+` FROM rehearsal WHERE sprite_id = ? ORDER BY started_at DESC, id DESC LIMIT ?`,
		spriteID, n)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Rehearsal
	for rows.Next() {
		rh, err := scanRehearsal(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, rh)
	}
	return out, rows.Err()
}

// ReportDrafter is report.drafted_by.
type ReportDrafter string

// Drafters.
const (
	DraftedByOllama   ReportDrafter = "ollama"
	DraftedByTemplate ReportDrafter = "template"
)

// Report is one row of report.
type Report struct {
	ID             int64
	StepInID       int64
	Markdown       string
	DraftedBy      ReportDrafter
	Model          string
	InsertedFields []string
	PostedURL      string
	PostedAt       time.Time
	CreatedAt      time.Time
}

// InsertReport stores a report draft and returns its ID.
func (s *Store) InsertReport(ctx context.Context, r Report) (int64, error) {
	if r.InsertedFields == nil {
		r.InsertedFields = []string{}
	}
	fields, err := marshalJSON(r.InsertedFields)
	if err != nil {
		return 0, err
	}
	res, err := s.db.ExecContext(ctx, `INSERT INTO report (stepin_id, markdown, drafted_by, model, inserted_fields_json, created_at)
		VALUES (?, ?, ?, ?, ?, ?)`, r.StepInID, r.Markdown, string(r.DraftedBy), nullString(r.Model), fields, formatTime(s.now()))
	if err != nil {
		return 0, fmt.Errorf("insert report: %w", err)
	}
	return res.LastInsertId()
}

// MarkReportPosted records the forum URL after the owner posted the report.
func (s *Store) MarkReportPosted(ctx context.Context, id int64, postedURL string) error {
	res, err := s.db.ExecContext(ctx, `UPDATE report SET posted_url = ?, posted_at = ? WHERE id = ?`, postedURL, formatTime(s.now()), id)
	if err != nil {
		return err
	}
	return expectOne(res, fmt.Sprintf("report %d", id))
}

// ReportForStepIn returns the newest report of a step-in, or ErrNotFound.
func (s *Store) ReportForStepIn(ctx context.Context, stepInID int64) (Report, error) {
	return s.report(ctx, fmt.Sprintf("report of step-in %d", stepInID), `WHERE stepin_id = ? ORDER BY id DESC LIMIT 1`, stepInID)
}

// Report returns one report by ID, or ErrNotFound.
func (s *Store) Report(ctx context.Context, id int64) (Report, error) {
	return s.report(ctx, fmt.Sprintf("report %d", id), `WHERE id = ?`, id)
}

func (s *Store) report(ctx context.Context, what, where string, arg int64) (Report, error) {
	var (
		r                       Report
		drafted, fields, create string
		model, url, posted      sql.NullString
	)
	err := s.db.QueryRowContext(ctx, `SELECT id, stepin_id, markdown, drafted_by, model, inserted_fields_json, posted_url, posted_at, created_at
		FROM report `+where, arg).
		Scan(&r.ID, &r.StepInID, &r.Markdown, &drafted, &model, &fields, &url, &posted, &create)
	if errors.Is(err, sql.ErrNoRows) {
		return r, fmt.Errorf("%s: %w", what, ErrNotFound)
	}
	if err != nil {
		return r, err
	}
	r.DraftedBy, r.Model, r.PostedURL = ReportDrafter(drafted), model.String, url.String
	if r.PostedAt, err = parseNullTime(posted); err != nil {
		return r, err
	}
	if r.CreatedAt, err = parseTime(create); err != nil {
		return r, err
	}
	return r, unmarshalJSON(fields, &r.InsertedFields)
}

// NotificationStatus is notification.status.
type NotificationStatus string

// Notification statuses.
const (
	NotificationQueued     NotificationStatus = "queued"
	NotificationSent       NotificationStatus = "sent"
	NotificationFailed     NotificationStatus = "failed"
	NotificationSuppressed NotificationStatus = "suppressed"
)

// Notification is one row of notification.
type Notification struct {
	ID                int64
	Kind              string
	Priority          int
	Title             string
	Message           string
	URL               string
	Status            NotificationStatus
	ProviderRequestID string
	Error             string
	CreatedAt         time.Time
	SentAt            time.Time
}

// QueueNotification stores a notification as queued and returns its ID.
func (s *Store) QueueNotification(ctx context.Context, n Notification) (int64, error) {
	res, err := s.db.ExecContext(ctx, `INSERT INTO notification (kind, priority, title, message, url, status, created_at)
		VALUES (?, ?, ?, ?, ?, 'queued', ?)`, n.Kind, n.Priority, n.Title, n.Message, nullString(n.URL), formatTime(s.now()))
	if err != nil {
		return 0, fmt.Errorf("queue notification: %w", err)
	}
	return res.LastInsertId()
}

// MarkNotificationSent records delivery and Pushover's request ID.
func (s *Store) MarkNotificationSent(ctx context.Context, id int64, requestID string) error {
	res, err := s.db.ExecContext(ctx, `UPDATE notification SET status = 'sent', provider_request_id = ?, sent_at = ?, error = NULL WHERE id = ?`,
		nullString(requestID), formatTime(s.now()), id)
	if err != nil {
		return err
	}
	return expectOne(res, fmt.Sprintf("notification %d", id))
}

// MarkNotificationFailed records a delivery failure, verbatim.
func (s *Store) MarkNotificationFailed(ctx context.Context, id int64, errMsg string) error {
	return s.setNotificationStatus(ctx, id, NotificationFailed, errMsg)
}

// MarkNotificationSuppressed records a notification deliberately not sent,
// such as during a Pushover limit pause (E10). reason says why.
func (s *Store) MarkNotificationSuppressed(ctx context.Context, id int64, reason string) error {
	return s.setNotificationStatus(ctx, id, NotificationSuppressed, reason)
}

func (s *Store) setNotificationStatus(ctx context.Context, id int64, status NotificationStatus, msg string) error {
	res, err := s.db.ExecContext(ctx, `UPDATE notification SET status = ?, error = ? WHERE id = ?`, string(status), nullString(msg), id)
	if err != nil {
		return err
	}
	return expectOne(res, fmt.Sprintf("notification %d", id))
}

// QueuedNotifications returns notifications still waiting to be sent, oldest
// first.
func (s *Store) QueuedNotifications(ctx context.Context) ([]Notification, error) {
	return s.listNotifications(ctx, `WHERE status = 'queued' ORDER BY id`)
}

// RecentNotifications returns up to n notifications, newest first.
func (s *Store) RecentNotifications(ctx context.Context, n int) ([]Notification, error) {
	return s.listNotifications(ctx, `ORDER BY id DESC LIMIT ?`, n)
}

func (s *Store) listNotifications(ctx context.Context, tail string, args ...any) ([]Notification, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, kind, priority, title, message, url, status, provider_request_id, error, created_at, sent_at
		FROM notification `+tail, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Notification
	for rows.Next() {
		var (
			n                  Notification
			url, reqID, errMsg sql.NullString
			status, created    string
			sent               sql.NullString
		)
		if err := rows.Scan(&n.ID, &n.Kind, &n.Priority, &n.Title, &n.Message, &url, &status, &reqID, &errMsg, &created, &sent); err != nil {
			return nil, err
		}
		n.URL, n.Status, n.ProviderRequestID, n.Error = url.String, NotificationStatus(status), reqID.String, errMsg.String
		if n.CreatedAt, err = parseTime(created); err != nil {
			return nil, err
		}
		if n.SentAt, err = parseNullTime(sent); err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

// Event is one line of a timeline and one SSE message. SpriteID is 0 for
// keeper-wide events.
type Event struct {
	ID       int64
	At       time.Time
	SpriteID int64
	Kind     string
	Plain    string
	Data     json.RawMessage
}

// AppendEvent stores an event and returns it with its ID and time. Events
// are never deleted, so IDs only grow and an SSE client can resume from
// Last-Event-ID.
func (s *Store) AppendEvent(ctx context.Context, e Event) (Event, error) {
	if e.At.IsZero() {
		e.At = s.now()
	}
	e.At = e.At.UTC()
	if len(e.Data) == 0 {
		e.Data = json.RawMessage(`{}`)
	}
	if !json.Valid(e.Data) {
		return e, fmt.Errorf("store: event %s data is not valid JSON", e.Kind)
	}
	res, err := s.db.ExecContext(ctx, `INSERT INTO event (at, sprite_id, kind, plain, data_json) VALUES (?, ?, ?, ?, ?)`,
		formatTime(e.At), nullID(e.SpriteID), e.Kind, e.Plain, string(e.Data))
	if err != nil {
		return e, fmt.Errorf("append event: %w", err)
	}
	e.ID, err = res.LastInsertId()
	return e, err
}

// EventsSince returns up to limit events with ID greater than afterID,
// ascending, across all Sprites.
func (s *Store) EventsSince(ctx context.Context, afterID int64, limit int) ([]Event, error) {
	return s.listEvents(ctx, `WHERE id > ? ORDER BY id LIMIT ?`, afterID, limit)
}

// SpriteEventsSince is EventsSince for one Sprite's timeline.
func (s *Store) SpriteEventsSince(ctx context.Context, spriteID, afterID int64, limit int) ([]Event, error) {
	return s.listEvents(ctx, `WHERE sprite_id = ? AND id > ? ORDER BY id LIMIT ?`, spriteID, afterID, limit)
}

// SpriteEventsBetween returns a Sprite's events in [from, to], ascending,
// for an incident timeline.
func (s *Store) SpriteEventsBetween(ctx context.Context, spriteID int64, from, to time.Time) ([]Event, error) {
	return s.listEvents(ctx, `WHERE sprite_id = ? AND at >= ? AND at <= ? ORDER BY id`, spriteID, formatTime(from), formatTime(to))
}

func (s *Store) listEvents(ctx context.Context, tail string, args ...any) ([]Event, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, at, sprite_id, kind, plain, data_json FROM event `+tail, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Event
	for rows.Next() {
		var (
			e        Event
			at, data string
			sprite   sql.NullInt64
		)
		if err := rows.Scan(&e.ID, &at, &sprite, &e.Kind, &e.Plain, &data); err != nil {
			return nil, err
		}
		e.SpriteID, e.Data = sprite.Int64, json.RawMessage(data)
		if e.At, err = parseTime(at); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}
