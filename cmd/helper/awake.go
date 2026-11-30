package main

import (
	"context"
	"log/slog"
	"time"

	"github.com/winsznx/understudy/internal/tasks"
)

// holdAwake keeps this Sprite running while a restore or rebuild works in
// the background. The keeper starts them detached and polls, and without a
// hold the Sprite pauses between polls and freezes the restore mid-download
// (seen live on 2026-11-30). The everyday `run` service never holds the
// Sprite awake. The hold expires on its own if this process dies.
func holdAwake(ctx context.Context, log *slog.Logger, name string) func() {
	tc := tasks.New("")
	const expire = 3 * time.Minute
	if err := tc.Hold(ctx, name, expire); err != nil {
		log.Warn("couldn't hold the Sprite awake", "task", name, "err", err)
	}
	done := make(chan struct{})
	go func() {
		t := time.NewTicker(time.Minute)
		defer t.Stop()
		for {
			select {
			case <-done:
				return
			case <-ctx.Done():
				return
			case <-t.C:
				if err := tc.Hold(ctx, name, expire); err != nil {
					log.Warn("couldn't renew the awake hold", "task", name, "err", err)
				}
			}
		}
	}()
	return func() {
		close(done)
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		if err := tc.Release(rctx, name); err != nil {
			log.Warn("couldn't release the awake hold", "task", name, "err", err)
		}
	}
}
