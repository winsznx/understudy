package keeper

import (
	"context"
	"strings"
	"testing"

	"github.com/winsznx/understudy/internal/proto"
)

func TestSimulatedFreezeOnlyOnDemoSprites(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	h.sp.add("mason")
	h.watched("mason", proto.EnvManifest{Version: 1})
	err := h.k.SimulateFreeze(ctx, "mason", "mason")
	if msg := userMessage(t, err); !strings.Contains(msg, "only run on demo Sprites") {
		t.Fatalf("a real Sprite was allowed: %q", msg)
	}
	if h.k.simulating(ctx, h.sprite("mason").ID) {
		t.Fatal("simulation flag set on a real Sprite")
	}
}

func TestSimulatedFreezeOnDemoSprite(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	h.sp.add("understudy-demo-1", proto.LabelDemo)
	h.watched("understudy-demo-1", proto.EnvManifest{Version: 1})
	if err := h.k.SimulateFreeze(ctx, "understudy-demo-1", "wrong"); err == nil {
		t.Fatal("accepted a mismatched confirmation")
	}
	if err := h.k.SimulateFreeze(ctx, "understudy-demo-1", "understudy-demo-1"); err != nil {
		t.Fatal(err)
	}
	ws := h.sprite("understudy-demo-1")
	if !h.k.simulating(ctx, ws.ID) {
		t.Fatal("simulation not recorded")
	}
	if notes := h.events(ws, "simulated_freeze"); len(notes) != 1 || !strings.Contains(notes[0].Plain, "simulated freeze") {
		t.Fatalf("events %+v", notes)
	}
}
