// Package stepin runs the step-in as a persisted state machine (PRD 15.6).
// Each step's state is written before it starts and after it ends, so a
// keeper restart resumes at the step that was running. Steps themselves must
// be idempotent; this package only sequences, retries and records them.
package stepin

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/winsznx/understudy/internal/copy"
)

// Step statuses as stored in stepin.steps_json.
const (
	StatusWaiting = "waiting"
	StatusDoing   = "doing"
	StatusDone    = "done"
	StatusFailed  = "failed"
	// StatusSkipped marks a soft step that failed and was recorded, so the
	// step-in carried on (packages, rebuilds, report and the like).
	StatusSkipped = "skipped"
)

// Run states, besides the name of the step currently running.
const (
	StateDone   = "done"
	StateFailed = "failed"
)

// StepRecord is one entry of stepin.steps_json.
type StepRecord struct {
	Name       string     `json:"name"`
	Status     string     `json:"status"`
	StartedAt  *time.Time `json:"started_at,omitempty"`
	FinishedAt *time.Time `json:"finished_at,omitempty"`
	Detail     string     `json:"detail,omitempty"`
	Attempts   int        `json:"attempts,omitempty"`
}

// Record is the persisted step-in.
type Record struct {
	ID    int64
	Old   string
	New   string
	State string
	Steps []StepRecord
	Error string
}

// NewRecord returns a record with every step waiting.
func NewRecord(id int64, old, standby string) *Record {
	r := &Record{ID: id, Old: old, New: standby, State: copy.StepOrder[0]}
	for _, name := range copy.StepOrder {
		r.Steps = append(r.Steps, StepRecord{Name: name, Status: StatusWaiting})
	}
	return r
}

// Finished reports whether the record is in a final state.
func (r *Record) Finished() bool { return r.State == StateDone || r.State == StateFailed }

// Step does one step's work and returns the detail shown beside it. It
// must be safe to run again after a crash part-way through.
type Step func(ctx context.Context, rec *Record) (detail string, err error)

// Kind says what a step's failure does to the step-in.
type Kind int

const (
	// Hard failures stop the step-in.
	Hard Kind = iota
	// Retried failures are retried with backoff, then stop the step-in.
	Retried
	// Soft failures are recorded and the step-in continues.
	Soft
)

// Kinds follows 15.6: restore_files retries 5 times then fails; packages,
// rebuilds and the report are recorded and skipped. The old Sprite's last
// checkpoint is expected to fail on a frozen Sprite. Telling the owner,
// checkpointing and watching the new Sprite are worth doing but must never
// undo a move that already worked.
var Kinds = map[string]Kind{
	copy.StepConfirm:           Hard,
	copy.StepLastCheckpointOld: Soft,
	copy.StepWakeStandby:       Retried,
	copy.StepRestoreFiles:      Retried,
	copy.StepPackages:          Soft,
	copy.StepServices:          Soft,
	copy.StepSessions:          Soft,
	copy.StepCheckpointNew:     Soft,
	copy.StepRebuildsStarted:   Soft,
	copy.StepNotify:            Soft,
	copy.StepReport:            Soft,
	copy.StepWatchNew:          Soft,
}

// Persister writes the record. It is called before and after every step.
type Persister interface {
	SaveStepIn(ctx context.Context, rec *Record) error
}

// Hooks lets the keeper react to progress. Any field may be nil.
type Hooks struct {
	// Changed runs after every persisted change, for the board's SSE.
	Changed func(rec *Record)
	// Retrying runs before each retry of a Retried step.
	Retrying func(rec *Record, step string, attempt, of int, err error)
	// Failed runs once when the step-in stops for good.
	Failed func(rec *Record, step string, err error)
}

// Runner sequences the steps.
type Runner struct {
	Steps    map[string]Step
	Persist  Persister
	Hooks    Hooks
	Attempts int
	Backoff  time.Duration
	Now      func() time.Time
	Sleep    func(context.Context, time.Duration) error
}

// ErrMissingStep means Steps has no function for a step in StepOrder.
var ErrMissingStep = errors.New("step not implemented")

func (r *Runner) now() time.Time {
	if r.Now != nil {
		return r.Now().UTC()
	}
	return time.Now().UTC()
}

func (r *Runner) sleep(ctx context.Context, d time.Duration) error {
	if r.Sleep != nil {
		return r.Sleep(ctx, d)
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

func (r *Runner) save(ctx context.Context, rec *Record) error {
	if err := r.Persist.SaveStepIn(ctx, rec); err != nil {
		return fmt.Errorf("saving step-in %d: %w", rec.ID, err)
	}
	if r.Hooks.Changed != nil {
		r.Hooks.Changed(rec)
	}
	return nil
}

// Run carries the step-in forward from its first unfinished step. A step
// left "doing" by a crash runs again, which is why steps are idempotent.
// It returns nil when the step-in finishes, and the stopping error when it
// fails. A context cancellation leaves the record resumable.
func (r *Runner) Run(ctx context.Context, rec *Record) error {
	if rec.Finished() {
		return nil
	}
	attempts := r.Attempts
	if attempts <= 0 {
		attempts = 5
	}
	backoff := r.Backoff
	if backoff <= 0 {
		backoff = time.Second
	}

	for i := range rec.Steps {
		st := &rec.Steps[i]
		if st.Status == StatusDone || st.Status == StatusSkipped {
			continue
		}
		fn, ok := r.Steps[st.Name]
		if !ok {
			return fmt.Errorf("%w: %s", ErrMissingStep, st.Name)
		}
		kind := Kinds[st.Name]
		tries := 1
		if kind == Retried {
			tries = attempts
		}

		var err error
		var detail string
		delay := backoff
		for try := 1; try <= tries; try++ {
			started := r.now()
			st.Status, st.StartedAt, st.FinishedAt, st.Attempts = StatusDoing, &started, nil, st.Attempts+1
			rec.State = st.Name
			if serr := r.save(ctx, rec); serr != nil {
				return serr
			}
			detail, err = fn(ctx, rec)
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if err == nil {
				break
			}
			if try < tries {
				st.Detail = err.Error()
				if r.Hooks.Retrying != nil {
					r.Hooks.Retrying(rec, st.Name, try+1, tries, err)
				}
				if serr := r.save(ctx, rec); serr != nil {
					return serr
				}
				if serr := r.sleep(ctx, delay); serr != nil {
					return serr
				}
				delay *= 2
			}
		}

		finished := r.now()
		st.FinishedAt = &finished
		switch {
		case err == nil:
			st.Status, st.Detail = StatusDone, detail
		case kind == Soft:
			st.Status, st.Detail = StatusSkipped, err.Error()
		default:
			st.Status, st.Detail = StatusFailed, err.Error()
			rec.State, rec.Error = StateFailed, err.Error()
			if serr := r.save(ctx, rec); serr != nil {
				return serr
			}
			if r.Hooks.Failed != nil {
				r.Hooks.Failed(rec, st.Name, err)
			}
			return fmt.Errorf("step %s: %w", st.Name, err)
		}
		if serr := r.save(ctx, rec); serr != nil {
			return serr
		}
	}
	rec.State = StateDone
	return r.save(ctx, rec)
}
