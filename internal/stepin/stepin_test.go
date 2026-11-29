package stepin

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/winsznx/understudy/internal/copy"
)

// memStore keeps a JSON copy of the record, like the database does, so a
// "crash" can reload exactly what was persisted.
type memStore struct {
	saved []byte
	saves int
}

func (m *memStore) SaveStepIn(ctx context.Context, rec *Record) error {
	b, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	m.saved = b
	m.saves++
	return nil
}

func (m *memStore) load(t *testing.T) *Record {
	t.Helper()
	var r Record
	if err := json.Unmarshal(m.saved, &r); err != nil {
		t.Fatal(err)
	}
	return &r
}

func runner(store Persister, steps map[string]Step) *Runner {
	return &Runner{
		Steps: steps, Persist: store, Attempts: 5, Backoff: time.Millisecond,
		Sleep: func(context.Context, time.Duration) error { return nil },
	}
}

func allSteps(calls map[string]int, fail map[string]error) map[string]Step {
	steps := map[string]Step{}
	for _, name := range copy.StepOrder {
		name := name
		steps[name] = func(ctx context.Context, rec *Record) (string, error) {
			calls[name]++
			if err := fail[name]; err != nil {
				return "", err
			}
			return name + " ok", nil
		}
	}
	return steps
}

func TestRunsEveryStepInOrder(t *testing.T) {
	calls := map[string]int{}
	var order []string
	steps := allSteps(calls, nil)
	for _, name := range copy.StepOrder {
		name, inner := name, steps[name]
		steps[name] = func(ctx context.Context, rec *Record) (string, error) {
			order = append(order, name)
			return inner(ctx, rec)
		}
	}
	store := &memStore{}
	rec := NewRecord(1, "mason", "mason-understudy")
	if err := runner(store, steps).Run(context.Background(), rec); err != nil {
		t.Fatal(err)
	}
	if rec.State != StateDone {
		t.Fatalf("state %s", rec.State)
	}
	for i, name := range copy.StepOrder {
		if order[i] != name {
			t.Fatalf("step %d ran %s, want %s", i, order[i], name)
		}
		if rec.Steps[i].Status != StatusDone || rec.Steps[i].Detail != name+" ok" {
			t.Fatalf("%s: %+v", name, rec.Steps[i])
		}
	}
	if want := 2*len(copy.StepOrder) + 1; store.saves != want {
		t.Fatalf("persisted %d times, want %d (before and after every step)", store.saves, want)
	}
}

// TestResumesAfterCrashAtEveryStep simulates the keeper dying while each step
// runs: the step is persisted "doing", the process stops, and a new runner
// reloads the record. Earlier steps must not run again; the crashed step
// must run again; the step-in must finish.
func TestResumesAfterCrashAtEveryStep(t *testing.T) {
	for crashAt, crashName := range copy.StepOrder {
		t.Run(crashName, func(t *testing.T) {
			store := &memStore{}
			calls := map[string]int{}
			steps := allSteps(calls, nil)
			ctx, cancel := context.WithCancel(context.Background())
			steps[crashName] = func(context.Context, *Record) (string, error) {
				calls[crashName]++
				cancel()
				return "", context.Canceled
			}
			rec := NewRecord(7, "mason", "mason-understudy")
			if err := runner(store, steps).Run(ctx, rec); !errors.Is(err, context.Canceled) {
				t.Fatalf("first run: %v", err)
			}

			reloaded := store.load(t)
			if reloaded.State != crashName || reloaded.Steps[crashAt].Status != StatusDoing {
				t.Fatalf("persisted state %s / %s", reloaded.State, reloaded.Steps[crashAt].Status)
			}
			after := map[string]int{}
			if err := runner(store, allSteps(after, nil)).Run(context.Background(), reloaded); err != nil {
				t.Fatal(err)
			}
			for i, name := range copy.StepOrder {
				want := 0
				if i >= crashAt {
					want = 1
				}
				if after[name] != want {
					t.Fatalf("after crash at %s, %s ran %d times, want %d", crashName, name, after[name], want)
				}
			}
			if store.load(t).State != StateDone {
				t.Fatalf("not done after resume")
			}
		})
	}
}

func TestRestoreRetriesThenFails(t *testing.T) {
	store := &memStore{}
	calls := map[string]int{}
	boom := errors.New("Box returned 503 for save #212")
	var retries []int
	var failed string
	r := runner(store, allSteps(calls, map[string]error{copy.StepRestoreFiles: boom}))
	r.Hooks.Retrying = func(_ *Record, _ string, attempt, of int, _ error) { retries = append(retries, attempt) }
	r.Hooks.Failed = func(_ *Record, step string, _ error) { failed = step }
	rec := NewRecord(1, "mason", "mason-understudy")
	err := r.Run(context.Background(), rec)
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v", err)
	}
	if calls[copy.StepRestoreFiles] != 5 || len(retries) != 4 || retries[0] != 2 || retries[3] != 5 {
		t.Fatalf("restore ran %d times, retries %v", calls[copy.StepRestoreFiles], retries)
	}
	if rec.State != StateFailed || failed != copy.StepRestoreFiles || calls[copy.StepPackages] != 0 {
		t.Fatalf("state %s failed %q packages ran %d", rec.State, failed, calls[copy.StepPackages])
	}
	if err := r.Run(context.Background(), rec); err != nil {
		t.Fatalf("a finished record must be a no-op, got %v", err)
	}
}

func TestSoftFailuresContinue(t *testing.T) {
	store := &memStore{}
	calls := map[string]int{}
	fail := map[string]error{
		copy.StepLastCheckpointOld: errors.New("timed out after 20s"),
		copy.StepPackages:          errors.New("apt failed"),
		copy.StepReport:            errors.New("ollama down"),
	}
	rec := NewRecord(1, "mason", "mason-understudy")
	if err := runner(store, allSteps(calls, fail)).Run(context.Background(), rec); err != nil {
		t.Fatal(err)
	}
	for i, name := range copy.StepOrder {
		want := StatusDone
		if fail[name] != nil {
			want = StatusSkipped
		}
		if rec.Steps[i].Status != want {
			t.Errorf("%s: %s, want %s", name, rec.Steps[i].Status, want)
		}
		if calls[name] != 1 {
			t.Errorf("%s ran %d times; soft steps aren't retried", name, calls[name])
		}
	}
	if rec.Steps[1].Detail != "timed out after 20s" {
		t.Errorf("detail %q", rec.Steps[1].Detail)
	}
}

func TestHardFailureStopsAtOnce(t *testing.T) {
	calls := map[string]int{}
	rec := NewRecord(1, "mason", "mason-understudy")
	err := runner(&memStore{}, allSteps(calls, map[string]error{copy.StepConfirm: errors.New("vetoed")})).Run(context.Background(), rec)
	if err == nil || calls[copy.StepConfirm] != 1 || calls[copy.StepLastCheckpointOld] != 0 {
		t.Fatalf("err %v calls %v", err, calls)
	}
}

func TestMissingStep(t *testing.T) {
	err := runner(&memStore{}, map[string]Step{}).Run(context.Background(), NewRecord(1, "a", "b"))
	if !errors.Is(err, ErrMissingStep) {
		t.Fatalf("err = %v", err)
	}
}

func TestEveryStepHasAKind(t *testing.T) {
	for _, name := range copy.StepOrder {
		if _, ok := Kinds[name]; !ok {
			t.Errorf("%s has no failure kind", name)
		}
	}
}
