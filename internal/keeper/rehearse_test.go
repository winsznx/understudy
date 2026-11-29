package keeper

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/winsznx/understudy/internal/proto"
	"github.com/winsznx/understudy/internal/store"
)

func drillDeletes(h *harness) []string {
	var out []string
	for _, r := range h.sp.requests() {
		if strings.HasPrefix(r, "DELETE ") {
			out = append(out, r)
		}
	}
	return out
}

func TestFirstRehearsalRunsAndDeletesTheDrill(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	h.sp.add("mason")
	ws := h.watched("mason", proto.EnvManifest{Version: 1})

	rs, err := h.k.Store.RecentRehearsals(ctx, ws.ID, 5)
	if err != nil || len(rs) != 1 {
		t.Fatalf("rehearsals %+v %v", rs, err)
	}
	r := rs[0]
	if r.Status != store.RehearsalPassed || !r.DrillDeleted || !strings.HasPrefix(r.DrillName, proto.DrillPrefix+"mason-") {
		t.Errorf("rehearsal %+v", r)
	}
	if h.sp.get(r.DrillName) != nil {
		t.Error("the drill Sprite is still there")
	}
	if dels := drillDeletes(h); len(dels) != 1 || dels[0] != "DELETE /v1/sprites/"+r.DrillName {
		t.Errorf("deletes %v", dels)
	}
	done := h.events(ws, "rehearsal_done")
	if len(done) != 1 || !strings.Contains(done[0].Plain, "restored save #1 into "+r.DrillName) || !strings.HasSuffix(done[0].Plain, "Drill Sprite deleted.") {
		t.Errorf("summary %+v", done)
	}
	if ws.State != store.StateProtected {
		t.Errorf("state %s after the base save and standby", ws.State)
	}
}

func TestRehearsalDeletesTheDrillEvenWhenRestoreFails(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	h.sp.add("mason")
	h.watched("mason", proto.EnvManifest{Version: 1})
	h.sp.setRestore(func(string, []string) restoreResult { return restoreResult{Error: "Box returned 503 for save #1"} })

	id, err := h.k.StartRehearsal(ctx, "mason")
	if err != nil {
		t.Fatal(err)
	}
	h.wait()
	r, _ := h.k.Store.Rehearsal(ctx, id)
	if r.Status != store.RehearsalFailed || !r.DrillDeleted || h.sp.get(r.DrillName) != nil {
		t.Errorf("rehearsal %+v", r)
	}
	if n := len(drillDeletes(h)); n != 2 {
		t.Errorf("%d drill deletes, want 2", n)
	}
}

func TestRehearsalReportsAFailedDrillDelete(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	h.sp.add("mason")
	ws := h.watched("mason", proto.EnvManifest{Version: 1})
	h.sp.setFailDelete(true)

	id, err := h.k.StartRehearsal(ctx, "mason")
	if err != nil {
		t.Fatal(err)
	}
	h.wait()
	r, _ := h.k.Store.Rehearsal(ctx, id)
	if r.DrillDeleted {
		t.Error("recorded as deleted")
	}
	want := "Delete " + r.DrillName + " yourself: `sprite destroy -s " + r.DrillName + "`"
	if evs := h.events(ws, "drill_not_deleted"); len(evs) != 1 || evs[0].Plain != want {
		t.Errorf("hint %+v, want %q", evs, want)
	}
	view, err := h.k.Rehearsal(ctx, id)
	if err != nil || view.DeleteHint != want {
		t.Errorf("screen hint %q %v", view.DeleteHint, err)
	}
}

func TestRehearsalDue(t *testing.T) {
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	day := 24 * time.Hour
	for _, c := range []struct {
		name           string
		mode           store.RehearseMode
		last, lastBeat time.Time
		want           bool
	}{
		{"daily, used today, last yesterday", store.RehearseDailyIfUsed, now.Add(-25 * time.Hour), now.Add(-time.Hour), true},
		{"daily, ran 2 h ago", store.RehearseDailyIfUsed, now.Add(-2 * time.Hour), now.Add(-time.Hour), false},
		{"daily, not used since", store.RehearseDailyIfUsed, now.Add(-3 * day), now.Add(-4 * day), false},
		{"daily, no heartbeat ever", store.RehearseDailyIfUsed, time.Time{}, time.Time{}, false},
		{"daily, never rehearsed, used", store.RehearseDailyIfUsed, time.Time{}, now.Add(-time.Minute), true},
		{"weekly, 6 days", store.RehearseWeekly, now.Add(-6 * day), now, false},
		{"weekly, 8 days", store.RehearseWeekly, now.Add(-8 * day), time.Time{}, true},
		{"manual", store.RehearseManual, time.Time{}, now, false},
	} {
		if got := rehearsalDue(c.mode, c.last, c.lastBeat, now); got != c.want {
			t.Errorf("%s: got %v", c.name, got)
		}
	}
}
