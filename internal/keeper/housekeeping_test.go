package keeper

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/winsznx/understudy/internal/pack"
	"github.com/winsznx/understudy/internal/proto"
	"github.com/winsznx/understudy/internal/retention"
	"github.com/winsznx/understudy/internal/store"
)

func TestRetentionDeletesOnlyPrunedParts(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	h.sp.add("mason")
	if err := h.k.Watch(ctx, watchRequest("mason")); err != nil {
		t.Fatal(err)
	}
	h.wait()
	ws := h.sprite("mason")
	saves := "/Understudy/mason__a04a0001/saves"
	kinds := []proto.SaveKind{proto.SaveBase, proto.SaveDelta, proto.SaveBase, proto.SaveDelta, proto.SaveBase, proto.SaveDelta}
	at := time.Now().UTC().Add(-time.Hour)
	for i, kind := range kinds {
		seq := int64(i + 1)
		name := pack.PartName(kind, seq, 1, 1)
		it := h.bx.put(saves+"/"+name, []byte(fmt.Sprintf("save %d", seq)))
		if err := h.k.Store.InsertSave(ctx, store.Save{
			SpriteID: ws.ID, Seq: seq, Kind: kind, StartedAt: at, FinishedAt: at, Files: 10, Bytes: 7,
			Parts: []proto.Part{{Name: name, BoxFileID: it.ID, Bytes: 7}}, Status: retention.Complete,
		}); err != nil {
			t.Fatal(err)
		}
	}
	h.bx.put("/Understudy/mason__a04a0001/index.json", []byte("{}"))

	n, err := h.k.pruneSaves(ctx, ws)
	if err != nil || n != 2 {
		t.Fatalf("pruned %d, %v", n, err)
	}
	if got, want := h.bx.children(saves), []string{"00000004.tar.zst", "00000006.tar.zst", "base-00000003", "base-00000005"}; !slices.Equal(got, want) {
		t.Errorf("saves left %v, want %v", got, want)
	}
	if h.bx.find("/Understudy/mason__a04a0001/index.json") == nil {
		t.Error("index.json was deleted")
	}
	all, _ := h.k.Store.ListSaves(ctx, ws.ID)
	for _, sv := range all {
		want := retention.Complete
		if sv.Seq <= 2 {
			want = retention.Pruned
		}
		if sv.Status != want {
			t.Errorf("save %d is %s, want %s", sv.Seq, sv.Status, want)
		}
	}
}

func TestKeeperBackupKeepsTheNewest48(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	old := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	for i := 0; i < 50; i++ {
		h.bx.put("/Understudy/_keeper/state-"+old.Add(time.Duration(i)*time.Hour).Format(backupTimeLayout)+".sqlite", []byte("old"))
	}
	if err := h.k.backupKeeper(ctx); err != nil {
		t.Fatal(err)
	}
	left := h.bx.children("/Understudy/_keeper")
	if len(left) != keepBackups {
		t.Fatalf("%d backups left", len(left))
	}
	newest := "state-" + h.k.Now().Format(backupTimeLayout) + ".sqlite"
	if !slices.Contains(left, newest) {
		t.Errorf("the new backup %s is missing", newest)
	}
	if slices.Contains(left, "state-"+old.Format(backupTimeLayout)+".sqlite") {
		t.Error("the oldest backup survived")
	}
	if h.k.setting(ctx, SettingLastBackup, "") == "" {
		t.Error("last backup time not recorded")
	}
}

func TestStateMD(t *testing.T) {
	last := store.Save{Seq: 213, FinishedAt: time.Date(2026, 11, 28, 14, 2, 11, 0, time.UTC)}
	got := stateMD("mason", last, 1904, []proto.RepoState{{Path: "/home/sprite/app", Branch: "main", Ahead: 3}, {Path: "/home/sprite/lib", Ahead: 0}})
	for _, want := range []string{"# mason", "Last save: 2026-11-28 14:02:11 UTC (save #213)", "Files: 1,904", "- /home/sprite/app (main): 3 unpushed commits"} {
		if !strings.Contains(got, want) {
			t.Errorf("STATE.md lacks %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "/home/sprite/lib") {
		t.Error("a repo with nothing unpushed is listed")
	}
}

// The live Box connector refuses deletes. Retention must stop quietly, keep
// every save marked complete, and tell the owner once.
func TestRetentionStopsWhenBoxCantDelete(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	h.sp.add("mason")
	if err := h.k.Watch(ctx, watchRequest("mason")); err != nil {
		t.Fatal(err)
	}
	h.wait()
	h.bx.noDelete = true
	ws := h.sprite("mason")
	saves := "/Understudy/mason__a04a0001/saves"
	at := time.Now().UTC().Add(-time.Hour)
	for i, kind := range []proto.SaveKind{proto.SaveBase, proto.SaveDelta, proto.SaveBase, proto.SaveBase} {
		seq := int64(i + 1)
		name := pack.PartName(kind, seq, 1, 1)
		it := h.bx.put(saves+"/"+name, []byte("x"))
		if err := h.k.Store.InsertSave(ctx, store.Save{SpriteID: ws.ID, Seq: seq, Kind: kind, StartedAt: at, FinishedAt: at,
			Parts: []proto.Part{{Name: name, BoxFileID: it.ID}}, Status: retention.Complete}); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		if n, err := h.k.pruneSaves(ctx, ws); err != nil || n != 0 {
			t.Fatalf("pruned %d, %v", n, err)
		}
	}
	all, _ := h.k.Store.ListSaves(ctx, ws.ID)
	for _, sv := range all {
		if sv.Status != retention.Complete {
			t.Errorf("save %d marked %s though nothing was deleted", sv.Seq, sv.Status)
		}
	}
	if notes := h.events(ws, "retention"); len(notes) != 1 {
		t.Errorf("want one note to the owner, got %d", len(notes))
	}
}
