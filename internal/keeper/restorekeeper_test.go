package keeper

import (
	"bytes"
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/winsznx/understudy/internal/proto"
)

func TestRestoreKeeperRekeysEveryHelper(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	h.sp.add("mason")
	h.watched("mason", proto.EnvManifest{Version: 1})
	oldKey := h.sp.get("mason").Services[proto.HelperServiceName].Env[proto.EnvHMACKey]
	if err := h.k.backupKeeper(ctx); err != nil {
		t.Fatal(err)
	}

	cfg := h.k.cfg
	cfg.DataDir = filepath.Join(t.TempDir(), "fresh")
	deps := Deps{Gateway: h.k.Gateway, Sprites: h.k.Sprites, Box: h.k.Box}
	var out bytes.Buffer
	if err := RestoreKeeper(ctx, cfg, deps, &out); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	newKey := h.sp.get("mason").Services[proto.HelperServiceName].Env[proto.EnvHMACKey]
	if newKey == "" || newKey == oldKey {
		t.Error("mason's helper kept its old key")
	}
	for _, want := range []string{"Downloaded state-", "Gave mason's helper a new key and restarted it.", "Open this link within 10 minutes: https://understudy-keeper.sprites.app/auth/login?t="} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output lacks %q:\n%s", want, out.String())
		}
	}
	restarted := false
	for _, r := range h.sp.requests() {
		if r == "POST /v1/sprites/mason/services/understudy/restart" {
			restarted = true
		}
	}
	if !restarted {
		t.Error("mason's helper wasn't restarted")
	}
}
