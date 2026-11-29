package decide

import (
	"math"
	"math/rand/v2"
	"strings"
	"testing"
	"time"

	"github.com/winsznx/understudy/internal/proto"
)

var now = time.Date(2026, 11, 28, 14, 2, 19, 0, time.UTC)

func execFail(start time.Time, elapsed time.Duration) Probe {
	return Probe{Kind: ProbeExec, StartedAt: start, Elapsed: elapsed, Error: "context deadline exceeded (Client.Timeout exceeded while awaiting headers)"}
}

func execOK(finished time.Time) Probe {
	return Probe{Kind: ProbeExec, StartedAt: finished.Add(-300 * time.Millisecond), Elapsed: 300 * time.Millisecond, OK: true}
}

func jev(p float64) *JevResult {
	choice := CondFrozen
	if p < AskAt {
		choice = CondBusy
	}
	return &JevResult{
		Choice:        choice,
		Probabilities: map[Condition]float64{CondFrozen: p, CondBusy: 1 - p},
		Confidence:    0.9, Model: "jev-1.13.0", Latency: 800 * time.Millisecond,
	}
}

// frozen is a Sprite every check agrees is frozen: running, silent for 70 s,
// writes stalled, three exec probes failed 15 s apart, a save exists, and
// Jev says frozen 0.93.
func frozen() Input {
	return Input{
		Sprite:          "mason",
		Now:             now,
		APIStatus:       StatusRunning,
		LastHeartbeatAt: now.Add(-70 * time.Second),
		WritePendingMs:  11_000,
		Alarms:          []proto.Alarm{proto.AlarmWritesStalled},
		EvaluatingSince: now.Add(-50 * time.Second),
		Probes: []Probe{
			execFail(now.Add(-50*time.Second), 20*time.Second),
			execFail(now.Add(-35*time.Second), 20*time.Second),
			execFail(now.Add(-20*time.Second), 20*time.Second),
		},
		ListSpritesOK:   true,
		HasCompleteSave: true,
		AutoStepIn:      true,
		Jev:             jev(0.93),
	}
}

func TestHeartbeatStateOf(t *testing.T) {
	cases := []struct {
		name   string
		age    time.Duration
		seen   bool
		status APIStatus
		want   HeartbeatState
	}{
		{"24.999 s is fresh", FreshFor - time.Millisecond, true, StatusRunning, HeartbeatFresh},
		{"25 s running is late", FreshFor, true, StatusRunning, HeartbeatLate},
		{"25 s in an unknown status is late", FreshFor, true, StatusOther, HeartbeatLate},
		{"25 s with the API failing is late", FreshFor, true, StatusError, HeartbeatLate},
		{"25 s warm is asleep", FreshFor, true, StatusWarm, HeartbeatAsleep},
		{"25 s cold is asleep", 10 * time.Minute, true, StatusCold, HeartbeatAsleep},
		{"never sent, running, is late", 0, false, StatusRunning, HeartbeatLate},
		{"never sent, warm, is asleep", 0, false, StatusWarm, HeartbeatAsleep},
		{"fresh while warm is still fresh", 3 * time.Second, true, StatusWarm, HeartbeatFresh},
	}
	for _, c := range cases {
		if got := HeartbeatStateOf(c.age, c.seen, c.status); got != c.want {
			t.Errorf("%s: got %s, want %s", c.name, got, c.want)
		}
	}
}

func TestParseAPIStatus(t *testing.T) {
	for in, want := range map[string]APIStatus{"cold": StatusCold, "warm": StatusWarm, "running": StatusRunning, "starting": StatusOther, "": StatusOther} {
		if got := ParseAPIStatus(in); got != want {
			t.Errorf("ParseAPIStatus(%q) = %s, want %s", in, got, want)
		}
	}
}

// TestF7 has one row per rule, veto, threshold and fallback condition of F7.
func TestF7(t *testing.T) {
	type want struct {
		outcome Outcome
		action  Action
		method  Method
		vetoes  []VetoCode // must be present
		reason  string     // exact, when set
		contain string     // substring of the reason, when set
	}
	cases := []struct {
		name string
		mod  func(*Input)
		want want
	}{
		{"baseline: every check says frozen", func(*Input) {},
			want{outcome: OutcomeFrozen, action: ActionStepIn, method: MethodJev, contain: "Jev: frozen 93%"}},

		// AC3 rules.
		{"AC3 warm is asleep", func(in *Input) { in.APIStatus = StatusWarm },
			want{outcome: OutcomeAsleep, action: ActionNone, method: MethodRule, vetoes: []VetoCode{VetoAsleep}, reason: "mason is asleep. Nothing to do."}},
		{"AC3 cold is asleep even with Jev frozen 0.99", func(in *Input) { in.APIStatus = StatusCold; in.Jev = jev(0.99) },
			want{outcome: OutcomeAsleep, action: ActionNone, method: MethodRule}},
		{"AC3 fresh heartbeat and fast writes is healthy", func(in *Input) {
			in.LastHeartbeatAt, in.WritePendingMs, in.WriteLastMs, in.Alarms = now.Add(-5*time.Second), 0, 4, nil
		}, want{outcome: OutcomeHealthy, action: ActionNone, method: MethodRule}},
		{"AC3 fresh heartbeat with 1.999 s writes is healthy", func(in *Input) {
			in.LastHeartbeatAt, in.WritePendingMs, in.WriteLastMs, in.Alarms = now.Add(-5*time.Second), 0, 1999, nil
		}, want{outcome: OutcomeHealthy, action: ActionNone, method: MethodRule}},
		{"AC3 fresh heartbeat with 2 s writes goes to Jev", func(in *Input) {
			in.LastHeartbeatAt, in.WritePendingMs, in.WriteLastMs, in.Alarms = now.Add(-5*time.Second), 0, 2000, nil
		}, want{action: ActionStepIn, method: MethodJev}},
		{"AC3 fresh heartbeat with a stall alarm goes to Jev", func(in *Input) {
			in.LastHeartbeatAt, in.WritePendingMs, in.WriteLastMs = now.Add(-5*time.Second), 0, 4
		}, want{method: MethodJev, action: ActionStepIn}},
		{"AC3 late heartbeat but exec answers is helper_stopped", func(in *Input) {
			in.Probes = append(in.Probes, execOK(now.Add(-time.Second)))
		}, want{outcome: OutcomeHelperStopped, action: ActionRestartHelper, method: MethodRule,
			reason: "mason is answering, but Understudy's helper on it stopped. Restarting it."}},
		{"AC3 this Sprite and one other failing is platform trouble", func(in *Input) { in.OtherSpritesFailing = 1 },
			want{outcome: OutcomePlatformTrouble, action: ActionNone, method: MethodRule, vetoes: []VetoCode{VetoPlatformTrouble},
				reason: "The Sprites API is failing for several Sprites. Understudy won't move anything until it recovers."}},
		{"AC3 GET /v1/sprites failing is platform trouble", func(in *Input) { in.ListSpritesOK = false; in.Jev = jev(0.99) },
			want{outcome: OutcomePlatformTrouble, action: ActionNone, method: MethodRule}},
		{"AC3 one other Sprite failing alone is not platform trouble", func(in *Input) {
			in.OtherSpritesFailing = 1
			in.Probes = nil
		}, want{outcome: OutcomeEvaluating, action: ActionKeepWatching, method: MethodJev, vetoes: []VetoCode{VetoTooFewFailedExecs}}},

		// AC4.
		{"AC4 remaining evaluations go to Jev and keep its numbers", func(in *Input) { in.Jev = jev(0.71); in.AutoStepIn = true },
			want{outcome: OutcomeFrozen, action: ActionAsk, method: MethodJev, reason: "mason may be frozen (Jev: frozen 71%). Step in now?"}},

		// AC5 vetoes.
		{"AC5 Jev frozen 0.99 but exec succeeded 10 s ago: never move", func(in *Input) {
			in.Jev = jev(0.99)
			in.LastExecSuccessAt = now.Add(-10 * time.Second)
		}, want{outcome: OutcomeBusy, action: ActionKeepWatching, method: MethodJev, vetoes: []VetoCode{VetoExecAnswered}}},
		{"AC5 exec probe in this evaluation succeeded 10 s ago: never move", func(in *Input) {
			in.Jev = jev(0.99)
			in.LastHeartbeatAt = now.Add(-5 * time.Second)
			in.Probes = append(in.Probes, execOK(now.Add(-10*time.Second)))
		}, want{outcome: OutcomeBusy, action: ActionKeepWatching, vetoes: []VetoCode{VetoExecAnswered}}},
		{"AC5 exec success exactly 20 s ago still vetoes", func(in *Input) { in.LastExecSuccessAt = now.Add(-ExecAnsweredWithin) },
			want{action: ActionKeepWatching, vetoes: []VetoCode{VetoExecAnswered}}},
		{"AC5 exec success 21 s ago no longer vetoes", func(in *Input) { in.LastExecSuccessAt = now.Add(-21 * time.Second) },
			want{outcome: OutcomeFrozen, action: ActionStepIn, method: MethodJev}},
		{"AC5 only one failed exec probe: never move", func(in *Input) { in.Probes = in.Probes[2:] },
			want{outcome: OutcomeEvaluating, action: ActionKeepWatching, vetoes: []VetoCode{VetoTooFewFailedExecs},
				reason: "No word from mason for 70 s. Checking it now."}},
		{"AC5 two failed exec probes 14 s apart: never move", func(in *Input) {
			in.Probes = []Probe{execFail(now.Add(-34*time.Second), 20*time.Second), execFail(now.Add(-20*time.Second), 20*time.Second)}
		}, want{outcome: OutcomeEvaluating, action: ActionKeepWatching, vetoes: []VetoCode{VetoTooFewFailedExecs}}},
		{"AC5 two failed exec probes 15 s apart: may move", func(in *Input) {
			in.Probes = []Probe{execFail(now.Add(-35*time.Second), 20*time.Second), execFail(now.Add(-20*time.Second), 20*time.Second)}
		}, want{outcome: OutcomeFrozen, action: ActionStepIn, method: MethodJev}},
		{"AC5 failed get and checkpoint probes don't count as exec failures", func(in *Input) {
			in.Probes = []Probe{
				{Kind: ProbeGet, StartedAt: now.Add(-40 * time.Second), Elapsed: 10 * time.Second, Error: "timeout"},
				{Kind: ProbeCheckpoints, StartedAt: now.Add(-20 * time.Second), Elapsed: 10 * time.Second, Error: "timeout"},
				execFail(now.Add(-20*time.Second), 20*time.Second),
			}
		}, want{action: ActionKeepWatching, vetoes: []VetoCode{VetoTooFewFailedExecs}}},
		{"AC5 no complete save: ask with the sentence instead of moving", func(in *Input) { in.HasCompleteSave = false; in.Jev = jev(0.99) },
			want{outcome: OutcomeFrozen, action: ActionAsk, method: MethodJev, vetoes: []VetoCode{VetoNoSave},
				reason: "There's no save yet, so the standby would be empty."}},
		{"AC5 no save and Jev unreachable: still ask, never move", func(in *Input) { in.HasCompleteSave = false; in.Jev = nil },
			want{outcome: OutcomeFrozen, action: ActionAsk, method: MethodRuleFallback, reason: "There's no save yet, so the standby would be empty."}},
		{"AC5 platform trouble from two other Sprites: no move", func(in *Input) { in.OtherSpritesFailing = 2; in.Jev = jev(0.99) },
			want{outcome: OutcomePlatformTrouble, action: ActionNone, vetoes: []VetoCode{VetoPlatformTrouble}}},

		// AC6 thresholds.
		{"AC6 p 0.85 with auto on steps in", func(in *Input) { in.Jev = jev(0.85) },
			want{outcome: OutcomeFrozen, action: ActionStepIn, method: MethodJev}},
		{"AC6 p 0.8499 asks", func(in *Input) { in.Jev = jev(0.8499) },
			want{outcome: OutcomeFrozen, action: ActionAsk, method: MethodJev}},
		{"AC6 p 0.50 asks", func(in *Input) { in.Jev = jev(0.50) },
			want{outcome: OutcomeFrozen, action: ActionAsk, method: MethodJev, reason: "mason may be frozen (Jev: frozen 50%). Step in now?"}},
		{"AC6 p 0.4999 keeps watching", func(in *Input) { in.Jev = jev(0.4999) },
			want{outcome: OutcomeBusy, action: ActionKeepWatching, method: MethodJev}},
		{"AC6 p 0.99 with auto off asks", func(in *Input) { in.Jev = jev(0.99); in.AutoStepIn = false },
			want{outcome: OutcomeFrozen, action: ActionAsk, method: MethodJev}},
		{"AC6 p 0.2 with auto off keeps watching", func(in *Input) { in.Jev = jev(0.2); in.AutoStepIn = false },
			want{action: ActionKeepWatching, method: MethodJev}},
		{"AC6 keep watching at 9 min 59 s", func(in *Input) { in.Jev = jev(0.3); in.EvaluatingSince = now.Add(-GiveUpAfter + time.Second) },
			want{action: ActionKeepWatching}},
		{"AC6 give up after 10 min", func(in *Input) { in.Jev = jev(0.3); in.EvaluatingSince = now.Add(-GiveUpAfter) },
			want{outcome: OutcomeBusy, action: ActionGiveUpSlow, reason: "mason is still slow but answering."}},
		{"AC6 give up after 10 min of exec answering despite Jev frozen", func(in *Input) {
			in.Jev = jev(0.97)
			in.LastExecSuccessAt = now.Add(-3 * time.Second)
			in.EvaluatingSince = now.Add(-11 * time.Minute)
		}, want{outcome: OutcomeBusy, action: ActionGiveUpSlow, vetoes: []VetoCode{VetoExecAnswered}}},

		// AC7 deterministic fallback.
		{"AC7 Jev unreachable: rule decides and says so", func(in *Input) { in.Jev = nil; in.JevError = "Post \"https://api.typesafe.ai/v1/systemone\": timeout" },
			want{outcome: OutcomeFrozen, action: ActionStepIn, method: MethodRuleFallback, contain: "decided by rule (Jev unreachable)"}},
		{"AC7 Jev answer without p(frozen) is treated as unreachable", func(in *Input) {
			in.Jev = &JevResult{Choice: CondFrozen, Probabilities: map[Condition]float64{CondBusy: 0.1}}
		}, want{action: ActionStepIn, method: MethodRuleFallback}},
		{"AC7 Jev answer with NaN is treated as unreachable", func(in *Input) {
			in.Jev = jev(math.NaN())
			in.LastHeartbeatAt = now.Add(-60 * time.Second)
		}, want{action: ActionKeepWatching, method: MethodRuleFallback}},
		{"AC7 Jev answer above 1 is treated as unreachable", func(in *Input) { in.Jev = jev(1.5) },
			want{action: ActionStepIn, method: MethodRuleFallback}},
		{"AC7 with auto off the fallback asks", func(in *Input) { in.Jev = nil; in.AutoStepIn = false },
			want{outcome: OutcomeFrozen, action: ActionAsk, method: MethodRuleFallback,
				reason: "mason may be frozen (decided by rule (Jev unreachable)). Step in now?"}},
		{"AC7 2 failed exec probes are not enough", func(in *Input) {
			in.Jev = nil
			in.Probes = []Probe{execFail(now.Add(-70*time.Second), 20*time.Second), execFail(now.Add(-20*time.Second), 20*time.Second)}
		}, want{outcome: OutcomeEvaluating, action: ActionKeepWatching, method: MethodRuleFallback}},
		{"AC7 3 failed exec probes spanning 44 s are not enough", func(in *Input) {
			in.Jev = nil
			in.Probes = spanned(44 * time.Second)
		}, want{action: ActionKeepWatching, method: MethodRuleFallback}},
		{"AC7 3 failed exec probes spanning 45 s are enough", func(in *Input) {
			in.Jev = nil
			in.Probes = spanned(45 * time.Second)
		}, want{action: ActionStepIn, method: MethodRuleFallback}},
		{"AC7 heartbeat 60 s old is not enough", func(in *Input) { in.Jev = nil; in.LastHeartbeatAt = now.Add(-60 * time.Second) },
			want{action: ActionKeepWatching, method: MethodRuleFallback}},
		{"AC7 heartbeat 61 s old is enough", func(in *Input) { in.Jev = nil; in.LastHeartbeatAt = now.Add(-61 * time.Second) },
			want{action: ActionStepIn, method: MethodRuleFallback}},
		{"AC7 silent 70 s but writes not stalled is not enough", func(in *Input) { in.Jev = nil; in.Alarms, in.WritePendingMs = nil, 30 },
			want{action: ActionKeepWatching, method: MethodRuleFallback}},
		{"AC7 pending write of 10 s counts as stalled without the alarm", func(in *Input) { in.Jev = nil; in.Alarms, in.WritePendingMs = nil, 10_000 },
			want{action: ActionStepIn, method: MethodRuleFallback}},
		{"AC7 no heartbeat at all counts instead of stalled writes", func(in *Input) {
			in.Jev = nil
			in.LastHeartbeatAt, in.Alarms, in.WritePendingMs = time.Time{}, nil, 0
		}, want{action: ActionStepIn, method: MethodRuleFallback}},
		{"AC7 fallback still obeys the exec veto", func(in *Input) { in.Jev = nil; in.LastExecSuccessAt = now.Add(-5 * time.Second) },
			want{outcome: OutcomeBusy, action: ActionKeepWatching, method: MethodRuleFallback, vetoes: []VetoCode{VetoExecAnswered}}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			in := frozen()
			c.mod(&in)
			d := Decide(in)
			if c.want.outcome != "" && d.Outcome != c.want.outcome {
				t.Errorf("outcome %s, want %s", d.Outcome, c.want.outcome)
			}
			if d.Action != c.want.action {
				t.Errorf("action %s, want %s", d.Action, c.want.action)
			}
			if c.want.method != "" && d.Method != c.want.method {
				t.Errorf("method %s, want %s", d.Method, c.want.method)
			}
			for _, v := range c.want.vetoes {
				if !hasVeto(d.Vetoes, v) {
					t.Errorf("veto %s missing from %+v", v, d.Vetoes)
				}
			}
			if c.want.reason != "" && d.Reason != c.want.reason {
				t.Errorf("reason %q, want %q", d.Reason, c.want.reason)
			}
			if !strings.Contains(d.Reason, c.want.contain) {
				t.Errorf("reason %q lacks %q", d.Reason, c.want.contain)
			}
			if d.Reason == "" {
				t.Error("empty reason")
			}
			for _, v := range d.Vetoes {
				if v.Reason == "" || strings.Contains(v.Reason, "%") {
					t.Errorf("veto %s has a bad sentence %q", v.Code, v.Reason)
				}
			}
			if d.Method == MethodJev && (d.Jev == nil || d.PFrozen != in.Jev.Probabilities[CondFrozen]) {
				t.Errorf("Jev numbers not carried on the decision: %+v", d)
			}
		})
	}
}

// spanned returns three failed exec probes whose first start and last
// answer are span apart, with the first two 15 s apart.
func spanned(span time.Duration) []Probe {
	start := now.Add(-span)
	return []Probe{
		execFail(start, time.Second),
		execFail(start.Add(15*time.Second), time.Second),
		execFail(now.Add(-time.Second), time.Second),
	}
}

func TestBoardCopy(t *testing.T) {
	in := frozen()
	in.Jev = jev(0.99)
	in.LastExecSuccessAt = now.Add(-4 * time.Second)
	in.RecentHeartbeats = []proto.Heartbeat{{CPUPct: 100, WriteProbe: proto.WriteProbe{LastMs: 3100}}}
	if got, want := Decide(in).Reason, "mason is busy (CPU 100%, disk writes 3.1 s), but it's answering. Not moving anything."; got != want {
		t.Errorf("busy copy %q, want %q", got, want)
	}
	in.RecentHeartbeats = []proto.Heartbeat{{CPUPct: 64.4, WriteProbe: proto.WriteProbe{LastMs: 240}}}
	if got, want := Decide(in).Reason, "mason is busy (CPU 64%, disk writes 240 ms), but it's answering. Not moving anything."; got != want {
		t.Errorf("busy copy %q, want %q", got, want)
	}

	late := frozen()
	late.LastHeartbeatAt = now.Add(-28 * time.Second)
	late.Probes = nil
	if got, want := Decide(late).Reason, "No word from mason for 28 s. Checking it now."; got != want {
		t.Errorf("late copy %q, want %q", got, want)
	}
	late.LastHeartbeatAt = time.Time{}
	if got, want := Decide(late).Reason, "No word from mason yet. Checking it now."; got != want {
		t.Errorf("never-heard copy %q, want %q", got, want)
	}

	if MethodRuleFallback.Label() != "decided by rule (Jev unreachable)" {
		t.Errorf("fallback label %q", MethodRuleFallback.Label())
	}
}

func TestVetoSentences(t *testing.T) {
	in := frozen()
	in.APIStatus = StatusWarm
	in.LastExecSuccessAt = now.Add(-10 * time.Second)
	in.ListSpritesOK = false
	in.Probes = nil
	in.HasCompleteSave = false
	want := map[VetoCode]string{
		VetoExecAnswered:      "mason answered an exec probe 10 s ago, so it isn't frozen.",
		VetoAsleep:            "The Sprites API says mason is warm, so it's asleep, not frozen.",
		VetoPlatformTrouble:   "The Sprites API is failing for several Sprites, so moving now could make things worse.",
		VetoTooFewFailedExecs: "Understudy needs at least 2 failed exec probes 15 s apart before moving mason.",
		VetoNoSave:            "There's no save yet, so the standby would be empty.",
	}
	vs := Vetoes(in)
	if len(vs) != len(want) {
		t.Fatalf("got %d vetoes, want %d: %+v", len(vs), len(want), vs)
	}
	for _, v := range vs {
		if want[v.Code] != v.Reason {
			t.Errorf("%s: %q, want %q", v.Code, v.Reason, want[v.Code])
		}
	}
}

// TestVetoesCannotBeBypassed throws random inputs at Decide and checks the
// hard vetoes against the raw measurements, independently of Vetoes().
func TestVetoesCannotBeBypassed(t *testing.T) {
	rng := rand.New(rand.NewPCG(7, 2026))
	statuses := []APIStatus{StatusCold, StatusWarm, StatusRunning, StatusOther, StatusError}
	for i := range 50_000 {
		in := Input{
			Sprite:              "mason",
			Now:                 now,
			APIStatus:           statuses[rng.IntN(len(statuses))],
			WriteLastMs:         rng.Int64N(20_000),
			WritePendingMs:      rng.Int64N(20_000),
			OtherSpritesFailing: rng.IntN(3),
			ListSpritesOK:       rng.IntN(8) != 0,
			HasCompleteSave:     rng.IntN(4) != 0,
			AutoStepIn:          rng.IntN(3) != 0,
		}
		if rng.IntN(5) != 0 {
			in.LastHeartbeatAt = now.Add(-time.Duration(rng.Int64N(int64(3 * time.Minute))))
		}
		if rng.IntN(2) == 0 {
			in.Alarms = []proto.Alarm{proto.AlarmWritesStalled}
		}
		if rng.IntN(3) == 0 {
			in.LastExecSuccessAt = now.Add(-time.Duration(rng.Int64N(int64(time.Minute))))
		}
		if rng.IntN(2) == 0 {
			in.EvaluatingSince = now.Add(-time.Duration(rng.Int64N(int64(15 * time.Minute))))
		}
		for range rng.IntN(6) {
			p := Probe{
				Kind:      []ProbeKind{ProbeGet, ProbeExec, ProbeExec, ProbeCheckpoints}[rng.IntN(4)],
				StartedAt: now.Add(-time.Duration(rng.Int64N(int64(2 * time.Minute)))),
				Elapsed:   time.Duration(rng.Int64N(int64(20 * time.Second))),
				OK:        rng.IntN(3) == 0,
			}
			in.Probes = append(in.Probes, p)
		}
		switch rng.IntN(4) {
		case 0:
			in.Jev = nil
		case 1:
			in.Jev = jev(rng.Float64())
		default:
			in.Jev = jev(0.85 + 0.15*rng.Float64())
		}

		d := Decide(in)
		move := d.Action == ActionStepIn
		invite := d.Action == ActionStepIn || d.Action == ActionAsk

		execRecent := false
		if !in.LastExecSuccessAt.IsZero() && now.Sub(in.LastExecSuccessAt) <= 20*time.Second {
			execRecent = true
		}
		var failedStarts []time.Time
		for _, p := range in.Probes {
			if p.Kind == ProbeExec && p.OK && now.Sub(p.StartedAt.Add(p.Elapsed)) <= 20*time.Second {
				execRecent = true
			}
			if p.Kind == ProbeExec && !p.OK {
				failedStarts = append(failedStarts, p.StartedAt)
			}
		}
		spaced := false
		for a := range failedStarts {
			for b := range failedStarts {
				if failedStarts[b].Sub(failedStarts[a]) >= 15*time.Second {
					spaced = true
				}
			}
		}
		asleep := in.APIStatus == StatusWarm || in.APIStatus == StatusCold

		switch {
		case execRecent && invite:
			t.Fatalf("#%d: %s although exec answered within 20 s: %+v", i, d.Action, in)
		case asleep && invite:
			t.Fatalf("#%d: %s although the API says %s", i, d.Action, in.APIStatus)
		case !in.ListSpritesOK && invite:
			t.Fatalf("#%d: %s although GET /v1/sprites failed", i, d.Action)
		case in.OtherSpritesFailing >= 2 && invite:
			t.Fatalf("#%d: %s although two other Sprites are failing", i, d.Action)
		case !spaced && invite:
			t.Fatalf("#%d: %s without 2 failed exec probes 15 s apart: %+v", i, d.Action, in.Probes)
		case !in.HasCompleteSave && move:
			t.Fatalf("#%d: stepped in with no complete save", i)
		case !in.AutoStepIn && move:
			t.Fatalf("#%d: stepped in with auto step-in off", i)
		case move && d.Method == MethodJev && d.PFrozen < StepInAt:
			t.Fatalf("#%d: stepped in at p(frozen) %.3f", i, d.PFrozen)
		case move && d.Method == MethodRuleFallback && !FallbackFrozen(in):
			t.Fatalf("#%d: fallback stepped in without its rule", i)
		case move && d.Method == MethodRule:
			t.Fatalf("#%d: a plain rule stepped in", i)
		}
	}
}

func TestEvaluator(t *testing.T) {
	t0 := now
	e := NewEvaluator(t0)
	if !e.RoundDue(t0) || !e.NextRoundAt().Equal(t0) {
		t.Fatal("the first round must be due at once")
	}
	base := frozen()
	base.Probes, base.EvaluatingSince, base.LastExecSuccessAt = nil, time.Time{}, time.Time{}

	e.BeginRound(t0)
	e.Observe(Probe{Kind: ProbeGet, StartedAt: t0, Elapsed: 80 * time.Millisecond, OK: true})
	e.Observe(execFail(t0, 20*time.Second))
	if e.RoundDue(t0.Add(14 * time.Second)) {
		t.Fatal("round due before 15 s")
	}
	in := base
	in.Now = t0.Add(20 * time.Second)
	if d := e.Decide(in); d.Action != ActionKeepWatching || !hasVeto(d.Vetoes, VetoTooFewFailedExecs) {
		t.Fatalf("after one failed exec: %+v", d)
	}

	t1 := t0.Add(ProbeEvery)
	if !e.RoundDue(t1) {
		t.Fatal("second round not due at 15 s")
	}
	e.BeginRound(t1)
	e.Observe(execFail(t1, 20*time.Second))
	if e.Rounds() != 2 || len(e.FailedExecProbes()) != 2 || len(e.Probes()) != 3 {
		t.Fatalf("rounds %d, failed %d, probes %d", e.Rounds(), len(e.FailedExecProbes()), len(e.Probes()))
	}
	in.Now = t1.Add(20 * time.Second)
	d := e.Decide(in)
	if d.Action != ActionStepIn || !Ends(d) {
		t.Fatalf("after two failed execs 15 s apart: %+v", d)
	}
	if got := e.Input(in); !got.EvaluatingSince.Equal(t0) || len(got.Probes) != 3 {
		t.Fatalf("Input not filled: %+v", got)
	}

	t2 := t1.Add(ProbeEvery)
	e.BeginRound(t2)
	e.Observe(execOK(t2.Add(400 * time.Millisecond)))
	in.Now = t2.Add(5 * time.Second)
	d = e.Decide(in)
	if d.Action == ActionStepIn || d.Action == ActionAsk || Ends(d) && d.Action != ActionRestartHelper {
		t.Fatalf("after an exec answered: %+v", d)
	}

	stale := base
	stale.Now = in.Now
	stale.LastExecSuccessAt = t0.Add(-time.Hour)
	if got := e.Input(stale); !got.LastExecSuccessAt.Equal(t2.Add(400 * time.Millisecond)) {
		t.Fatalf("Input kept the stale exec success: %v", got.LastExecSuccessAt)
	}

	slow := NewEvaluator(t0)
	in = base
	in.Jev = jev(0.2)
	in.LastHeartbeatAt = t0
	in.Now = t0.Add(GiveUpAfter)
	d = slow.Decide(in)
	if d.Action != ActionGiveUpSlow || !Ends(d) || d.Reason != "mason is still slow but answering." {
		t.Fatalf("give-up: %+v", d)
	}
	if Ends(Decision{Action: ActionAsk}) || Ends(Decision{Action: ActionKeepWatching}) {
		t.Fatal("ask and keep watching must continue the evaluation")
	}
}
