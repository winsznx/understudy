package keeper

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/winsznx/understudy/internal/gateway"
	"github.com/winsznx/understudy/internal/proto"
	"github.com/winsznx/understudy/internal/sprites"
	"github.com/winsznx/understudy/internal/store"
	"github.com/winsznx/understudy/internal/view"
)

const (
	rehearsalCheckEvery = 15 * time.Minute
	drillDeleteTimeout  = time.Minute
	drillServiceName    = "understudy-drill-check"
)

// StartRehearsal implements view.Backend (9.7, F13).
func (k *Keeper) StartRehearsal(ctx context.Context, name string) (int64, error) {
	ws, err := k.activeSprite(ctx, name)
	if err != nil {
		return 0, view.ErrNotFound
	}
	return k.startRehearsal(ctx, ws)
}

// startRehearsal restores the latest saves into a new drill Sprite in the
// background. It never runs during a step-in (F13 AC2), and only one runs
// per Sprite at a time.
func (k *Keeper) startRehearsal(ctx context.Context, ws store.WatchedSprite) (int64, error) {
	if !watchable(ws.State) {
		return 0, userErr("stepping_in", 409, fmt.Sprintf("%s is being moved, so the rehearsal waits until that's done.", ws.Name))
	}
	if _, err := k.Store.ActiveStepIn(ctx, ws.ID); err == nil {
		return 0, userErr("stepping_in", 409, fmt.Sprintf("%s is being moved, so the rehearsal waits until that's done.", ws.Name))
	} else if !errors.Is(err, store.ErrNotFound) {
		return 0, err
	}
	for _, role := range []gateway.Role{gateway.RoleSprites, gateway.RoleBox} {
		if err := k.requiredReady(role); err != nil {
			return 0, err
		}
	}
	if ok, err := k.Store.HasCompleteSave(ctx, ws.ID); err != nil {
		return 0, err
	} else if !ok {
		return 0, userErr("no_save", 409, fmt.Sprintf("%s has no complete save in Box yet, so there's nothing to rehearse. Wait for the first save to finish.", ws.Name))
	}
	if !k.ops().begin(opRehearsal, ws.ID, k.Now()) {
		return 0, userErr("rehearsal_running", 409, fmt.Sprintf("A rehearsal for %s is already running.", ws.Name))
	}
	drill := sprites.DrillName(ws.Name, k.Now())
	id, err := k.Store.StartRehearsal(ctx, ws.ID, drill)
	if err != nil {
		k.ops().end(opRehearsal, ws.ID)
		return 0, err
	}
	k.event(ctx, ws, "rehearsal_started", fmt.Sprintf("Rehearsing %s: restoring the latest saves into %s.", ws.Name, drill), map[string]any{"rehearsal_id": id, "drill": drill})
	k.goWork(ctx, "rehearsal "+ws.Name, func(ctx context.Context) {
		defer k.ops().end(opRehearsal, ws.ID)
		k.runRehearsal(ctx, ws, id, drill)
	})
	return id, nil
}

func (k *Keeper) runRehearsal(ctx context.Context, ws store.WatchedSprite, id int64, drill string) {
	var (
		res            restoreResult
		diffs          []store.Difference
		runErr, delErr error
	)
	func() {
		defer func() { delErr = k.deleteDrill(ctx, drill) }()
		res, diffs, runErr = k.rehearseInto(ctx, ws, drill)
	}()

	status := store.RehearsalPassed
	switch {
	case runErr != nil:
		status = store.RehearsalFailed
	case len(diffs) > 0:
		status = store.RehearsalDifferences
	}
	if err := k.Store.FinishRehearsal(ctx, id, status, res.RestoredSeq, diffs); err != nil {
		k.log.Error("recording a rehearsal", "sprite", ws.Name, "err", err)
	}
	if delErr == nil {
		if err := k.Store.MarkDrillDeleted(ctx, id); err != nil {
			k.log.Error("recording a drill delete", "sprite", ws.Name, "err", err)
		}
	}
	if fresh, err := k.Store.WatchedSprite(ctx, ws.ID); err == nil {
		ws = fresh
	}
	r, err := k.Store.Rehearsal(ctx, id)
	if err != nil {
		return
	}
	plain := rehearsalSummary(ws.Name, r, k.Location(ctx), int(res.Files), res.ReposMatched)
	data := map[string]any{"rehearsal_id": id, "repos_matched": res.ReposMatched, "differences": len(diffs), "files": res.Files}
	if runErr != nil {
		plain += " " + errText(runErr)
		data["error"] = errText(runErr)
	}
	k.event(ctx, ws, "rehearsal_done", plain, data)
	if delErr != nil {
		k.event(ctx, ws, "drill_not_deleted", fmt.Sprintf("Delete %s yourself: `sprite destroy -s %s`", drill, drill), map[string]any{"drill": drill, "error": errText(delErr)})
	}
}

// deleteDrill removes a drill Sprite. A drill that was never created counts
// as deleted. It runs on a fresh deadline so a cancelled rehearsal still
// cleans up.
func (k *Keeper) deleteDrill(ctx context.Context, drill string) error {
	dctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), drillDeleteTimeout)
	defer cancel()
	err := k.Sprites.DeleteDrill(dctx, drill)
	if err == nil || sprites.IsNotFound(err) {
		return nil
	}
	return err
}

// rehearseInto creates the drill, restores with --verify, and checks the
// sessions and that services can be created (9.7).
func (k *Keeper) rehearseInto(ctx context.Context, ws store.WatchedSprite, drill string) (restoreResult, []store.Difference, error) {
	var res restoreResult
	if err := k.createSprite(ctx, drill, []string{proto.LabelShared}); err != nil {
		return res, nil, err
	}
	if err := k.installHelper(ctx, drill); err != nil {
		return res, nil, fmt.Errorf("installing the helper on %s: %s", drill, errText(err))
	}
	folder, err := k.spriteFolderPath(ctx, ws.Name, ws.SpriteID)
	if err != nil {
		return res, nil, err
	}
	res, err = k.runRestore(ctx, drill, folder, true, nil)
	if err != nil {
		return res, nil, err
	}
	diffs := []store.Difference{}
	for _, d := range res.Differences {
		diffs = append(diffs, store.Difference{Path: d.Path, Reason: d.What})
	}
	claude, _, err := k.checkSessions(ctx, drill)
	if err != nil {
		diffs = append(diffs, store.Difference{Path: claudeSessionsDir, Reason: "couldn't check the sessions: " + errText(err)})
	} else if hb, herr := k.Store.LastHeartbeat(ctx, ws.ID); herr == nil && hb.Payload.Sessions > 0 && !claude {
		diffs = append(diffs, store.Difference{Path: claudeSessionsDir, Reason: "the Claude Code sessions folder wasn't restored"})
	}
	if _, err := k.Sprites.PutService(ctx, drill, drillServiceName, sprites.ServiceRequest{Cmd: "true"}); err != nil {
		diffs = append(diffs, store.Difference{Path: "services", Reason: "couldn't create a service: " + errText(err)})
	}
	return res, diffs, nil
}

// rehearsalScheduler starts scheduled rehearsals (F13 AC2).
func (k *Keeper) rehearsalScheduler(ctx context.Context) {
	t := time.NewTicker(rehearsalCheckEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		k.scheduleRehearsals(ctx)
	}
}

func (k *Keeper) scheduleRehearsals(ctx context.Context) {
	all, err := k.Store.ListWatchedSprites(ctx, false)
	if err != nil {
		return
	}
	now := k.Now()
	for _, ws := range all {
		if ws.State != store.StateProtected || k.ops().busy(opRehearsal, ws.ID) {
			continue
		}
		var lastAt time.Time
		if rs, err := k.Store.RecentRehearsals(ctx, ws.ID, 1); err == nil && len(rs) > 0 {
			lastAt = rs[0].StartedAt
		}
		if !rehearsalDue(ws.Rehearse, lastAt, ws.LastHeartbeatAt, now) {
			continue
		}
		if _, err := k.startRehearsal(ctx, ws); err != nil {
			k.log.Info("scheduled rehearsal not started", "sprite", ws.Name, "err", err)
		}
	}
}

// rehearsalDue applies the schedule: daily_if_used at most once per 24 h
// and only when a heartbeat arrived since the last rehearsal and within the
// last day, so a Sprite nobody used isn't rehearsed; weekly once per 7 days;
// manual never.
func rehearsalDue(mode store.RehearseMode, lastAt, lastBeat, now time.Time) bool {
	switch mode {
	case store.RehearseManual:
		return false
	case store.RehearseWeekly:
		return lastAt.IsZero() || now.Sub(lastAt) >= 7*24*time.Hour
	}
	if !lastAt.IsZero() && now.Sub(lastAt) < 24*time.Hour {
		return false
	}
	return !lastBeat.IsZero() && now.Sub(lastBeat) < 24*time.Hour && lastBeat.After(lastAt)
}
