package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/winsznx/understudy/internal/decide"
	"github.com/winsznx/understudy/internal/proto"
	"github.com/winsznx/understudy/internal/retention"
)

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *clock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

func openTest(t *testing.T) (*Store, *clock) {
	t.Helper()
	c := &clock{t: time.Date(2026, 11, 28, 14, 0, 0, 123_456_789, time.UTC)}
	s, err := Open(context.Background(), filepath.Join(t.TempDir(), "keeper.db"), WithClock(c.now))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	return s, c
}

func watch(t *testing.T, s *Store, name string) WatchedSprite {
	t.Helper()
	w, err := s.Watch(context.Background(), NewWatchedSprite{
		Name: name, SpriteID: "sprite-" + name, Org: "personal", Labels: []string{proto.LabelWatched},
		HMACKeyEnc: []byte{1, 2, 3}, AutoStepIn: true,
	})
	if err != nil {
		t.Fatalf("Watch %s: %v", name, err)
	}
	return w
}

func TestOpenAppliesMigrationsAndPragmas(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "keeper.db")
	s, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	v, err := s.SchemaVersion(ctx)
	if err != nil {
		t.Fatal(err)
	}
	ms, err := loadMigrations()
	if err != nil {
		t.Fatal(err)
	}
	if v != len(ms) || v < 2 {
		t.Fatalf("schema version %d, want %d", v, len(ms))
	}
	var mode string
	if err := s.db.QueryRowContext(ctx, `PRAGMA journal_mode`).Scan(&mode); err != nil || mode != "wal" {
		t.Fatalf("journal_mode = %q, %v; want wal", mode, err)
	}
	var fk int
	if err := s.db.QueryRowContext(ctx, `PRAGMA foreign_keys`).Scan(&fk); err != nil || fk != 1 {
		t.Fatalf("foreign_keys = %d, %v; want 1", fk, err)
	}
	var busy int
	if err := s.db.QueryRowContext(ctx, `PRAGMA busy_timeout`).Scan(&busy); err != nil || busy != int(BusyTimeout.Milliseconds()) {
		t.Fatalf("busy_timeout = %d, %v", busy, err)
	}
	s.Close()

	s2, err := Open(ctx, path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer s2.Close()
	if v2, _ := s2.SchemaVersion(ctx); v2 != v {
		t.Fatalf("reopen changed schema version %d -> %d", v, v2)
	}
}

func TestMigrationOneIsTheVerbatimPRDSchema(t *testing.T) {
	body, err := migrationFS.ReadFile("migrations/0001_schema.sql")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"CREATE TABLE setting (key TEXT PRIMARY KEY, value TEXT NOT NULL, updated_at TEXT NOT NULL);",
		"PRIMARY KEY (sprite_id, seq)",
		"CREATE UNIQUE INDEX one_active_stepin ON stepin(old_sprite_id) WHERE state NOT IN ('done','failed');",
		"CREATE TABLE web_session (hash TEXT PRIMARY KEY, csrf TEXT NOT NULL, expires_at TEXT NOT NULL, created_at TEXT NOT NULL);",
	} {
		if !strings.Contains(string(body), want) {
			t.Errorf("migration 1 lacks %q", want)
		}
	}
	if strings.Contains(string(body), "box_folder_id") || strings.Contains(string(body), "boot_id") {
		t.Error("migration 1 must hold only the 15.1 schema")
	}
}

func TestTimesAreFixedWidthUTCMillis(t *testing.T) {
	cases := []time.Time{
		time.Date(2026, 11, 28, 14, 2, 19, 0, time.UTC),
		time.Date(2026, 11, 28, 15, 2, 19, 999_999_999, time.FixedZone("CET", 3600)),
	}
	for _, in := range cases {
		got := formatTime(in)
		if len(got) != len("2026-11-28T14:02:19.000Z") || !strings.HasSuffix(got, "Z") {
			t.Errorf("formatTime(%v) = %q", in, got)
		}
		back, err := parseTime(got)
		if err != nil || !back.Equal(in.Truncate(time.Millisecond)) {
			t.Errorf("round trip %v -> %q -> %v, %v", in, got, back, err)
		}
	}
}

func TestSettings(t *testing.T) {
	s, _ := openTest(t)
	ctx := context.Background()
	if _, err := s.Setting(ctx, "box_root"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing setting: %v", err)
	}
	if err := s.SetSetting(ctx, "box_root", "Understudy"); err != nil {
		t.Fatal(err)
	}
	if err := s.SetSetting(ctx, "box_root", "Backups"); err != nil {
		t.Fatal(err)
	}
	if v, err := s.Setting(ctx, "box_root"); err != nil || v != "Backups" {
		t.Fatalf("Setting = %q, %v", v, err)
	}
	all, err := s.Settings(ctx)
	if err != nil || len(all) != 1 || all["box_root"] != "Backups" {
		t.Fatalf("Settings = %v, %v", all, err)
	}
}

func TestWatchedSpriteLifecycle(t *testing.T) {
	s, c := openTest(t)
	ctx := context.Background()
	w := watch(t, s, "mason")
	if w.State != StateSettingUp || w.StandbyState != StandbyNone || w.SaveIntervalS != 30 ||
		w.Rehearse != RehearseDailyIfUsed || !w.AutoStepIn || len(w.Labels) != 1 || w.SkipPaths == nil {
		t.Fatalf("defaults wrong: %+v", w)
	}
	if _, err := s.Watch(ctx, NewWatchedSprite{Name: "mason", SpriteID: "x", Org: "o", HMACKeyEnc: []byte{1}}); !errors.Is(err, ErrExists) {
		t.Fatalf("duplicate watch: %v", err)
	}
	if got, err := s.WatchedSpriteByName(ctx, "mason"); err != nil || got.ID != w.ID {
		t.Fatalf("by name: %+v, %v", got, err)
	}
	if _, err := s.WatchedSpriteByName(ctx, "nobody"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing by name: %v", err)
	}

	if err := s.UpdateSpriteSettings(ctx, w.ID, SpriteSettings{AutoStepIn: false, SaveIntervalS: 60, SkipPaths: []string{"data/"}, Rehearse: RehearseWeekly}); err != nil {
		t.Fatal(err)
	}
	if err := s.UpdateSpriteSettings(ctx, w.ID, SpriteSettings{SaveIntervalS: 5, Rehearse: RehearseWeekly}); err == nil {
		t.Fatal("save interval 5 s accepted; the schema allows 15-300")
	}
	if err := s.SetStandby(ctx, w.ID, "mason-understudy", StandbyAsleep); err != nil {
		t.Fatal(err)
	}
	if err := s.SetBoxFolder(ctx, w.ID, "123456"); err != nil {
		t.Fatal(err)
	}
	if err := s.SetURLAuth(ctx, w.ID, "sprite"); err != nil {
		t.Fatal(err)
	}
	if err := s.SetHMACKey(ctx, w.ID, []byte{9}); err != nil {
		t.Fatal(err)
	}

	c.advance(time.Second)
	if err := s.SetState(ctx, w.ID, StateProtected); err != nil {
		t.Fatal(err)
	}
	if err := s.TransitionState(ctx, w.ID, StateLate, StateEvaluating); !errors.Is(err, ErrStateConflict) {
		t.Fatalf("transition from wrong state: %v", err)
	}
	if err := s.TransitionState(ctx, w.ID, StateProtected, StateLate); err != nil {
		t.Fatal(err)
	}
	if err := s.SetState(ctx, w.ID, StateRetired); err == nil {
		t.Fatal("SetState(retired) must go through Retire")
	}
	if err := s.SetState(ctx, w.ID, SpriteState("melted")); err == nil {
		t.Fatal("unknown state accepted")
	}

	got, err := s.WatchedSprite(ctx, w.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.State != StateLate || !got.StateSince.Equal(c.now().Truncate(time.Millisecond)) || got.AutoStepIn ||
		got.SaveIntervalS != 60 || got.SkipPaths[0] != "data/" || got.StandbyName != "mason-understudy" ||
		got.StandbyState != StandbyAsleep || got.BoxFolderID != "123456" || got.URLAuth != "sprite" || got.HMACKeyEnc[0] != 9 {
		t.Fatalf("after updates: %+v", got)
	}

	next := watch(t, s, "mason-understudy")
	if err := s.Retire(ctx, w.ID, next.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.Retire(ctx, w.ID, 0); !errors.Is(err, ErrRetired) {
		t.Fatalf("retire twice: %v", err)
	}
	if err := s.SetState(ctx, w.ID, StateProtected); !errors.Is(err, ErrRetired) {
		t.Fatalf("leave retired: %v", err)
	}
	active, err := s.ListWatchedSprites(ctx, false)
	if err != nil || len(active) != 1 || active[0].Name != "mason-understudy" {
		t.Fatalf("active list: %+v, %v", active, err)
	}
	all, err := s.ListWatchedSprites(ctx, true)
	if err != nil || len(all) != 2 || all[0].ReplacedBy != next.ID || all[0].RetiredAt.IsZero() {
		t.Fatalf("full list: %+v, %v", all, err)
	}
}

func TestDeleteWatchedSpriteRefusesWithHistory(t *testing.T) {
	s, _ := openTest(t)
	ctx := context.Background()
	fresh := watch(t, s, "scratch")
	if err := s.DeleteWatchedSprite(ctx, fresh.ID); err != nil {
		t.Fatalf("delete without history: %v", err)
	}
	if err := s.DeleteWatchedSprite(ctx, fresh.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("delete twice: %v", err)
	}
	w := watch(t, s, "mason")
	if _, err := s.AcceptHeartbeat(ctx, w.ID, heartbeat("boot-a", 1)); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteWatchedSprite(ctx, w.ID); err == nil {
		t.Fatal("delete with heartbeats succeeded; foreign keys are off")
	}
}

func heartbeat(boot string, seq int64) proto.Heartbeat {
	return proto.Heartbeat{
		V: proto.HeartbeatVersion, Sprite: "mason", Seq: seq, BootID: boot,
		SentAt:     time.Date(2026, 11, 28, 14, 1, 59, 120_000_000, time.UTC),
		WriteProbe: proto.WriteProbe{LastMs: 4}, CPUPct: 12,
	}
}

func TestHeartbeatSequenceRules(t *testing.T) {
	s, c := openTest(t)
	ctx := context.Background()
	w := watch(t, s, "mason")

	if _, err := s.AcceptHeartbeat(ctx, w.ID, heartbeat("", 1)); !errors.Is(err, ErrHeartbeatNoBoot) {
		t.Fatalf("no boot id: %v", err)
	}
	if _, err := s.AcceptHeartbeat(ctx, w.ID, heartbeat("boot-a", 0)); !errors.Is(err, ErrHeartbeatBootSeq) {
		t.Fatalf("first heartbeat at seq 0: %v", err)
	}
	steps := []struct {
		boot string
		seq  int64
		want error
	}{
		{"boot-a", 1, nil},
		{"boot-a", 2, nil},
		{"boot-a", 2, ErrHeartbeatReplay},
		{"boot-a", 1, ErrHeartbeatReplay},
		{"boot-a", 7, nil},
		// The helper counted seq 1 and 2 but their POSTs never arrived.
		{"boot-b", 3, nil},
		{"boot-b", 1, ErrHeartbeatReplay},
		{"boot-b", 4, nil},
		{"boot-a", 1, ErrHeartbeatOldBoot},
		{"boot-a", 8, ErrHeartbeatOldBoot},
	}
	var acceptedAt time.Time
	for i, st := range steps {
		c.advance(10 * time.Second)
		_, err := s.AcceptHeartbeat(ctx, w.ID, heartbeat(st.boot, st.seq))
		if !errors.Is(err, st.want) || (st.want == nil && err != nil) {
			t.Fatalf("step %d (%s seq %d): err %v, want %v", i, st.boot, st.seq, err, st.want)
		}
		if err == nil {
			acceptedAt = c.now()
		}
	}

	last, err := s.LastHeartbeat(ctx, w.ID)
	if err != nil || last.BootID != "boot-b" || last.Seq != 4 || !last.ReceivedAt.Equal(acceptedAt.Truncate(time.Millisecond)) {
		t.Fatalf("LastHeartbeat = %+v, %v", last, err)
	}
	recent, err := s.RecentHeartbeats(ctx, w.ID, 3)
	if err != nil || len(recent) != 3 {
		t.Fatalf("RecentHeartbeats: %d, %v", len(recent), err)
	}
	if recent[0].BootID != "boot-b" || recent[0].Seq != 4 || recent[1].Seq != 3 || recent[2].BootID != "boot-a" || recent[2].Seq != 7 {
		t.Fatalf("order: %+v", recent)
	}
	if recent[0].Payload.WriteProbe.LastMs != 4 {
		t.Fatalf("payload not kept: %+v", recent[0].Payload)
	}

	other := watch(t, s, "lily")
	if _, err := s.LastHeartbeat(ctx, other.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("LastHeartbeat before any: %v", err)
	}
	if _, err := s.AcceptHeartbeat(ctx, other.ID, heartbeat("boot-a", 1)); err != nil {
		t.Fatalf("boot ids are per Sprite: %v", err)
	}
	if _, err := s.AcceptHeartbeat(ctx, 999, heartbeat("boot-z", 1)); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown sprite: %v", err)
	}
	if err := s.Retire(ctx, other.ID, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AcceptHeartbeat(ctx, other.ID, heartbeat("boot-a", 2)); !errors.Is(err, ErrRetired) {
		t.Fatalf("retired sprite: %v", err)
	}
}

func TestConcurrentDuplicateHeartbeatsAcceptOnce(t *testing.T) {
	s, _ := openTest(t)
	ctx := context.Background()
	w := watch(t, s, "mason")
	const n = 8
	var wg sync.WaitGroup
	errs := make(chan error, n)
	for range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := s.AcceptHeartbeat(ctx, w.ID, heartbeat("boot-a", 1))
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	ok := 0
	for err := range errs {
		switch {
		case err == nil:
			ok++
		case errors.Is(err, ErrHeartbeatReplay):
		default:
			t.Errorf("unexpected error: %v", err)
		}
	}
	if ok != 1 {
		t.Fatalf("%d copies accepted, want exactly 1", ok)
	}
}

func TestPruneHeartbeats(t *testing.T) {
	s, c := openTest(t)
	ctx := context.Background()
	w := watch(t, s, "mason")
	for seq := int64(1); seq <= 3; seq++ {
		if _, err := s.AcceptHeartbeat(ctx, w.ID, heartbeat("boot-a", seq)); err != nil {
			t.Fatal(err)
		}
		c.advance(13 * time.Hour)
	}
	n, err := s.PruneHeartbeats(ctx)
	if err != nil || n != 2 {
		t.Fatalf("pruned %d, %v; want 2 (39 h and 26 h old)", n, err)
	}
	left, err := s.RecentHeartbeats(ctx, w.ID, 10)
	if err != nil || len(left) != 1 || left[0].Seq != 3 {
		t.Fatalf("left %+v, %v", left, err)
	}
	if _, err := s.AcceptHeartbeat(ctx, w.ID, heartbeat("boot-a", 3)); !errors.Is(err, ErrHeartbeatReplay) {
		t.Fatalf("seq check must survive pruning: %v", err)
	}
}

func TestSaves(t *testing.T) {
	s, c := openTest(t)
	ctx := context.Background()
	w := watch(t, s, "mason")
	if ok, err := s.HasCompleteSave(ctx, w.ID); err != nil || ok {
		t.Fatalf("HasCompleteSave on empty = %v, %v", ok, err)
	}
	if _, err := s.LatestCompleteSave(ctx, w.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("LatestCompleteSave on empty: %v", err)
	}
	start := c.now()
	base := Save{SpriteID: w.ID, Seq: 1, Kind: proto.SaveBase, BaseSeq: 1, StartedAt: start, Status: retention.Uploading}
	if err := s.InsertSave(ctx, base); err != nil {
		t.Fatal(err)
	}
	if err := s.InsertSave(ctx, base); !errors.Is(err, ErrExists) {
		t.Fatalf("duplicate save: %v", err)
	}
	base.Status, base.FinishedAt, base.Files, base.Bytes = retention.Complete, start.Add(time.Minute), 1904, 260<<20
	base.Parts = []proto.Part{{BoxFileID: "f1", Name: "part-001.tar.zst", Bytes: 45 << 20, SHA256: "ab"}}
	base.Skipped = []proto.Skipped{{Path: ".env", Reason: "never-copy"}}
	if err := s.UpdateSave(ctx, base); err != nil {
		t.Fatal(err)
	}
	if err := s.UpdateSave(ctx, Save{SpriteID: w.ID, Seq: 42, Status: retention.Complete}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("update missing save: %v", err)
	}
	if err := s.InsertSave(ctx, Save{SpriteID: w.ID, Seq: 2, Kind: proto.SaveKind("full"), BaseSeq: 1, StartedAt: start, Status: retention.Complete}); err == nil {
		t.Fatal("unknown kind accepted")
	}
	for _, sv := range []Save{
		{Seq: 2, Kind: proto.SaveDelta, Status: retention.Complete},
		{Seq: 3, Kind: proto.SaveDelta, Status: retention.Failed},
		{Seq: 4, Kind: proto.SaveEmergency, Status: retention.Complete},
		{Seq: 5, Kind: proto.SaveDelta, Status: retention.Uploading},
	} {
		sv.SpriteID, sv.BaseSeq, sv.StartedAt = w.ID, 1, start
		if err := s.InsertSave(ctx, sv); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.Save(ctx, w.ID, 1)
	if err != nil || got.Files != 1904 || got.Parts[0].SHA256 != "ab" || got.Skipped[0].Path != ".env" || got.FinishedAt.IsZero() {
		t.Fatalf("Save(1) = %+v, %v", got, err)
	}
	latest, err := s.LatestCompleteSave(ctx, w.ID)
	if err != nil || latest.Seq != 4 {
		t.Fatalf("LatestCompleteSave = %d, %v; want 4", latest.Seq, err)
	}
	gaps, err := s.SaveGaps(ctx, w.ID)
	if err != nil || len(gaps) != 1 || gaps[0] != (retention.Gap{From: 3, To: 3}) {
		t.Fatalf("SaveGaps = %v, %v", gaps, err)
	}
	if err := s.MarkSavesPruned(ctx, w.ID, []int64{2, 3}); err != nil {
		t.Fatal(err)
	}
	all, err := s.ListSaves(ctx, w.ID)
	if err != nil || len(all) != 5 {
		t.Fatalf("ListSaves: %d, %v", len(all), err)
	}
	for i, sv := range all {
		if sv.Seq != int64(i+1) {
			t.Fatalf("ListSaves order: %+v", all)
		}
	}
	if all[1].Status != retention.Pruned || all[2].Status != retention.Pruned || all[3].Status != retention.Complete {
		t.Fatalf("statuses after prune: %v %v %v", all[1].Status, all[2].Status, all[3].Status)
	}
	rs, err := s.RetentionSaves(ctx, w.ID)
	if err != nil || len(rs) != 5 || rs[0].Bytes != 260<<20 || rs[0].Kind != proto.SaveBase {
		t.Fatalf("RetentionSaves = %+v, %v", rs, err)
	}
}

func TestEnvManifests(t *testing.T) {
	s, c := openTest(t)
	ctx := context.Background()
	w := watch(t, s, "mason")
	if _, err := s.LatestEnvManifest(ctx, w.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("empty: %v", err)
	}
	for v := int64(6); v <= 7; v++ {
		m := proto.EnvManifest{Version: v, CapturedAt: c.now(), Arch: "x86_64", AptManual: []string{"ripgrep"}}
		if err := s.InsertEnvManifest(ctx, w.ID, m); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.InsertEnvManifest(ctx, w.ID, proto.EnvManifest{Version: 7, CapturedAt: c.now()}); !errors.Is(err, ErrExists) {
		t.Fatalf("duplicate version: %v", err)
	}
	m, err := s.LatestEnvManifest(ctx, w.ID)
	if err != nil || m.Version != 7 || m.Manifest.Arch != "x86_64" || m.Manifest.AptManual[0] != "ripgrep" {
		t.Fatalf("latest = %+v, %v", m, err)
	}
	if m6, err := s.EnvManifestVersion(ctx, w.ID, 6); err != nil || m6.Version != 6 {
		t.Fatalf("version 6 = %+v, %v", m6, err)
	}
}

func TestDecisions(t *testing.T) {
	s, c := openTest(t)
	ctx := context.Background()
	w := watch(t, s, "mason")
	in := decide.Input{
		Sprite: "mason", Now: c.now(), APIStatus: decide.StatusRunning, ListSpritesOK: true, HasCompleteSave: true, AutoStepIn: true,
		LastHeartbeatAt: c.now().Add(-40 * time.Second),
		Probes: []decide.Probe{
			{Kind: decide.ProbeExec, StartedAt: c.now().Add(-35 * time.Second), Elapsed: 20 * time.Second, Error: "context deadline exceeded"},
			{Kind: decide.ProbeExec, StartedAt: c.now().Add(-20 * time.Second), Elapsed: 20 * time.Second, Error: "context deadline exceeded"},
		},
		Jev: &decide.JevResult{Choice: decide.CondFrozen, Probabilities: map[decide.Condition]float64{decide.CondFrozen: 0.93, decide.CondBusy: 0.06},
			Confidence: 0.9, Model: "jev-1.13.0", Latency: 812 * time.Millisecond},
	}
	d := decide.Decide(in)
	if d.Action != decide.ActionStepIn {
		t.Fatalf("setup: decision %+v", d)
	}
	rec, err := DecisionFrom(w.ID, in, d)
	if err != nil {
		t.Fatal(err)
	}
	id, err := s.InsertDecision(ctx, rec)
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.Decision(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if got.Method != decide.MethodJev || got.JevModel != "jev-1.13.0" || got.JevLatency != 812*time.Millisecond ||
		got.Probabilities[decide.CondFrozen] != 0.93 || !got.HasConfidence || got.Outcome != decide.OutcomeFrozen ||
		got.Action != decide.ActionStepIn || len(got.Vetoes) != 0 {
		t.Fatalf("round trip: %+v", got)
	}
	if !strings.Contains(string(got.Inputs), "context deadline exceeded") {
		t.Fatalf("verbatim probe error lost from inputs: %s", got.Inputs)
	}

	c.advance(time.Minute)
	in.Jev, in.JevError, in.Now = nil, "timeout after 5s", c.now()
	fb := decide.Decide(in)
	rec, err = DecisionFrom(w.ID, in, fb)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.InsertDecision(ctx, rec); err != nil {
		t.Fatal(err)
	}
	recent, err := s.RecentDecisions(ctx, w.ID, 5)
	if err != nil || len(recent) != 2 {
		t.Fatalf("recent: %d, %v", len(recent), err)
	}
	if recent[0].Method != decide.MethodRuleFallback || recent[0].HasConfidence || recent[0].Probabilities != nil || recent[0].JevModel != "" {
		t.Fatalf("fallback decision row: %+v", recent[0])
	}
	if _, err := s.InsertDecision(ctx, Decision{SpriteID: w.ID, Method: "vibes", Outcome: "healthy", Action: "none"}); err == nil {
		t.Fatal("method outside the CHECK accepted")
	}
	if _, err := s.Decision(ctx, 9999); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing decision: %v", err)
	}
}

func TestStepInUniquePerSprite(t *testing.T) {
	s, c := openTest(t)
	ctx := context.Background()
	w := watch(t, s, "mason")
	first, err := s.StartStepIn(ctx, NewStepIn{OldSpriteID: w.ID, NewName: "mason-understudy", Trigger: TriggerAuto})
	if err != nil {
		t.Fatal(err)
	}
	if first.State != StepConfirm || len(first.Steps) != 0 || first.Trigger != TriggerAuto {
		t.Fatalf("new step-in: %+v", first)
	}
	_, err = s.StartStepIn(ctx, NewStepIn{OldSpriteID: w.ID, NewName: "mason-understudy", Trigger: TriggerManual})
	if !errors.Is(err, ErrStepInRunning) {
		t.Fatalf("second step-in: %v, want ErrStepInRunning", err)
	}
	other := watch(t, s, "lily")
	if _, err := s.StartStepIn(ctx, NewStepIn{OldSpriteID: other.ID, NewName: "lily-understudy", Trigger: TriggerAsked}); err != nil {
		t.Fatalf("step-in for another Sprite: %v", err)
	}
	c.advance(time.Minute)
	if err := s.FinishStepIn(ctx, first.ID, StepInFailed, "restore_files failed 5 times"); err != nil {
		t.Fatal(err)
	}
	again, err := s.StartStepIn(ctx, NewStepIn{OldSpriteID: w.ID, NewName: "mason-understudy-2", Trigger: TriggerManual})
	if err != nil {
		t.Fatalf("step-in after the first failed: %v", err)
	}
	if act, err := s.ActiveStepIn(ctx, w.ID); err != nil || act.ID != again.ID {
		t.Fatalf("ActiveStepIn = %+v, %v", act, err)
	}
	failed, err := s.StepIn(ctx, first.ID)
	if err != nil || failed.State != StepInFailed || failed.Error == "" || failed.FinishedAt.IsZero() {
		t.Fatalf("failed step-in: %+v, %v", failed, err)
	}
	list, err := s.ListStepIns(ctx, w.ID)
	if err != nil || len(list) != 2 || list[0].ID != again.ID {
		t.Fatalf("ListStepIns = %+v, %v", list, err)
	}
}

func TestConcurrentStepInsOnlyOneWins(t *testing.T) {
	s, _ := openTest(t)
	ctx := context.Background()
	w := watch(t, s, "mason")
	const n = 6
	var wg sync.WaitGroup
	errs := make(chan error, n)
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			trigger := TriggerAuto
			if i%2 == 1 {
				trigger = TriggerManual
			}
			_, err := s.StartStepIn(ctx, NewStepIn{OldSpriteID: w.ID, NewName: "mason-understudy", Trigger: trigger})
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	won := 0
	for err := range errs {
		switch {
		case err == nil:
			won++
		case errors.Is(err, ErrStepInRunning):
		default:
			t.Errorf("unexpected: %v", err)
		}
	}
	if won != 1 {
		t.Fatalf("%d step-ins started, want 1", won)
	}
}

func TestStepInStepsPersistAndResume(t *testing.T) {
	s, c := openTest(t)
	ctx := context.Background()
	w := watch(t, s, "mason")
	decisionID, err := s.InsertDecision(ctx, Decision{SpriteID: w.ID, Method: decide.MethodRule, Outcome: decide.OutcomeFrozen, Action: decide.ActionStepIn})
	if err != nil {
		t.Fatal(err)
	}
	st, err := s.StartStepIn(ctx, NewStepIn{OldSpriteID: w.ID, NewName: "mason-understudy", DecisionID: decisionID, Trigger: TriggerAuto})
	if err != nil {
		t.Fatal(err)
	}
	crashAt := StepRestoreFiles
	for _, step := range StepOrder {
		c.advance(time.Second)
		if err := s.BeginStep(ctx, st.ID, step); err != nil {
			t.Fatalf("BeginStep %s: %v", step, err)
		}
		if step == crashAt {
			break
		}
		c.advance(time.Second)
		if err := s.EndStep(ctx, st.ID, step, StepOK, ""); err != nil {
			t.Fatalf("EndStep %s: %v", step, err)
		}
	}

	unfinished, err := s.UnfinishedStepIns(ctx)
	if err != nil || len(unfinished) != 1 || unfinished[0].State != crashAt || unfinished[0].DecisionID != decisionID {
		t.Fatalf("after crash: %+v, %v", unfinished, err)
	}
	steps := unfinished[0].Steps
	last := steps[len(steps)-1]
	if last.Name != crashAt || last.Status != StepRunning || !last.FinishedAt.IsZero() {
		t.Fatalf("crashed step record: %+v", last)
	}
	if steps[0].Status != StepOK || steps[0].FinishedAt.IsZero() {
		t.Fatalf("finished step record: %+v", steps[0])
	}

	c.advance(time.Minute)
	if err := s.BeginStep(ctx, st.ID, crashAt); err != nil {
		t.Fatal(err)
	}
	if err := s.EndStep(ctx, st.ID, crashAt, StepOK, "1,904 files"); err != nil {
		t.Fatal(err)
	}
	if err := s.SetStepInRestore(ctx, st.ID, 213, 1904, 2); err != nil {
		t.Fatal(err)
	}
	state, recs, err := s.StepInSteps(ctx, st.ID)
	if err != nil || state != crashAt {
		t.Fatalf("StepInSteps state %s, %v", state, err)
	}
	count := 0
	for _, r := range recs {
		if r.Name == crashAt {
			count++
			if r.Detail != "1,904 files" || r.Status != StepOK {
				t.Fatalf("resumed step: %+v", r)
			}
		}
	}
	if count != 1 {
		t.Fatalf("resumed step recorded %d times, want 1", count)
	}
	if err := s.EndStep(ctx, st.ID, StepNotify, StepOK, ""); !errors.Is(err, ErrStateConflict) {
		t.Fatalf("ending a step that never began: %v", err)
	}

	if err := s.FinishStepIn(ctx, st.ID, StepInDone, ""); err != nil {
		t.Fatal(err)
	}
	if err := s.WriteStepInSteps(ctx, st.ID, StepNotify, recs); !errors.Is(err, ErrStateConflict) {
		t.Fatalf("reopening a finished step-in: %v", err)
	}
	if err := s.BeginStep(ctx, st.ID, StepNotify); !errors.Is(err, ErrStateConflict) {
		t.Fatalf("BeginStep after done: %v", err)
	}
	if err := s.FinishStepIn(ctx, st.ID, StepNotify, ""); err == nil {
		t.Fatal("FinishStepIn with a non-final state accepted")
	}
	done, err := s.StepIn(ctx, st.ID)
	if err != nil || done.State != StepInDone || !done.HasRestoredSeq || done.RestoredSeq != 213 || done.FilesRestored != 1904 ||
		done.FilesPendingEstimate != 2 || done.FinishedAt.IsZero() {
		t.Fatalf("done step-in: %+v, %v", done, err)
	}
	if left, err := s.UnfinishedStepIns(ctx); err != nil || len(left) != 0 {
		t.Fatalf("unfinished after done: %+v, %v", left, err)
	}
	if err := s.WriteStepInSteps(ctx, 999, StepConfirm, nil); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing step-in: %v", err)
	}
}

func TestRehearsals(t *testing.T) {
	s, c := openTest(t)
	ctx := context.Background()
	w := watch(t, s, "mason")
	id, err := s.StartRehearsal(ctx, w.ID, proto.DrillPrefix+"mason-1")
	if err != nil {
		t.Fatal(err)
	}
	c.advance(41 * time.Second)
	if err := s.FinishRehearsal(ctx, id, RehearsalRunning, 0, nil); err == nil {
		t.Fatal("finish as running accepted")
	}
	diffs := []Difference{{Path: "app/a.go", Reason: "sha256 differs"}}
	if err := s.FinishRehearsal(ctx, id, RehearsalDifferences, 213, diffs); err != nil {
		t.Fatal(err)
	}
	if err := s.MarkDrillDeleted(ctx, id); err != nil {
		t.Fatal(err)
	}
	rh, err := s.Rehearsal(ctx, id)
	if err != nil || rh.Status != RehearsalDifferences || rh.Duration != 41*time.Second || rh.RestoredSeq != 213 ||
		!rh.DrillDeleted || len(rh.Differences) != 1 || rh.FinishedAt.IsZero() {
		t.Fatalf("rehearsal = %+v, %v", rh, err)
	}
	id2, err := s.StartRehearsal(ctx, w.ID, proto.DrillPrefix+"mason-2")
	if err != nil {
		t.Fatal(err)
	}
	recent, err := s.RecentRehearsals(ctx, w.ID, 10)
	if err != nil || len(recent) != 2 || recent[0].ID != id2 || recent[0].Status != RehearsalRunning || recent[0].HasRestoredSeq {
		t.Fatalf("recent = %+v, %v", recent, err)
	}
	if err := s.FinishRehearsal(ctx, 999, RehearsalPassed, 1, nil); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing rehearsal: %v", err)
	}
}

func TestReports(t *testing.T) {
	s, _ := openTest(t)
	ctx := context.Background()
	w := watch(t, s, "mason")
	st, err := s.StartStepIn(ctx, NewStepIn{OldSpriteID: w.ID, NewName: "mason-understudy", Trigger: TriggerAuto})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.ReportForStepIn(ctx, st.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("no report yet: %v", err)
	}
	if _, err := s.InsertReport(ctx, Report{StepInID: st.ID, Markdown: "# draft", DraftedBy: DraftedByTemplate}); err != nil {
		t.Fatal(err)
	}
	id, err := s.InsertReport(ctx, Report{StepInID: st.ID, Markdown: "# mason froze", DraftedBy: DraftedByOllama, Model: "gpt-oss:120b",
		InsertedFields: []string{"storage_driver"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.InsertReport(ctx, Report{StepInID: st.ID, Markdown: "x", DraftedBy: "me"}); err == nil {
		t.Fatal("drafted_by outside the CHECK accepted")
	}
	if err := s.MarkReportPosted(ctx, id, "https://community.fly.io/t/123"); err != nil {
		t.Fatal(err)
	}
	r, err := s.ReportForStepIn(ctx, st.ID)
	if err != nil || r.ID != id || r.Model != "gpt-oss:120b" || r.InsertedFields[0] != "storage_driver" || r.PostedURL == "" || r.PostedAt.IsZero() {
		t.Fatalf("report = %+v, %v", r, err)
	}
}

func TestNotifications(t *testing.T) {
	s, _ := openTest(t)
	ctx := context.Background()
	a, err := s.QueueNotification(ctx, Notification{Kind: "stepped_in", Priority: 1, Title: "mason froze", Message: "You're on mason-understudy", URL: "https://k/incident/1"})
	if err != nil {
		t.Fatal(err)
	}
	b, err := s.QueueNotification(ctx, Notification{Kind: "ask", Priority: 1, Title: "t", Message: "m"})
	if err != nil {
		t.Fatal(err)
	}
	c, err := s.QueueNotification(ctx, Notification{Kind: "box_down", Priority: 0, Title: "t", Message: "m"})
	if err != nil {
		t.Fatal(err)
	}
	q, err := s.QueuedNotifications(ctx)
	if err != nil || len(q) != 3 || q[0].ID != a {
		t.Fatalf("queued = %+v, %v", q, err)
	}
	if err := s.MarkNotificationSent(ctx, a, "req-1"); err != nil {
		t.Fatal(err)
	}
	if err := s.MarkNotificationFailed(ctx, b, "429 Too Many Requests"); err != nil {
		t.Fatal(err)
	}
	if err := s.MarkNotificationSuppressed(ctx, c, "monthly limit"); err != nil {
		t.Fatal(err)
	}
	if err := s.MarkNotificationSent(ctx, 999, ""); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing notification: %v", err)
	}
	if q, err := s.QueuedNotifications(ctx); err != nil || len(q) != 0 {
		t.Fatalf("queued after delivery = %+v, %v", q, err)
	}
	recent, err := s.RecentNotifications(ctx, 10)
	if err != nil || len(recent) != 3 {
		t.Fatalf("recent: %+v, %v", recent, err)
	}
	if recent[0].Status != NotificationSuppressed || recent[1].Error != "429 Too Many Requests" ||
		recent[2].ProviderRequestID != "req-1" || recent[2].SentAt.IsZero() || recent[2].URL == "" {
		t.Fatalf("recent = %+v", recent)
	}
}

func TestEvents(t *testing.T) {
	s, c := openTest(t)
	ctx := context.Background()
	w := watch(t, s, "mason")
	e1, err := s.AppendEvent(ctx, Event{SpriteID: w.ID, Kind: "late", Plain: "No word from mason for 28 s. Checking it now."})
	if err != nil {
		t.Fatal(err)
	}
	c.advance(time.Second)
	e2, err := s.AppendEvent(ctx, Event{Kind: "keeper_started", Plain: "Keeper started.", Data: []byte(`{"version":"1.0.0"}`)})
	if err != nil {
		t.Fatal(err)
	}
	c.advance(time.Second)
	e3, err := s.AppendEvent(ctx, Event{SpriteID: w.ID, Kind: "decision", Plain: "mason stopped answering."})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.AppendEvent(ctx, Event{Kind: "bad", Plain: "x", Data: []byte(`{`)}); err == nil {
		t.Fatal("invalid JSON data accepted")
	}
	if !(e1.ID < e2.ID && e2.ID < e3.ID) {
		t.Fatalf("ids not increasing: %d %d %d", e1.ID, e2.ID, e3.ID)
	}
	all, err := s.EventsSince(ctx, e1.ID, 10)
	if err != nil || len(all) != 2 || all[0].ID != e2.ID || string(all[0].Data) != `{"version":"1.0.0"}` || all[0].SpriteID != 0 {
		t.Fatalf("EventsSince = %+v, %v", all, err)
	}
	if lim, err := s.EventsSince(ctx, 0, 1); err != nil || len(lim) != 1 || lim[0].ID != e1.ID {
		t.Fatalf("limit: %+v, %v", lim, err)
	}
	mine, err := s.SpriteEventsSince(ctx, w.ID, 0, 10)
	if err != nil || len(mine) != 2 || mine[1].ID != e3.ID || string(mine[0].Data) != `{}` {
		t.Fatalf("SpriteEventsSince = %+v, %v", mine, err)
	}
	window, err := s.SpriteEventsBetween(ctx, w.ID, e1.At.Add(time.Millisecond), e3.At)
	if err != nil || len(window) != 1 || window[0].ID != e3.ID {
		t.Fatalf("SpriteEventsBetween = %+v, %v", window, err)
	}
}

func TestLoginTokens(t *testing.T) {
	s, c := openTest(t)
	ctx := context.Background()
	tok, err := s.IssueLoginToken(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(tok) != 43 {
		t.Fatalf("token %q is not 256 bits base64url", tok)
	}
	var stored int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM login_token WHERE hash = ?`, tok).Scan(&stored); err != nil || stored != 0 {
		t.Fatalf("plaintext token stored: %d, %v", stored, err)
	}
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM login_token WHERE hash = ?`, hashToken(tok)).Scan(&stored); err != nil || stored != 1 {
		t.Fatalf("hash not stored: %d, %v", stored, err)
	}
	if err := s.ConsumeLoginToken(ctx, "not-a-token"); !errors.Is(err, ErrTokenInvalid) {
		t.Fatalf("unknown: %v", err)
	}
	if err := s.ConsumeLoginToken(ctx, tok); err != nil {
		t.Fatalf("first use: %v", err)
	}
	if err := s.ConsumeLoginToken(ctx, tok); !errors.Is(err, ErrTokenUsed) {
		t.Fatalf("second use: %v", err)
	}

	old, err := s.IssueLoginToken(ctx)
	if err != nil {
		t.Fatal(err)
	}
	c.advance(LoginTokenTTL)
	if err := s.ConsumeLoginToken(ctx, old); !errors.Is(err, ErrTokenExpired) {
		t.Fatalf("expired at exactly the TTL: %v", err)
	}
	n, err := s.PruneLoginTokens(ctx)
	if err != nil || n != 2 {
		t.Fatalf("pruned %d, %v; want 2", n, err)
	}
}

func TestConcurrentLoginTokenUseOnce(t *testing.T) {
	s, _ := openTest(t)
	ctx := context.Background()
	tok, err := s.IssueLoginToken(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs <- s.ConsumeLoginToken(ctx, tok)
		}()
	}
	wg.Wait()
	close(errs)
	ok := 0
	for err := range errs {
		if err == nil {
			ok++
		} else if !errors.Is(err, ErrTokenUsed) {
			t.Errorf("unexpected: %v", err)
		}
	}
	if ok != 1 {
		t.Fatalf("token used %d times", ok)
	}
}

func TestWebSessions(t *testing.T) {
	s, c := openTest(t)
	ctx := context.Background()
	ws, err := s.CreateWebSession(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if ws.Token == ws.CSRF || len(ws.CSRF) != 43 {
		t.Fatalf("session tokens: %+v", ws)
	}
	var plain int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM web_session WHERE hash = ?`, ws.Token).Scan(&plain); err != nil || plain != 0 {
		t.Fatalf("plaintext session token stored: %d, %v", plain, err)
	}
	for range 3 {
		c.advance(SessionTTL - time.Minute)
		got, err := s.TouchWebSession(ctx, ws.Token)
		if err != nil {
			t.Fatalf("sliding expiry: %v", err)
		}
		if got.CSRF != ws.CSRF || !got.ExpiresAt.Equal(c.now().Add(SessionTTL)) {
			t.Fatalf("touched session: %+v", got)
		}
	}
	c.advance(SessionTTL)
	if _, err := s.TouchWebSession(ctx, ws.Token); !errors.Is(err, ErrSessionExpired) {
		t.Fatalf("idle 12 h: %v", err)
	}
	if _, err := s.TouchWebSession(ctx, "nope"); !errors.Is(err, ErrSessionInvalid) {
		t.Fatalf("unknown: %v", err)
	}
	live, err := s.CreateWebSession(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if n, err := s.PruneWebSessions(ctx); err != nil || n != 1 {
		t.Fatalf("pruned %d, %v; want 1", n, err)
	}
	if err := s.DeleteWebSession(ctx, live.Token); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteWebSession(ctx, live.Token); err != nil {
		t.Fatalf("second sign-out: %v", err)
	}
	if _, err := s.TouchWebSession(ctx, live.Token); !errors.Is(err, ErrSessionInvalid) {
		t.Fatalf("after sign-out: %v", err)
	}
}

func TestBackupIsAConsistentCopy(t *testing.T) {
	s, _ := openTest(t)
	ctx := context.Background()
	w := watch(t, s, "mason")
	if _, err := s.AcceptHeartbeat(ctx, w.ID, heartbeat("boot-a", 1)); err != nil {
		t.Fatal(err)
	}
	if err := s.SetSetting(ctx, "box_root", "Understudy"); err != nil {
		t.Fatal(err)
	}

	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for seq := int64(2); ; seq++ {
			select {
			case <-stop:
				return
			default:
			}
			if _, err := s.AcceptHeartbeat(ctx, w.ID, heartbeat("boot-a", seq)); err != nil {
				t.Errorf("heartbeat during backup: %v", err)
				return
			}
		}
	}()
	path := filepath.Join(t.TempDir(), "state-2026-11-28T14-00-00Z.sqlite")
	err := s.Backup(ctx, path)
	close(stop)
	wg.Wait()
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Backup(ctx, path); !errors.Is(err, ErrExists) {
		t.Fatalf("backup over an existing file: %v", err)
	}

	b, err := Open(ctx, path)
	if err != nil {
		t.Fatalf("open backup: %v", err)
	}
	defer b.Close()
	got, err := b.WatchedSpriteByName(ctx, "mason")
	if err != nil {
		t.Fatal(err)
	}
	if v, err := b.Setting(ctx, "box_root"); err != nil || v != "Understudy" {
		t.Fatalf("backup setting = %q, %v", v, err)
	}
	hbs, err := b.RecentHeartbeats(ctx, got.ID, 1_000_000)
	if err != nil || len(hbs) == 0 {
		t.Fatalf("backup heartbeats: %d, %v", len(hbs), err)
	}
	if int64(len(hbs)) != got.LastSeq {
		t.Fatalf("backup is torn: %d heartbeat rows but cache says seq %d", len(hbs), got.LastSeq)
	}
}

func TestMigrationTwoKeepsHeartbeatsFromSchemaOne(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "keeper.db")
	ms, err := loadMigrations()
	if err != nil {
		t.Fatal(err)
	}
	raw, err := sql.Open("sqlite", "file:"+path+"?_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`CREATE TABLE schema_version (version INTEGER PRIMARY KEY, name TEXT NOT NULL, applied_at TEXT NOT NULL)`,
		ms[0].sql,
		`INSERT INTO schema_version VALUES (1, '0001_schema.sql', '2026-11-28T13:00:00.000Z')`,
		`INSERT INTO watched_sprite (name, sprite_id, org, labels_json, hmac_key_enc, created_at)
			VALUES ('mason', 'sp-1', 'personal', '[]', x'01', '2026-11-28T13:00:00.000Z')`,
		`INSERT INTO heartbeat VALUES (1, 4182, '2026-11-28T14:01:59.120Z', '2026-11-28T14:01:59.300Z', '{"seq":4182,"boot_id":"5f0c"}')`,
	} {
		if _, err := raw.ExecContext(ctx, q); err != nil {
			t.Fatalf("seed schema 1: %v", err)
		}
	}
	raw.Close()

	s, err := Open(ctx, path)
	if err != nil {
		t.Fatalf("migrate: %v", err)
	}
	defer s.Close()
	hbs, err := s.RecentHeartbeats(ctx, 1, 10)
	if err != nil || len(hbs) != 1 || hbs[0].BootID != "5f0c" || hbs[0].Seq != 4182 {
		t.Fatalf("heartbeats after migration: %+v, %v", hbs, err)
	}
}

func TestArchiveNameFreesARetiredName(t *testing.T) {
	ctx := context.Background()
	s, _ := openTest(t)
	ws, err := s.Watch(ctx, NewWatchedSprite{Name: "mason", SpriteID: "sprite-1", Org: "o", HMACKeyEnc: []byte{1}, SaveIntervalS: 30, Rehearse: RehearseManual})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.ArchiveName(ctx, ws.ID); err == nil {
		t.Fatal("archived a Sprite that is still watched")
	}
	if err := s.Retire(ctx, ws.ID, 0); err != nil {
		t.Fatal(err)
	}
	if err := s.ArchiveName(ctx, ws.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Watch(ctx, NewWatchedSprite{Name: "mason", SpriteID: "sprite-2", Org: "o", HMACKeyEnc: []byte{1}, SaveIntervalS: 30, Rehearse: RehearseManual}); err != nil {
		t.Fatalf("re-watch: %v", err)
	}
	old, err := s.WatchedSprite(ctx, ws.ID)
	if err != nil || old.Name != fmt.Sprintf("mason~%d", ws.ID) {
		t.Fatalf("old row %+v %v", old, err)
	}
}
