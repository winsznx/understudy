package keeper

import (
	"context"
	"sync"

	"github.com/winsznx/understudy/internal/view"
)

// broker fans updates out to SSE subscribers. Slow subscribers drop updates
// rather than block the keeper; the next update or a reload catches them up.
type broker struct {
	mu   sync.Mutex
	subs map[chan view.Update]bool // value: demo-only subscriber
}

func newBroker() *broker { return &broker{subs: map[chan view.Update]bool{}} }

func (b *broker) subscribe(ctx context.Context, demo bool) <-chan view.Update {
	ch := make(chan view.Update, 32)
	b.mu.Lock()
	b.subs[ch] = demo
	b.mu.Unlock()
	go func() {
		<-ctx.Done()
		b.mu.Lock()
		delete(b.subs, ch)
		b.mu.Unlock()
		close(ch)
	}()
	return ch
}

// publish sends u to owner subscribers, and to demo subscribers only when
// the update is about a demo Sprite. Demo updates carry the card alone, so
// no other Sprite's name can reach /demo through a step-in or board update.
func (b *broker) publish(u view.Update, demo bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for ch, demoOnly := range b.subs {
		msg := u
		if demoOnly {
			if !demo || u.Card == nil {
				continue
			}
			msg = view.Update{Card: u.Card}
		}
		select {
		case ch <- msg:
		default:
		}
	}
}

// Subscribe implements view.Backend.
func (k *Keeper) Subscribe(ctx context.Context, demo bool) <-chan view.Update {
	return k.broker.subscribe(ctx, demo)
}
