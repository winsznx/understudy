package keeper

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/winsznx/understudy/internal/copy"
	"github.com/winsznx/understudy/internal/envscan"
	"github.com/winsznx/understudy/internal/gateway"
	"github.com/winsznx/understudy/internal/proto"
	"github.com/winsznx/understudy/internal/sprites"
	"github.com/winsznx/understudy/internal/stepin"
	"github.com/winsznx/understudy/internal/store"
	"github.com/winsznx/understudy/internal/view"
)

const (
	lastCheckpointTimeout = 20 * time.Second
	restoreTimeout        = 45 * time.Minute
	// autoRetryAfterFailure stops the monitor from starting a new automatic
	// step-in straight after one failed; 10.6 hands that choice to the owner.
	autoRetryAfterFailure = time.Hour
)

// stepInBackoff is the first retry delay of a retried step; a test seam.
var stepInBackoff = 2 * time.Second

func stepInTargetKey(id int64) string { return fmt.Sprintf("stepin_target:%d", id) }
func stepInFreshKey(id int64) string  { return fmt.Sprintf("stepin_fresh:%d", id) }
func stepInNotifiedKey(id int64) string {
	return fmt.Sprintf("stepin_notified:%d", id)
}

// stepInTarget is the Sprite a step-in moves onto. It starts as the
// stepin row's new_name; when the standby was broken and a fresh Sprite
// took its place, the store has no way to change new_name, so the fresh
// name is kept in a setting.
func (k *Keeper) stepInTarget(ctx context.Context, st store.StepIn) string {
	return k.setting(ctx, stepInTargetKey(st.ID), st.NewName)
}

// stepLabel is how the phone message names the step a step-in stopped at
// (10.12: "Stopped at restoring files: …").
var stepLabel = map[string]string{
	copy.StepConfirm:           "confirming the freeze",
	copy.StepLastCheckpointOld: "the last checkpoint",
	copy.StepWakeStandby:       "waking the standby",
	copy.StepRestoreFiles:      "restoring files",
	copy.StepPackages:          "installing packages",
	copy.StepServices:          "recreating services",
	copy.StepSessions:          "restoring sessions",
	copy.StepCheckpointNew:     "checkpointing the new Sprite",
	copy.StepRebuildsStarted:   "starting rebuilds",
	copy.StepNotify:            "telling your phone",
	copy.StepReport:            "drafting the report",
	copy.StepWatchNew:          "watching the new Sprite",
}

// StepInNow implements view.Backend. It is always available (10.5): the
// owner typing the Sprite's name is the explicit choice the code vetoes
// exist to protect, so they don't apply here.
func (k *Keeper) StepInNow(ctx context.Context, name, confirm string) (int64, error) {
	ws, err := k.activeSprite(ctx, name)
	if err != nil {
		return 0, view.ErrNotFound
	}
	if confirm != ws.Name {
		return 0, userErr("confirm", 400, fmt.Sprintf("Type %s to confirm the move.", ws.Name))
	}
	if ws.State == store.StateMoved {
		return 0, userErr("moved", 409, fmt.Sprintf("%s was already moved to another Sprite.", ws.Name))
	}
	trigger, decisionID := store.TriggerManual, int64(0)
	if ws.State == store.StateAsking {
		trigger = store.TriggerAsked
		if ds, err := k.Store.RecentDecisions(ctx, ws.ID, 1); err == nil && len(ds) > 0 {
			decisionID = ds[0].ID
		}
	}
	return k.startStepIn(ctx, ws, decisionID, trigger)
}

// startStepIn records a step-in and runs it in the background. The stepin
// table's partial unique index makes a second concurrent request fail
// whatever the race (E14).
func (k *Keeper) startStepIn(ctx context.Context, ws store.WatchedSprite, decisionID int64, trigger store.StepInTrigger) (int64, error) {
	for _, role := range []gateway.Role{gateway.RoleSprites, gateway.RoleBox} {
		if err := k.requiredReady(role); err != nil {
			return 0, err
		}
	}
	if ok, err := k.Store.HasCompleteSave(ctx, ws.ID); err != nil {
		return 0, err
	} else if !ok {
		return 0, userErr("no_save", 409, fmt.Sprintf("%s has no complete save in Box yet, so there's nothing to move. Understudy can step in once the first save finishes.", ws.Name))
	}
	if trigger == store.TriggerAuto && k.recentlyFailedStepIn(ctx, ws.ID) {
		return 0, fmt.Errorf("an automatic step-in for %s failed less than %s ago; waiting for the owner to press Step in now", ws.Name, autoRetryAfterFailure)
	}
	target := ws.StandbyName
	if target == "" {
		if n, err := k.Sprites.FreeStandbyName(ctx, ws.Name); err == nil {
			target = n
		} else {
			target = standbyName(ws)
		}
	}
	st, err := k.Store.StartStepIn(ctx, store.NewStepIn{OldSpriteID: ws.ID, NewName: target, DecisionID: decisionID, Trigger: trigger})
	if errors.Is(err, store.ErrStepInRunning) {
		return 0, userErr("already_running", 409, copy.AlreadyRunning(ws.Name))
	}
	if err != nil {
		return 0, err
	}
	k.setState(ctx, ws, store.StateSteppingIn)
	k.event(ctx, ws, "stepin_started", fmt.Sprintf("Stepping in for %s: moving you to %s.", ws.Name, target), map[string]any{"stepin_id": st.ID, "trigger": trigger})
	k.goWork(ctx, "step-in "+ws.Name, func(ctx context.Context) { k.runStepIn(ctx, st.ID) })
	return st.ID, nil
}

func (k *Keeper) recentlyFailedStepIn(ctx context.Context, id int64) bool {
	sts, err := k.Store.ListStepIns(ctx, id)
	if err != nil || len(sts) == 0 {
		return false
	}
	last := sts[0]
	return last.State == store.StepInFailed && k.Now().Sub(last.FinishedAt) < autoRetryAfterFailure
}

// resumeStepIns carries on every step-in a keeper restart interrupted (E15).
func (k *Keeper) resumeStepIns(ctx context.Context) {
	sts, err := k.Store.UnfinishedStepIns(ctx)
	if err != nil {
		k.log.Error("listing unfinished step-ins", "err", err)
		return
	}
	for _, st := range sts {
		old, err := k.Store.WatchedSprite(ctx, st.OldSpriteID)
		if err != nil {
			continue
		}
		k.event(ctx, old, "stepin_resumed", fmt.Sprintf("The keeper restarted during the step-in for %s. Carrying on from where it stopped.", old.Name), map[string]any{"stepin_id": st.ID})
		if old.State != store.StateRetired {
			k.setState(ctx, old, store.StateSteppingIn)
		}
		id := st.ID
		k.goWork(ctx, "step-in "+old.Name, func(ctx context.Context) { k.runStepIn(ctx, id) })
	}
}

// stepInRun holds what the step functions of one step-in share.
type stepInRun struct {
	k          *Keeper
	id         int64
	old        store.WatchedSprite
	startedAt  time.Time
	decisionID int64
}

func (k *Keeper) runStepIn(ctx context.Context, id int64) {
	st, err := k.Store.StepIn(ctx, id)
	if err != nil {
		k.log.Error("reading step-in", "id", id, "err", err)
		return
	}
	old, err := k.Store.WatchedSprite(ctx, st.OldSpriteID)
	if err != nil {
		k.log.Error("reading step-in sprite", "id", id, "err", err)
		return
	}
	rec := recordFromStore(st, old.Name, k.stepInTarget(ctx, st))
	run := &stepInRun{k: k, id: id, old: old, startedAt: st.StartedAt, decisionID: st.DecisionID}
	runner := &stepin.Runner{
		Steps:    run.steps(),
		Persist:  stepInPersister{k.Store},
		Attempts: 5,
		Backoff:  stepInBackoff,
		Now:      k.Now,
		Hooks: stepin.Hooks{
			Changed: func(rec *stepin.Record) { run.publish(ctx) },
			Retrying: func(rec *stepin.Record, step string, attempt, of int, err error) {
				run.retrying(ctx, rec, step, attempt, of, err)
			},
			Failed: func(rec *stepin.Record, step string, err error) { run.failed(ctx, rec, step, err) },
		},
	}
	if err := runner.Run(ctx, rec); err != nil && rec.State != stepin.StateFailed {
		k.log.Warn("step-in paused", "sprite", old.Name, "err", err)
		return
	}
	if rec.State == stepin.StateDone {
		run.done(ctx, rec)
	}
}

func (r *stepInRun) steps() map[string]stepin.Step {
	return map[string]stepin.Step{
		copy.StepConfirm:           r.confirm,
		copy.StepLastCheckpointOld: r.lastCheckpointOld,
		copy.StepWakeStandby:       r.wakeStandby,
		copy.StepRestoreFiles:      r.restoreFiles,
		copy.StepPackages:          r.packages,
		copy.StepServices:          r.services,
		copy.StepSessions:          r.sessions,
		copy.StepCheckpointNew:     r.checkpointNew,
		copy.StepRebuildsStarted:   r.rebuildsStarted,
		copy.StepNotify:            r.notify,
		copy.StepReport:            r.report,
		copy.StepWatchNew:          r.watchNew,
	}
}

func (r *stepInRun) oldNow(ctx context.Context) store.WatchedSprite {
	if ws, err := r.k.Store.WatchedSprite(ctx, r.old.ID); err == nil {
		return ws
	}
	return r.old
}

func (r *stepInRun) publish(ctx context.Context) {
	if si, err := r.k.StepInView(ctx, r.id); err == nil {
		r.k.broker.publish(view.Update{StepIn: &si}, false)
	}
	r.k.publishSprite(ctx, r.old.ID)
}

func (r *stepInRun) retrying(ctx context.Context, rec *stepin.Record, step string, attempt, of int, err error) {
	plain := copy.StepInRetrying(copy.StepNumber(step), errText(err), attempt, of)
	r.k.event(ctx, r.oldNow(ctx), "stepin_retry", plain, map[string]any{"stepin_id": r.id, "step": step, "attempt": attempt, "of": of})
}

func (r *stepInRun) failed(ctx context.Context, rec *stepin.Record, step string, err error) {
	var seq int64
	if st, serr := r.k.Store.StepIn(ctx, r.id); serr == nil && st.HasRestoredSeq {
		seq = st.RestoredSeq
	}
	old := r.oldNow(ctx)
	r.k.event(ctx, old, "stepin_failed", copy.StepInStopped(copy.StepNumber(step), rec.New, seq), map[string]any{"stepin_id": r.id, "step": step, "error": errText(err)})
	r.k.notify(ctx, copy.NotifyStepInFailed, copy.NotifyFacts{
		Facts:     copy.Facts{Sprite: old.Name, Standby: rec.New, Error: errText(err)},
		StoppedAt: stepLabel[step],
	})
	if old.State != store.StateRetired {
		r.k.setState(ctx, old, store.StateAttention)
	}
}

func (r *stepInRun) done(ctx context.Context, rec *stepin.Record) {
	msg, _, _ := copy.StepInSuccess(rec.New)
	r.k.event(ctx, r.oldNow(ctx), "stepin_done", msg, map[string]any{"stepin_id": r.id, "new": rec.New})
	if err := r.k.backupKeeper(ctx); err != nil {
		r.k.log.Warn("keeper backup after step-in failed", "err", err)
	}
	r.k.publishBoard(ctx)
}

func (r *stepInRun) restoredSave(ctx context.Context) (store.Save, bool) {
	st, err := r.k.Store.StepIn(ctx, r.id)
	if err != nil || !st.HasRestoredSeq {
		return store.Save{}, false
	}
	sv, err := r.k.Store.Save(ctx, r.old.ID, st.RestoredSeq)
	return sv, err == nil
}

func (r *stepInRun) confirm(ctx context.Context, rec *stepin.Record) (string, error) {
	if r.decisionID == 0 {
		return fmt.Sprintf("You chose to step in for %s.", r.old.Name), nil
	}
	d, err := r.k.Store.Decision(ctx, r.decisionID)
	if err != nil {
		return "", fmt.Errorf("reading decision #%d: %w", r.decisionID, err)
	}
	return fmt.Sprintf("Decision #%d: %s, %s.", d.ID, d.Outcome, d.Method.Label()), nil
}

// lastCheckpointOld tries a checkpoint of the frozen Sprite. On a frozen
// Sprite it is expected to fail, which isn't a failed step.
func (r *stepInRun) lastCheckpointOld(ctx context.Context, rec *stepin.Record) (string, error) {
	cctx, cancel := context.WithTimeout(ctx, lastCheckpointTimeout)
	defer cancel()
	_, err := r.k.Sprites.CreateCheckpoint(cctx, r.old.Name, fmt.Sprintf("understudy: last checkpoint before stepping in [stepin %d]", r.id))
	out := map[string]any{"checkpoint_ok": err == nil}
	if err != nil {
		out["error"] = errText(err)
	}
	return jsonString(out), nil
}

// wakeStandby wakes the standby with `true`. A missing standby is replaced
// by a fresh Sprite of the same name, and one that doesn't answer by a
// fresh Sprite of the next free name, and the board says so (F8 AC2).
// Waking a cold standby: tries and the wait between them.
var (
	wakeTries      = 3
	wakeRetryAfter = 5 * time.Second
)

func (r *stepInRun) wakeStandby(ctx context.Context, rec *stepin.Record) (string, error) {
	k := r.k
	target := rec.New
	s, err := k.Sprites.Get(ctx, target)
	switch {
	case sprites.IsNotFound(err):
		if err := r.createFresh(ctx, target); err != nil {
			return "", err
		}
		plain := fmt.Sprintf("%s was missing, so Understudy created a fresh Sprite with that name instead.", target)
		k.event(ctx, r.oldNow(ctx), "standby_missing", plain, map[string]any{"standby": target, "stepin_id": r.id})
		return plain, nil
	case err != nil:
		return "", errors.New(errText(err))
	}
	ours := s.HasLabel(proto.LabelStandby) || k.setting(ctx, stepInFreshKey(r.id), "") == target
	if ours {
		// A cold standby can miss the first exec while it boots (seen live),
		// so it gets a few tries before Understudy gives up on it.
		for try := 0; try < wakeTries; try++ {
			if try > 0 {
				select {
				case <-ctx.Done():
					return "", ctx.Err()
				case <-time.After(wakeRetryAfter):
				}
			}
			if p := k.Sprites.ProbeExec(ctx, target); p.OK {
				return copy.StepText(copy.StepWakeStandby, copy.StepFacts{Standby: target}), nil
			}
		}
	}
	fresh, err := k.Sprites.FreeStandbyName(ctx, r.old.Name)
	if err != nil {
		return "", errors.New(errText(err))
	}
	if err := r.createFresh(ctx, fresh); err != nil {
		return "", err
	}
	if err := k.Store.SetSetting(ctx, stepInTargetKey(r.id), fresh); err != nil {
		return "", err
	}
	rec.New = fresh
	why := "didn't answer"
	if !ours {
		why = "isn't one of Understudy's standbys"
	}
	plain := fmt.Sprintf("%s %s, so Understudy created a fresh Sprite, %s, instead.", target, why, fresh)
	k.event(ctx, r.oldNow(ctx), "standby_missing", plain, map[string]any{"standby": target, "fresh": fresh, "stepin_id": r.id})
	return plain, nil
}

func (r *stepInRun) createFresh(ctx context.Context, name string) error {
	if err := r.k.createSprite(ctx, name, primaryLabels(r.old.Labels)); err != nil {
		return err
	}
	if err := r.k.Store.SetSetting(ctx, stepInFreshKey(r.id), name); err != nil {
		return err
	}
	var last sprites.ProbeResult
	for try := 0; try < 3; try++ {
		if last = r.k.Sprites.ProbeExec(ctx, name); last.OK {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(remotePollEvery):
		}
	}
	return fmt.Errorf("the fresh Sprite %s isn't answering: %s", name, last.Error)
}

func (r *stepInRun) restoreFiles(ctx context.Context, rec *stepin.Record) (string, error) {
	k := r.k
	target := rec.New
	if err := k.installHelper(ctx, target); err != nil {
		return "", fmt.Errorf("installing the helper on %s: %s", target, errText(err))
	}
	folder, err := k.spriteFolderPath(ctx, r.old.Name, r.old.SpriteID)
	if err != nil {
		return "", err
	}
	res, err := k.runRestore(ctx, target, folder, false, func(p restoreProgress) {
		k.event(ctx, r.oldNow(ctx), "restore_progress",
			fmt.Sprintf("Restoring files onto %s: %s of %s.", target, copy.Count(p.FilesDone), copy.Count(p.FilesTotal)),
			map[string]any{"files_done": p.FilesDone, "files_total": p.FilesTotal})
	})
	if err != nil {
		return "", err
	}
	if res.RestoredSeq <= 0 {
		return "", errors.New("the restore finished without applying a save")
	}
	var pending int64
	if hb, err := k.Store.LastHeartbeat(ctx, r.old.ID); err == nil {
		pending = int64(hb.Payload.Save.PendingFiles)
	}
	if err := k.Store.SetStepInRestore(ctx, r.id, res.RestoredSeq, res.Files, pending); err != nil {
		return "", err
	}
	if res.GapAfter > 0 {
		k.event(ctx, r.oldNow(ctx), "restore_gap", fmt.Sprintf("Save #%d is missing, so files were restored up to save #%d.", res.GapAfter, res.RestoredSeq), map[string]any{"missing": res.GapAfter, "restored_seq": res.RestoredSeq})
	}
	f := copy.StepFacts{SaveSeq: res.RestoredSeq, Files: int(res.Files), ChecksumsOK: true}
	if sv, err := k.Store.Save(ctx, r.old.ID, res.RestoredSeq); err == nil {
		f.SaveClock = sv.FinishedAt.In(k.Location(ctx)).Format("15:04:05")
	}
	return copy.StepText(copy.StepRestoreFiles, f), nil
}

// packages installs what the manifest has and the new Sprite lacks, by
// asking the new Sprite's helper for its own manifest (F9 AC3).
func (r *stepInRun) packages(ctx context.Context, rec *stepin.Record) (string, error) {
	m, err := r.k.Store.LatestEnvManifest(ctx, r.old.ID)
	if errors.Is(err, store.ErrNotFound) {
		return jsonString(map[string]any{"packages_added": 0, "note": "no environment manifest was recorded"}), nil
	}
	if err != nil {
		return "", err
	}
	have, err := r.k.remoteManifest(ctx, rec.New)
	if err != nil {
		have = proto.EnvManifest{}
	}
	plan := envscan.Diff(m.Manifest, have)
	added, failed := r.k.runInstalls(ctx, rec.New, plan, nil)
	rejected := []string{}
	for _, rj := range plan.Rejected {
		rejected = append(rejected, string(rj.Manager)+" "+rj.Name+": "+rj.Reason)
	}
	return jsonString(map[string]any{"packages_added": added, "failed": nonNil(failed), "rejected": rejected}), nil
}

// orderServices puts services after the services they need, so a PUT
// never names a dependency that doesn't exist yet. Needs outside the list
// don't hold a service back, and a cycle falls back to manifest order.
func orderServices(specs []proto.ServiceSpec) []proto.ServiceSpec {
	names := map[string]bool{}
	for _, s := range specs {
		names[s.Name] = true
	}
	placed := map[string]bool{}
	var out []proto.ServiceSpec
	remaining := specs
	for len(remaining) > 0 {
		var next []proto.ServiceSpec
		for _, s := range remaining {
			ready := true
			for _, n := range s.Needs {
				if names[n] && !placed[n] {
					ready = false
				}
			}
			if ready {
				out = append(out, s)
				placed[s.Name] = true
			} else {
				next = append(next, s)
			}
		}
		if len(next) == len(remaining) {
			return append(out, next...)
		}
		remaining = next
	}
	return out
}

// stripUnderstudyEnv drops every key Understudy sets, keeping the owner's
// own values (F9 AC4).
func stripUnderstudyEnv(env map[string]string) map[string]string {
	if env == nil {
		return nil
	}
	out := map[string]string{}
	for k, v := range env {
		keep := true
		for _, u := range proto.UnderstudyEnvKeys {
			if k == u {
				keep = false
			}
		}
		if keep {
			out[k] = v
		}
	}
	return out
}

func (r *stepInRun) services(ctx context.Context, rec *stepin.Record) (string, error) {
	m, err := r.k.Store.LatestEnvManifest(ctx, r.old.ID)
	if errors.Is(err, store.ErrNotFound) {
		return jsonString(map[string]any{"services": []string{}}), nil
	}
	if err != nil {
		return "", err
	}
	var specs []proto.ServiceSpec
	for _, s := range m.Manifest.Services {
		if s.Name != proto.HelperServiceName {
			specs = append(specs, s)
		}
	}
	ok, failed := []string{}, []string{}
	for _, s := range orderServices(specs) {
		_, err := r.k.Sprites.PutService(ctx, rec.New, s.Name, sprites.ServiceRequest{
			Cmd: s.Cmd, Args: s.Args, Needs: s.Needs, Dir: s.Dir, Env: stripUnderstudyEnv(s.Env), HTTPPort: s.HTTPPort,
		})
		if err != nil {
			failed = append(failed, fmt.Sprintf("%s: %s", s.Name, errText(err)))
			continue
		}
		ok = append(ok, s.Name)
	}
	if len(ok) == 0 && len(failed) > 0 {
		return "", errors.New(strings.Join(failed, "; "))
	}
	return jsonString(map[string]any{"services": ok, "failed": failed}), nil
}

// checkSessions reports which agent session folders exist on a Sprite.
func (k *Keeper) checkSessions(ctx context.Context, sprite string) (claude, codex bool, err error) {
	out, err := k.remote(ctx, sprite, execTimeout, "sh", "-c", `for d in "$@"; do if [ -d "$d" ]; then echo "$d"; fi; done`, "sessions", claudeSessionsDir, codexSessionsDir)
	if err != nil {
		return false, false, err
	}
	for _, line := range strings.Split(out, "\n") {
		switch strings.TrimSpace(line) {
		case claudeSessionsDir:
			claude = true
		case codexSessionsDir:
			codex = true
		}
	}
	return claude, codex, nil
}

func (r *stepInRun) sessions(ctx context.Context, rec *stepin.Record) (string, error) {
	claude, codex, err := r.k.checkSessions(ctx, rec.New)
	if err != nil {
		return "", errors.New(errText(err))
	}
	return jsonString(map[string]any{"claude": claude, "codex": codex}), nil
}

// checkpointNew checkpoints the new Sprite. The comment carries the step-in
// ID so a resumed step-in finds its own checkpoint instead of taking a
// second one (15.6).
func (r *stepInRun) checkpointNew(ctx context.Context, rec *stepin.Record) (string, error) {
	tag := fmt.Sprintf("[stepin %d]", r.id)
	if cps, err := r.k.Sprites.ListCheckpoints(ctx, rec.New); err == nil {
		for _, cp := range cps {
			if strings.Contains(cp.Comment, tag) {
				return jsonString(map[string]any{"checkpoint": cp.ID, "skipped": "already taken"}), nil
			}
		}
	}
	var seq int64
	if sv, ok := r.restoredSave(ctx); ok {
		seq = sv.Seq
	}
	comment := fmt.Sprintf("understudy: stepped in for %s at %s, save #%d %s", r.old.Name, r.startedAt.UTC().Format(time.RFC3339), seq, tag)
	res, err := r.k.Sprites.CreateCheckpoint(ctx, rec.New, comment)
	if err != nil {
		return "", errors.New(errText(err))
	}
	return jsonString(map[string]any{"checkpoint": res.Complete}), nil
}

// rebuildsStarted asks the new Sprite's helper to start rebuilding skipped
// folders. The helper backgrounds the rebuilds itself and prints one line
// per rebuild it started, which the board lists (F9 AC6).
func (r *stepInRun) rebuildsStarted(ctx context.Context, rec *stepin.Record) (string, error) {
	out, err := r.k.remote(ctx, rec.New, execTimeout, proto.HelperPath, "rebuild")
	if err != nil {
		return "", errors.New(errText(err))
	}
	return jsonString(map[string]any{"rebuilds": parseRebuilds(out)}), nil
}

func parseRebuilds(out string) []string {
	var list []string
	if err := json.Unmarshal([]byte(out), &list); err == nil {
		return nonNil(list)
	}
	list = []string{}
	for _, line := range strings.Split(out, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			list = append(list, line)
		}
	}
	return list
}

func (r *stepInRun) notify(ctx context.Context, rec *stepin.Record) (string, error) {
	text := copy.StepText(copy.StepNotify, copy.StepFacts{})
	if r.k.setting(ctx, stepInNotifiedKey(r.id), "") != "" {
		return text, nil
	}
	f := copy.Facts{Sprite: r.old.Name, Standby: rec.New}
	if sv, ok := r.restoredSave(ctx); ok {
		f.LastSaveAt = sv.FinishedAt
		if lead := r.startedAt.Sub(sv.FinishedAt); lead > 0 {
			f.SaveLeadBefore = lead
		}
	}
	r.k.notify(ctx, copy.NotifySteppedIn, copy.NotifyFacts{Facts: f})
	if err := r.k.Store.SetSetting(ctx, stepInNotifiedKey(r.id), r.k.Now().Format(time.RFC3339)); err != nil {
		return "", err
	}
	return text, nil
}

func (r *stepInRun) report(ctx context.Context, rec *stepin.Record) (string, error) {
	return r.k.draftReport(ctx, r.old, r.id, rec.New)
}

// watchNew makes the new Sprite the watched one (F9 AC7, AC8). The old
// Sprite only gains the understudy-frozen label and is otherwise left as
// it was for Fly support.
func (r *stepInRun) watchNew(ctx context.Context, rec *stepin.Record) (string, error) {
	k := r.k
	old := r.oldNow(ctx)
	if old.URLAuth == sprites.AuthPublic {
		if _, err := k.Sprites.SetURLAuth(ctx, rec.New, sprites.AuthPublic); err != nil {
			return "", fmt.Errorf("making %s's URL public like %s's: %s", rec.New, old.Name, errText(err))
		}
	}
	if _, err := k.Sprites.AddLabels(ctx, old.Name, proto.LabelFrozen); err != nil {
		k.event(ctx, old, "label", fmt.Sprintf("Couldn't add the label understudy-frozen to %s: %s.", old.Name, errText(err)), nil)
	}
	nws, err := k.watchSprite(ctx, rec.New, watchOptions{
		AutoStepIn: old.AutoStepIn, SaveIntervalS: old.SaveIntervalS, SkipPaths: old.SkipPaths,
		AllowPaths: k.allowPaths(ctx, old.ID), Rehearse: old.Rehearse, Promote: true,
	})
	if err != nil {
		if old.State != store.StateRetired {
			k.setState(ctx, old, store.StateMoved)
		}
		return "", errors.New(errText(err))
	}
	if err := k.Store.Retire(ctx, old.ID, nws.ID); err != nil && !errors.Is(err, store.ErrRetired) {
		return "", err
	}
	return copy.StepText(copy.StepWatchNew, copy.StepFacts{Standby: rec.New}), nil
}

// stepInPersister maps the runner's record onto the stepin row: waiting
// steps aren't stored, and the store's status names differ.
type stepInPersister struct{ s *store.Store }

func (p stepInPersister) SaveStepIn(ctx context.Context, rec *stepin.Record) error {
	steps := toStoreSteps(rec.Steps)
	if !rec.Finished() {
		return p.s.WriteStepInSteps(ctx, rec.ID, store.StepName(rec.State), steps)
	}
	current := store.StepConfirm
	for _, s := range steps {
		current = s.Name
	}
	if err := p.s.WriteStepInSteps(ctx, rec.ID, current, steps); err != nil {
		return err
	}
	final := store.StepInDone
	if rec.State == stepin.StateFailed {
		final = store.StepInFailed
	}
	return p.s.FinishStepIn(ctx, rec.ID, final, rec.Error)
}

var toStoreStatus = map[string]store.StepStatus{
	stepin.StatusDoing:   store.StepRunning,
	stepin.StatusDone:    store.StepOK,
	stepin.StatusFailed:  store.StepFailed,
	stepin.StatusSkipped: store.StepSkipped,
}

func toStoreSteps(steps []stepin.StepRecord) []store.StepRecord {
	out := []store.StepRecord{}
	for _, s := range steps {
		status, ok := toStoreStatus[s.Status]
		if !ok {
			continue
		}
		r := store.StepRecord{Name: store.StepName(s.Name), Status: status, Detail: s.Detail}
		if s.StartedAt != nil {
			r.StartedAt = *s.StartedAt
		}
		if s.FinishedAt != nil {
			r.FinishedAt = *s.FinishedAt
		}
		out = append(out, r)
	}
	return out
}

// recordFromStore rebuilds the runner's record from the stepin row. A step
// stored as running becomes "doing", so the runner runs it again (15.6).
func recordFromStore(st store.StepIn, old, target string) *stepin.Record {
	rec := stepin.NewRecord(st.ID, old, target)
	rec.Error = st.Error
	if st.State.Final() {
		rec.State = string(st.State)
	}
	for _, s := range st.Steps {
		for i := range rec.Steps {
			if rec.Steps[i].Name != string(s.Name) {
				continue
			}
			for from, to := range toStoreStatus {
				if to == s.Status {
					rec.Steps[i].Status = from
				}
			}
			rec.Steps[i].Detail = s.Detail
			if !s.StartedAt.IsZero() {
				t := s.StartedAt
				rec.Steps[i].StartedAt = &t
			}
			if !s.FinishedAt.IsZero() {
				t := s.FinishedAt
				rec.Steps[i].FinishedAt = &t
			}
		}
	}
	return rec
}

// restoreProgress is the helper's --progress-file.
type restoreProgress struct {
	FilesDone  int64 `json:"files_done"`
	FilesTotal int64 `json:"files_total"`
	BytesDone  int64 `json:"bytes_done"`
	BytesTotal int64 `json:"bytes_total"`
	Seq        int64 `json:"seq"`
}

// restoreDifference is one file a --verify restore found different.
type restoreDifference struct {
	Path string `json:"path"`
	What string `json:"what"`
}

// restoreResult is the helper's --result-file.
type restoreResult struct {
	RestoredSeq  int64               `json:"restored_seq"`
	Files        int64               `json:"files"`
	Bytes        int64               `json:"bytes"`
	GapAfter     int64               `json:"gap_after"`
	Error        string              `json:"error"`
	Differences  []restoreDifference `json:"differences"`
	ReposMatched int                 `json:"repos_matched"`
}

// launchDetached starts argv on a Sprite in its own session, so it keeps
// running after the exec call returns. The arguments travel as positional
// parameters, never inside the script text, so no value needs quoting.
func (k *Keeper) launchDetached(ctx context.Context, sprite, logPath string, argv ...string) error {
	cmd := append([]string{"bash", "-c", `setsid "$@" </dev/null >` + logPath + ` 2>&1 &`, "understudy-launch"}, argv...)
	_, err := k.remote(ctx, sprite, execTimeout, cmd...)
	return err
}

// helperRunning reports whether a helper subcommand is running on a Sprite.
func (k *Keeper) helperRunning(ctx context.Context, sprite, sub string) (bool, error) {
	res, err := k.Sprites.Exec(ctx, sprite, sprites.ExecRequest{Cmd: []string{"pgrep", "-f", proto.HelperPath + " " + sub}, Timeout: 30 * time.Second})
	if err != nil {
		return false, err
	}
	switch res.ExitCode {
	case 0:
		return true, nil
	case 1:
		return false, nil
	case sprites.ExitUnknown:
		return strings.TrimSpace(string(res.Stdout)) != "", nil
	}
	return false, fmt.Errorf("pgrep exited with code %d", res.ExitCode)
}

func (k *Keeper) readJSONFile(ctx context.Context, sprite, path string, v any) bool {
	b, err := k.Sprites.ReadFile(ctx, sprite, path)
	if err != nil || len(b) == 0 {
		return false
	}
	return json.Unmarshal(b, v) == nil
}

// runRestore runs `understudy-helper restore` detached on a Sprite and
// polls its progress and result files. A restore still running from before
// a keeper restart is waited for rather than started twice, and a finished
// successful one is taken as it is.
func (k *Keeper) runRestore(ctx context.Context, sprite, folder string, verify bool, onProgress func(restoreProgress)) (restoreResult, error) {
	var res restoreResult
	running, err := k.helperRunning(ctx, sprite, "restore")
	if err != nil {
		return res, fmt.Errorf("checking for a running restore on %s: %s", sprite, errText(err))
	}
	if !running {
		var prev restoreResult
		if !verify && k.readJSONFile(ctx, sprite, restoreResultPath, &prev) && prev.Error == "" && prev.RestoredSeq > 0 {
			return prev, nil
		}
		if _, err := k.remote(ctx, sprite, execTimeout, "rm", "-f", restoreProgressPath, restoreResultPath); err != nil {
			return res, fmt.Errorf("clearing the last restore's files on %s: %s", sprite, errText(err))
		}
		argv := []string{proto.HelperPath, "restore", "--sprite-dir", folder, "--progress-file", restoreProgressPath, "--result-file", restoreResultPath}
		if verify {
			argv = append(argv, "--verify")
		}
		if err := k.launchDetached(ctx, sprite, restoreLogPath, argv...); err != nil {
			return res, fmt.Errorf("starting the restore on %s: %s", sprite, errText(err))
		}
	}
	deadline := time.Now().Add(restoreTimeout)
	var last restoreProgress
	stopped := 0
	t := time.NewTicker(remotePollEvery)
	defer t.Stop()
	for poll := 1; ; poll++ {
		if k.readJSONFile(ctx, sprite, restoreResultPath, &res) {
			if res.Error != "" {
				return res, errors.New(res.Error)
			}
			return res, nil
		}
		var p restoreProgress
		if k.readJSONFile(ctx, sprite, restoreProgressPath, &p) && p != last {
			last = p
			if onProgress != nil {
				onProgress(p)
			}
		}
		if poll%5 == 0 {
			if running, err := k.helperRunning(ctx, sprite, "restore"); err == nil && !running {
				stopped++
			} else {
				stopped = 0
			}
			if stopped >= 2 {
				tail, _ := k.remote(ctx, sprite, execTimeout, "tail", "-n", "5", restoreLogPath)
				return res, fmt.Errorf("the restore on %s stopped without a result: %s", sprite, clipText(tail, 500))
			}
		}
		if time.Now().After(deadline) {
			return res, fmt.Errorf("the restore on %s didn't finish within %s", sprite, restoreTimeout)
		}
		select {
		case <-ctx.Done():
			return res, ctx.Err()
		case <-t.C:
		}
	}
}
