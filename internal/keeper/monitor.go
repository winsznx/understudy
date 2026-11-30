package keeper

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/winsznx/understudy/internal/copy"
	"github.com/winsznx/understudy/internal/decide"
	"github.com/winsznx/understudy/internal/jev"
	"github.com/winsznx/understudy/internal/proto"
	"github.com/winsznx/understudy/internal/sprites"
	"github.com/winsznx/understudy/internal/store"
	"github.com/winsznx/understudy/internal/view"
)

const (
	monitorEvery = 5 * time.Second
	// sleepingStatusEvery rate-limits status reads of Sprites that are
	// asleep, in case reading status wakes them (V-17 fallback).
	sleepingStatusEvery = 5 * time.Minute
	platformWindow      = 2 * time.Minute
	helperRestartWait   = 60 * time.Second
	platformNoticeEvery = time.Hour
)

// evaluation is one running freeze evaluation for a watched Sprite.
type evaluation struct {
	spriteID    int64
	kick        chan struct{}
	keepWaiting chan struct{}
	stop        context.CancelFunc

	mu          sync.Mutex
	asked       bool
	dismissed   bool
	lastStatus  time.Time
	lastPFrozen float64
	lastJev     map[string]float64
}

// statusSeen tracks when each Sprite's API status was last read.
var statusSeen sync.Map

func (k *Keeper) monitorLoop(ctx context.Context) {
	t := time.NewTicker(monitorEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		k.scan(ctx, false)
	}
}

// Sweep implements view.Backend (E2): opening the board reads every watched
// Sprite's status and probes running ones with no recent heartbeat.
func (k *Keeper) Sweep(ctx context.Context) {
	k.goWork(ctx, "sweep", func(ctx context.Context) { k.scan(ctx, true) })
}

func watchable(st store.SpriteState) bool {
	switch st {
	case store.StateRetired, store.StateMoved, store.StateSteppingIn:
		return false
	}
	return true
}

func (k *Keeper) scan(ctx context.Context, sweep bool) {
	all, err := k.Store.ListWatchedSprites(ctx, false)
	if err != nil {
		k.log.Error("listing watched sprites", "err", err)
		return
	}
	for _, ws := range all {
		if !watchable(ws.State) || k.evaluating(ws.ID) {
			continue
		}
		last, err := k.Store.LastHeartbeat(ctx, ws.ID)
		seen := err == nil
		var age time.Duration
		if seen {
			age = k.Now().Sub(last.ReceivedAt)
		}
		if seen && age < decide.FreshFor {
			statusSeen.Delete(ws.ID)
			switch ws.State {
			case store.StateLate, store.StateBusy, store.StateHelperStopped, store.StatePlatformTrouble, store.StateEvaluating, store.StateAsking:
				k.setState(ctx, ws, k.restingState(ctx, ws))
			}
			continue
		}
		if !seen && !sweep {
			continue
		}
		if v, ok := statusSeen.Load(ws.ID); ok && !sweep && k.Now().Sub(v.(time.Time)) < sleepingStatusEvery {
			continue
		}
		s, err := k.Sprites.Get(ctx, ws.Name)
		statusSeen.Store(ws.ID, k.Now())
		if err != nil {
			if sprites.IsNotFound(err) {
				k.markGone(ctx, ws)
				continue
			}
			k.startEvaluation(ctx, ws, "status read failed")
			continue
		}
		switch decide.ParseAPIStatus(s.Status) {
		case decide.StatusWarm, decide.StatusCold:
			if ws.State != k.restingState(ctx, ws) {
				k.setState(ctx, ws, k.restingState(ctx, ws))
			}
			continue
		}
		statusSeen.Delete(ws.ID)
		k.startEvaluation(ctx, ws, "heartbeat late")
	}
}

// restingState is where a Sprite returns when nothing is wrong.
func (k *Keeper) restingState(ctx context.Context, ws store.WatchedSprite) store.SpriteState {
	ok, err := k.Store.HasCompleteSave(ctx, ws.ID)
	if err != nil || !ok || ws.StandbyState == store.StandbyBuilding || ws.StandbyState == store.StandbyNone {
		return store.StateSettingUp
	}
	return store.StateProtected
}

func (k *Keeper) markGone(ctx context.Context, ws store.WatchedSprite) {
	if ws.State == store.StateAttention {
		return
	}
	k.setState(ctx, ws, store.StateAttention)
	k.event(ctx, ws, "gone", copy.Status(view.StateGone, copy.Facts{Sprite: ws.Name}), nil)
}

func (k *Keeper) evaluating(id int64) bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	_, ok := k.evals[id]
	return ok
}

func (k *Keeper) kickEvaluation(id int64) {
	k.mu.Lock()
	ev := k.evals[id]
	k.mu.Unlock()
	if ev == nil {
		return
	}
	select {
	case ev.kick <- struct{}{}:
	default:
	}
}

// startEvaluation begins probing a Sprite that may be frozen, unless an
// evaluation or step-in for it is already running.
func (k *Keeper) startEvaluation(ctx context.Context, ws store.WatchedSprite, why string) {
	if !watchable(ws.State) {
		return
	}
	k.mu.Lock()
	if _, ok := k.evals[ws.ID]; ok {
		k.mu.Unlock()
		return
	}
	ectx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	ev := &evaluation{spriteID: ws.ID, kick: make(chan struct{}, 1), keepWaiting: make(chan struct{}, 1), stop: cancel}
	k.evals[ws.ID] = ev
	k.mu.Unlock()

	k.log.Info("evaluating", "sprite", ws.Name, "why", why)
	k.goWork(ectx, "evaluate "+ws.Name, func(ctx context.Context) {
		defer func() {
			k.mu.Lock()
			delete(k.evals, ws.ID)
			k.mu.Unlock()
			cancel()
		}()
		k.evaluate(ectx, ws, ev)
	})
}

// evaluate runs probe rounds every 15 s until a decision ends it (F7).
func (k *Keeper) evaluate(ctx context.Context, ws store.WatchedSprite, ev *evaluation) {
	e := decide.NewEvaluator(k.Now())
	k.setState(ctx, ws, store.StateLate)
	var lastExecOK time.Time

	for ctx.Err() == nil {
		ws, _ = k.Store.WatchedSprite(ctx, ws.ID)
		if !watchable(ws.State) {
			return
		}
		var apiStatus decide.APIStatus = decide.StatusRunning
		var apiErr string
		var lastRunning time.Time
		if e.RoundDue(k.Now()) {
			e.BeginRound(k.Now())
			results := k.probeRound(ctx, ws.Name, k.simulating(ctx, ws.ID))
			for _, r := range results {
				p := decide.Probe{Kind: decide.ProbeKind(r.Kind), StartedAt: r.At, Elapsed: r.Elapsed, OK: r.OK, Error: r.Error}
				e.Observe(p)
				if r.Kind == sprites.ProbeExec && r.OK {
					lastExecOK = p.FinishedAt()
				}
				if !r.OK {
					k.noteFailure(ws.ID)
				}
				if r.Kind == sprites.ProbeGet {
					if r.OK && r.Sprite != nil {
						apiStatus = decide.ParseAPIStatus(r.Sprite.Status)
						if r.Sprite.LastRunningAt != nil {
							lastRunning = *r.Sprite.LastRunningAt
						}
					} else {
						apiStatus, apiErr = decide.StatusError, r.Error
					}
				}
			}
			k.checkList(ctx)
			ev.mu.Lock()
			ev.lastStatus = k.Now()
			ev.mu.Unlock()
		}

		in := k.decisionInput(ctx, ws, e, apiStatus, apiErr, lastRunning, lastExecOK)
		d := decide.Decide(in)
		if d.Method != decide.MethodRule {
			k.askJev(ctx, ws, &in)
			d = decide.Decide(in)
		}
		decisionID := k.recordDecision(ctx, ws, in, d)
		if d.Jev != nil {
			ev.mu.Lock()
			ev.lastPFrozen = d.PFrozen
			ev.lastJev = map[string]float64{}
			for c, p := range d.Jev.Probabilities {
				ev.lastJev[string(c)] = p
			}
			ev.mu.Unlock()
		}

		if done := k.act(ctx, ws, ev, e, d, decisionID); done {
			return
		}

		wait := time.Until(e.NextRoundAt())
		if wait < time.Second {
			wait = time.Second
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		case <-ev.kick:
		case <-ev.keepWaiting:
			ev.mu.Lock()
			ev.dismissed = true
			ev.mu.Unlock()
			k.event(ctx, ws, "keep_waiting", fmt.Sprintf("You chose to keep waiting for %s. Understudy keeps checking.", ws.Name), nil)
		}
	}
}

// act carries out a decision. It returns true when the evaluation is over.
func (k *Keeper) act(ctx context.Context, ws store.WatchedSprite, ev *evaluation, e *decide.Evaluator, d decide.Decision, decisionID int64) bool {
	ev.mu.Lock()
	asked, dismissed := ev.asked, ev.dismissed
	ev.mu.Unlock()

	switch d.Action {
	case decide.ActionNone:
		switch d.Outcome {
		case decide.OutcomePlatformTrouble:
			k.setState(ctx, ws, store.StatePlatformTrouble)
			k.platformNotice(ctx)
			return false
		}
		if asked {
			k.notify(ctx, copy.NotifyAnsweringAgain, copy.NotifyFacts{Facts: copy.Facts{Sprite: ws.Name}})
			k.event(ctx, ws, "answering", copy.AnsweringAgain(ws.Name), nil)
		}
		k.setState(ctx, ws, k.restingState(ctx, ws))
		return true

	case decide.ActionRestartHelper:
		k.setState(ctx, ws, store.StateHelperStopped)
		k.restartHelper(ctx, ws)
		return true

	case decide.ActionKeepWatching:
		if d.Outcome == decide.OutcomeBusy {
			k.setState(ctx, ws, store.StateBusy)
		} else {
			k.setState(ctx, ws, store.StateEvaluating)
		}
		return false

	case decide.ActionGiveUpSlow:
		k.event(ctx, ws, "slow", copy.StillSlow(ws.Name)+".", nil)
		k.setState(ctx, ws, k.restingState(ctx, ws))
		return true

	case decide.ActionAsk:
		k.setState(ctx, ws, store.StateAsking)
		if !asked && !dismissed {
			ev.mu.Lock()
			ev.asked = true
			ev.mu.Unlock()
			k.event(ctx, ws, "ask", d.Reason, map[string]any{"decision_id": decisionID})
			k.notify(ctx, copy.NotifyAsking, copy.NotifyFacts{
				Facts:        copy.Facts{Sprite: ws.Name, PFrozen: d.PFrozen},
				ChecksFailed: len(e.FailedExecProbes()),
			})
		}
		return false

	case decide.ActionStepIn:
		k.event(ctx, ws, "decision", d.Reason, map[string]any{"decision_id": decisionID, "method": d.Method})
		if _, err := k.startStepIn(ctx, ws, decisionID, store.TriggerAuto); err != nil {
			k.log.Error("starting step-in", "sprite", ws.Name, "err", err)
		}
		return true
	}
	return false
}

func (k *Keeper) probeRound(ctx context.Context, name string, simulated bool) []sprites.ProbeResult {
	out := make([]sprites.ProbeResult, 3)
	var wg sync.WaitGroup
	probes := []func(context.Context, string) sprites.ProbeResult{k.Sprites.ProbeGet, k.Sprites.ProbeExec, k.Sprites.ProbeCheckpoints}
	if simulated {
		probes[1] = func(ctx context.Context, _ string) sprites.ProbeResult {
			return k.simulatedProbe(ctx, sprites.ProbeExec)
		}
		probes[2] = func(ctx context.Context, _ string) sprites.ProbeResult {
			return k.simulatedProbe(ctx, sprites.ProbeCheckpoints)
		}
	}
	for i, f := range probes {
		wg.Add(1)
		go func(i int, f func(context.Context, string) sprites.ProbeResult) {
			defer wg.Done()
			out[i] = f(ctx, name)
		}(i, f)
	}
	wg.Wait()
	return out
}

func (k *Keeper) noteFailure(id int64) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.probeFailures[id] = k.Now()
}

func (k *Keeper) othersFailing(self int64) int {
	k.mu.Lock()
	defer k.mu.Unlock()
	n := 0
	for id, at := range k.probeFailures {
		if id != self && k.Now().Sub(at) <= platformWindow {
			n++
		}
	}
	return n
}

// checkList records whether the keeper's own GET /v1/sprites works, which
// separates "this Sprite is frozen" from "the API is down" (F7 AC3).
func (k *Keeper) checkList(ctx context.Context) {
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	_, err := k.Sprites.List(cctx, sprites.ListOptions{MaxResults: 1, Attempts: 1, Timeout: 10 * time.Second, FirstPageOnly: true})
	k.mu.Lock()
	defer k.mu.Unlock()
	k.listOK, k.listAt = err == nil, k.Now()
	k.listError = ""
	if err != nil {
		k.listError = err.Error()
	}
}

func (k *Keeper) decisionInput(ctx context.Context, ws store.WatchedSprite, e *decide.Evaluator, status decide.APIStatus, apiErr string, lastRunning, lastExecOK time.Time) decide.Input {
	in := decide.Input{
		Sprite: ws.Name, Now: k.Now(), APIStatus: status, APIError: apiErr, LastRunningAt: lastRunning,
		LastExecSuccessAt: lastExecOK, OtherSpritesFailing: k.othersFailing(ws.ID), AutoStepIn: ws.AutoStepIn,
	}
	k.mu.Lock()
	in.ListSpritesOK = k.listOK
	k.mu.Unlock()
	if last, err := k.Store.LastHeartbeat(ctx, ws.ID); err == nil {
		in.LastHeartbeatAt = last.ReceivedAt
		in.WriteLastMs = last.Payload.WriteProbe.LastMs
		in.WritePendingMs = last.Payload.WriteProbe.PendingMs
	}
	if recent, err := k.Store.RecentHeartbeats(ctx, ws.ID, 6); err == nil {
		for _, r := range recent {
			in.RecentHeartbeats = append(in.RecentHeartbeats, r.Payload)
			if a := r.Payload.AlarmValue(); a != proto.AlarmNone && a != proto.AlarmResumed {
				in.Alarms = append(in.Alarms, a)
			}
		}
	}
	in.HasCompleteSave, _ = k.Store.HasCompleteSave(ctx, ws.ID)
	return e.Input(in)
}

// askJev fills in Jev's answer, or the error that sends the decision to the
// fallback rule (F7 AC4, AC7).
func (k *Keeper) askJev(ctx context.Context, ws store.WatchedSprite, in *decide.Input) {
	if k.Jev == nil {
		in.JevError = "TypeSafe isn't connected"
		return
	}
	st := jev.State{
		Now: in.Now, APIStatus: string(in.APIStatus), Heartbeats: in.RecentHeartbeats,
		OtherSpritesFailing: in.OtherSpritesFailing, KeeperListOK: in.ListSpritesOK,
	}
	if !in.LastRunningAt.IsZero() {
		t := in.LastRunningAt
		st.LastRunningAt = &t
	}
	if !in.LastHeartbeatAt.IsZero() {
		t := in.LastHeartbeatAt
		st.LastHeartbeat = &t
	}
	k.mu.Lock()
	st.KeeperListError = k.listError
	k.mu.Unlock()
	for _, p := range in.Probes {
		st.Probes = append(st.Probes, jev.Probe{Kind: string(p.Kind), OK: p.OK, At: p.StartedAt, Elapsed: p.Elapsed, Error: p.Error})
	}
	state, err := jev.BuildState(st)
	if err != nil {
		in.JevError = err.Error()
		return
	}
	ans, err := k.Jev.Classify(ctx, state)
	if err != nil {
		in.JevError = err.Error()
		return
	}
	probs := map[decide.Condition]float64{}
	for c, p := range ans.Probabilities {
		probs[decide.Condition(c)] = p
	}
	in.Jev = &decide.JevResult{Choice: decide.Condition(ans.Choice), Probabilities: probs, Confidence: ans.Confidence, Model: ans.Model, Latency: ans.Latency}
}

func (k *Keeper) recordDecision(ctx context.Context, ws store.WatchedSprite, in decide.Input, d decide.Decision) int64 {
	rec, err := store.DecisionFrom(ws.ID, in, d)
	if err != nil {
		k.log.Error("recording decision", "err", err)
		return 0
	}
	id, err := k.Store.InsertDecision(ctx, rec)
	if err != nil {
		k.log.Error("recording decision", "err", err)
	}
	return id
}

// restartHelper handles E3: restart the service, and if no heartbeat comes
// back in 60 s, say so with the service log's tail.
func (k *Keeper) restartHelper(ctx context.Context, ws store.WatchedSprite) {
	since := k.Now()
	if _, err := k.Sprites.RestartService(ctx, ws.Name, proto.HelperServiceName); err != nil {
		k.log.Warn("restarting helper", "sprite", ws.Name, "err", err)
	}
	deadline := time.After(helperRestartWait)
	tick := time.NewTicker(5 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-deadline:
			tail := k.helperLogTail(ctx, ws.Name)
			k.event(ctx, ws, "helper", copy.HelperWontStart(copy.Facts{Sprite: ws.Name, LogTail: tail}), nil)
			ws, _ = k.Store.WatchedSprite(ctx, ws.ID)
			k.setState(ctx, ws, store.StateAttention)
			return
		case <-tick.C:
			if last, err := k.Store.LastHeartbeat(ctx, ws.ID); err == nil && last.ReceivedAt.After(since) {
				k.event(ctx, ws, "helper", fmt.Sprintf("Restarted Understudy's helper on %s. It's sending heartbeats again.", ws.Name), nil)
				ws, _ = k.Store.WatchedSprite(ctx, ws.ID)
				k.setState(ctx, ws, k.restingState(ctx, ws))
				return
			}
		}
	}
}

func (k *Keeper) helperLogTail(ctx context.Context, name string) string {
	res, err := k.Sprites.Exec(ctx, name, sprites.ExecRequest{
		Cmd:     []string{"tail", "-n", "5", "/.sprite/logs/services/" + proto.HelperServiceName + ".log"},
		Timeout: 20 * time.Second,
	})
	if err != nil {
		return err.Error()
	}
	return string(res.Stdout)
}

// platformNotice tells the owner about platform trouble at most hourly (E6).
func (k *Keeper) platformNotice(ctx context.Context) {
	last, err := time.Parse(time.RFC3339, k.setting(ctx, SettingLastPlatformNote, ""))
	if err == nil && k.Now().Sub(last) < platformNoticeEvery {
		return
	}
	_ = k.Store.SetSetting(ctx, SettingLastPlatformNote, k.Now().Format(time.RFC3339))
	k.notify(ctx, copy.NotifyPlatformTrouble, copy.NotifyFacts{})
}

// KeepWaiting implements view.Backend: it dismisses an ask. Evaluation goes
// on, and the Sprite is moved only if the owner presses Step in now.
func (k *Keeper) KeepWaiting(ctx context.Context, name string) error {
	ws, err := k.activeSprite(ctx, name)
	if err != nil {
		return userErr("not_found", 404, "Nothing here. Go to your Sprites.")
	}
	k.mu.Lock()
	ev := k.evals[ws.ID]
	k.mu.Unlock()
	if ev == nil {
		return nil
	}
	select {
	case ev.keepWaiting <- struct{}{}:
	default:
	}
	return nil
}

// evalSnapshot is what the card shows about a running evaluation.
func (k *Keeper) evalSnapshot(id int64) (pFrozen float64, jevProbs map[string]float64, running bool) {
	k.mu.Lock()
	ev := k.evals[id]
	k.mu.Unlock()
	if ev == nil {
		return 0, nil, false
	}
	ev.mu.Lock()
	defer ev.mu.Unlock()
	return ev.lastPFrozen, ev.lastJev, true
}
