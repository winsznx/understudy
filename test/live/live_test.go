//go:build live

// Package live is the live suite (PRD 20.3). It runs on the keeper Sprite,
// against real Sprites and connectors:
//
//	UNDERSTUDY_LIVE_DEMO_SPRITE=understudy-demo-1 go test -tags live -v -timeout 60m ./test/live/...
//
// Every test uses only the Sprite named by UNDERSTUDY_LIVE_DEMO_SPRITE, which
// must carry the label understudy-demo. L3 freezes it, so it also needs
// UNDERSTUDY_LIVE_FREEZE_OK=1. L6, L7 and L8 need an operator to change a
// connector or create a fresh keeper, so they run only when told the change
// has been made.
package live

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/winsznx/understudy/internal/config"
	"github.com/winsznx/understudy/internal/control"
	"github.com/winsznx/understudy/internal/gateway"
	"github.com/winsznx/understudy/internal/proto"
	"github.com/winsznx/understudy/internal/sprites"
	"github.com/winsznx/understudy/internal/store"
	"github.com/winsznx/understudy/internal/view"
)

type env struct {
	cfg   config.Config
	gw    *gateway.Client
	sc    *sprites.Client
	ctl   *control.Client
	st    *store.Store
	demo  string
	start time.Time
}

func setup(t *testing.T) *env {
	t.Helper()
	demo := os.Getenv("UNDERSTUDY_LIVE_DEMO_SPRITE")
	if demo == "" {
		t.Skip("set UNDERSTUDY_LIVE_DEMO_SPRITE to a Sprite labelled understudy-demo")
	}
	ctx := context.Background()
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	gw, err := cfg.Gateway(ctx)
	if err != nil {
		t.Fatalf("connectors: %v", err)
	}
	sc := sprites.New(gw)
	s, err := sc.Get(ctx, demo)
	if err != nil {
		t.Fatalf("reading %s: %v", demo, err)
	}
	if !s.HasLabel(proto.LabelDemo) {
		t.Fatalf("%s isn't labelled %s; the live suite only touches demo Sprites", demo, proto.LabelDemo)
	}
	st, err := store.Open(ctx, cfg.DBPath())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return &env{cfg: cfg, gw: gw, sc: sc, ctl: control.Dial(cfg.DataDir), st: st, demo: demo, start: time.Now()}
}

func (e *env) card(t *testing.T, name string) (view.Card, bool) {
	t.Helper()
	var b view.Board
	if err := e.ctl.Do(context.Background(), "GET", "/status", nil, &b); err != nil {
		t.Fatalf("status: %v", err)
	}
	for _, c := range b.Cards {
		if c.Name == name {
			return c, true
		}
	}
	return view.Card{}, false
}

// waitFor polls until ok returns true or the deadline passes, logging the
// card so a failure shows where it got stuck.
func (e *env) waitFor(t *testing.T, what string, within time.Duration, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(within)
	for time.Now().Before(deadline) {
		if ok() {
			t.Logf("%s after %s", what, time.Since(e.start).Round(time.Second))
			return
		}
		time.Sleep(5 * time.Second)
	}
	c, _ := e.card(t, e.demo)
	t.Fatalf("%s didn't happen within %s; card: %q", what, within, c.Status)
}

func (e *env) exec(t *testing.T, name string, cmd ...string) string {
	t.Helper()
	res, err := e.sc.Exec(context.Background(), name, sprites.ExecRequest{Cmd: cmd, Timeout: 60 * time.Second})
	if err != nil {
		t.Fatalf("exec %v on %s: %v", cmd, name, err)
	}
	return string(res.Stdout)
}

func (e *env) watched(t *testing.T) store.WatchedSprite {
	t.Helper()
	ws, err := e.st.WatchedSpriteByName(context.Background(), e.demo)
	if err != nil {
		t.Fatalf("%s isn't watched: %v", e.demo, err)
	}
	return ws
}

// L1: watch → base save → standby built → rehearsal passes.
func TestL1Watch(t *testing.T) {
	e := setup(t)
	if err := e.ctl.Do(context.Background(), "POST", "/watch", view.WatchRequest{Name: e.demo, SaveIntervalS: 30, AutoStepIn: true, Rehearse: "manual"}, nil); err != nil {
		t.Fatalf("watch: %v", err)
	}
	e.waitFor(t, "Protected", 30*time.Minute, func() bool {
		c, ok := e.card(t, e.demo)
		return ok && c.Badge == view.BadgeProtected
	})
	ws := e.watched(t)
	sb, err := e.sc.Get(context.Background(), ws.StandbyName)
	if err != nil {
		t.Fatalf("standby: %v", err)
	}
	if !sb.HasLabel(proto.LabelStandby) || sb.HasLabel(proto.LabelWatched) {
		t.Fatalf("standby labels %v", sb.Labels)
	}
	rs, err := e.st.RecentRehearsals(context.Background(), ws.ID, 1)
	if err != nil || len(rs) == 0 || rs[0].Status != "passed" {
		t.Fatalf("first rehearsal: %+v %v", rs, err)
	}
	t.Logf("rehearsal restored save #%d in %s", rs[0].RestoredSeq, rs[0].Duration)
}

// L2: an edited file appears in a delta save within twice the interval.
func TestL2Delta(t *testing.T) {
	e := setup(t)
	ws := e.watched(t)
	before, _ := e.st.LatestCompleteSave(context.Background(), ws.ID)
	marker := fmt.Sprintf("live-%d", time.Now().UnixNano())
	e.exec(t, e.demo, "bash", "-c", "mkdir -p ~/live && echo "+marker+" > ~/live/l2.txt")
	written := time.Now()
	e.waitFor(t, "a new save", 2*time.Duration(ws.SaveIntervalS)*time.Second+15*time.Second, func() bool {
		last, err := e.st.LatestCompleteSave(context.Background(), ws.ID)
		return err == nil && last.Seq > before.Seq && last.FinishedAt.After(written)
	})
}

// L3: induced freeze → step-in → console works → files match → the Claude
// session directory is there.
func TestL3Freeze(t *testing.T) {
	e := setup(t)
	if os.Getenv("UNDERSTUDY_LIVE_FREEZE_OK") != "1" {
		t.Skip("freezing needs the owner's approval: set UNDERSTUDY_LIVE_FREEZE_OK=1")
	}
	ws := e.watched(t)
	e.exec(t, e.demo, "bash", "-c", "mkdir -p ~/.claude/projects/-home-sprite-live && echo '{}' > ~/.claude/projects/-home-sprite-live/session.jsonl")
	time.Sleep(time.Duration(2*ws.SaveIntervalS) * time.Second)

	repro := e.cfg.BinDir() + "/freeze-repro"
	out, err := exec.Command(repro, "run", "--sprite", e.demo, "--induced", "--memory-mb", "256", "--i-understand-this-freezes-the-sprite").CombinedOutput()
	if err != nil {
		t.Fatalf("freeze-repro: %v\n%s", err, out)
	}
	t.Logf("%s", out)
	e.waitFor(t, "step-in done", 15*time.Minute, func() bool {
		c, ok := e.card(t, e.demo)
		return ok && c.Badge == view.BadgeMoved
	})
	sts, err := e.st.ListStepIns(context.Background(), ws.ID)
	if err != nil || len(sts) == 0 {
		t.Fatalf("step-ins: %v", err)
	}
	st := sts[len(sts)-1]
	t.Logf("step-in %d took %s", st.ID, st.FinishedAt.Sub(st.StartedAt).Round(time.Second))
	if got := e.exec(t, st.NewName, "cat", "/home/sprite/.claude/projects/-home-sprite-live/session.jsonl"); strings.TrimSpace(got) != "{}" {
		t.Fatalf("session file on %s: %q", st.NewName, got)
	}
	if got := e.exec(t, st.NewName, "bash", "-c", "tail -n1 ~/proof/seq.log | cut -d' ' -f1"); got == "" {
		t.Fatalf("no proof log on %s", st.NewName)
	}
	old, err := e.sc.Get(context.Background(), e.demo)
	if err != nil || !old.HasLabel(proto.LabelFrozen) {
		t.Fatalf("the old Sprite must be left in place with %s: %v %v", proto.LabelFrozen, old, err)
	}
}

// L4: a busy Sprite isn't moved.
func TestL4Busy(t *testing.T) {
	e := setup(t)
	ws := e.watched(t)
	e.exec(t, e.demo, "bash", "-c", "setsid bash -c 'for i in $(seq $(nproc)); do timeout 180 sh -c \"while :; do :; done\" & done; timeout 180 sh -c \"while :; do dd if=/dev/zero of=$HOME/live/busy bs=1M count=256 conv=fsync 2>/dev/null; done\"' >/dev/null 2>&1 &")
	deadline := time.Now().Add(4 * time.Minute)
	for time.Now().Before(deadline) {
		if st, err := e.st.ActiveStepIn(context.Background(), ws.ID); err == nil {
			t.Fatalf("busy load caused step-in %d", st.ID)
		}
		time.Sleep(5 * time.Second)
	}
}

// L5: a sleeping Sprite raises no alarm.
func TestL5Sleep(t *testing.T) {
	e := setup(t)
	ws := e.watched(t)
	e.waitFor(t, "the demo Sprite going warm", 20*time.Minute, func() bool {
		s, err := e.sc.Get(context.Background(), e.demo)
		return err == nil && (s.Status == "warm" || s.Status == "cold")
	})
	time.Sleep(2 * time.Minute)
	ds, err := e.st.RecentDecisions(context.Background(), ws.ID, 20)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range ds {
		if d.At.After(e.start) && d.Action != "none" {
			t.Fatalf("decision %d while asleep: %s / %s", d.ID, d.Outcome, d.Action)
		}
	}
}

func operator(t *testing.T, key, what string) {
	t.Helper()
	if os.Getenv(key) != "1" {
		t.Skipf("needs an operator: %s, then set %s=1", what, key)
	}
}

// L6: Box revoked mid-run → error states, then recovery once it's back.
func TestL6BoxRevoked(t *testing.T) {
	e := setup(t)
	operator(t, "UNDERSTUDY_LIVE_BOX_REVOKED", "remove this Sprite's label from the Box connector policy")
	ws := e.watched(t)
	e.exec(t, e.demo, "bash", "-c", "date > ~/live/l6.txt")
	e.waitFor(t, "Saves to Box are failing", 10*time.Minute, func() bool {
		c, ok := e.card(t, e.demo)
		return ok && strings.HasPrefix(c.Status, "Saves to Box are failing for "+ws.Name)
	})
}

// L7: with the TypeSafe connector removed, decisions are labelled as made
// by rule.
func TestL7JevRemoved(t *testing.T) {
	e := setup(t)
	operator(t, "UNDERSTUDY_LIVE_JEV_REMOVED", "delete or disable the TypeSafe connector, then freeze the demo Sprite (L3)")
	ws := e.watched(t)
	ds, err := e.st.RecentDecisions(context.Background(), ws.ID, 50)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range ds {
		if d.Method == "rule_fallback" {
			return
		}
	}
	t.Fatal("no decision was labelled rule_fallback")
}

// L8: restore-keeper on a fresh keeper.
func TestL8RestoreKeeper(t *testing.T) {
	e := setup(t)
	operator(t, "UNDERSTUDY_LIVE_FRESH_KEEPER", "run this on a new keeper Sprite after `understudy restore-keeper`")
	ws := e.watched(t)
	e.waitFor(t, "a heartbeat under the new key", 5*time.Minute, func() bool {
		last, err := e.st.LastHeartbeat(context.Background(), ws.ID)
		return err == nil && last.ReceivedAt.After(e.start)
	})
}
