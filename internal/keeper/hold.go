package keeper

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/winsznx/understudy/internal/tasks"
)

const (
	taskName       = "watch"
	beatHoldExpire = 2 * time.Minute
	workHoldExpire = 2 * time.Minute
	holdRenewEvery = 60 * time.Second
)

// holder keeps the keeper Sprite awake only while it has something to do
// (F7 AC10). Each accepted heartbeat upserts the "watch" task for 2 minutes;
// running work (an evaluation, step-in, rehearsal or standby build) renews
// it every 60 s. When neither applies the task is deleted so the keeper can
// sleep.
type holder struct {
	tasks *tasks.Client
	log   *slog.Logger

	mu        sync.Mutex
	work      map[int]string
	nextID    int
	beatUntil time.Time
	held      bool
	kick      chan struct{}
}

func newHolder(t *tasks.Client, log *slog.Logger) *holder {
	return &holder{tasks: t, log: log, work: map[int]string{}, kick: make(chan struct{}, 1)}
}

func (h *holder) poke() {
	select {
	case h.kick <- struct{}{}:
	default:
	}
}

// heartbeat extends the hold after an accepted heartbeat.
func (h *holder) heartbeat(ctx context.Context) {
	h.mu.Lock()
	h.beatUntil = time.Now().Add(beatHoldExpire)
	h.mu.Unlock()
	h.renew(ctx, beatHoldExpire)
}

// acquire holds the keeper awake until the returned release is called.
func (h *holder) acquire(ctx context.Context, reason string) func() {
	h.mu.Lock()
	h.nextID++
	id := h.nextID
	h.work[id] = reason
	h.mu.Unlock()
	h.renew(ctx, workHoldExpire)
	var once sync.Once
	return func() {
		once.Do(func() {
			h.mu.Lock()
			delete(h.work, id)
			h.mu.Unlock()
			h.poke()
		})
	}
}

func (h *holder) renew(ctx context.Context, expire time.Duration) {
	if h.tasks == nil {
		return
	}
	if err := h.tasks.Hold(ctx, taskName, expire); err != nil {
		h.log.Warn("couldn't hold the keeper awake", "err", err)
		return
	}
	h.mu.Lock()
	h.held = true
	h.mu.Unlock()
}

func (h *holder) loop(ctx context.Context) {
	t := time.NewTicker(holdRenewEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			h.release(context.WithoutCancel(ctx))
			return
		case <-t.C:
		case <-h.kick:
		}
		h.mu.Lock()
		busy := len(h.work) > 0
		beating := time.Now().Before(h.beatUntil)
		held := h.held
		h.mu.Unlock()
		switch {
		case busy:
			h.renew(ctx, workHoldExpire)
		case !beating && held:
			h.release(ctx)
		}
	}
}

func (h *holder) release(ctx context.Context) {
	if h.tasks == nil {
		return
	}
	if err := h.tasks.Release(ctx, taskName); err != nil {
		h.log.Warn("couldn't release the keeper's hold", "err", err)
		return
	}
	h.mu.Lock()
	h.held = false
	h.mu.Unlock()
}

// busy reports whether any work holds the keeper.
func (h *holder) busy() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.work) > 0
}
