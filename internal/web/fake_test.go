package web

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	copytext "github.com/winsznx/understudy/internal/copy"
	"github.com/winsznx/understudy/internal/view"
	webassets "github.com/winsznx/understudy/web"
)

// testNow is the fixed start of every test clock.
var testNow = time.Date(2026, 11, 28, 14, 2, 30, 0, time.UTC)

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *clock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

// fakeBackend serves fixed view values and records what was asked of it.
type fakeBackend struct {
	mu sync.Mutex

	board      view.Board
	boardErr   error
	boardBlock bool
	demo       view.Board
	details    map[string]view.Detail
	incidents  map[int64]view.Incident
	reports    map[int64]view.Report
	stepins    map[int64]view.StepIn
	rehearsals map[int64]view.Rehearsal
	setup      view.Setup
	setupErr   error
	settings   view.Settings
	org        []view.OrgSprite
	detailErr  error

	postURL string
	postErr error
	testErr error

	ownerUpdates chan view.Update
	demoUpdates  chan view.Update

	sweeps   atomic.Int32
	calls    []string
	watched  []view.WatchRequest
	updated  []view.SettingsUpdate
	stopped  []view.StopRequest
	stepInBy []string
	posted   []int64
}

func newFakeBackend() *fakeBackend {
	return &fakeBackend{
		details:      map[string]view.Detail{},
		incidents:    map[int64]view.Incident{},
		reports:      map[int64]view.Report{},
		stepins:      map[int64]view.StepIn{},
		rehearsals:   map[int64]view.Rehearsal{},
		setup:        allGoodSetup(),
		ownerUpdates: make(chan view.Update, 16),
		demoUpdates:  make(chan view.Update, 16),
	}
}

func (f *fakeBackend) record(call string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, call)
}

func (f *fakeBackend) Board(ctx context.Context) (view.Board, error) {
	if f.boardBlock {
		<-ctx.Done()
		return view.Board{}, ctx.Err()
	}
	return f.board, f.boardErr
}

func (f *fakeBackend) DemoBoard(context.Context) (view.Board, error) { return f.demo, nil }

func (f *fakeBackend) Detail(_ context.Context, name string) (view.Detail, error) {
	if f.detailErr != nil {
		return view.Detail{}, f.detailErr
	}
	d, ok := f.details[name]
	if !ok {
		return view.Detail{}, view.ErrNotFound
	}
	return d, nil
}

func (f *fakeBackend) Incident(_ context.Context, id int64) (view.Incident, error) {
	inc, ok := f.incidents[id]
	if !ok {
		return view.Incident{}, view.ErrNotFound
	}
	return inc, nil
}

func (f *fakeBackend) Report(_ context.Context, id int64) (view.Report, error) {
	r, ok := f.reports[id]
	if !ok {
		return view.Report{}, view.ErrNotFound
	}
	return r, nil
}

func (f *fakeBackend) StepInView(_ context.Context, id int64) (view.StepIn, error) {
	st, ok := f.stepins[id]
	if !ok {
		return view.StepIn{}, view.ErrNotFound
	}
	return st, nil
}

func (f *fakeBackend) Rehearsal(_ context.Context, id int64) (view.Rehearsal, error) {
	r, ok := f.rehearsals[id]
	if !ok {
		return view.Rehearsal{}, view.ErrNotFound
	}
	return r, nil
}

func (f *fakeBackend) Setup(_ context.Context, recheck bool) (view.Setup, error) {
	if recheck {
		f.record("setup-recheck")
	}
	return f.setup, f.setupErr
}

func (f *fakeBackend) Settings(context.Context) (view.Settings, error) { return f.settings, nil }

func (f *fakeBackend) UpdateSettings(_ context.Context, u view.SettingsUpdate) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.updated = append(f.updated, u)
	return nil
}

func (f *fakeBackend) OrgSprites(context.Context) ([]view.OrgSprite, error) { return f.org, nil }

func (f *fakeBackend) Watch(_ context.Context, req view.WatchRequest) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.watched = append(f.watched, req)
	return nil
}

func (f *fakeBackend) UpdateSprite(context.Context, string, view.SpriteSettings) error {
	f.record("update-sprite")
	return nil
}

func (f *fakeBackend) StopWatching(_ context.Context, _ string, req view.StopRequest) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stopped = append(f.stopped, req)
	return nil
}

func (f *fakeBackend) StepInNow(_ context.Context, name, confirm string) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stepInBy = append(f.stepInBy, name+"/"+confirm)
	return 42, nil
}

func (f *fakeBackend) KeepWaiting(context.Context, string) error {
	f.record("keep-waiting")
	return nil
}

func (f *fakeBackend) StartRehearsal(context.Context, string) (int64, error) { return 9, nil }

func (f *fakeBackend) TestNotification(context.Context) error { return f.testErr }

func (f *fakeBackend) PostReport(_ context.Context, id int64) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.posted = append(f.posted, id)
	return f.postURL, f.postErr
}

func (f *fakeBackend) Subscribe(_ context.Context, demo bool) <-chan view.Update {
	if demo {
		return f.demoUpdates
	}
	return f.ownerUpdates
}

func (f *fakeBackend) Sweep(context.Context) { f.sweeps.Add(1) }

// fakeAuth hands out one session per redeemed link.
type fakeAuth struct {
	mu       sync.Mutex
	links    map[string]string
	sessions map[string]string
	n        int
}

const (
	linkFresh   = "fresh"
	linkUsed    = "used"
	linkExpired = "expired"

	testSession = "session-token-abc"
	testCSRF    = "csrf-token-xyz"
)

func newFakeAuth() *fakeAuth {
	return &fakeAuth{
		links:    map[string]string{},
		sessions: map[string]string{testSession: testCSRF},
	}
}

func (a *fakeAuth) RedeemLogin(_ context.Context, token string) (string, string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	switch a.links[token] {
	case linkFresh:
		a.links[token] = linkUsed
		a.n++
		raw := "redeemed-session-" + string(rune('a'+a.n))
		a.sessions[raw] = "csrf-" + raw
		return raw, a.sessions[raw], nil
	case linkUsed:
		return "", "", view.ErrLinkUsed
	default:
		return "", "", view.ErrLinkExpired
	}
}

func (a *fakeAuth) Session(_ context.Context, raw string) (string, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	csrf, ok := a.sessions[raw]
	return csrf, ok
}

func (a *fakeAuth) Logout(_ context.Context, raw string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.sessions, raw)
	return nil
}

// fakeHelper knows one Sprite's key and records accepted bodies.
type fakeHelper struct {
	mu    sync.Mutex
	keys  map[string][]byte
	beats [][]byte
	saves [][]byte
	envs  [][]byte
}

func newFakeHelper() *fakeHelper {
	return &fakeHelper{keys: map[string][]byte{"mason": []byte("0123456789abcdef0123456789abcdef")}}
}

func (h *fakeHelper) HelperKey(_ context.Context, sprite string) ([]byte, bool) {
	k, ok := h.keys[sprite]
	return k, ok
}

func (h *fakeHelper) Heartbeat(_ context.Context, _ string, body []byte) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.beats = append(h.beats, body)
	return nil
}

func (h *fakeHelper) SaveRecorded(_ context.Context, _ string, body []byte) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.saves = append(h.saves, body)
	return nil
}

func (h *fakeHelper) EnvManifest(_ context.Context, _ string, body []byte) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.envs = append(h.envs, body)
	return nil
}

type harness struct {
	s       *server
	backend *fakeBackend
	auth    *fakeAuth
	helper  *fakeHelper
	clock   *clock
	logs    *syncBuffer
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.String()
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	h := &harness{
		backend: newFakeBackend(),
		auth:    newFakeAuth(),
		helper:  newFakeHelper(),
		clock:   &clock{t: testNow},
		logs:    &syncBuffer{},
	}
	s, err := newServer(Config{
		Backend:       h.backend,
		Helper:        h.helper,
		Auth:          h.auth,
		Templates:     webassets.Templates(),
		Static:        webassets.Static(),
		Version:       "1.2.3",
		Now:           h.clock.Now,
		Logger:        slog.New(slog.NewJSONHandler(h.logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
		SecureCookies: true,
	})
	if err != nil {
		t.Fatalf("newServer: %v", err)
	}
	h.s = s
	return h
}

type reqOpt func(*http.Request)

func withSession() reqOpt {
	return func(r *http.Request) {
		r.AddCookie(&http.Cookie{Name: "__Host-understudy", Value: testSession})
	}
}

func withCSRF(token string) reqOpt {
	return func(r *http.Request) { r.Header.Set("X-CSRF-Token", token) }
}

func withHeader(k, v string) reqOpt {
	return func(r *http.Request) { r.Header.Set(k, v) }
}

func owner() []reqOpt { return []reqOpt{withSession(), withCSRF(testCSRF)} }

func (h *harness) do(method, target string, body io.Reader, opts ...reqOpt) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, target, body)
	for _, o := range opts {
		o(r)
	}
	w := httptest.NewRecorder()
	h.s.ServeHTTP(w, r)
	return w
}

func (h *harness) get(target string, opts ...reqOpt) *httptest.ResponseRecorder {
	return h.do(http.MethodGet, target, nil, opts...)
}

func jsonBody(s string) io.Reader { return strings.NewReader(s) }

// makeCard builds a card the way the keeper does, from internal/copy.
func makeCard(name string, st view.CardState) view.Card {
	badge, tone := copytext.Badge(st)
	f := copytext.Facts{
		Sprite: name, Standby: name + "-understudy", Now: testNow,
		FilesDone: 312, FilesTotal: 1904, BytesDone: 41_000_000, BytesTotal: 260_000_000,
		PackagesDone: 23, PackagesTotal: 41,
		LastSaveAt: testNow.Add(-12 * time.Second), LastGoodSaveAt: testNow.Add(-20 * time.Minute),
		LateFor: 28 * time.Second, WriteLatency: 4 * time.Millisecond, CPUPct: 100, PFrozen: 0.71,
		FrozeAt: testNow.Add(-11 * time.Second), SaveLeadBefore: 8 * time.Second,
		Error: "503 Service Unavailable", Differences: 3,
	}
	c := view.Card{
		Name: name, State: st, Badge: badge, Tone: tone,
		Status:    copytext.Status(st, f),
		Attention: copytext.Attention(st),
		Footer: []string{
			copytext.RehearsalFooter(testNow, testNow.Add(-2*time.Hour), 41*time.Second, 0),
			copytext.SavesFooter(1, 212, 310_000_000),
		},
		Updated: testNow,
	}
	switch st {
	case view.StateAsking:
		c.CanStepIn, c.CanKeepWaiting = true, true
		c.Jev = copytext.JevLine(map[string]float64{"frozen": 0.71, "busy": 0.2, "asleep": 0.05, "platform_trouble": 0.04})
	case view.StateSteppedIn:
		c.IncidentID = 7
	}
	return c
}

func allGoodSetup() view.Setup {
	return view.Setup{
		AllGood: true,
		Rows: []view.ConnectorRow{
			{Role: roleSprites, Name: "Sprites API", UsedFor: "Reads and wakes your Sprites.", State: view.ConnOK},
			{Role: roleBox, Name: "Box", UsedFor: "Holds your saves.", State: view.ConnOK},
			{Role: rolePushover, Name: "Pushover", UsedFor: "Tells your phone.", State: view.ConnOK},
			{Role: roleDiscourse, Name: "Discourse", UsedFor: "Posts reports.", State: view.ConnOptionalOff, Optional: true},
		},
		CheckedAt: testNow,
	}
}

func runningStepIn() view.StepIn {
	sf := copytext.StepFacts{Sprite: "mason", Standby: "mason-understudy", ChecksFailed: 2, PFrozen: 0.93, SaveSeq: 213, SaveClock: "14:02:11", Files: 1904, ChecksumsOK: true}
	st := view.StepIn{ID: 42, Old: "mason", New: "mason-understudy"}
	for i, name := range copytext.StepOrder[:11] {
		step := view.Step{Name: name, Text: copytext.StepText(name, sf)}
		switch {
		case i < 3:
			step.Status, step.Duration = view.StepDone, time.Duration(i+1)*1300*time.Millisecond
		case i == 3:
			step.Status = view.StepDoing
		default:
			step.Status = view.StepWaiting
		}
		st.Steps = append(st.Steps, step)
	}
	return st
}

func doneStepIn() view.StepIn {
	st := runningStepIn()
	for i := range st.Steps {
		st.Steps[i].Status, st.Steps[i].Duration = view.StepDone, 2*time.Second
	}
	st.Done = true
	st.Message, st.Console, st.Resume = copytext.StepInSuccess("mason-understudy")
	return st
}

func failedStepIn() view.StepIn {
	st := runningStepIn()
	st.Steps[3].Status = view.StepFailed
	st.Steps[3].Detail = "Box returned 503 for save #212"
	st.Failed = true
	st.Message = copytext.StepInStopped(4, "mason-understudy", 211)
	return st
}
