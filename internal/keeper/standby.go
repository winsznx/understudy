package keeper

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/winsznx/understudy/internal/copy"
	"github.com/winsznx/understudy/internal/envscan"
	"github.com/winsznx/understudy/internal/proto"
	"github.com/winsznx/understudy/internal/sprites"
	"github.com/winsznx/understudy/internal/store"
	"github.com/winsznx/understudy/internal/view"
)

const (
	standbyRefreshEvery = 6 * time.Hour
	standbyCheckEvery   = 10 * time.Minute
	brokenRetryAfter    = time.Hour
)

// Test seams: how long a fresh standby build waits for the watched Sprite's
// first environment manifest, and how often remote state is polled.
var (
	manifestWait    = 2 * time.Minute
	remotePollEvery = 2 * time.Second
)

func standbyHashKey(id int64) string      { return fmt.Sprintf("standby_packages_hash:%d", id) }
func standbyRefreshedKey(id int64) string { return fmt.Sprintf("standby_refreshed_at:%d", id) }

// standbyLabels are the watched Sprite's labels plus the standby and shared
// labels (9.2 step 7, DECISIONS #1). understudy-watched is never copied, so
// the standby can't be mistaken for a watched Sprite or reach the keeper's
// helper endpoints.
func standbyLabels(watched []string) []string {
	return withLabels(watched, []string{proto.LabelWatched, proto.LabelFrozen, proto.LabelKeeper}, proto.LabelStandby, proto.LabelShared)
}

// primaryLabels are for a fresh Sprite made at step-in time when the standby
// is missing or broken: it will be the primary, so it isn't a standby.
func primaryLabels(watched []string) []string {
	return withLabels(watched, []string{proto.LabelWatched, proto.LabelFrozen, proto.LabelKeeper, proto.LabelStandby}, proto.LabelShared)
}

// buildStandbyAsync builds or repairs the standby in the background, once
// per Sprite at a time.
func (k *Keeper) buildStandbyAsync(ctx context.Context, ws store.WatchedSprite) {
	if !k.ops().begin(opStandby, ws.ID, k.Now()) {
		return
	}
	k.goWork(ctx, "standby "+ws.Name, func(ctx context.Context) {
		defer k.ops().end(opStandby, ws.ID)
		k.buildStandby(ctx, ws.ID)
	})
}

// buildStandby creates the standby, installs the helper binary and the
// manifest's packages, and then leaves it alone so it sleeps (F8 AC1). The
// helper service is never created on a standby (F8 AC3).
func (k *Keeper) buildStandby(ctx context.Context, id int64) {
	ws, err := k.Store.WatchedSprite(ctx, id)
	if err != nil || !watchable(ws.State) {
		return
	}
	name := ws.StandbyName
	var existing *sprites.Sprite
	if name != "" {
		if existing, err = k.findSprite(ctx, name); err != nil {
			k.standbyFailed(ctx, ws, name, err)
			return
		}
		if existing != nil && !existing.HasLabel(proto.LabelStandby) {
			existing, name = nil, ""
		}
	}
	if name == "" {
		if name, err = k.Sprites.FreeStandbyName(ctx, ws.Name); err != nil {
			k.standbyFailed(ctx, ws, ws.Name+"-understudy", err)
			return
		}
	}
	if err := k.Store.SetStandby(ctx, ws.ID, name, store.StandbyBuilding); err != nil {
		k.log.Error("recording the standby", "sprite", ws.Name, "err", err)
		return
	}
	ws.StandbyName, ws.StandbyState = name, store.StandbyBuilding
	k.event(ctx, ws, "standby_building", fmt.Sprintf("Building the standby %s for %s.", name, ws.Name), map[string]any{"standby": name})

	labels := standbyLabels(ws.Labels)
	if existing == nil {
		k.planWarning(ctx, ws, name)
		if err := k.createSprite(ctx, name, labels); err != nil {
			k.standbyFailed(ctx, ws, name, err)
			return
		}
	} else if !hasAll(existing.Labels, labels) {
		if _, err := k.Sprites.AddLabels(ctx, name, labels...); err != nil {
			k.standbyFailed(ctx, ws, name, err)
			return
		}
	}
	if err := k.installHelper(ctx, name); err != nil {
		k.standbyFailed(ctx, ws, name, err)
		return
	}
	done, total, err := k.installStandbyPackages(ctx, ws, name, true)
	if err != nil {
		k.standbyFailed(ctx, ws, name, err)
		return
	}
	if err := k.Store.SetStandby(ctx, ws.ID, name, store.StandbyAsleep); err != nil {
		k.log.Error("recording the standby", "sprite", ws.Name, "err", err)
		return
	}
	if ws, err = k.Store.WatchedSprite(ctx, ws.ID); err != nil {
		return
	}
	k.event(ctx, ws, "standby_ready", fmt.Sprintf("%s is ready and asleep: %d of %d packages installed.", name, done, total), map[string]any{"standby": name, "done": done, "total": total})
	if ws.State == store.StateSettingUp {
		k.setState(ctx, ws, k.restingState(ctx, ws))
	}
	k.maybeFirstRehearsal(ctx, ws.ID)
}

func (k *Keeper) standbyFailed(ctx context.Context, ws store.WatchedSprite, name string, err error) {
	if serr := k.Store.SetStandby(ctx, ws.ID, name, store.StandbyBroken); serr != nil {
		k.log.Error("recording the standby", "sprite", ws.Name, "err", serr)
	}
	if fresh, ferr := k.Store.WatchedSprite(ctx, ws.ID); ferr == nil {
		ws = fresh
	}
	k.event(ctx, ws, "standby_failed", fmt.Sprintf("Couldn't build the standby %s: %s. Understudy will try again within the hour.", name, errText(err)), map[string]any{"standby": name, "error": errText(err)})
}

// createSprite makes a Sprite with labels. Create is never retried by the
// client, so a lost response is told apart from a failure by looking for
// the Sprite afterwards.
func (k *Keeper) createSprite(ctx context.Context, name string, labels []string) error {
	s, err := k.Sprites.Create(ctx, sprites.CreateRequest{Name: name, URLSettings: &sprites.URLSettingsRequest{Auth: sprites.AuthSprite}, Labels: labels})
	if err != nil {
		found, ferr := k.findSprite(ctx, name)
		if ferr != nil || found == nil || !found.HasLabel(proto.LabelShared) {
			return fmt.Errorf("creating %s: %s", name, errText(err))
		}
		s = found
	}
	if !hasAll(s.Labels, labels) {
		if _, err := k.Sprites.AddLabels(ctx, name, labels...); err != nil {
			return fmt.Errorf("labelling %s: %s", name, errText(err))
		}
	}
	return nil
}

// planWarning records an event when creating a Sprite may go past the
// plan's running or warm limits (E31). It never changes the plan.
func (k *Keeper) planWarning(ctx context.Context, ws store.WatchedSprite, name string) {
	list, err := k.Sprites.List(ctx, sprites.ListOptions{MaxResults: 500, Attempts: 1})
	if err != nil {
		return
	}
	var plain string
	switch {
	case list.RunningLimit > 0 && list.Running+1 > list.RunningLimit:
		plain = fmt.Sprintf("Creating %s may go past your plan: it allows %d running Sprites and %d are running. Understudy won't change your plan.", name, list.RunningLimit, list.Running)
	case list.WarmLimit > 0 && list.Warm+1 > list.WarmLimit:
		plain = fmt.Sprintf("Creating %s may go past your plan: it allows %d warm Sprites and %d are warm. Understudy won't change your plan.", name, list.WarmLimit, list.Warm)
	default:
		return
	}
	data := map[string]any{"running": list.Running, "running_limit": list.RunningLimit, "warm": list.Warm, "warm_limit": list.WarmLimit}
	now := k.Now()
	if u, err := k.Sprites.Usage(ctx, sprites.UsageQuery{Start: time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)}); err == nil {
		var cpu float64
		for _, b := range u.Buckets {
			cpu += b.CPUTimeSec
		}
		data["cpu_hours_this_month"] = cpu / 3600
	}
	k.event(ctx, ws, "plan_limit", plain, data)
}

// latestManifest returns the newest environment manifest. A standby built
// right after Watch races the helper's first manifest, so with wait set it
// gives the helper up to manifestWait to send one.
func (k *Keeper) latestManifest(ctx context.Context, id int64, wait bool) (proto.EnvManifest, bool) {
	deadline := time.Now().Add(manifestWait)
	for {
		m, err := k.Store.LatestEnvManifest(ctx, id)
		if err == nil {
			return m.Manifest, true
		}
		if !wait || !time.Now().Before(deadline) {
			return proto.EnvManifest{}, false
		}
		select {
		case <-ctx.Done():
			return proto.EnvManifest{}, false
		case <-time.After(remotePollEvery):
		}
	}
}

// remoteManifest asks the helper binary on a Sprite for that Sprite's own
// environment, which is what envscan.Diff compares against.
func (k *Keeper) remoteManifest(ctx context.Context, sprite string) (proto.EnvManifest, error) {
	out, err := k.remote(ctx, sprite, 2*time.Minute, proto.HelperPath, "manifest")
	if err != nil {
		return proto.EnvManifest{}, err
	}
	var m proto.EnvManifest
	if err := json.Unmarshal([]byte(out), &m); err != nil {
		return proto.EnvManifest{}, fmt.Errorf("the helper's manifest isn't valid JSON: %w", err)
	}
	return m, nil
}

func planTotal(plan envscan.InstallPlan) int {
	n := 0
	for _, inst := range plan.Installs {
		n += len(inst.Packages)
	}
	return n
}

// runInstalls runs every install command as an argv through exec, never a
// shell string built from package names. It returns how many packages went
// in and a line per failure; a failure never stops the others (F9 AC3).
func (k *Keeper) runInstalls(ctx context.Context, target string, plan envscan.InstallPlan, onBatch func(done int)) (int, []string) {
	added, done := 0, 0
	var failed []string
	for _, inst := range plan.Installs {
		perPackage := len(inst.Commands) == len(inst.Packages)
		allOK := true
		for i, cmd := range inst.Commands {
			if _, err := k.remote(ctx, target, installTimeout, cmd...); err != nil {
				allOK = false
				what := string(inst.Manager)
				if perPackage {
					what = string(inst.Manager) + " " + inst.Packages[i]
				}
				failed = append(failed, fmt.Sprintf("%s: %s", what, errText(err)))
				continue
			}
			if perPackage {
				added++
			}
		}
		if !perPackage && allOK {
			added += len(inst.Packages)
		}
		done += len(inst.Packages)
		if onBatch != nil {
			onBatch(done)
		}
	}
	return added, failed
}

// installStandbyPackages installs what the watched Sprite's manifest has
// and the standby lacks, reporting progress per package manager.
func (k *Keeper) installStandbyPackages(ctx context.Context, ws store.WatchedSprite, standby string, wait bool) (int, int, error) {
	want, ok := k.latestManifest(ctx, ws.ID, wait)
	progress := func(done, total int) {
		k.event(ctx, ws, "standby_progress",
			copy.Status(view.StateBuildingStandby, copy.Facts{Standby: standby, PackagesDone: done, PackagesTotal: total}),
			map[string]any{"done": done, "total": total, "standby": standby})
	}
	if !ok {
		progress(0, 0)
		return 0, 0, nil
	}
	have, err := k.remoteManifest(ctx, standby)
	if err != nil {
		k.log.Info("standby manifest unavailable, installing every package", "standby", standby, "err", err)
		have = proto.EnvManifest{}
	}
	plan := envscan.Diff(want, have)
	total := planTotal(plan)
	progress(0, total)
	added, failed := k.runInstalls(ctx, standby, plan, func(done int) { progress(done, total) })
	if len(failed) > 0 {
		k.event(ctx, ws, "standby_packages", fmt.Sprintf("%d packages couldn't be installed on %s. Understudy carries on without them.", len(failed), standby), map[string]any{"failed": failed})
	}
	if len(plan.Rejected) > 0 {
		names := make([]string, 0, len(plan.Rejected))
		for _, r := range plan.Rejected {
			names = append(names, string(r.Manager)+" "+r.Name+": "+r.Reason)
		}
		k.event(ctx, ws, "standby_packages", fmt.Sprintf("Skipped %d packages Understudy won't install automatically.", len(names)), map[string]any{"rejected": names})
	}
	if err := k.Store.SetSetting(ctx, standbyHashKey(ws.ID), envscan.PackagesHash(want)); err != nil {
		return added, total, err
	}
	if err := k.Store.SetSetting(ctx, standbyRefreshedKey(ws.ID), k.Now().Format(time.RFC3339)); err != nil {
		return added, total, err
	}
	return added, total, nil
}

// afterManifest refreshes the standby's packages when the manifest's
// package lists changed (F8 AC1).
func (k *Keeper) afterManifest(ctx context.Context, ws store.WatchedSprite, prev, cur proto.EnvManifest) {
	if envscan.PackagesHash(prev) == envscan.PackagesHash(cur) && k.setting(ctx, standbyHashKey(ws.ID), "") != "" {
		return
	}
	k.maybeRefreshStandby(ctx, ws)
}

// maybeRefreshStandby refreshes packages at most every 6 h, except that a
// standby that never had packages from a manifest is refreshed at once.
func (k *Keeper) maybeRefreshStandby(ctx context.Context, ws store.WatchedSprite) {
	if ws.StandbyState != store.StandbyAsleep && ws.StandbyState != store.StandbyRefreshing {
		return
	}
	if ws.StandbyName == "" || !watchable(ws.State) {
		return
	}
	m, err := k.Store.LatestEnvManifest(ctx, ws.ID)
	if err != nil {
		return
	}
	recorded := k.setting(ctx, standbyHashKey(ws.ID), "")
	if envscan.PackagesHash(m.Manifest) == recorded {
		return
	}
	if recorded != "" {
		if last, err := time.Parse(time.RFC3339, k.setting(ctx, standbyRefreshedKey(ws.ID), "")); err == nil && k.Now().Sub(last) < standbyRefreshEvery {
			return
		}
	}
	if !k.ops().begin(opStandby, ws.ID, k.Now()) {
		return
	}
	k.goWork(ctx, "refresh standby "+ws.Name, func(ctx context.Context) {
		defer k.ops().end(opStandby, ws.ID)
		k.refreshStandby(ctx, ws)
	})
}

func (k *Keeper) refreshStandby(ctx context.Context, ws store.WatchedSprite) {
	name := ws.StandbyName
	if err := k.Store.SetStandby(ctx, ws.ID, name, store.StandbyRefreshing); err != nil {
		return
	}
	added, total, err := k.installStandbyPackages(ctx, ws, name, false)
	if err != nil {
		k.standbyFailed(ctx, ws, name, err)
		return
	}
	if err := k.Store.SetStandby(ctx, ws.ID, name, store.StandbyAsleep); err != nil {
		return
	}
	k.event(ctx, ws, "standby_ready", fmt.Sprintf("Refreshed %s: installed %d of %d new packages. It's asleep again.", name, added, total), map[string]any{"standby": name, "done": added, "total": total})
}

// standbyLoop finds missing or stale standbys (F8 AC1, AC2, E11) and
// rebuilds standbys a restart left half built.
func (k *Keeper) standbyLoop(ctx context.Context) {
	t := time.NewTicker(standbyCheckEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		k.checkStandbys(ctx)
	}
}

func (k *Keeper) checkStandbys(ctx context.Context) {
	all, err := k.Store.ListWatchedSprites(ctx, false)
	if err != nil {
		return
	}
	// One list for every standby, because a Get on a sleeping standby may
	// wake it (V-17).
	list, err := k.Sprites.List(ctx, sprites.ListOptions{MaxResults: 500})
	if err != nil {
		return
	}
	exists := map[string]bool{}
	for _, s := range list.Sprites {
		exists[s.Name] = true
	}
	for _, ws := range all {
		if !watchable(ws.State) || k.ops().busy(opStandby, ws.ID) {
			continue
		}
		if _, err := k.Store.ActiveStepIn(ctx, ws.ID); err == nil {
			continue
		} else if !errors.Is(err, store.ErrNotFound) {
			continue
		}
		switch ws.StandbyState {
		case store.StandbyNone, store.StandbyBuilding, "":
			k.buildStandbyAsync(ctx, ws)
		case store.StandbyBroken:
			if k.Now().Sub(k.ops().last(opStandby, ws.ID)) >= brokenRetryAfter {
				k.buildStandbyAsync(ctx, ws)
			}
		default:
			if ws.StandbyName == "" || !exists[ws.StandbyName] {
				k.standbyMissing(ctx, ws)
				continue
			}
			k.maybeRefreshStandby(ctx, ws)
		}
	}
}

func (k *Keeper) standbyMissing(ctx context.Context, ws store.WatchedSprite) {
	name := standbyName(ws)
	if err := k.Store.SetStandby(ctx, ws.ID, ws.StandbyName, store.StandbyBroken); err != nil {
		return
	}
	ws.StandbyState = store.StandbyBroken
	k.event(ctx, ws, "standby_missing", copy.Status(view.StateStandbyMissing, copy.Facts{Standby: name}), map[string]any{"standby": name})
	k.buildStandbyAsync(ctx, ws)
}

// afterSave moves a new Sprite out of Setting up once it has a save and a
// standby, and starts the first rehearsal (9.2 step 8).
func (k *Keeper) afterSave(ctx context.Context, ws store.WatchedSprite, rec proto.SaveRecord) {
	fresh, err := k.Store.WatchedSprite(ctx, ws.ID)
	if err != nil {
		return
	}
	if fresh.State == store.StateSettingUp {
		if st := k.restingState(ctx, fresh); st != fresh.State {
			k.setState(ctx, fresh, st)
		}
	}
	if rec.Kind == proto.SaveBase {
		k.maybeFirstRehearsal(ctx, ws.ID)
	}
}

// maybeFirstRehearsal runs the first rehearsal once the base save is done
// and the standby is asleep, whichever happens last.
func (k *Keeper) maybeFirstRehearsal(ctx context.Context, id int64) {
	ws, err := k.Store.WatchedSprite(ctx, id)
	if err != nil || !watchable(ws.State) || ws.StandbyState != store.StandbyAsleep {
		return
	}
	if ok, err := k.Store.HasCompleteSave(ctx, id); err != nil || !ok {
		return
	}
	if rs, err := k.Store.RecentRehearsals(ctx, id, 1); err != nil || len(rs) > 0 {
		return
	}
	if _, err := k.startRehearsal(ctx, ws); err != nil {
		k.log.Info("first rehearsal not started", "sprite", ws.Name, "err", err)
	}
}
