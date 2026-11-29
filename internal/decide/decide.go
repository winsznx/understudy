// Package decide turns measurements of a watched Sprite into a decision:
// leave it, ask the owner, restart the helper, or step in (PRD F7).
//
// Code measures, Jev judges frozen-or-busy, and code acts only past fixed
// thresholds. The order is fixed: plain rules first, then Jev (or the
// deterministic fallback when Jev is unreachable), then the hard vetoes.
// Vetoes are computed from the raw input on every call and applied last by
// a single function, so no path through the rules or Jev can move a Sprite
// that a veto protects.
//
// Everything here is a pure function of its input, including the clock, so
// the same input always gives the same decision and the record in the
// decision table can be replayed.
package decide

import (
	"fmt"
	"math"
	"time"

	"github.com/winsznx/understudy/internal/proto"
)

// Thresholds from F7. They are constants, not settings, because the PRD's
// safety argument and the T2 trial depend on these exact values.
const (
	FreshFor          = 25 * time.Second // F7 AC1
	HealthyWriteBelow = 2 * time.Second  // F7 AC3
	WriteStalledAfter = proto.WriteStallAfter
	ProbeEvery        = 15 * time.Second // F7 AC2
	GiveUpAfter       = 10 * time.Minute // F7 AC6

	ExecAnsweredWithin   = 20 * time.Second // F7 AC5
	MinFailedExecProbes  = 2                // F7 AC5
	MinFailedExecSpacing = 15 * time.Second // F7 AC5
	PlatformSprites      = 2                // F7 AC3: distinct watched Sprites failing

	StepInAt = 0.85 // F7 AC6
	AskAt    = 0.50 // F7 AC6

	FallbackMinFailedExec = 3                // F7 AC7
	FallbackMinSpan       = 45 * time.Second // F7 AC7
	FallbackMinSilence    = 60 * time.Second // F7 AC7
)

// APIStatus is the Sprite status from GET /v1/sprites/{name}, folded to what
// the rules distinguish.
type APIStatus string

// API statuses. StatusError means the GET itself failed.
const (
	StatusCold    APIStatus = "cold"
	StatusWarm    APIStatus = "warm"
	StatusRunning APIStatus = "running"
	StatusOther   APIStatus = "other"
	StatusError   APIStatus = "error"
)

// ParseAPIStatus maps the API's status string. Anything unknown is
// StatusOther, which the rules treat like running: only warm and cold
// explain silence.
func ParseAPIStatus(s string) APIStatus {
	switch APIStatus(s) {
	case StatusCold, StatusWarm, StatusRunning:
		return APIStatus(s)
	}
	return StatusOther
}

func (st APIStatus) asleep() bool { return st == StatusWarm || st == StatusCold }

// ProbeKind names the three probes of F7 AC2.
type ProbeKind string

// Probe kinds.
const (
	ProbeGet         ProbeKind = "get"
	ProbeExec        ProbeKind = "exec"
	ProbeCheckpoints ProbeKind = "checkpoints"
)

// Probe is one probe result. Error is the verbatim error or response body,
// kept for the decision record and Jev's state.
type Probe struct {
	Kind      ProbeKind     `json:"kind"`
	StartedAt time.Time     `json:"started_at"`
	Elapsed   time.Duration `json:"elapsed_ns"`
	OK        bool          `json:"ok"`
	Error     string        `json:"error,omitempty"`
}

// FinishedAt is when the probe's answer, or its timeout, arrived.
func (p Probe) FinishedAt() time.Time { return p.StartedAt.Add(p.Elapsed) }

// Condition is one of Jev's four choices (17.3).
type Condition string

// Jev choices.
const (
	CondFrozen          Condition = "frozen"
	CondBusy            Condition = "busy"
	CondAsleep          Condition = "asleep"
	CondPlatformTrouble Condition = "platform_trouble"
)

// JevResult is a parsed Jev answer.
type JevResult struct {
	Choice        Condition             `json:"choice"`
	Probabilities map[Condition]float64 `json:"probabilities"`
	Confidence    float64               `json:"confidence"`
	Model         string                `json:"model"`
	Latency       time.Duration         `json:"latency_ns"`
}

// usable reports whether the answer can be acted on. A malformed answer is
// treated like an unreachable Jev, so the fallback rule decides instead of a
// garbage number.
func (j *JevResult) usable() bool {
	if j == nil {
		return false
	}
	p, ok := j.Probabilities[CondFrozen]
	return ok && !math.IsNaN(p) && p >= 0 && p <= 1
}

// Input is everything one decision looks at. Zero times mean "never".
type Input struct {
	Sprite string    `json:"sprite"`
	Now    time.Time `json:"now"`

	APIStatus     APIStatus `json:"api_status"`
	APIError      string    `json:"api_error,omitempty"`
	LastRunningAt time.Time `json:"last_running_at,omitzero"`

	LastHeartbeatAt  time.Time         `json:"last_heartbeat_at,omitzero"`
	RecentHeartbeats []proto.Heartbeat `json:"recent_heartbeats,omitempty"`
	WriteLastMs      int64             `json:"write_last_ms"`
	WritePendingMs   int64             `json:"write_pending_ms"`
	Alarms           []proto.Alarm     `json:"alarms,omitempty"`

	EvaluatingSince   time.Time `json:"evaluating_since,omitzero"`
	Probes            []Probe   `json:"probes,omitempty"`
	LastExecSuccessAt time.Time `json:"last_exec_success_at,omitzero"`

	OtherSpritesFailing int  `json:"other_sprites_failing"`
	ListSpritesOK       bool `json:"list_sprites_ok"`

	HasCompleteSave bool `json:"has_complete_save"`
	AutoStepIn      bool `json:"auto_step_in"`

	Jev      *JevResult `json:"jev,omitempty"`
	JevError string     `json:"jev_error,omitempty"`
}

// HeartbeatAge is how long since the last heartbeat, or false if there has
// never been one.
func (in Input) HeartbeatAge() (time.Duration, bool) {
	if in.LastHeartbeatAt.IsZero() {
		return 0, false
	}
	return in.Now.Sub(in.LastHeartbeatAt), true
}

// HeartbeatState is the signal-level state of F7 AC1.
type HeartbeatState string

// Heartbeat states. Evaluating and the final outcomes are Outcome values.
const (
	HeartbeatFresh  HeartbeatState = "fresh"
	HeartbeatLate   HeartbeatState = "late"
	HeartbeatAsleep HeartbeatState = "asleep"
)

// HeartbeatStateOf applies F7 AC1. Silence from a warm or cold Sprite is
// sleep; silence of 25 s or more in any other status, including an API
// error and a Sprite that never sent a heartbeat, is late.
func HeartbeatStateOf(age time.Duration, seen bool, status APIStatus) HeartbeatState {
	if seen && age < FreshFor {
		return HeartbeatFresh
	}
	if status.asleep() {
		return HeartbeatAsleep
	}
	return HeartbeatLate
}

// Outcome is what the keeper concluded about the Sprite.
type Outcome string

// Outcomes. Evaluating means probes continue.
const (
	OutcomeHealthy         Outcome = "healthy"
	OutcomeAsleep          Outcome = "asleep"
	OutcomeBusy            Outcome = "busy"
	OutcomeFrozen          Outcome = "frozen"
	OutcomePlatformTrouble Outcome = "platform_trouble"
	OutcomeHelperStopped   Outcome = "helper_stopped"
	OutcomeEvaluating      Outcome = "evaluating"
)

// Action is what the keeper does next.
type Action string

// Actions.
const (
	ActionNone          Action = "none"
	ActionAsk           Action = "ask"
	ActionStepIn        Action = "step_in"
	ActionRestartHelper Action = "restart_helper"
	ActionKeepWatching  Action = "keep_watching"
	ActionGiveUpSlow    Action = "give_up_slow"
)

// Method says who decided, as stored in decision.method.
type Method string

// Methods.
const (
	MethodRule         Method = "rule"
	MethodJev          Method = "jev"
	MethodRuleFallback Method = "rule_fallback"
)

// Label is the phrase the record and board show for the method (F7 AC7).
func (m Method) Label() string {
	switch m {
	case MethodJev:
		return "decided by Jev"
	case MethodRuleFallback:
		return "decided by rule (Jev unreachable)"
	}
	return "decided by rule"
}

// VetoCode identifies a hard veto of F7 AC5.
type VetoCode string

// Vetoes. VetoNoSave turns a move into a question; every other veto blocks
// both moving and asking, because asking would invite the owner to make the
// move the veto exists to stop.
const (
	VetoExecAnswered      VetoCode = "exec_answered"
	VetoAsleep            VetoCode = "asleep"
	VetoPlatformTrouble   VetoCode = "platform_trouble"
	VetoTooFewFailedExecs VetoCode = "too_few_failed_execs"
	VetoNoSave            VetoCode = "no_save"
)

// Veto is one hard veto that held, with the sentence the board shows.
type Veto struct {
	Code   VetoCode `json:"code"`
	Reason string   `json:"reason"`
}

// Decision is the answer for one evaluation.
type Decision struct {
	Outcome   Outcome        `json:"outcome"`
	Action    Action         `json:"action"`
	Method    Method         `json:"method"`
	Heartbeat HeartbeatState `json:"heartbeat"`
	Vetoes    []Veto         `json:"vetoes"`
	// Reason is the plain board sentence for this decision.
	Reason string `json:"reason"`
	// PFrozen is Jev's probability of frozen, when Jev answered.
	PFrozen float64    `json:"p_frozen,omitempty"`
	Jev     *JevResult `json:"jev,omitempty"`
}

// Moves reports whether the decision moves the Sprite without asking.
func (d Decision) Moves() bool { return d.Action == ActionStepIn }

// Decide applies F7 to one input.
func Decide(in Input) Decision {
	age, seen := in.HeartbeatAge()
	hb := HeartbeatStateOf(age, seen, in.APIStatus)
	d := Decision{Method: MethodRule, Heartbeat: hb}

	if r, ok := rules(in, hb); ok {
		d.Outcome, d.Action, d.Reason = r.outcome, r.action, r.reason
		return enforce(in, d)
	}

	if in.Jev.usable() {
		d.Method = MethodJev
		d.Jev = in.Jev
		d.PFrozen = in.Jev.Probabilities[CondFrozen]
		d.Outcome, d.Action, d.Reason = judgeJev(in, d.PFrozen)
	} else {
		d.Method = MethodRuleFallback
		d.Outcome, d.Action, d.Reason = judgeFallback(in)
	}
	return enforce(in, d)
}

type ruleResult struct {
	outcome Outcome
	action  Action
	reason  string
}

// rules is F7 AC3, in the PRD's order.
func rules(in Input, hb HeartbeatState) (ruleResult, bool) {
	name := in.Sprite
	if in.APIStatus.asleep() {
		return ruleResult{OutcomeAsleep, ActionNone, fmt.Sprintf("%s is asleep. Nothing to do.", name)}, true
	}
	if hb == HeartbeatFresh && writeLatency(in) < HealthyWriteBelow && !writesStalled(in) {
		return ruleResult{OutcomeHealthy, ActionNone, fmt.Sprintf("%s is answering and its disk writes are fast.", name)}, true
	}
	if hb == HeartbeatLate {
		if p, ok := latestProbe(in.Probes, ProbeExec); ok && p.OK {
			return ruleResult{OutcomeHelperStopped, ActionRestartHelper,
				fmt.Sprintf("%s is answering, but Understudy's helper on it stopped. Restarting it.", name)}, true
		}
	}
	if platformTrouble(in) {
		return ruleResult{OutcomePlatformTrouble, ActionNone,
			"The Sprites API is failing for several Sprites. Understudy won't move anything until it recovers."}, true
	}
	return ruleResult{}, false
}

// judgeJev is F7 AC6 before vetoes.
func judgeJev(in Input, p float64) (Outcome, Action, string) {
	pct := percent(p)
	switch {
	case p >= StepInAt && in.AutoStepIn:
		return OutcomeFrozen, ActionStepIn, fmt.Sprintf("%s stopped answering (Jev: frozen %d%%). Stepping in.", in.Sprite, pct)
	case p >= AskAt:
		return OutcomeFrozen, ActionAsk, fmt.Sprintf("%s may be frozen (Jev: frozen %d%%). Step in now?", in.Sprite, pct)
	}
	if in.Jev.Choice == CondBusy {
		return OutcomeBusy, ActionKeepWatching, busySentence(in)
	}
	return OutcomeEvaluating, ActionKeepWatching, lateSentence(in)
}

// judgeFallback is F7 AC7: with Jev unreachable, only overwhelming evidence
// counts as frozen.
func judgeFallback(in Input) (Outcome, Action, string) {
	if !FallbackFrozen(in) {
		return OutcomeEvaluating, ActionKeepWatching, lateSentence(in)
	}
	label := MethodRuleFallback.Label()
	if in.AutoStepIn {
		return OutcomeFrozen, ActionStepIn, fmt.Sprintf("%s stopped answering (%s). Stepping in.", in.Sprite, label)
	}
	return OutcomeFrozen, ActionAsk, fmt.Sprintf("%s may be frozen (%s). Step in now?", in.Sprite, label)
}

// FallbackFrozen is the deterministic rule of F7 AC7: at least 3 failed exec
// probes spanning at least 45 s (first failed start to last failed answer),
// heartbeat silence over 60 s, and either stalled writes or no heartbeat
// ever.
func FallbackFrozen(in Input) bool {
	failed := failedExecs(in.Probes)
	if len(failed) < FallbackMinFailedExec {
		return false
	}
	first, last := failed[0].StartedAt, failed[0].FinishedAt()
	for _, p := range failed[1:] {
		if p.StartedAt.Before(first) {
			first = p.StartedAt
		}
		if p.FinishedAt().After(last) {
			last = p.FinishedAt()
		}
	}
	if last.Sub(first) < FallbackMinSpan {
		return false
	}
	age, seen := in.HeartbeatAge()
	if seen && age <= FallbackMinSilence {
		return false
	}
	return !seen || writesStalled(in)
}

// Vetoes returns every hard veto that holds for the input, in a fixed order.
// It looks only at measurements, never at Jev.
func Vetoes(in Input) []Veto {
	var vs []Veto
	if at, ok := lastExecSuccess(in); ok && in.Now.Sub(at) <= ExecAnsweredWithin {
		ago := max(in.Now.Sub(at), 0).Round(time.Second)
		vs = append(vs, Veto{VetoExecAnswered,
			fmt.Sprintf("%s answered an exec probe %s ago, so it isn't frozen.", in.Sprite, seconds(ago))})
	}
	if in.APIStatus.asleep() {
		vs = append(vs, Veto{VetoAsleep,
			fmt.Sprintf("The Sprites API says %s is %s, so it's asleep, not frozen.", in.Sprite, in.APIStatus)})
	}
	if platformTrouble(in) {
		vs = append(vs, Veto{VetoPlatformTrouble,
			"The Sprites API is failing for several Sprites, so moving now could make things worse."})
	}
	if !failedExecsSpaced(in.Probes) {
		vs = append(vs, Veto{VetoTooFewFailedExecs,
			fmt.Sprintf("Understudy needs at least 2 failed exec probes 15 s apart before moving %s.", in.Sprite)})
	}
	if !in.HasCompleteSave {
		vs = append(vs, Veto{VetoNoSave, "There's no save yet, so the standby would be empty."})
	}
	return vs
}

func hasVeto(vs []Veto, c VetoCode) bool {
	for _, v := range vs {
		if v.Code == c {
			return true
		}
	}
	return false
}

// enforce is the only way a Decision leaves this package. It computes the
// vetoes from the input, never from anything the rules or Jev produced, then
// downgrades any move or question they forbid.
func enforce(in Input, d Decision) Decision {
	vs := Vetoes(in)
	d.Vetoes = vs
	if d.Action != ActionStepIn && d.Action != ActionAsk {
		return giveUp(in, d)
	}
	switch {
	case hasVeto(vs, VetoAsleep):
		d.Outcome, d.Action, d.Reason = OutcomeAsleep, ActionNone, fmt.Sprintf("%s is asleep. Nothing to do.", in.Sprite)
	case hasVeto(vs, VetoPlatformTrouble):
		d.Outcome, d.Action = OutcomePlatformTrouble, ActionNone
		d.Reason = "The Sprites API is failing for several Sprites. Understudy won't move anything until it recovers."
	case hasVeto(vs, VetoExecAnswered):
		d.Outcome, d.Action, d.Reason = OutcomeBusy, ActionKeepWatching, busySentence(in)
	case hasVeto(vs, VetoTooFewFailedExecs):
		d.Outcome, d.Action, d.Reason = OutcomeEvaluating, ActionKeepWatching, lateSentence(in)
	case hasVeto(vs, VetoNoSave):
		d.Action, d.Reason = ActionAsk, "There's no save yet, so the standby would be empty."
	}
	return giveUp(in, d)
}

// giveUp ends an evaluation that has kept watching for 10 minutes (F7 AC6).
func giveUp(in Input, d Decision) Decision {
	if d.Action != ActionKeepWatching || in.EvaluatingSince.IsZero() || in.Now.Sub(in.EvaluatingSince) < GiveUpAfter {
		return d
	}
	d.Outcome, d.Action = OutcomeBusy, ActionGiveUpSlow
	d.Reason = fmt.Sprintf("%s is still slow but answering.", in.Sprite)
	return d
}

func writeLatency(in Input) time.Duration {
	return time.Duration(max(in.WriteLastMs, in.WritePendingMs)) * time.Millisecond
}

func writesStalled(in Input) bool {
	if time.Duration(in.WritePendingMs)*time.Millisecond >= WriteStalledAfter {
		return true
	}
	for _, a := range in.Alarms {
		if a == proto.AlarmWritesStalled {
			return true
		}
	}
	return false
}

// platformTrouble is F7 AC3's platform rule. This Sprite counts towards the
// two distinct failing Sprites when its own status call or any probe failed.
func platformTrouble(in Input) bool {
	if !in.ListSpritesOK {
		return true
	}
	failing := in.OtherSpritesFailing
	if in.APIStatus == StatusError || anyProbeFailed(in.Probes) {
		failing++
	}
	return failing >= PlatformSprites
}

func anyProbeFailed(ps []Probe) bool {
	for _, p := range ps {
		if !p.OK {
			return true
		}
	}
	return false
}

func failedExecs(ps []Probe) []Probe {
	var out []Probe
	for _, p := range ps {
		if p.Kind == ProbeExec && !p.OK {
			out = append(out, p)
		}
	}
	return out
}

// failedExecsSpaced reports whether at least two failed exec probes started
// 15 s or more apart. Two failures from one burst could share one cause, such
// as a single network blip.
func failedExecsSpaced(ps []Probe) bool {
	failed := failedExecs(ps)
	if len(failed) < MinFailedExecProbes {
		return false
	}
	first, last := failed[0].StartedAt, failed[0].StartedAt
	for _, p := range failed[1:] {
		if p.StartedAt.Before(first) {
			first = p.StartedAt
		}
		if p.StartedAt.After(last) {
			last = p.StartedAt
		}
	}
	return last.Sub(first) >= MinFailedExecSpacing
}

// latestProbe returns the most recently started probe of a kind. Start
// time, not answer time, because an older probe that timed out late says
// less about the Sprite now than a newer one that answered.
func latestProbe(ps []Probe, kind ProbeKind) (Probe, bool) {
	var best Probe
	found := false
	for _, p := range ps {
		if p.Kind == kind && (!found || !p.StartedAt.Before(best.StartedAt)) {
			best, found = p, true
		}
	}
	return best, found
}

func lastExecSuccess(in Input) (time.Time, bool) {
	at := in.LastExecSuccessAt
	for _, p := range in.Probes {
		if p.Kind == ProbeExec && p.OK && p.FinishedAt().After(at) {
			at = p.FinishedAt()
		}
	}
	return at, !at.IsZero()
}

func busySentence(in Input) string {
	if n := len(in.RecentHeartbeats); n > 0 {
		h := in.RecentHeartbeats[0]
		return fmt.Sprintf("%s is busy (CPU %.0f%%, disk writes %s), but it's answering. Not moving anything.",
			in.Sprite, h.CPUPct, writeDuration(max(h.WriteProbe.LastMs, h.WriteProbe.PendingMs)))
	}
	return fmt.Sprintf("%s is busy, but it's answering. Not moving anything.", in.Sprite)
}

func lateSentence(in Input) string {
	age, seen := in.HeartbeatAge()
	if !seen {
		return fmt.Sprintf("No word from %s yet. Checking it now.", in.Sprite)
	}
	return fmt.Sprintf("No word from %s for %s. Checking it now.", in.Sprite, seconds(age))
}

func seconds(d time.Duration) string { return fmt.Sprintf("%d s", int64(d/time.Second)) }

func writeDuration(ms int64) string {
	if ms < 1000 {
		return fmt.Sprintf("%d ms", ms)
	}
	return fmt.Sprintf("%.1f s", float64(ms)/1000)
}

func percent(p float64) int { return int(math.Round(p * 100)) }
