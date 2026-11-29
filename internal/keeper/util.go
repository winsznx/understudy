package keeper

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"strings"

	"github.com/winsznx/understudy/internal/store"
	"github.com/winsznx/understudy/internal/view"
)

func userErr(code string, status int, msg string) error {
	return &view.UserError{Code: code, Status: status, Message: msg}
}

func decodeHex(s string) ([]byte, error) { return hex.DecodeString(s) }

// event appends a plain-sentence event (the timeline and SSE source) and
// pushes the Sprite's fresh card to subscribers.
func (k *Keeper) event(ctx context.Context, ws store.WatchedSprite, kind, plain string, data any) {
	raw := json.RawMessage(`{}`)
	if data != nil {
		if b, err := json.Marshal(data); err == nil {
			raw = b
		}
	}
	ev, err := k.Store.AppendEvent(ctx, store.Event{SpriteID: ws.ID, Kind: kind, Plain: plain, Data: raw})
	if err != nil {
		k.log.Error("appending event", "kind", kind, "err", err)
	} else if !strings.HasSuffix(kind, "_progress") {
		k.broker.publish(view.Update{Sprite: ws.Name, Timeline: &view.TimelineEntry{At: ev.At, Plain: plain, Kind: kind}}, false)
	}
	k.publishSprite(ctx, ws.ID)
}

// publishSprite sends the current card for a watched Sprite.
func (k *Keeper) publishSprite(ctx context.Context, id int64) {
	ws, err := k.Store.WatchedSprite(ctx, id)
	if err != nil {
		return
	}
	card, err := k.cardFor(ctx, ws)
	if err != nil {
		k.log.Warn("building card", "sprite", ws.Name, "err", err)
		return
	}
	k.broker.publish(view.Update{Card: &card}, card.Demo)
}

// publishBoard sends the whole owner board, for changes that touch more
// than one card (banners, a new Sprite, a retired one).
func (k *Keeper) publishBoard(ctx context.Context) {
	b, err := k.Board(ctx)
	if err != nil {
		return
	}
	k.broker.publish(view.Update{Board: &b}, false)
}

// allowedFrom guards state changes made from stale snapshots. An
// evaluation can hold a snapshot for seconds while it probes; without this,
// it could overwrite "stepping in" set meanwhile by Step in now, and the
// monitor or Stop watching would treat a Sprite being moved as idle.
func allowedFrom(cur, to store.SpriteState) bool {
	switch cur {
	case store.StateSteppingIn:
		return to == store.StateMoved || to == store.StateAttention || to == store.StateRetired
	case store.StateMoved, store.StateRetired:
		return to == store.StateRetired
	}
	return true
}

// setState records a watched Sprite's state and publishes its card. It
// re-reads the current state rather than trusting the caller's snapshot.
func (k *Keeper) setState(ctx context.Context, ws store.WatchedSprite, st store.SpriteState) {
	cur, err := k.Store.WatchedSprite(ctx, ws.ID)
	if err != nil {
		k.log.Error("reading state", "sprite", ws.Name, "err", err)
		return
	}
	if cur.State == st {
		return
	}
	if !allowedFrom(cur.State, st) {
		k.log.Info("ignored a state change from a stale view", "sprite", ws.Name, "from", cur.State, "to", st)
		return
	}
	if err := k.Store.TransitionState(ctx, ws.ID, cur.State, st); err != nil {
		k.log.Error("setting state", "sprite", ws.Name, "state", st, "err", err)
		return
	}
	k.publishSprite(ctx, ws.ID)
}
