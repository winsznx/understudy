package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/winsznx/understudy/internal/decide"
)

// Decision is one row of the decision table: what was measured, who
// decided, and what happened.
type Decision struct {
	ID       int64
	SpriteID int64
	At       time.Time
	// Inputs is the decide.Input as JSON, verbatim errors included, so the
	// decision can be replayed.
	Inputs        json.RawMessage
	Method        decide.Method
	JevModel      string
	JevLatency    time.Duration
	Probabilities map[decide.Condition]float64
	// Confidence is Jev's confidence; HasConfidence is false when Jev didn't
	// answer.
	Confidence    float64
	HasConfidence bool
	Vetoes        []decide.Veto
	Outcome       decide.Outcome
	Action        decide.Action
}

// DecisionFrom builds the row for a decision made from in.
func DecisionFrom(spriteID int64, in decide.Input, d decide.Decision) (Decision, error) {
	inputs, err := json.Marshal(in)
	if err != nil {
		return Decision{}, fmt.Errorf("store: encode decision input: %w", err)
	}
	rec := Decision{
		SpriteID: spriteID,
		At:       in.Now,
		Inputs:   inputs,
		Method:   d.Method,
		Vetoes:   d.Vetoes,
		Outcome:  d.Outcome,
		Action:   d.Action,
	}
	if d.Jev != nil {
		rec.JevModel = d.Jev.Model
		rec.JevLatency = d.Jev.Latency
		rec.Probabilities = d.Jev.Probabilities
		rec.Confidence, rec.HasConfidence = d.Jev.Confidence, true
	}
	return rec, nil
}

// InsertDecision stores a decision and returns its ID. A zero At is now.
func (s *Store) InsertDecision(ctx context.Context, d Decision) (int64, error) {
	if d.At.IsZero() {
		d.At = s.now()
	}
	if d.Vetoes == nil {
		d.Vetoes = []decide.Veto{}
	}
	if len(d.Inputs) == 0 {
		d.Inputs = json.RawMessage(`{}`)
	}
	vetoes, err := marshalJSON(d.Vetoes)
	if err != nil {
		return 0, err
	}
	var probs sql.NullString
	if d.Probabilities != nil {
		p, err := marshalJSON(d.Probabilities)
		if err != nil {
			return 0, err
		}
		probs = sql.NullString{String: p, Valid: true}
	}
	var latency sql.NullInt64
	if d.JevModel != "" || d.JevLatency > 0 {
		latency = nullInt(d.JevLatency.Milliseconds(), true)
	}
	var conf sql.NullFloat64
	if d.HasConfidence {
		conf = sql.NullFloat64{Float64: d.Confidence, Valid: true}
	}
	res, err := s.db.ExecContext(ctx, `INSERT INTO decision
		(sprite_id, at, inputs_json, method, jev_model, jev_latency_ms, probabilities_json, confidence, vetoes_json, outcome, action)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		d.SpriteID, formatTime(d.At), string(d.Inputs), string(d.Method), nullString(d.JevModel), latency, probs, conf,
		vetoes, string(d.Outcome), string(d.Action))
	if err != nil {
		return 0, fmt.Errorf("insert decision: %w", err)
	}
	return res.LastInsertId()
}

const decisionColumns = `id, sprite_id, at, inputs_json, method, jev_model, jev_latency_ms, probabilities_json, confidence, vetoes_json, outcome, action`

func scanDecision(r rowScanner) (Decision, error) {
	var (
		d                       Decision
		at, inputs, vetoes      string
		method, outcome, action string
		model, probs            sql.NullString
		latency                 sql.NullInt64
		conf                    sql.NullFloat64
	)
	if err := r.Scan(&d.ID, &d.SpriteID, &at, &inputs, &method, &model, &latency, &probs, &conf, &vetoes, &outcome, &action); err != nil {
		return d, err
	}
	var err error
	if d.At, err = parseTime(at); err != nil {
		return d, err
	}
	d.Inputs = json.RawMessage(inputs)
	d.Method, d.Outcome, d.Action = decide.Method(method), decide.Outcome(outcome), decide.Action(action)
	d.JevModel = model.String
	d.JevLatency = time.Duration(latency.Int64) * time.Millisecond
	d.Confidence, d.HasConfidence = conf.Float64, conf.Valid
	if probs.Valid {
		if err := unmarshalJSON(probs.String, &d.Probabilities); err != nil {
			return d, err
		}
	}
	return d, unmarshalJSON(vetoes, &d.Vetoes)
}

// Decision returns one decision.
func (s *Store) Decision(ctx context.Context, id int64) (Decision, error) {
	d, err := scanDecision(s.db.QueryRowContext(ctx, `SELECT `+decisionColumns+` FROM decision WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return d, fmt.Errorf("decision %d: %w", id, ErrNotFound)
	}
	return d, err
}

// RecentDecisions returns up to n decisions for a Sprite, newest first.
func (s *Store) RecentDecisions(ctx context.Context, spriteID int64, n int) ([]Decision, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+decisionColumns+` FROM decision WHERE sprite_id = ? ORDER BY at DESC, id DESC LIMIT ?`,
		spriteID, n)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Decision
	for rows.Next() {
		d, err := scanDecision(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}
