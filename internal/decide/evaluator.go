package decide

import "time"

// Evaluator tracks one evaluation of one Sprite from the moment its
// heartbeat went late (or writes stalled) until a decision ends it. The
// keeper starts a probe round when RoundDue says so, feeds each result to
// Observe, and asks Decide what to do now. It is not safe for concurrent use;
// the keeper runs one evaluation per Sprite on one goroutine.
type Evaluator struct {
	started    time.Time
	lastRound  time.Time
	rounds     int
	probes     []Probe
	lastExecOK time.Time
}

// NewEvaluator starts an evaluation at now. The first probe round is due
// immediately.
func NewEvaluator(now time.Time) *Evaluator {
	return &Evaluator{started: now}
}

// StartedAt is when the evaluation began; the 10-minute give-up counts from
// here.
func (e *Evaluator) StartedAt() time.Time { return e.started }

// Rounds is how many probe rounds have started.
func (e *Evaluator) Rounds() int { return e.rounds }

// NextRoundAt is when the next probe round is due: at once for the first,
// then every ProbeEvery after the previous round started (F7 AC2).
func (e *Evaluator) NextRoundAt() time.Time {
	if e.rounds == 0 {
		return e.started
	}
	return e.lastRound.Add(ProbeEvery)
}

// RoundDue reports whether a probe round should start at now.
func (e *Evaluator) RoundDue(now time.Time) bool { return !now.Before(e.NextRoundAt()) }

// BeginRound records that a probe round started at now.
func (e *Evaluator) BeginRound(now time.Time) {
	e.rounds++
	e.lastRound = now
}

// Observe records one probe result.
func (e *Evaluator) Observe(p Probe) {
	e.probes = append(e.probes, p)
	if p.Kind == ProbeExec && p.OK && p.FinishedAt().After(e.lastExecOK) {
		e.lastExecOK = p.FinishedAt()
	}
}

// Probes returns every probe result so far, in the order observed.
func (e *Evaluator) Probes() []Probe { return append([]Probe(nil), e.probes...) }

// FailedExecProbes returns the failed exec probes so far, with their times.
func (e *Evaluator) FailedExecProbes() []Probe { return failedExecs(e.probes) }

// Input completes in with this evaluation's probes, start time and last exec
// success, keeping a later exec success the caller already knew of.
func (e *Evaluator) Input(in Input) Input {
	in.EvaluatingSince = e.started
	in.Probes = append(append([]Probe(nil), in.Probes...), e.probes...)
	if e.lastExecOK.After(in.LastExecSuccessAt) {
		in.LastExecSuccessAt = e.lastExecOK
	}
	return in
}

// Decide answers "what now" for this evaluation.
func (e *Evaluator) Decide(in Input) Decision { return Decide(e.Input(in)) }

// Ends reports whether a decision closes the evaluation. Keep watching and
// ask both continue it: an ask keeps probing every 15 s because it is
// withdrawn when the Sprite answers again (9.5).
func Ends(d Decision) bool {
	return d.Action != ActionKeepWatching && d.Action != ActionAsk
}
