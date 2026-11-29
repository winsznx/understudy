package beat

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"sync"
	"testing"
	"time"

	"github.com/winsznx/understudy/internal/probe"
	"github.com/winsznx/understudy/internal/proto"
)

var testKey = []byte("0123456789abcdef0123456789abcdef")

type keeper struct {
	t   *testing.T
	srv *httptest.Server

	mu     sync.Mutex
	status int
	paths  []string
	beats  []proto.Heartbeat
	bodies [][]byte
	got    chan proto.Heartbeat
}

func newKeeper(t *testing.T) *keeper {
	k := &keeper{t: t, status: http.StatusOK, got: make(chan proto.Heartbeat, 64)}
	k.srv = httptest.NewServer(http.HandlerFunc(k.serve))
	t.Cleanup(k.srv.Close)
	return k
}

func (k *keeper) serve(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		k.t.Errorf("read body: %v", err)
		return
	}
	if r.Method != http.MethodPost {
		k.t.Errorf("method %s", r.Method)
	}
	if ct := r.Header.Get("Content-Type"); ct != "application/json" {
		k.t.Errorf("Content-Type %q", ct)
	}
	if s := r.Header.Get(proto.HeaderSprite); s != "mason" {
		k.t.Errorf("%s = %q", proto.HeaderSprite, s)
	}
	if err := proto.Verify(testKey, body, r.Header.Get(proto.HeaderSignature), time.Now()); err != nil {
		k.t.Errorf("signature: %v", err)
	}

	k.mu.Lock()
	status := k.status
	k.paths = append(k.paths, r.URL.Path)
	k.bodies = append(k.bodies, body)
	k.mu.Unlock()

	if r.URL.Path == HeartbeatPath {
		var hb proto.Heartbeat
		if err := json.Unmarshal(body, &hb); err != nil {
			k.t.Errorf("heartbeat json: %v", err)
		}
		k.mu.Lock()
		k.beats = append(k.beats, hb)
		k.mu.Unlock()
		select {
		case k.got <- hb:
		default:
		}
	}
	w.WriteHeader(status)
}

func (k *keeper) setStatus(code int) {
	k.mu.Lock()
	k.status = code
	k.mu.Unlock()
}

func (k *keeper) heartbeats() []proto.Heartbeat {
	k.mu.Lock()
	defer k.mu.Unlock()
	return append([]proto.Heartbeat(nil), k.beats...)
}

type fakeClock struct {
	mu   sync.Mutex
	wall time.Time
	mono time.Duration
}

func newFakeClock() *fakeClock { return &fakeClock{wall: time.Unix(1_800_000_000, 0)} }

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.wall
}

func (c *fakeClock) Mono() time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.mono
}

func (c *fakeClock) advance(d time.Duration) {
	c.mu.Lock()
	c.wall = c.wall.Add(d)
	c.mono += d
	c.mu.Unlock()
}

// resume simulates a VM pause: wall time moves, monotonic time doesn't.
func (c *fakeClock) resume(d time.Duration) {
	c.mu.Lock()
	c.wall = c.wall.Add(d)
	c.mu.Unlock()
}

type fakeNotifier struct {
	mu  sync.Mutex
	got []Notification
}

func (n *fakeNotifier) Notify(_ context.Context, msg Notification) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.got = append(n.got, msg)
	return nil
}

func (n *fakeNotifier) count() int {
	n.mu.Lock()
	defer n.mu.Unlock()
	return len(n.got)
}

func snapshot(sessions int) Source {
	return SourceFunc(func() proto.Heartbeat {
		return proto.Heartbeat{
			UptimeS:        2710,
			MemAvailableKB: 204800,
			MemTotalKB:     8388608,
			Load1:          0.5,
			WriteProbe:     proto.WriteProbe{LastMs: 4},
			Sessions:       sessions,
			StorageDriver:  "sbd",
			// The loop owns these; a source that sets them is overridden.
			Seq:    999,
			Sprite: "wrong",
		}
	})
}

func newLoop(t *testing.T, k *keeper, cfg Config) (*Loop, *fakeClock) {
	t.Helper()
	clock := newFakeClock()
	cfg.Client = &Client{KeeperURL: k.srv.URL + "/", Sprite: "mason", Key: testKey}
	if cfg.Source == nil {
		cfg.Source = snapshot(1)
	}
	cfg.Helper = "1.0.0+test"
	cfg.Clock = clock
	l, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return l, clock
}

func alarmOf(hb proto.Heartbeat) proto.Alarm { return hb.AlarmValue() }

var uuidV4 = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

func TestHeartbeatsSignedAndSequenced(t *testing.T) {
	k := newKeeper(t)
	l, clock := newLoop(t, k, Config{})
	ctx := context.Background()

	for range 3 {
		l.tick(ctx)
		clock.advance(10 * time.Second)
	}

	beats := k.heartbeats()
	if len(beats) != 3 {
		t.Fatalf("%d heartbeats, want 3", len(beats))
	}
	for i, hb := range beats {
		if hb.Seq != int64(i+1) {
			t.Errorf("beat %d seq = %d", i, hb.Seq)
		}
		if hb.V != 1 || hb.Sprite != "mason" || hb.Helper != "1.0.0+test" || hb.StorageDriver != "sbd" {
			t.Errorf("beat %d fields: %+v", i, hb)
		}
		if hb.BootID != l.BootID() || !uuidV4.MatchString(hb.BootID) {
			t.Errorf("boot id %q", hb.BootID)
		}
		if hb.MemTotalKB != 8388608 || hb.WriteProbe.LastMs != 4 {
			t.Errorf("snapshot not carried: %+v", hb)
		}
	}
	if alarmOf(beats[0]) != proto.AlarmResumed {
		t.Errorf("first heartbeat alarm = %q, want resumed", alarmOf(beats[0]))
	}
	if beats[1].Alarm != nil || beats[2].Alarm != nil {
		t.Errorf("later heartbeats carry alarms: %v %v", beats[1].Alarm, beats[2].Alarm)
	}
	if !beats[1].SentAt.Equal(beats[0].SentAt.Add(10 * time.Second)) {
		t.Errorf("sent_at not from the injected clock: %v, %v", beats[0].SentAt, beats[1].SentAt)
	}
}

func TestNewBootIDsDiffer(t *testing.T) {
	a, err := NewBootID()
	if err != nil {
		t.Fatal(err)
	}
	b, err := NewBootID()
	if err != nil {
		t.Fatal(err)
	}
	if a == b || !uuidV4.MatchString(a) || !uuidV4.MatchString(b) {
		t.Fatalf("boot ids %q %q", a, b)
	}
}

func TestWarmResumeSendsAtOnce(t *testing.T) {
	k := newKeeper(t)
	l, clock := newLoop(t, k, Config{})
	ctx := context.Background()
	l.tick(ctx)

	clock.advance(time.Second)
	if l.checkResume() {
		t.Fatal("normal second flagged as resume")
	}
	clock.advance(time.Second)
	clock.resume(4 * time.Second)
	if l.checkResume() {
		t.Fatal("4 s drift flagged as resume")
	}

	clock.advance(time.Second)
	clock.resume(30 * time.Second)
	if !l.checkResume() {
		t.Fatal("30 s jump not detected")
	}
	if wait := l.flushAlarms(ctx); wait != 0 {
		t.Fatalf("flush wait = %v", wait)
	}
	beats := k.heartbeats()
	if len(beats) != 2 || alarmOf(beats[1]) != proto.AlarmResumed || beats[1].Seq != 2 {
		t.Fatalf("beats after resume: %+v", beats)
	}
}

func TestAlarmWaitsOutRateLimit(t *testing.T) {
	k := newKeeper(t)
	l, clock := newLoop(t, k, Config{})
	ctx := context.Background()
	l.tick(ctx)

	clock.advance(500 * time.Millisecond)
	l.queue(probe.Alarm{Kind: proto.AlarmWritesStalled, PendingMs: 10_200})
	if wait := l.flushAlarms(ctx); wait != 1500*time.Millisecond {
		t.Fatalf("wait = %v, want 1.5s", wait)
	}
	if n := len(k.heartbeats()); n != 1 {
		t.Fatalf("alarm sent inside the keeper's 2 s window (%d beats)", n)
	}
	clock.advance(1500 * time.Millisecond)
	if wait := l.flushAlarms(ctx); wait != 0 {
		t.Fatalf("wait = %v", wait)
	}
	beats := k.heartbeats()
	hb := beats[len(beats)-1]
	if alarmOf(hb) != proto.AlarmWritesStalled || hb.WriteProbe.PendingMs != 10_200 {
		t.Fatalf("alarm heartbeat = %+v", hb)
	}
}

func TestKeeperDownNotifiesOncePerHour(t *testing.T) {
	k := newKeeper(t)
	k.setStatus(http.StatusBadGateway)
	n := &fakeNotifier{}
	l, clock := newLoop(t, k, Config{Notifier: n})
	ctx := context.Background()

	for range 6 {
		l.tick(ctx)
		clock.advance(10 * time.Second)
	}
	l.notifying.Wait()
	if n.count() != 0 {
		t.Fatalf("notified before 60 s")
	}
	l.tick(ctx) // 60 s without an accepted heartbeat
	l.notifying.Wait()
	if n.count() != 1 {
		t.Fatalf("notifications at 60 s = %d, want 1", n.count())
	}
	if got := n.got[0]; got.Title != KeeperDownTitle || got.Message != KeeperDownMessage || got.Priority != 1 {
		t.Fatalf("notification = %+v", got)
	}

	for range 3 * 60 {
		clock.advance(10 * time.Second)
		l.tick(ctx)
	}
	l.notifying.Wait()
	if n.count() != 1 {
		t.Fatalf("notifications within the hour = %d, want 1", n.count())
	}
	for range 3 * 60 {
		clock.advance(10 * time.Second)
		l.tick(ctx)
	}
	l.notifying.Wait()
	if n.count() != 2 {
		t.Fatalf("notifications after an hour = %d, want 2", n.count())
	}

	// The keeper is back: the next heartbeats explain the gap.
	k.setStatus(http.StatusOK)
	clock.advance(10 * time.Second)
	l.tick(ctx)
	clock.advance(10 * time.Second)
	l.tick(ctx)
	beats := k.heartbeats()
	kinds := []proto.Alarm{alarmOf(beats[len(beats)-2]), alarmOf(beats[len(beats)-1])}
	if kinds[0] != proto.AlarmResumed || kinds[1] != proto.AlarmKeeperUnreachable {
		t.Fatalf("alarms after recovery = %v, want [resumed keeper_unreachable]", kinds)
	}
	for i := 1; i < len(beats); i++ {
		if beats[i].Seq <= beats[i-1].Seq {
			t.Fatalf("seq not increasing across failures: %d then %d", beats[i-1].Seq, beats[i].Seq)
		}
	}
}

func TestRateLimitIsNotKeeperDown(t *testing.T) {
	k := newKeeper(t)
	k.setStatus(http.StatusTooManyRequests)
	n := &fakeNotifier{}
	l, clock := newLoop(t, k, Config{Notifier: n})
	ctx := context.Background()

	l.tick(ctx)
	before := len(k.heartbeats())
	if wait := l.flushAlarms(ctx); wait != 0 || len(k.heartbeats()) != before {
		t.Fatalf("retried before the next tick (wait %v)", wait)
	}
	for range 12 {
		clock.advance(10 * time.Second)
		l.tick(ctx)
	}
	l.notifying.Wait()
	if n.count() != 0 {
		t.Fatalf("429s counted as keeper down")
	}

	k.setStatus(http.StatusOK)
	clock.advance(10 * time.Second)
	l.tick(ctx)
	beats := k.heartbeats()
	if alarmOf(beats[len(beats)-1]) != proto.AlarmResumed {
		t.Fatalf("resumed alarm lost to a 429")
	}
}

func TestOnlyWithSessions(t *testing.T) {
	k := newKeeper(t)
	otherExec := false
	l, clock := newLoop(t, k, Config{
		Source:           snapshot(0),
		OnlyWithSessions: true,
		OtherExecSession: func() bool { return otherExec },
	})
	ctx := context.Background()

	l.tick(ctx)
	if n := len(k.heartbeats()); n != 1 {
		t.Fatalf("the restart alarm must go out even when idle: %d beats", n)
	}
	clock.advance(10 * time.Second)
	l.tick(ctx)
	if n := len(k.heartbeats()); n != 1 {
		t.Fatalf("idle heartbeat sent: %d beats", n)
	}
	otherExec = true
	clock.advance(10 * time.Second)
	l.tick(ctx)
	if n := len(k.heartbeats()); n != 2 {
		t.Fatalf("exec session present but no heartbeat: %d beats", n)
	}
}

func TestRunSendsProbeAlarmsAsSoonAsAllowed(t *testing.T) {
	k := newKeeper(t)
	alarms := make(chan probe.Alarm, 1)
	l, err := New(Config{
		Client: &Client{KeeperURL: k.srv.URL, Sprite: "mason", Key: testKey},
		Source: snapshot(1),
		Alarms: alarms,
		Every:  time.Hour,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { l.Run(ctx); close(done) }()

	first := recv(t, k.got)
	if alarmOf(first) != proto.AlarmResumed {
		t.Fatalf("first alarm = %q", alarmOf(first))
	}
	sent := time.Now()
	alarms <- probe.Alarm{Kind: proto.AlarmMemoryPressure}
	hb := recv(t, k.got)
	if alarmOf(hb) != proto.AlarmMemoryPressure || hb.Seq != 2 {
		t.Fatalf("alarm heartbeat = %+v", hb)
	}
	// The hourly ticker can't have fired, so the alarm went out on its own,
	// held back only by the keeper's 2 s limit.
	if wait := time.Since(sent); wait > MinGap+time.Second {
		t.Fatalf("alarm took %v", wait)
	}
	cancel()
	<-done
}

func recv(t *testing.T, ch <-chan proto.Heartbeat) proto.Heartbeat {
	t.Helper()
	select {
	case hb := <-ch:
		return hb
	case <-time.After(5 * time.Second):
		t.Fatal("no heartbeat")
		return proto.Heartbeat{}
	}
}

func TestPostSaveAndEnv(t *testing.T) {
	k := newKeeper(t)
	c := &Client{KeeperURL: k.srv.URL, Sprite: "mason", Key: testKey}
	ctx := context.Background()

	if err := c.PostSave(ctx, proto.SaveRecord{Seq: 7, Kind: proto.SaveDelta}); err != nil {
		t.Fatal(err)
	}
	if err := c.PostEnv(ctx, proto.EnvManifest{Version: 3, Arch: "x86_64"}); err != nil {
		t.Fatal(err)
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	if len(k.paths) != 2 || k.paths[0] != SavesPath || k.paths[1] != EnvPath {
		t.Fatalf("paths = %v", k.paths)
	}
	var rec proto.SaveRecord
	if err := json.Unmarshal(k.bodies[0], &rec); err != nil || rec.Seq != 7 {
		t.Fatalf("save body %s: %v", k.bodies[0], err)
	}
}

func TestStatusErrors(t *testing.T) {
	k := newKeeper(t)
	c := &Client{KeeperURL: k.srv.URL, Sprite: "mason", Key: testKey}

	k.setStatus(http.StatusTooManyRequests)
	err := c.PostEnv(context.Background(), proto.EnvManifest{})
	if !errors.Is(err, ErrRateLimited) {
		t.Fatalf("429 = %v, want ErrRateLimited", err)
	}
	k.setStatus(http.StatusUnauthorized)
	err = c.PostEnv(context.Background(), proto.EnvManifest{})
	var se *StatusError
	if !errors.As(err, &se) || se.Code != 401 || errors.Is(err, ErrRateLimited) {
		t.Fatalf("401 = %v", err)
	}
}
