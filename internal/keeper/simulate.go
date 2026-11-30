package keeper

import (
	"context"
	"fmt"
	"time"

	"github.com/winsznx/understudy/internal/proto"
	"github.com/winsznx/understudy/internal/sprites"
)

// A real Sprite freeze (running, but exec and the API hang) is a platform
// bug that doesn't reproduce on demand: on 2026-11-30 both the forum recipe
// and a low memory limit ended in a restart and sleep instead. The demo
// therefore uses a labelled simulation, allowed only on Sprites labelled
// understudy-demo:
//
//   - real: the helper on the Sprite is paused (SIGSTOP), so heartbeats
//     stop; a Task keeps the Sprite running, so the API says running;
//     Jev, the vetoes, the step-in, the restore and the report are real.
//   - simulated: the keeper's exec and checkpoint probes for that Sprite
//     report a timeout after waiting the real 20 s and 10 s.
//
// Every record says "simulated freeze".

const (
	simulateFor         = 15 * time.Minute
	simulatedExecError  = "timed out after 20s (simulated freeze)"
	simulatedCheckError = "timed out after 10s (simulated freeze)"
)

func simulateKey(id int64) string { return fmt.Sprintf("simulate_freeze:%d", id) }

// simulating reports whether a simulated freeze is active for a Sprite.
func (k *Keeper) simulating(ctx context.Context, id int64) bool {
	until, err := time.Parse(time.RFC3339, k.setting(ctx, simulateKey(id), ""))
	return err == nil && k.Now().Before(until)
}

// SimulateFreeze starts a labelled simulated freeze on a demo Sprite.
func (k *Keeper) SimulateFreeze(ctx context.Context, name, confirm string) error {
	if confirm != name {
		return userErr("confirm_mismatch", 400, "Type the Sprite's name to confirm.")
	}
	ws, err := k.activeSprite(ctx, name)
	if err != nil {
		return userErr("not_watched", 404, fmt.Sprintf("%s isn't watched.", name))
	}
	s, err := k.Sprites.Get(ctx, name)
	if err != nil {
		return userErr("sprites_api", 502, errText(err))
	}
	if !s.HasLabel(proto.LabelDemo) {
		return userErr("not_demo", 403, fmt.Sprintf("%s isn't labelled %s. Simulated freezes only run on demo Sprites.", name, proto.LabelDemo))
	}
	// Keep the Sprite running with a Task, then pause the helper so its
	// heartbeats really stop.
	script := proto.HelperPath + " hold-awake --for " + simulateFor.String() + " </dev/null >/dev/null 2>&1 & sleep 1; pkill -STOP -f '" + proto.HelperPath + " run'"
	if _, err := k.Sprites.Exec(ctx, name, sprites.ExecRequest{Cmd: []string{"setsid", "bash", "-c", script}, Timeout: 30 * time.Second}); err != nil {
		return userErr("simulate", 502, fmt.Sprintf("Couldn't start the simulated freeze on %s: %s", name, errText(err)))
	}
	if err := k.Store.SetSetting(ctx, simulateKey(ws.ID), k.Now().Add(simulateFor).Format(time.RFC3339)); err != nil {
		return err
	}
	k.event(ctx, ws, "simulated_freeze", fmt.Sprintf("Started a simulated freeze on %s (demo only): its helper is paused and the keeper's exec probes time out. Everything Understudy does next is real.", name), nil)
	return nil
}

// simulatedProbe replaces an exec or checkpoint probe during a simulated
// freeze, after waiting as long as the real probe's timeout.
func (k *Keeper) simulatedProbe(ctx context.Context, kind sprites.ProbeKind) sprites.ProbeResult {
	wait, msg := 20*time.Second, simulatedExecError
	if kind == sprites.ProbeCheckpoints {
		wait, msg = 10*time.Second, simulatedCheckError
	}
	start := k.Now()
	select {
	case <-ctx.Done():
	case <-time.After(wait):
	}
	return sprites.ProbeResult{Kind: kind, OK: false, At: start, Elapsed: wait, Error: msg}
}
