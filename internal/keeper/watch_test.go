package keeper

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/winsznx/understudy/internal/proto"
	"github.com/winsznx/understudy/internal/sprites"
	"github.com/winsznx/understudy/internal/store"
	"github.com/winsznx/understudy/internal/view"
)

func userMessage(t *testing.T, err error) string {
	t.Helper()
	var ue *view.UserError
	if !errors.As(err, &ue) {
		t.Fatalf("want a UserError, got %v", err)
	}
	return ue.Message
}

func TestWatchRefusesUnderstudysOwnSprites(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	h.sp.add("understudy-keeper", proto.LabelKeeper)
	h.sp.add("understudy-drill-mason-202611281420", proto.LabelShared)
	h.sp.add("mason-understudy", proto.LabelStandby, proto.LabelShared)

	for _, tc := range []struct{ name, want string }{
		{"understudy-keeper", "The keeper can't watch itself. Its data is backed up to Box hourly."},
		{"understudy-drill-mason-202611281420", "is one of Understudy's own Sprites"},
		{"mason-understudy", "is one of Understudy's own Sprites"},
	} {
		err := h.k.Watch(ctx, watchRequest(tc.name))
		if msg := userMessage(t, err); !strings.Contains(msg, tc.want) {
			t.Errorf("Watch(%s) = %q, want it to contain %q", tc.name, msg, tc.want)
		}
	}
	for _, r := range h.sp.requests() {
		if strings.HasPrefix(r, "PUT") {
			t.Errorf("a refused watch changed something: %s", r)
		}
	}
}

func TestWatchRefusesForeignUnderstudyService(t *testing.T) {
	h := newHarness(t)
	s := h.sp.add("mason", "team:web")
	s.Services[proto.HelperServiceName] = sprites.ServiceRequest{Cmd: "/usr/bin/somebody-elses"}

	err := h.k.Watch(context.Background(), watchRequest("mason"))
	if msg := userMessage(t, err); !strings.Contains(msg, "already has a service named understudy") {
		t.Fatalf("message %q", msg)
	}
	if got := h.sp.labels("mason"); len(got) != 1 {
		t.Errorf("labels changed: %v", got)
	}
	if _, err := h.k.Store.WatchedSpriteByName(context.Background(), "mason"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("a refused Sprite was stored: %v", err)
	}
}

func TestWatchRefusesFrozenSprite(t *testing.T) {
	h := newHarness(t)
	h.sp.add("mason").Frozen = true
	err := h.k.Watch(context.Background(), watchRequest("mason"))
	want := "mason isn't answering, so Understudy can't install its helper. It can't protect a Sprite that's already frozen."
	if msg := userMessage(t, err); msg != want {
		t.Fatalf("got %q", msg)
	}
}

func TestWatchInstallsEverythingAndIsIdempotent(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	h.sp.add("mason", "team:web", proto.LabelDemo)

	if err := h.k.Watch(ctx, watchRequest("mason")); err != nil {
		t.Fatal(err)
	}
	h.wait()

	mason := h.sp.get("mason")
	if !containsAll(mason.Labels, "team:web", proto.LabelDemo, proto.LabelWatched, proto.LabelShared) {
		t.Errorf("mason labels %v", mason.Labels)
	}
	if string(mason.Files[proto.HelperPath]) != string(helperBuild) {
		t.Error("helper binary not written to mason")
	}
	svc, ok := mason.Services[proto.HelperServiceName]
	if !ok || svc.Cmd != proto.HelperPath || len(svc.Args) != 1 || svc.Args[0] != "run" {
		t.Fatalf("helper service %+v", svc)
	}
	ws := h.sprite("mason")
	for _, key := range []string{proto.EnvSprite, proto.EnvSpriteID, proto.EnvKeeperURL, proto.EnvHMACKey, proto.EnvBoxRoot, proto.EnvBoxFolder, proto.EnvSaveInterval} {
		if svc.Env[key] == "" {
			t.Errorf("service env %s is empty", key)
		}
	}
	if svc.Env[proto.EnvBoxFolder] != "/Understudy/mason__a04a0001" {
		t.Errorf("box folder %q", svc.Env[proto.EnvBoxFolder])
	}
	for _, sub := range []string{"saves", "env", "incidents"} {
		if h.bx.find("/Understudy/mason__a04a0001/"+sub) == nil {
			t.Errorf("Box folder %s missing", sub)
		}
	}

	if ws.StandbyName != "mason-understudy" || ws.StandbyState != store.StandbyAsleep {
		t.Fatalf("standby %q %s", ws.StandbyName, ws.StandbyState)
	}
	standby := h.sp.get("mason-understudy")
	if standby == nil {
		t.Fatal("standby not created")
	}
	if !containsAll(standby.Labels, "team:web", proto.LabelDemo, proto.LabelStandby, proto.LabelShared) || containsAll(standby.Labels, proto.LabelWatched) {
		t.Errorf("standby labels %v", standby.Labels)
	}
	if string(standby.Files[proto.HelperPath]) != string(helperBuild) {
		t.Error("helper binary not on the standby")
	}
	if len(standby.Services) != 0 {
		t.Errorf("the standby runs services: %v", standby.Services)
	}

	before := len(h.sp.requests())
	if err := h.k.Watch(ctx, watchRequest("mason")); err != nil {
		t.Fatal(err)
	}
	h.wait()
	for _, r := range h.sp.requests()[before:] {
		if strings.HasPrefix(r, "PUT /v1/sprites/mason/services") || strings.HasPrefix(r, "POST /v1/sprites ") || r == "POST /v1/sprites" || strings.Contains(r, "/fs/write") {
			t.Errorf("re-watching repeated work: %s", r)
		}
	}
	if evs := h.events(ws, "watch"); len(evs) != 2 || evs[1].Plain != "Checked mason: nothing was missing." {
		t.Errorf("watch events %+v", evs)
	}
}

func TestStandbyLabels(t *testing.T) {
	got := standbyLabels([]string{"team:web", proto.LabelWatched, proto.LabelShared, proto.LabelFrozen})
	want := []string{"team:web", proto.LabelShared, proto.LabelStandby}
	if !containsAll(got, want...) || len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestStopWatchingRefusesMismatchedConfirmations(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	h.sp.add("mason")
	ws := h.watched("mason", proto.EnvManifest{Version: 1})
	saves := "/Understudy/mason__a04a0001/saves"
	h.bx.put(saves+"/base-00000001/part-001.tar.zst", []byte("part"))

	cases := []struct {
		req  view.StopRequest
		want string
	}{
		{view.StopRequest{DeleteStandbyConfirm: "mason-understudi"}, "Type mason-understudy exactly to delete the standby."},
		{view.StopRequest{DeleteSavesConfirm: "Mason"}, "Type mason exactly to delete its saves from Box."},
		{view.StopRequest{DeleteStandbyConfirm: "mason-understudy"}, "Understudy never deletes a standby itself. Delete it yourself with `sprite destroy -s mason-understudy`"},
	}
	for _, c := range cases {
		if msg := userMessage(t, h.k.StopWatching(ctx, "mason", c.req)); !strings.HasPrefix(msg, c.want) {
			t.Errorf("got %q, want %q", msg, c.want)
		}
	}
	if h.sprite("mason").State == store.StateRetired {
		t.Fatal("a refused stop retired the Sprite")
	}
	if h.sp.get("mason-understudy") == nil || len(h.bx.children(saves)) == 0 {
		t.Fatal("a refused stop deleted something")
	}

	if err := h.k.StopWatching(ctx, "mason", view.StopRequest{DeleteSavesConfirm: "mason"}); err != nil {
		t.Fatal(err)
	}
	if h.sprite("mason").State != store.StateRetired {
		t.Error("not retired")
	}
	if len(h.bx.children(saves)) != 0 {
		t.Errorf("saves left: %v", h.bx.children(saves))
	}
	if h.sp.get("mason-understudy") == nil {
		t.Error("the standby was deleted")
	}
	if svc := h.sp.get("mason").Services[proto.HelperServiceName]; svc.Cmd == proto.HelperPath || svc.Env[proto.EnvHMACKey] != "" {
		t.Errorf("helper service still runs the helper: %+v", svc)
	}
	notes := h.events(ws, "stop")
	if len(notes) != 1 {
		t.Errorf("stop notes %+v", notes)
	}
	for _, l := range h.sp.get("mason").Labels {
		if l == proto.LabelWatched {
			t.Error("understudy-watched is still on mason")
		}
	}
}

func TestEnvManifestIsWrittenToBox(t *testing.T) {
	h := newHarness(t)
	h.sp.add("mason")
	h.watched("mason", proto.EnvManifest{Version: 1, Repos: []proto.RepoState{{Path: "/home/sprite/app", Head: "abc123"}}})
	got := h.bx.children("/Understudy/mason__a04a0001/env")
	if len(got) != 1 || got[0] != "manifest-000001.json" {
		t.Fatalf("env folder holds %v", got)
	}
}

func TestWatchAcceptsDemoSprites(t *testing.T) {
	h := newHarness(t)
	h.sp.add("understudy-demo-1", proto.LabelDemo)
	if err := h.k.Watch(context.Background(), watchRequest("understudy-demo-1")); err != nil {
		t.Fatalf("demo Sprites are watched on purpose: %v", err)
	}
	h.wait()
	if h.sprite("understudy-demo-1").Name == "" {
		t.Fatal("not watched")
	}
}

func TestManifestVersionsSurviveAHelperRestart(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	h.sp.add("mason")
	h.watched("mason", proto.EnvManifest{Version: 1})
	body, _ := json.Marshal(proto.EnvManifest{Version: 1})
	if err := h.k.EnvManifest(ctx, "mason", body); err != nil {
		t.Fatalf("a restarted helper's first manifest was refused: %v", err)
	}
	m, err := h.k.Store.LatestEnvManifest(ctx, h.sprite("mason").ID)
	if err != nil || m.Version != 2 {
		t.Fatalf("latest manifest %d, %v", m.Version, err)
	}
}
