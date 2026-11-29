package keeper

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/winsznx/understudy/internal/copy"
	"github.com/winsznx/understudy/internal/proto"
	"github.com/winsznx/understudy/internal/sprites"
	"github.com/winsznx/understudy/internal/stepin"
	"github.com/winsznx/understudy/internal/store"
)

func manifestWithPackages() proto.EnvManifest {
	return proto.EnvManifest{Version: 1, AptManual: []string{"ripgrep"}, NpmGlobal: map[string]string{"pnpm": "9.1.0"}}
}

func TestStepInHappyPath(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	mason := h.sp.add("mason", "team:web")
	mason.URLAuth = sprites.AuthPublic
	mason.Services["web"] = sprites.ServiceRequest{Cmd: "npm", Args: []string{"start"}, Env: map[string]string{"PORT": "3000", proto.EnvHMACKey: "not-for-the-new-sprite"}}
	ws := h.watched("mason", manifestWithPackages())

	labelsBefore := h.sp.labels("mason")
	h.sp.setFrozen("mason", true)
	before := len(h.sp.requests())

	id, err := h.k.startStepIn(ctx, ws, 0, store.TriggerAuto)
	if err != nil {
		t.Fatal(err)
	}
	h.wait()

	st, err := h.k.Store.StepIn(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if st.State != store.StepInDone {
		t.Fatalf("step-in %s: %s (%+v)", st.State, st.Error, st.Steps)
	}
	if len(st.Steps) != len(store.StepOrder) {
		t.Fatalf("%d steps recorded", len(st.Steps))
	}
	for _, s := range st.Steps {
		if s.Status != store.StepOK {
			t.Errorf("step %s is %s: %s", s.Name, s.Status, s.Detail)
		}
	}
	if !st.HasRestoredSeq || st.RestoredSeq != 1 || st.FilesRestored != 1904 {
		t.Errorf("restore recorded %+v", st)
	}

	old, moved := h.sprite("mason"), h.sprite("mason-understudy")
	if old.State != store.StateRetired || old.ReplacedBy != moved.ID {
		t.Errorf("old sprite %s replaced by %d, want retired by %d", old.State, old.ReplacedBy, moved.ID)
	}
	if got, want := h.sp.labels("mason"), append(labelsBefore, proto.LabelFrozen); !containsAll(got, want...) || len(got) != len(want) {
		t.Errorf("old labels %v, want %v", got, want)
	}
	for _, r := range h.sp.requests()[before:] {
		f := strings.Fields(r)
		method, path := f[0], f[1]
		if method == "DELETE" && !strings.HasPrefix(path, "/v1/sprites/"+proto.DrillPrefix) {
			t.Errorf("deleted a non-drill Sprite: %s", r)
		}
		if path != "/v1/sprites/mason" && !strings.HasPrefix(path, "/v1/sprites/mason/") {
			continue
		}
		switch method + " " + path {
		case "POST /v1/sprites/mason/checkpoint", "GET /v1/sprites/mason", "PUT /v1/sprites/mason":
		default:
			t.Errorf("the frozen Sprite was touched: %s", r)
		}
	}

	target := h.sp.get("mason-understudy")
	web, ok := target.Services["web"]
	if !ok || web.Env["PORT"] != "3000" || web.Env[proto.EnvHMACKey] != "" {
		t.Errorf("web service on the new Sprite: %+v", web)
	}
	if target.Services[proto.HelperServiceName].Cmd != proto.HelperPath {
		t.Error("the new Sprite isn't watched by a helper")
	}
	if target.URLAuth != sprites.AuthPublic {
		t.Errorf("new URL auth %q, want public", target.URLAuth)
	}
	if len(target.Checkpoints) != 1 || !strings.HasPrefix(target.Checkpoints[0].Comment, "understudy: stepped in for mason at ") ||
		!strings.HasSuffix(target.Checkpoints[0].Comment, ", save #1 [stepin 1]") {
		t.Errorf("checkpoints %+v", target.Checkpoints)
	}
	if !containsAll(target.Labels, proto.LabelWatched, proto.LabelShared) {
		t.Errorf("new labels %v", target.Labels)
	}
	if h.sp.get("mason-understudy-understudy") == nil {
		t.Error("the new Sprite got no standby")
	}

	notes, err := h.k.Store.RecentNotifications(ctx, 10)
	if err != nil {
		t.Fatal(err)
	}
	sent := false
	for _, n := range notes {
		if n.Kind == string(copy.NotifySteppedIn) && n.Title == "mason froze. You're on mason-understudy." {
			sent = true
		}
	}
	if !sent {
		t.Errorf("no stepped-in notification: %+v", notes)
	}
	rep, err := h.k.Store.ReportForStepIn(ctx, id)
	if err != nil || rep.DraftedBy != store.DraftedByTemplate || !strings.Contains(rep.Markdown, "left untouched for inspection") {
		t.Errorf("report %+v %v", rep, err)
	}
	incident := "/Understudy/mason__a04a0001/incidents/" + st.StartedAt.UTC().Format("2006-01-02T15-04-05Z") + "/INCIDENT.md"
	if h.bx.find(incident) == nil {
		t.Errorf("no %s in Box", incident)
	}
	if h.bx.find("/Understudy/_keeper") == nil || len(h.bx.children("/Understudy/_keeper")) != 1 {
		t.Error("no keeper backup after the step-in")
	}
	if evs := h.events(old, "stepin_done"); len(evs) != 1 || evs[0].Plain != "You're on mason-understudy." {
		t.Errorf("done events %+v", evs)
	}
}

func TestStepInRestoreFailureRetriesThenStops(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	h.sp.add("mason")
	ws := h.watched("mason", proto.EnvManifest{Version: 1})
	h.sp.setRestore(func(string, []string) restoreResult {
		return restoreResult{Error: "Box returned 503 for save #1"}
	})

	id, err := h.k.startStepIn(ctx, ws, 0, store.TriggerManual)
	if err != nil {
		t.Fatal(err)
	}
	h.wait()

	st, _ := h.k.Store.StepIn(ctx, id)
	if st.State != store.StepInFailed {
		t.Fatalf("state %s", st.State)
	}
	retries := h.events(ws, "stepin_retry")
	if len(retries) != 4 || retries[0].Plain != copy.StepInRetrying(4, "Box returned 503 for save #1", 2, 5) {
		t.Errorf("retries %+v", retries)
	}
	stopped := h.events(ws, "stepin_failed")
	if len(stopped) != 1 || stopped[0].Plain != copy.StepInStopped(4, "mason-understudy", 0) {
		t.Errorf("stopped %+v", stopped)
	}
	notes, _ := h.k.Store.RecentNotifications(ctx, 10)
	found := false
	for _, n := range notes {
		if n.Kind == string(copy.NotifyStepInFailed) && n.Message == "Stopped at restoring files: Box returned 503 for save #1. Your saves are safe in Box." {
			found = true
		}
	}
	if !found {
		t.Errorf("no failure notification: %+v", notes)
	}
	if got := h.sprite("mason").State; got != store.StateAttention {
		t.Errorf("old state %s", got)
	}
	if _, err := h.k.startStepIn(ctx, h.sprite("mason"), 0, store.TriggerAuto); err == nil {
		t.Error("an automatic step-in started right after one failed")
	}
}

func TestStepInNowNeedsTheNameAndRefusesASecondStepIn(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	h.sp.add("mason")
	ws := h.watched("mason", proto.EnvManifest{Version: 1})

	if _, err := h.k.StepInNow(ctx, "mason", "mason-understudy"); userMessage(t, err) != "Type mason to confirm the move." {
		t.Errorf("confirm message %q", userMessage(t, err))
	}
	if _, err := h.k.Store.StartStepIn(ctx, store.NewStepIn{OldSpriteID: ws.ID, NewName: "mason-understudy", Trigger: store.TriggerAuto}); err != nil {
		t.Fatal(err)
	}
	_, err := h.k.StepInNow(ctx, "mason", "mason")
	if msg := userMessage(t, err); msg != copy.AlreadyRunning("mason") {
		t.Errorf("got %q", msg)
	}
}

func TestCheckpointNewSkippedWhenCommentExists(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	target := h.sp.add("mason-understudy", proto.LabelStandby)
	target.Checkpoints = []sprites.Checkpoint{{ID: "v1", Comment: "understudy: stepped in for mason at 2026-11-28T14:02:19Z, save #3 [stepin 7]"}}
	run := &stepInRun{k: h.k, id: 7, old: store.WatchedSprite{Name: "mason"}, startedAt: time.Now()}

	detail, err := run.checkpointNew(ctx, stepin.NewRecord(7, "mason", "mason-understudy"))
	if err != nil || !strings.Contains(detail, "already taken") {
		t.Fatalf("detail %q, err %v", detail, err)
	}
	for _, r := range h.sp.requests() {
		if strings.HasPrefix(r, "POST /v1/sprites/mason-understudy/checkpoint") {
			t.Errorf("took a second checkpoint: %s", r)
		}
	}
}

func TestStepRecordsRoundTripThroughTheStore(t *testing.T) {
	rec := stepin.NewRecord(3, "mason", "mason-understudy")
	at := time.Date(2026, 11, 28, 14, 2, 19, 0, time.UTC)
	rec.Steps[0].Status, rec.Steps[0].StartedAt, rec.Steps[0].FinishedAt = stepin.StatusDone, &at, &at
	rec.Steps[1].Status, rec.Steps[1].Detail = stepin.StatusSkipped, "no answer"
	rec.Steps[2].Status, rec.Steps[2].StartedAt = stepin.StatusDoing, &at

	stored := toStoreSteps(rec.Steps)
	if len(stored) != 3 || stored[2].Status != store.StepRunning {
		t.Fatalf("stored %+v", stored)
	}
	back := recordFromStore(store.StepIn{ID: 3, State: store.StepWakeStandby, Steps: stored}, "mason", "mason-understudy")
	for i, want := range []string{stepin.StatusDone, stepin.StatusSkipped, stepin.StatusDoing, stepin.StatusWaiting} {
		if back.Steps[i].Status != want {
			t.Errorf("step %d is %s, want %s", i, back.Steps[i].Status, want)
		}
	}
	if back.Steps[1].Detail != "no answer" || back.Finished() {
		t.Errorf("round trip lost data: %+v", back)
	}
}

func TestOrderServicesPutsNeedsFirst(t *testing.T) {
	got := orderServices([]proto.ServiceSpec{{Name: "web", Needs: []string{"db"}}, {Name: "db"}, {Name: "worker", Needs: []string{"web", "external"}}})
	var names []string
	for _, s := range got {
		names = append(names, s.Name)
	}
	if strings.Join(names, ",") != "db,web,worker" {
		t.Fatalf("order %v", names)
	}
}
