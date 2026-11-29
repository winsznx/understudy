package keeper

import (
	"context"
	"testing"

	"github.com/winsznx/understudy/internal/proto"
	"github.com/winsznx/understudy/internal/store"
)

// An evaluation holds a snapshot while it probes. If Step in now runs in
// that window, the evaluation's later state change must not undo it.
func TestStaleSnapshotCantLeaveSteppingIn(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	h.sp.add("mason")
	stale := h.watched("mason", proto.EnvManifest{Version: 1})
	if err := h.k.Store.SetState(ctx, stale.ID, store.StateSteppingIn); err != nil {
		t.Fatal(err)
	}
	for _, to := range []store.SpriteState{store.StateProtected, store.StateEvaluating, store.StateAsking, store.StateLate} {
		h.k.setState(ctx, stale, to)
		if got := h.sprite("mason").State; got != store.StateSteppingIn {
			t.Fatalf("setState(%s) from a stale snapshot left %s", to, got)
		}
	}
	h.k.setState(ctx, stale, store.StateMoved)
	if got := h.sprite("mason").State; got != store.StateMoved {
		t.Fatalf("the step-in's own move was refused: %s", got)
	}
	h.k.setState(ctx, stale, store.StateProtected)
	if got := h.sprite("mason").State; got != store.StateMoved {
		t.Fatalf("a moved Sprite was revived: %s", got)
	}
}
