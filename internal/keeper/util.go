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

// setState records a watched Sprite's state and publishes its card.
func (k *Keeper) setState(ctx context.Context, ws store.WatchedSprite, st store.SpriteState) {
	if ws.State == st {
		return
	}
	if err := k.Store.SetState(ctx, ws.ID, st); err != nil {
		k.log.Error("setting state", "sprite", ws.Name, "state", st, "err", err)
		return
	}
	k.publishSprite(ctx, ws.ID)
}
