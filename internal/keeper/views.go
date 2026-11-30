package keeper

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/winsznx/understudy/internal/copy"
	"github.com/winsznx/understudy/internal/proto"
	"github.com/winsznx/understudy/internal/store"
	"github.com/winsznx/understudy/internal/view"
)

func isDemo(ws store.WatchedSprite) bool {
	for _, l := range ws.Labels {
		if l == proto.LabelDemo {
			return true
		}
	}
	return false
}

func standbyName(ws store.WatchedSprite) string {
	if ws.StandbyName != "" {
		return ws.StandbyName
	}
	return ws.Name + "-understudy"
}

// latestEvent returns the newest event of a kind for a Sprite in the last
// day, decoding its data into out when out is non-nil.
func (k *Keeper) latestEvent(ctx context.Context, ws store.WatchedSprite, kind string, out any) (store.Event, bool) {
	evs, err := k.Store.SpriteEventsBetween(ctx, ws.ID, k.Now().Add(-24*time.Hour), k.Now().Add(time.Minute))
	if err != nil {
		return store.Event{}, false
	}
	for i := len(evs) - 1; i >= 0; i-- {
		if evs[i].Kind == kind {
			if out != nil {
				_ = json.Unmarshal(evs[i].Data, out)
			}
			return evs[i], true
		}
	}
	return store.Event{}, false
}

type saveSummary struct {
	bases, deltas int
	bytes         int64
	last          store.Save
	hasLast       bool
}

func (k *Keeper) saveSummary(ctx context.Context, ws store.WatchedSprite) saveSummary {
	var s saveSummary
	saves, err := k.Store.ListSaves(ctx, ws.ID)
	if err != nil {
		return s
	}
	for _, sv := range saves {
		if sv.Status != "complete" {
			continue
		}
		if sv.Kind == proto.SaveBase {
			s.bases++
		} else {
			s.deltas++
		}
		s.bytes += sv.Bytes
		if !s.hasLast || sv.Seq > s.last.Seq {
			s.last, s.hasLast = sv, true
		}
	}
	return s
}

// cardFor builds a watched Sprite's board card from its stored state.
func (k *Keeper) cardFor(ctx context.Context, ws store.WatchedSprite) (view.Card, error) {
	now := k.Now()
	f := copy.Facts{Sprite: ws.Name, Standby: standbyName(ws), Now: now, Location: k.Location(ctx)}
	ss := k.saveSummary(ctx, ws)
	if ss.hasLast {
		f.LastSaveAt, f.LastGoodSaveAt = ss.last.FinishedAt, ss.last.FinishedAt
	}
	last, lastErr := k.Store.LastHeartbeat(ctx, ws.ID)
	fresh := false
	if lastErr == nil {
		hb := last.Payload
		f.WriteLatency = time.Duration(hb.WriteProbe.LastMs) * time.Millisecond
		if hb.WriteProbe.PendingMs > hb.WriteProbe.LastMs {
			f.WriteLatency = time.Duration(hb.WriteProbe.PendingMs) * time.Millisecond
		}
		f.CPUPct = hb.CPUPct
		f.LateFor = now.Sub(last.ReceivedAt)
		fresh = f.LateFor < 25*time.Second
		if p := hb.Save.Progress; p != nil {
			f.FilesDone, f.FilesTotal, f.BytesDone, f.BytesTotal = p.FilesDone, p.FilesTotal, p.BytesDone, p.BytesTotal
		}
	}

	card := view.Card{Name: ws.Name, Updated: now, Demo: isDemo(ws)}
	state := k.cardState(ctx, ws, ss, fresh, &f, &card)
	card.State = state
	card.Badge, card.Tone = copy.Badge(state)
	card.Status = copy.Status(state, f)
	card.Attention = copy.Attention(state)

	var rehearsalLine string
	if rs, err := k.Store.RecentRehearsals(ctx, ws.ID, 1); err == nil && len(rs) > 0 {
		r := rs[0]
		rehearsalLine = copy.RehearsalFooter(now, r.StartedAt, r.Duration, len(r.Differences))
		if r.Status == store.RehearsalFailed {
			rehearsalLine = copy.RehearsalFailedFooter(now, r.StartedAt)
		}
	} else {
		rehearsalLine = copy.RehearsalFooter(now, time.Time{}, 0, 0)
	}
	card.Footer = []string{rehearsalLine, copy.SavesFooter(ss.bases, ss.deltas, ss.bytes)}
	if card.Demo {
		card.Footer = card.Footer[:1]
	}
	return card, nil
}

func (k *Keeper) cardState(ctx context.Context, ws store.WatchedSprite, ss saveSummary, fresh bool, f *copy.Facts, card *view.Card) view.CardState {
	if p, probs, ok := k.evalSnapshot(ws.ID); ok && probs != nil {
		f.PFrozen = p
		card.Jev = copy.JevLine(probs)
	}
	switch ws.State {
	case store.StateSteppingIn:
		if st, err := k.Store.ActiveStepIn(ctx, ws.ID); err == nil {
			f.Standby = k.stepInTarget(ctx, st)
			f.FrozeAt = st.StartedAt
			var prog struct {
				FilesDone  int `json:"files_done"`
				FilesTotal int `json:"files_total"`
			}
			if _, ok := k.latestEvent(ctx, ws, "restore_progress", &prog); ok {
				f.FilesDone, f.FilesTotal = prog.FilesDone, prog.FilesTotal
			} else {
				f.FilesDone, f.FilesTotal = 0, ss.last.Files
			}
		}
		return view.StateSteppingIn
	case store.StateMoved, store.StateRetired:
		if sts, err := k.Store.ListStepIns(ctx, ws.ID); err == nil && len(sts) > 0 {
			st := sts[len(sts)-1]
			for _, s := range sts {
				if s.ID > st.ID {
					st = s
				}
			}
			card.IncidentID = st.ID
			f.Standby = k.stepInTarget(ctx, st)
			f.Manual = st.Trigger == store.TriggerManual
			if st.HasRestoredSeq {
				if sv, err := k.Store.Save(ctx, ws.ID, st.RestoredSeq); err == nil {
					f.LastSaveAt = sv.FinishedAt
				}
			}
			f.SaveLeadBefore = st.StartedAt.Sub(f.LastSaveAt)
			if f.SaveLeadBefore < 0 {
				f.SaveLeadBefore = 0
			}
		}
		return view.StateSteppedIn
	case store.StateAsking:
		card.CanStepIn, card.CanKeepWaiting = true, true
		return view.StateAsking
	case store.StateLate, store.StateEvaluating:
		return view.StateLate
	case store.StateBusy:
		return view.StateBusy
	case store.StatePlatformTrouble:
		return view.StatePlatformTrouble
	case store.StateHelperStopped:
		return view.StateHelperStopped
	case store.StateAttention:
		return k.attentionState(ctx, ws, f)
	case store.StateSettingUp:
		if !ss.hasLast {
			if f.FilesTotal == 0 {
				f.FilesTotal = f.FilesDone
			}
			return view.StateFirstSave
		}
		var prog struct {
			Done    int    `json:"done"`
			Total   int    `json:"total"`
			Standby string `json:"standby"`
		}
		if _, ok := k.latestEvent(ctx, ws, "standby_progress", &prog); ok {
			f.PackagesDone, f.PackagesTotal = prog.Done, prog.Total
			if prog.Standby != "" {
				f.Standby = prog.Standby
			}
		}
		return view.StateBuildingStandby
	}
	if ws.StandbyState == store.StandbyBroken {
		return view.StateStandbyMissing
	}
	if rs, err := k.Store.RecentRehearsals(ctx, ws.ID, 1); err == nil && len(rs) > 0 && len(rs[0].Differences) > 0 {
		f.Differences = len(rs[0].Differences)
		return view.StateRehearsalFailed
	}
	if fresh {
		return view.StateProtectedAwake
	}
	return view.StateProtectedAsleep
}

func (k *Keeper) attentionState(ctx context.Context, ws store.WatchedSprite, f *copy.Facts) view.CardState {
	if ws.StandbyState == store.StandbyBroken || ws.StandbyState == store.StandbyNone {
		return view.StateStandbyMissing
	}
	if gone, ok := k.latestEvent(ctx, ws, "gone", nil); ok {
		if failed, fok := k.latestEvent(ctx, ws, "save_failed", nil); !fok || gone.ID > failed.ID {
			return view.StateGone
		}
	}
	var fail struct {
		Error string `json:"error"`
	}
	if _, ok := k.latestEvent(ctx, ws, "save_failed", &fail); ok {
		f.Error = fail.Error
		return view.StateSaveFailing
	}
	if rs, err := k.Store.RecentRehearsals(ctx, ws.ID, 1); err == nil && len(rs) > 0 && len(rs[0].Differences) > 0 {
		f.Differences = len(rs[0].Differences)
		return view.StateRehearsalFailed
	}
	return view.StateHelperStopped
}

// Board implements view.Backend.
func (k *Keeper) Board(ctx context.Context) (view.Board, error) {
	return k.board(ctx, false)
}

// DemoBoard implements view.Backend: only Sprites labelled understudy-demo.
func (k *Keeper) DemoBoard(ctx context.Context) (view.Board, error) {
	return k.board(ctx, true)
}

func (k *Keeper) board(ctx context.Context, demo bool) (view.Board, error) {
	all, err := k.Store.ListWatchedSprites(ctx, true)
	if err != nil {
		return view.Board{}, err
	}
	b := view.Board{Cards: []view.Card{}}
	for _, ws := range all {
		if demo && !isDemo(ws) {
			continue
		}
		if ws.State == store.StateRetired && !k.recentlyMoved(ctx, ws) {
			continue
		}
		c, err := k.cardFor(ctx, ws)
		if err != nil {
			continue
		}
		b.Cards = append(b.Cards, c)
		if last, err := k.Store.LastHeartbeat(ctx, ws.ID); err == nil && last.Payload.WatchScanMode && !demo {
			b.ScanMode = true
		}
	}
	sort.SliceStable(b.Cards, func(i, j int) bool { return b.Cards[i].Attention && !b.Cards[j].Attention })
	if demo {
		return b, nil
	}
	if until, err := time.Parse(time.RFC3339, k.setting(ctx, SettingPausedUntil, "")); err == nil && k.Now().Before(until) {
		b.Banner = copy.NotificationsPaused(copy.Facts{ResetAt: until, Location: k.Location(ctx)})
	}
	k.mu.Lock()
	listOK, listErr, listAt := k.listOK, k.listError, k.listAt
	k.mu.Unlock()
	if !listAt.IsZero() && !listOK && k.Now().Sub(listAt) < 5*time.Minute {
		b.Error = copy.BoardError(listErr)
	}
	return b, nil
}

// recentlyMoved keeps a retired Sprite's "You're on …" card on the board
// for a week after its step-in, so the owner can find the incident.
func (k *Keeper) recentlyMoved(ctx context.Context, ws store.WatchedSprite) bool {
	sts, err := k.Store.ListStepIns(ctx, ws.ID)
	if err != nil {
		return false
	}
	for _, st := range sts {
		if string(st.State) == "done" && k.Now().Sub(st.FinishedAt) < 7*24*time.Hour {
			return true
		}
	}
	return false
}

func (k *Keeper) spriteByName(ctx context.Context, name string) (store.WatchedSprite, error) {
	ws, err := k.Store.WatchedSpriteByName(ctx, name)
	if errors.Is(err, store.ErrNotFound) {
		return ws, view.ErrNotFound
	}
	return ws, err
}

// Detail implements view.Backend.
func (k *Keeper) Detail(ctx context.Context, name string) (view.Detail, error) {
	ws, err := k.spriteByName(ctx, name)
	if err != nil {
		return view.Detail{}, err
	}
	card, err := k.cardFor(ctx, ws)
	if err != nil {
		return view.Detail{}, err
	}
	d := view.Detail{Card: card}

	if evs, err := k.Store.SpriteEventsBetween(ctx, ws.ID, k.Now().Add(-7*24*time.Hour), k.Now().Add(time.Minute)); err == nil {
		for i := len(evs) - 1; i >= 0 && len(d.Timeline) < 200; i-- {
			e := evs[i]
			if e.Kind == "restore_progress" || e.Kind == "standby_progress" {
				continue
			}
			d.Timeline = append(d.Timeline, view.TimelineEntry{At: e.At, Plain: e.Plain, Kind: e.Kind})
		}
	}
	d.Signals = k.signals(ctx, ws)

	root := k.BoxRoot(ctx)
	if saves, err := k.Store.ListSaves(ctx, ws.ID); err == nil {
		for i := len(saves) - 1; i >= 0 && len(d.Saves) < 50; i-- {
			sv := saves[i]
			row := view.SaveRow{Seq: sv.Seq, Kind: string(sv.Kind), Files: sv.Files, Bytes: sv.Bytes, At: sv.FinishedAt, Status: string(sv.Status)}
			if len(sv.Parts) > 0 && sv.Parts[0].BoxFileID != "" {
				row.BoxLink = "https://app.box.com/file/" + sv.Parts[0].BoxFileID
			}
			d.Saves = append(d.Saves, row)
		}
		seen := map[string]bool{}
		for i := len(saves) - 1; i >= 0; i-- {
			for _, sk := range saves[i].Skipped {
				if seen[sk.Path] {
					continue
				}
				seen[sk.Path] = true
				row := view.SkippedRow{Path: sk.Path, Reason: sk.Reason}
				if strings.HasSuffix(sk.Path, ".jsonl") && strings.HasPrefix(sk.Reason, "removed ") {
					d.Redacted = append(d.Redacted, row)
				} else {
					d.Skipped = append(d.Skipped, row)
				}
			}
		}
	}
	_ = root

	d.Standby = view.StandbyInfo{Name: standbyName(ws), State: string(ws.StandbyState)}
	if m, err := k.Store.LatestEnvManifest(ctx, ws.ID); err == nil {
		mm := m.Manifest
		d.Standby.Packages = len(mm.AptManual) + len(mm.NpmGlobal) + len(mm.Pipx) + len(mm.UvTools) + len(mm.CargoInstalled)
	}
	if ev, ok := k.latestEvent(ctx, ws, "standby_ready", nil); ok {
		d.Standby.LastRefreshed = ev.At
	}

	if rs, err := k.Store.RecentRehearsals(ctx, ws.ID, 10); err == nil {
		for _, r := range rs {
			d.Rehearsals = append(d.Rehearsals, view.RehearsalRow{ID: r.ID, At: r.StartedAt, Status: string(r.Status), Summary: rehearsalRowSummary(r)})
		}
	}
	d.Settings = view.SpriteSettings{
		SaveIntervalS: ws.SaveIntervalS, AutoStepIn: ws.AutoStepIn, SkipPaths: ws.SkipPaths,
		Rehearse: string(ws.Rehearse), AllowPaths: k.allowPaths(ctx, ws.ID),
	}
	if st, err := k.Store.ActiveStepIn(ctx, ws.ID); err == nil {
		si, err := k.StepInView(ctx, st.ID)
		if err == nil {
			d.StepIn = &si
		}
	}
	return d, nil
}

func rehearsalRowSummary(r store.Rehearsal) string {
	switch r.Status {
	case "running":
		return "Running now"
	case "failed":
		return "Couldn't finish"
	}
	return fmt.Sprintf("Restored in %s · %d differences", copy.Seconds(r.Duration), len(r.Differences))
}

func allowPathsKey(id int64) string { return fmt.Sprintf("allow_paths:%d", id) }

func (k *Keeper) allowPaths(ctx context.Context, id int64) []string {
	var out []string
	_ = json.Unmarshal([]byte(k.setting(ctx, allowPathsKey(id), "[]")), &out)
	return out
}

// signals builds the last hour's charts, each with a text summary (F14 AC4).
func (k *Keeper) signals(ctx context.Context, ws store.WatchedSprite) []view.Signal {
	recent, err := k.Store.RecentHeartbeats(ctx, ws.ID, 360)
	if err != nil || len(recent) == 0 {
		return nil
	}
	sort.Slice(recent, func(i, j int) bool { return recent[i].ReceivedAt.Before(recent[j].ReceivedAt) })
	cutoff := k.Now().Add(-time.Hour)
	type series struct {
		name, unit string
		get        func(proto.Heartbeat) float64
		summary    func(median, worst float64, at string) string
		worstHigh  bool
	}
	loc := k.Location(ctx)
	all := []series{
		{"Disk writes", "ms", func(h proto.Heartbeat) float64 { return float64(max(h.WriteProbe.LastMs, h.WriteProbe.PendingMs)) },
			func(m, w float64, at string) string {
				return fmt.Sprintf("Disk writes: median %s, worst %s at %s.", copy.Latency(time.Duration(m)*time.Millisecond), copy.Latency(time.Duration(w)*time.Millisecond), at)
			}, true},
		{"Available memory", "MB", func(h proto.Heartbeat) float64 { return float64(h.MemAvailableKB) / 1000 },
			func(m, w float64, at string) string {
				return fmt.Sprintf("Available memory: median %s MB, lowest %s MB at %s.", copy.Count(int64(m)), copy.Count(int64(w)), at)
			}, false},
		{"Load", "", func(h proto.Heartbeat) float64 { return h.Load1 },
			func(m, w float64, at string) string {
				return fmt.Sprintf("Load: median %.1f, highest %.1f at %s.", m, w, at)
			}, true},
		{"Open files", "", func(h proto.Heartbeat) float64 { return float64(h.FileNr) },
			func(m, w float64, at string) string {
				return fmt.Sprintf("Open files: median %s, highest %s at %s.", copy.Count(int64(m)), copy.Count(int64(w)), at)
			}, true},
	}
	var out []view.Signal
	for _, s := range all {
		sig := view.Signal{Name: s.name, Unit: s.unit}
		var vals []float64
		var worst float64
		var worstAt time.Time
		for i, r := range recent {
			if r.ReceivedAt.Before(cutoff) {
				continue
			}
			v := s.get(r.Payload)
			sig.Points = append(sig.Points, v)
			sig.Times = append(sig.Times, r.ReceivedAt)
			vals = append(vals, v)
			if len(vals) == 1 || (s.worstHigh && v > worst) || (!s.worstHigh && v < worst) {
				worst, worstAt = v, recent[i].ReceivedAt
			}
		}
		if len(vals) == 0 {
			continue
		}
		sorted := append([]float64(nil), vals...)
		sort.Float64s(sorted)
		sig.Summary = s.summary(sorted[len(sorted)/2], worst, worstAt.In(loc).Format("15:04"))
		out = append(out, sig)
	}
	return out
}

func stepStatus(s string) view.StepStatus {
	switch s {
	case "doing":
		return view.StepDoing
	case "done", "ok", "skipped":
		return view.StepDone
	case "failed":
		return view.StepFailed
	}
	return view.StepWaiting
}

// StepInView implements view.Backend.
func (k *Keeper) StepInView(ctx context.Context, id int64) (view.StepIn, error) {
	st, err := k.Store.StepIn(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return view.StepIn{}, view.ErrNotFound
	}
	if err != nil {
		return view.StepIn{}, err
	}
	old, err := k.Store.WatchedSprite(ctx, st.OldSpriteID)
	if err != nil {
		return view.StepIn{}, err
	}
	target := k.stepInTarget(ctx, st)
	facts := k.stepFacts(ctx, old, st)
	si := view.StepIn{ID: st.ID, Old: old.Name, New: target}
	byName := map[string]store.StepRecord{}
	for _, r := range st.Steps {
		byName[string(r.Name)] = r
	}
	var failedAt string
	for _, name := range copy.StepOrder {
		if name == copy.StepWatchNew {
			continue
		}
		r, ok := byName[name]
		step := view.Step{Name: name, Text: copy.StepText(name, facts), Status: view.StepWaiting}
		if ok {
			step.Status = stepStatus(string(r.Status))
			if !r.StartedAt.IsZero() {
				end := r.FinishedAt
				if end.IsZero() {
					end = k.Now()
				}
				step.Duration = end.Sub(r.StartedAt)
			}
			if string(r.Status) == "skipped" || string(r.Status) == "failed" {
				step.Detail = r.Detail
			}
			if string(r.Status) == "failed" {
				failedAt = name
			}
		}
		si.Steps = append(si.Steps, step)
	}
	switch string(st.State) {
	case "done":
		si.Done = true
		si.Message, si.Console, si.Resume = copy.StepInSuccess(target)
		if s, err := k.Sprites.Get(ctx, target); err == nil && s.URLSettings != nil && s.URLSettings.Auth == "public" {
			si.NewURL = s.URL
		}
	case "failed":
		si.Failed = true
		seq := int64(0)
		if st.HasRestoredSeq {
			seq = st.RestoredSeq
		}
		si.Message = copy.StepInStopped(copy.StepNumber(failedAt), target, seq)
	}
	return si, nil
}

func (k *Keeper) stepFacts(ctx context.Context, old store.WatchedSprite, st store.StepIn) copy.StepFacts {
	f := copy.StepFacts{Sprite: old.Name, Standby: k.stepInTarget(ctx, st), ChecksumsOK: st.HasRestoredSeq, Files: int(st.FilesRestored)}
	if st.DecisionID != 0 {
		if d, err := k.Store.Decision(ctx, st.DecisionID); err == nil {
			f.ByRule = d.Method == "rule_fallback"
			f.PFrozen = d.Probabilities["frozen"]
			var in struct {
				Probes []struct {
					Kind string `json:"kind"`
					OK   bool   `json:"ok"`
				} `json:"probes"`
			}
			_ = json.Unmarshal(d.Inputs, &in)
			for _, p := range in.Probes {
				if p.Kind == "exec" && !p.OK {
					f.ChecksFailed++
				}
			}
		}
	}
	if st.HasRestoredSeq {
		f.SaveSeq = st.RestoredSeq
		if sv, err := k.Store.Save(ctx, old.ID, st.RestoredSeq); err == nil {
			f.SaveClock = sv.FinishedAt.In(k.Location(ctx)).Format("15:04:05")
		}
	}
	for _, r := range st.Steps {
		var detail struct {
			Added    int      `json:"packages_added"`
			Services []string `json:"services"`
			Rebuilds []string `json:"rebuilds"`
			OK       *bool    `json:"checkpoint_ok"`
		}
		if json.Unmarshal([]byte(r.Detail), &detail) != nil {
			continue
		}
		switch string(r.Name) {
		case copy.StepPackages:
			f.PackagesAdded = detail.Added
		case copy.StepServices:
			f.Services = detail.Services
		case copy.StepRebuildsStarted:
			f.Rebuilds = detail.Rebuilds
		case copy.StepLastCheckpointOld:
			f.CheckpointOK = detail.OK != nil && *detail.OK
		}
	}
	return f
}

// Incident implements view.Backend. Incident IDs are step-in IDs.
func (k *Keeper) Incident(ctx context.Context, id int64) (view.Incident, error) {
	si, err := k.StepInView(ctx, id)
	if err != nil {
		return view.Incident{}, err
	}
	st, err := k.Store.StepIn(ctx, id)
	if err != nil {
		return view.Incident{}, err
	}
	old, err := k.Store.WatchedSprite(ctx, st.OldSpriteID)
	if err != nil {
		return view.Incident{}, err
	}
	facts := k.stepFacts(ctx, old, st)
	loc := k.Location(ctx)
	inc := view.Incident{ID: id, Old: old.Name, New: si.New, FrozeAt: st.StartedAt, StepIn: si}
	took := ""
	if !st.FinishedAt.IsZero() {
		took = fmt.Sprintf(" The move took %s.", copy.Seconds(st.FinishedAt.Sub(st.StartedAt)))
	}
	judge := fmt.Sprintf("Jev said frozen %s", copy.Percent(facts.PFrozen))
	if facts.ByRule {
		judge = "it was decided by rule (Jev unreachable)"
	}
	inc.Summary = []string{
		fmt.Sprintf("%s stopped answering at %s (%s UTC).", old.Name, st.StartedAt.In(loc).Format("15:04:05"), st.StartedAt.UTC().Format("15:04:05")),
		fmt.Sprintf("Understudy checked %d times, %s, and moved you to %s.%s", max(facts.ChecksFailed, 1), judge, si.New, took),
	}
	if facts.SaveSeq > 0 {
		inc.CarriedOver = append(inc.CarriedOver, fmt.Sprintf("%s files, from save #%d at %s", copy.Count(int64(facts.Files)), facts.SaveSeq, facts.SaveClock))
	}
	inc.CarriedOver = append(inc.CarriedOver,
		fmt.Sprintf("%d packages added since the standby was built", facts.PackagesAdded),
		fmt.Sprintf("%d services: %s", len(facts.Services), strings.Join(facts.Services, ", ")),
		"Claude Code and Codex sessions")
	inc.NotCarriedOver = []string{"Running processes and memory (Sprite checkpoints don't carry these either)"}
	if st.FilesPendingEstimate > 0 {
		inc.NotCarriedOver = append(inc.NotCarriedOver, fmt.Sprintf("About %d files changed after the last save", st.FilesPendingEstimate))
	}
	for _, r := range facts.Rebuilds {
		inc.NotCarriedOver = append(inc.NotCarriedOver, r+", being rebuilt")
	}
	if rep, err := k.Store.ReportForStepIn(ctx, id); err == nil {
		inc.ReportID, inc.ReportMarkdown, inc.DraftedBy, inc.PostedURL = rep.ID, rep.Markdown, string(rep.DraftedBy), rep.PostedURL
	}
	if conn, ok := k.Gateway.Directory().Get("discourse"); ok && conn.Connected && k.Discourse != nil {
		inc.ForumConnected = true
		if u, err := k.Discourse.CurrentUser(ctx); err == nil {
			inc.ForumUser = u.Username
		}
	}
	inc.OldSpriteNote, inc.DestroyCommand = copy.OldSpriteNote(old.Name)
	return inc, nil
}

// Rehearsal implements view.Backend (10.8).
func (k *Keeper) Rehearsal(ctx context.Context, id int64) (view.Rehearsal, error) {
	r, err := k.Store.Rehearsal(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return view.Rehearsal{}, view.ErrNotFound
	}
	if err != nil {
		return view.Rehearsal{}, err
	}
	ws, err := k.Store.WatchedSprite(ctx, r.SpriteID)
	if err != nil {
		return view.Rehearsal{}, err
	}
	out := view.Rehearsal{ID: r.ID, Sprite: ws.Name, Status: string(r.Status)}
	for _, d := range r.Differences {
		out.Differences = append(out.Differences, view.Difference{Path: d.Path, What: d.Reason})
	}
	out.Summary = rehearsalSummary(ws.Name, r, k.Location(ctx), k.rehearsalFiles(ctx, ws, r), k.reposMatched(ctx, r))
	if !r.DrillDeleted && r.Status != "running" {
		out.DeleteHint = fmt.Sprintf("Delete %s yourself: `sprite destroy -s %s`", r.DrillName, r.DrillName)
	}
	return out, nil
}

func (k *Keeper) rehearsalFiles(ctx context.Context, ws store.WatchedSprite, r store.Rehearsal) int {
	if !r.HasRestoredSeq {
		return 0
	}
	total := 0
	saves, err := k.Store.ListSaves(ctx, ws.ID)
	if err != nil {
		return 0
	}
	for _, sv := range saves {
		if sv.Kind == proto.SaveBase && sv.Seq <= r.RestoredSeq {
			total = sv.Files
		}
	}
	return total
}

func (k *Keeper) reposMatched(ctx context.Context, r store.Rehearsal) int {
	var data struct {
		Repos int `json:"repos_matched"`
	}
	ws, err := k.Store.WatchedSprite(ctx, r.SpriteID)
	if err != nil {
		return 0
	}
	k.latestEvent(ctx, ws, "rehearsal_done", &data)
	return data.Repos
}

func rehearsalSummary(name string, r store.Rehearsal, loc *time.Location, files, repos int) string {
	at := r.StartedAt.In(loc).Format("15:04")
	switch r.Status {
	case "running":
		return fmt.Sprintf("Rehearsal for %s, %s: restoring into %s.", name, at, r.DrillName)
	case "failed":
		return fmt.Sprintf("Rehearsal for %s, %s: couldn't restore into %s.", name, at, r.DrillName)
	}
	deleted := "Drill Sprite deleted."
	if !r.DrillDeleted {
		deleted = "Drill Sprite not deleted."
	}
	s := fmt.Sprintf("Rehearsal for %s, %s: restored save #%d into %s in %s. %s files, %d differences.",
		name, at, r.RestoredSeq, r.DrillName, copy.Seconds(r.Duration), copy.Count(int64(files)), len(r.Differences))
	if len(r.Differences) == 0 && repos > 0 {
		s += fmt.Sprintf(" %d repos match their last commit and working tree.", repos)
	}
	return s + " " + deleted
}

// Report implements view.Backend.
func (k *Keeper) Report(ctx context.Context, id int64) (view.Report, error) {
	r, err := k.Store.Report(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return view.Report{}, view.ErrNotFound
	}
	if err != nil {
		return view.Report{}, err
	}
	return view.Report{ID: r.ID, StepInID: r.StepInID, Markdown: r.Markdown, DraftedBy: string(r.DraftedBy), PostedURL: r.PostedURL}, nil
}
