package main

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"

	"github.com/winsznx/understudy/internal/beat"
	"strings"
	"testing"
	"time"

	"github.com/winsznx/understudy/internal/proto"
	"github.com/winsznx/understudy/internal/saveset"
)

func setEnv(t *testing.T, kv map[string]string) {
	t.Helper()
	for _, k := range proto.UnderstudyEnvKeys {
		t.Setenv(k, "")
	}
	for k, v := range kv {
		t.Setenv(k, v)
	}
}

func TestLoadConfig(t *testing.T) {
	setEnv(t, map[string]string{
		proto.EnvSprite: "mason", proto.EnvKeeperURL: "https://k.sprites.app", proto.EnvBoxFolder: "/Understudy/mason__a04a04b4",
		proto.EnvHMACKey: strings.Repeat("ab", 32), proto.EnvSaveInterval: "45s", proto.EnvSkipPaths: `["~/big"]`,
	})
	c, err := loadConfig(true)
	if err != nil {
		t.Fatal(err)
	}
	if c.SaveInterval != 45*time.Second || len(c.Key) != 32 || c.SkipPaths[0] != "~/big" || c.Home != "/home/sprite" {
		t.Fatalf("%+v", c)
	}
}

func TestLoadConfigRejects(t *testing.T) {
	base := map[string]string{proto.EnvSprite: "mason", proto.EnvKeeperURL: "https://k", proto.EnvBoxFolder: "/U/m", proto.EnvHMACKey: strings.Repeat("ab", 32)}
	cases := map[string]map[string]string{
		"short key":     {proto.EnvHMACKey: "abcd"},
		"interval low":  {proto.EnvSaveInterval: "5s"},
		"interval junk": {proto.EnvSaveInterval: "soon"},
		"interval high": {proto.EnvSaveInterval: "301"},
		"bad skip json": {proto.EnvSkipPaths: "~/x"},
		"no sprite":     {proto.EnvSprite: ""},
	}
	for name, override := range cases {
		t.Run(name, func(t *testing.T) {
			env := map[string]string{}
			for k, v := range base {
				env[k] = v
			}
			for k, v := range override {
				env[k] = v
			}
			setEnv(t, env)
			if _, err := loadConfig(true); err == nil {
				t.Fatal("accepted")
			}
		})
	}
}

func TestRestoreNeedsNoKey(t *testing.T) {
	setEnv(t, nil)
	if _, err := loadConfig(false); err != nil {
		t.Fatal(err)
	}
}

func TestNextKind(t *testing.T) {
	s := &saver{}
	if s.nextKind(false) != proto.SaveBase {
		t.Fatal("first save must be a base save")
	}
	s.index.Saves = []proto.IndexEntry{{Seq: 1, Kind: proto.SaveBase, BaseSeq: 1}, {Seq: 2, Kind: proto.SaveDelta, BaseSeq: 1}}
	s.prev = newEmptyIndex()
	if k := s.nextKind(false); k != proto.SaveDelta {
		t.Fatalf("got %s", k)
	}
	if k := s.nextKind(true); k != proto.SaveEmergency {
		t.Fatalf("got %s", k)
	}
	s.gapPending = true
	if k := s.nextKind(false); k != proto.SaveBase {
		t.Fatalf("after a gap got %s", k)
	}
	s.gapPending = false
	s.awakeSince = proto.BaseEveryAwake
	if k := s.nextKind(false); k != proto.SaveBase {
		t.Fatalf("after 6 h awake got %s", k)
	}
}

func newEmptyIndex() *saveset.Index { return saveset.NewIndex(nil) }

func TestUnreportedSavesAreResent(t *testing.T) {
	var got []int64
	fail := true
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if fail {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		var rec proto.SaveRecord
		_ = json.NewDecoder(r.Body).Decode(&rec)
		got = append(got, rec.Seq)
	}))
	defer srv.Close()
	s := &saver{keeper: &beat.Client{KeeperURL: srv.URL, Sprite: "mason", Key: make([]byte, 32)}, log: slog.Default()}
	s.unreported = []proto.SaveRecord{{Seq: 1}, {Seq: 2}}
	s.flushUnreported(context.Background())
	if len(s.unreported) != 2 {
		t.Fatalf("dropped records while the keeper was down: %d left", len(s.unreported))
	}
	fail = false
	s.flushUnreported(context.Background())
	if len(s.unreported) != 0 || len(got) != 2 || got[0] != 1 || got[1] != 2 {
		t.Fatalf("left %d, sent %v", len(s.unreported), got)
	}
}
