// Package fixtures is a view.Backend that serves every screen state from
// canned values. `keeper --fixtures` uses it so the end-to-end suite can
// reach each state in PRD section 10 on demand, without freezing a Sprite.
package fixtures

import (
	"context"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/winsznx/understudy/internal/copy"
	"github.com/winsznx/understudy/internal/saveset"
	"github.com/winsznx/understudy/internal/view"
)

// LoginToken is the sign-in token fixtures mode accepts, any number of times.
const LoginToken = "e2e"

// Now is the fixed clock every fixture is drawn against.
var Now = time.Date(2026, 11, 28, 14, 2, 23, 0, time.UTC)

type sprite struct {
	card   view.Card
	facts  copy.Facts
	detail func() view.Detail
}

// Backend implements view.Backend, view.Helper and view.Auth.
type Backend struct {
	mu       sync.Mutex
	sprites  []sprite
	subs     []chan view.Update
	sessions map[string]string
}

// New returns a Backend holding one Sprite per board card state.
func New() *Backend {
	b := &Backend{sessions: map[string]string{}}
	base := copy.Facts{
		Now: Now, FilesDone: 312, FilesTotal: 1904, BytesDone: 41_000_000, BytesTotal: 260_000_000,
		PackagesDone: 23, PackagesTotal: 41, LastSaveAt: Now.Add(-12 * time.Second),
		LastGoodSaveAt: time.Date(2026, 11, 28, 13, 40, 2, 0, time.UTC), LateFor: 28 * time.Second,
		WriteLatency: 4 * time.Millisecond, CPUPct: 100, PFrozen: 0.71,
		FrozeAt: time.Date(2026, 11, 28, 14, 2, 19, 0, time.UTC), SaveLeadBefore: 8 * time.Second,
		Error: "503 Service Unavailable", Differences: 3,
	}
	add := func(name string, state view.CardState, mut func(*copy.Facts)) {
		f := base
		f.Sprite, f.Standby = name, name+"-understudy"
		if mut != nil {
			mut(&f)
		}
		badge, tone := copy.Badge(state)
		c := view.Card{
			Name: name, State: state, Badge: badge, Tone: tone, Status: copy.Status(state, f),
			Attention: copy.Attention(state), Updated: Now,
			Footer: []string{
				copy.RehearsalFooter(Now, Now.Add(-2*time.Hour), 41*time.Second, 0),
				copy.SavesFooter(1, 212, 310_000_000),
			},
		}
		switch state {
		case view.StateAsking:
			c.CanStepIn, c.CanKeepWaiting = true, true
			c.Jev = copy.JevLine(map[string]float64{"frozen": 0.71, "busy": 0.27, "asleep": 0.01, "platform_trouble": 0.01})
		case view.StateSteppedIn:
			c.IncidentID = 1
		case view.StateSteppingIn:
			c.Jev = copy.JevLine(map[string]float64{"frozen": 0.93, "busy": 0.06, "asleep": 0, "platform_trouble": 0.01})
		}
		b.sprites = append(b.sprites, sprite{card: c, facts: f})
	}
	add("mason", view.StateProtectedAwake, nil)
	add("atlas", view.StateProtectedAsleep, func(f *copy.Facts) { f.LastSaveAt = time.Date(2026, 11, 28, 14, 2, 11, 0, time.UTC) })
	add("mason", view.StateFirstSave, nil)
	add("birch", view.StateBuildingStandby, func(f *copy.Facts) { f.Standby = "mason-understudy" })
	add("cedar", view.StateLate, nil)
	add("delta", view.StateBusy, func(f *copy.Facts) { f.WriteLatency = 3100 * time.Millisecond })
	add("ember", view.StateAsking, nil)
	add("fable", view.StateSteppingIn, func(f *copy.Facts) { f.FilesDone = 1204 })
	add("garnet", view.StateSteppedIn, func(f *copy.Facts) { f.LastSaveAt = time.Date(2026, 11, 28, 14, 2, 11, 0, time.UTC) })
	add("harbor", view.StatePlatformTrouble, nil)
	add("iris", view.StateHelperStopped, nil)
	add("juniper", view.StateSaveFailing, nil)
	add("kestrel", view.StateStandbyMissing, nil)
	add("linden", view.StateRehearsalFailed, nil)
	add("understudy-demo-1", view.StateProtectedAwake, nil)
	b.sprites[len(b.sprites)-1].card.Demo = true
	add("secret-sprite", view.StateLate, nil)
	return b
}

type emptyKey struct{}

type brokenKey struct{}

// Middleware lets a request pick a variant: ?fixture=empty for the board
// with nothing watched (the hero), ?fixture=broken for a Setup screen with
// every connector problem at once.
func Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Query().Get("fixture") {
		case "empty":
			r = r.WithContext(context.WithValue(r.Context(), emptyKey{}, true))
		case "broken":
			r = r.WithContext(context.WithValue(r.Context(), brokenKey{}, true))
		}
		next.ServeHTTP(w, r)
	})
}

func (b *Backend) cards(ctx context.Context, demo bool) []view.Card {
	if empty, _ := ctx.Value(emptyKey{}).(bool); empty && !demo {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []view.Card
	seen := map[string]bool{}
	for _, s := range b.sprites {
		if demo != s.card.Demo {
			continue
		}
		key := s.card.Name + string(s.card.State)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, s.card)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Attention && !out[j].Attention })
	return out
}

func (b *Backend) Board(ctx context.Context) (view.Board, error) {
	return view.Board{Cards: b.cards(ctx, false)}, nil
}

func (b *Backend) DemoBoard(ctx context.Context) (view.Board, error) {
	return view.Board{Cards: b.cards(ctx, true)}, nil
}

func (b *Backend) Detail(ctx context.Context, name string) (view.Detail, error) {
	var card *view.Card
	for _, c := range b.cards(ctx, false) {
		if c.Name == name {
			c := c
			card = &c
			break
		}
	}
	if card == nil {
		return view.Detail{}, view.ErrNotFound
	}
	points := []float64{4, 5, 4, 6, 4, 9100, 4, 5, 4, 4, 3, 4}
	times := make([]time.Time, len(points))
	for i := range times {
		times[i] = Now.Add(time.Duration(i-len(points)) * 5 * time.Minute)
	}
	return view.Detail{
		Card: *card,
		Timeline: []view.TimelineEntry{
			{At: Now.Add(-12 * time.Second), Plain: "Saved 3 changed files (save #213).", Kind: "save"},
			{At: Now.Add(-2 * time.Hour), Plain: "Rehearsal passed: restored save #190 in 41 s, 0 differences.", Kind: "rehearsal"},
			{At: Now.Add(-26 * time.Hour), Plain: "Started watching mason.", Kind: "watch"},
		},
		Signals: []view.Signal{
			{Name: "Disk writes", Unit: "ms", Summary: "Disk writes: median 4 ms, worst 9.1 s at 13:58.", Points: points, Times: times},
			{Name: "Available memory", Unit: "MB", Summary: "Available memory: median 1,904 MB, lowest 212 MB at 13:58.", Points: []float64{1904, 1900, 1880, 1700, 900, 212, 1500, 1890, 1900, 1904, 1904, 1904}, Times: times},
			{Name: "Load", Unit: "", Summary: "Load: median 0.4, highest 7.9 at 13:58.", Points: []float64{0.4, 0.3, 0.5, 1.2, 4.0, 7.9, 2.1, 0.6, 0.4, 0.4, 0.3, 0.4}, Times: times},
			{Name: "Open files", Unit: "", Summary: "Open files: median 4,096, highest 4,410 at 13:58.", Points: []float64{4096, 4096, 4100, 4200, 4410, 4300, 4100, 4096, 4096, 4096, 4096, 4096}, Times: times},
		},
		Saves: []view.SaveRow{
			{Seq: 213, Kind: "delta", Files: 3, Bytes: 48_211, At: Now.Add(-12 * time.Second), Status: "complete", BoxLink: "https://app.box.com/folder/0"},
			{Seq: 212, Kind: "delta", Files: 1, Bytes: 2_310, At: Now.Add(-42 * time.Second), Status: "complete"},
			{Seq: 1, Kind: "base", Files: 1904, Bytes: 260_000_000, At: Now.Add(-26 * time.Hour), Status: "complete"},
		},
		Standby:    view.StandbyInfo{Name: name + "-understudy", State: "asleep", Packages: 41, LastRefreshed: Now.Add(-3 * time.Hour)},
		Rehearsals: []view.RehearsalRow{{ID: 1, At: Now.Add(-2 * time.Hour), Summary: "Restored in 41 s · 0 differences", Status: "passed"}, {ID: 2, At: Now.Add(-26 * time.Hour), Summary: "3 differences", Status: "differences"}},
		Skipped: []view.SkippedRow{
			{Path: "~/app/config/deploy.yml", Reason: "secret pattern: GitHub token"},
			{Path: "~/.ssh/", Reason: "never-copy list"},
			{Path: "~/app/.env", Reason: "never-copy list"},
		},
		Redacted: []view.SkippedRow{{Path: "~/.claude/projects/-home-sprite-app/0a1b2c.jsonl", Reason: "secret pattern: Anthropic key"}},
		Settings: view.SpriteSettings{SaveIntervalS: 30, AutoStepIn: true, Rehearse: "daily_if_used"},
	}, nil
}

var stepFacts = copy.StepFacts{
	Sprite: "mason", Standby: "mason-understudy", ChecksFailed: 2, PFrozen: 0.93, SaveSeq: 213, SaveClock: "14:02:11",
	Files: 1904, ChecksumsOK: true, PackagesAdded: 2, Services: []string{"web", "worker"}, Rebuilds: []string{"node_modules (npm ci)"},
}

func steps(failAt string) []view.Step {
	var out []view.Step
	status := view.StepDone
	for _, name := range copy.StepOrder {
		if name == copy.StepWatchNew {
			continue
		}
		s := view.Step{Name: name, Text: copy.StepText(name, stepFacts), Status: status, Duration: 3 * time.Second}
		if name == failAt {
			s.Status = view.StepFailed
			s.Detail = "Box returned 503 for save #212."
			status = view.StepWaiting
		} else if status == view.StepWaiting {
			s.Duration = 0
		}
		out = append(out, s)
	}
	return out
}

func (b *Backend) StepInView(ctx context.Context, id int64) (view.StepIn, error) {
	msg, console, resume := copy.StepInSuccess("mason-understudy")
	switch id {
	case 1:
		return view.StepIn{ID: 1, Old: "mason", New: "mason-understudy", Steps: steps(""), Done: true, Message: msg, Console: console, Resume: resume}, nil
	case 2:
		return view.StepIn{ID: 2, Old: "mason", New: "mason-understudy", Steps: steps(copy.StepRestoreFiles), Failed: true,
			Message: copy.StepInStopped(copy.StepNumber(copy.StepRestoreFiles), "mason-understudy", 211)}, nil
	}
	return view.StepIn{}, view.ErrNotFound
}

const reportMarkdown = "# Sprite mason stopped answering at 2026-11-28 14:02:19 UTC\n\n## What happened\n\n- 14:02:08 UTC: disk writes stopped completing.\n- 14:02:19 UTC: exec probe timed out.\n\n## What I checked\n\n- exec: `timed out after 20s`\n\n## Current state\n\nThe Sprite has been left untouched for inspection.\n"

func (b *Backend) Incident(ctx context.Context, id int64) (view.Incident, error) {
	if id != 1 && id != 2 {
		return view.Incident{}, view.ErrNotFound
	}
	si, _ := b.StepInView(ctx, id)
	note, cmd := copy.OldSpriteNote("mason")
	return view.Incident{
		ID: id, Old: "mason", New: "mason-understudy", FrozeAt: time.Date(2026, 11, 28, 14, 2, 19, 0, time.UTC),
		Summary: []string{
			"mason stopped answering at 14:02:19 UTC. Disk writes had been pending for 11 s.",
			"Understudy checked twice, Jev said frozen 93%, and it stepped in. The move took 48 s.",
		},
		CarriedOver:    []string{"1,904 files, from the save at 14:02:11", "2 packages", "2 services: web, worker", "Claude Code and Codex sessions"},
		NotCarriedOver: []string{"Running processes and memory (Sprite checkpoints don't carry these either)", "About 2 files changed after the last save", "node_modules, being rebuilt"},
		ReportID:       1, ReportMarkdown: reportMarkdown, DraftedBy: "ollama",
		ForumConnected: true, ForumUser: "mason-owner",
		OldSpriteNote: note, DestroyCommand: cmd, StepIn: si,
	}, nil
}

func (b *Backend) Rehearsal(ctx context.Context, id int64) (view.Rehearsal, error) {
	switch id {
	case 1:
		return view.Rehearsal{ID: 1, Sprite: "mason", Status: "passed",
			Summary: "Rehearsal for mason, 14:20: restored save #219 into understudy-drill-mason-202611281420 in 41 s. 1,904 files, 0 differences. 2 repos match their last commit and working tree. Drill Sprite deleted."}, nil
	case 2:
		return view.Rehearsal{ID: 2, Sprite: "mason", Status: "differences",
			Summary: "Rehearsal for mason, 12:00: restored save #190 into understudy-drill-mason-202611281200 in 44 s. 1,904 files, 3 differences.",
			Differences: []view.Difference{
				{Path: "~/app/src/main.rs", What: "SHA-256 differs"},
				{Path: "~/app/.git", What: "git status --porcelain differs"},
				{Path: "~/.claude/projects/-home-sprite-app", What: "missing"},
			},
			DeleteHint: "Delete understudy-drill-mason-202611281200 yourself: `sprite destroy -s understudy-drill-mason-202611281200`"}, nil
	}
	return view.Rehearsal{}, view.ErrNotFound
}

func (b *Backend) Setup(ctx context.Context, recheck bool) (view.Setup, error) {
	if broken, _ := ctx.Value(brokenKey{}).(bool); !broken {
		rows := []view.ConnectorRow{
			{Role: "sprites", Name: "Sprites API", UsedFor: "Watching your Sprites, building standbys and stepping in", State: view.ConnOK},
			{Role: "box", Name: "Box", UsedFor: "Saving your files", State: view.ConnOK},
			{Role: "typesafe", Name: "TypeSafe (Jev)", UsedFor: "Deciding frozen or busy", State: view.ConnOK},
			{Role: "ollama", Name: "Ollama Cloud", UsedFor: "Drafting the report for Fly support", State: view.ConnOK},
			{Role: "pushover", Name: "Pushover", UsedFor: "Telling you on your phone", State: view.ConnOK},
			{Role: "discourse", Name: "Discourse", UsedFor: "Posting the report to the Fly forum, only when you click", State: view.ConnOK, Optional: true},
		}
		return view.Setup{Rows: rows, AllGood: true, PushoverKeySet: true, CheckedAt: Now}, nil
	}
	return view.Setup{
		Rows: []view.ConnectorRow{
			{Role: "sprites", Name: "Sprites API", UsedFor: "Watching your Sprites, building standbys and stepping in", State: view.ConnOK},
			{Role: "box", Name: "Box", UsedFor: "Saving your files", State: view.ConnMissing, Message: "Box isn't connected. Understudy saves your files there.", SetupURL: "https://sprites.dev/connectors/new?provider=box"},
			{Role: "pushover", Name: "Pushover", UsedFor: "Telling you on your phone", State: view.ConnNotAllowed, Message: "Pushover is connected, but its access policy doesn't include this keeper. Add the label `understudy-keeper` to the policy."},
			{Role: "typesafe", Name: "TypeSafe (Jev)", UsedFor: "Deciding frozen or busy", State: view.ConnTestFailed, Message: "TypeSafe answered 401 Unauthorized. Check the API key in the connector."},
			{Role: "ollama", Name: "Ollama Cloud", UsedFor: "Drafting the report for Fly support", State: view.ConnOK},
			{Role: "discourse", Name: "Discourse", UsedFor: "Posting the report to the Fly forum, only when you click", State: view.ConnOptionalOff, Optional: true},
		},
		Usage:     "This month: $1.12 of $5.00 included usage.",
		CheckedAt: Now,
	}, nil
}

func (b *Backend) Settings(ctx context.Context) (view.Settings, error) {
	return view.Settings{
		PushoverKeyMasked: "u••••••••••••••••••••••••••••3k", QuietFrom: "23:00", QuietTo: "07:00",
		DefaultSaveInterval: 30, NeverCopyDefaults: saveset.NeverCopyDisplay(), BoxRoot: "Understudy",
		ReportModel: "gemma4:31b", LastKeeperBackup: "Keeper backups: last backed up to Box 14:00",
	}, nil
}

func (b *Backend) UpdateSettings(ctx context.Context, u view.SettingsUpdate) error { return nil }

func (b *Backend) OrgSprites(ctx context.Context) ([]view.OrgSprite, error) {
	return []view.OrgSprite{
		{Name: "mason", Status: "running", Labels: []string{"team:web"}, CreatedAt: Now.Add(-4 * 24 * time.Hour)},
		{Name: "scratch", Status: "cold", CreatedAt: Now.Add(-30 * time.Hour)},
	}, nil
}

func (b *Backend) Watch(ctx context.Context, req view.WatchRequest) error {
	if req.Name == "frozen" {
		return &view.UserError{Code: "frozen", Status: 409, Message: fmt.Sprintf("%s isn't answering, so Understudy can't install its helper. It can't protect a Sprite that's already frozen.", req.Name)}
	}
	return nil
}

func (b *Backend) UpdateSprite(ctx context.Context, name string, s view.SpriteSettings) error {
	return nil
}

func (b *Backend) StopWatching(ctx context.Context, name string, req view.StopRequest) error {
	if req.DeleteStandbyConfirm != "" && req.DeleteStandbyConfirm != name+"-understudy" {
		return &view.UserError{Code: "confirm_mismatch", Status: 400, Message: "Type the standby's name exactly to delete it."}
	}
	return nil
}

func (b *Backend) StepInNow(ctx context.Context, name, confirm string) (int64, error) {
	if confirm != name {
		return 0, &view.UserError{Code: "confirm_mismatch", Status: 400, Message: "Type the Sprite's name to confirm."}
	}
	return 1, nil
}

func (b *Backend) KeepWaiting(ctx context.Context, name string) error             { return nil }
func (b *Backend) StartRehearsal(ctx context.Context, name string) (int64, error) { return 1, nil }
func (b *Backend) TestNotification(ctx context.Context) error                     { return nil }
func (b *Backend) PostReport(ctx context.Context, id int64) (string, error) {
	return "https://community.fly.io/t/sprite-mason-stopped-answering/99999", nil
}

// Subscribe sends nothing until Publish is called.
func (b *Backend) Subscribe(ctx context.Context, demo bool) <-chan view.Update {
	ch := make(chan view.Update, 8)
	b.mu.Lock()
	b.subs = append(b.subs, ch)
	b.mu.Unlock()
	go func() {
		<-ctx.Done()
		b.mu.Lock()
		defer b.mu.Unlock()
		for i, s := range b.subs {
			if s == ch {
				b.subs = append(b.subs[:i], b.subs[i+1:]...)
				break
			}
		}
		close(ch)
	}()
	return ch
}

func (b *Backend) Sweep(ctx context.Context) {}

func (b *Backend) HelperKey(ctx context.Context, sprite string) ([]byte, bool) { return nil, false }
func (b *Backend) Heartbeat(ctx context.Context, sprite string, body []byte) error {
	return view.ErrNotFound
}
func (b *Backend) SaveRecorded(ctx context.Context, sprite string, body []byte) error {
	return view.ErrNotFound
}
func (b *Backend) EnvManifest(ctx context.Context, sprite string, body []byte) error {
	return view.ErrNotFound
}

// RedeemLogin accepts LoginToken repeatedly so tests can sign in at will.
func (b *Backend) RedeemLogin(ctx context.Context, token string) (string, string, error) {
	if token != LoginToken {
		return "", "", view.ErrLinkExpired
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	session := fmt.Sprintf("fixture-session-%d", len(b.sessions)+1)
	csrf := strings.Repeat("c", 32)
	b.sessions[session] = csrf
	return session, csrf, nil
}

func (b *Backend) Session(ctx context.Context, session string) (string, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	csrf, ok := b.sessions[session]
	return csrf, ok
}

func (b *Backend) Logout(ctx context.Context, session string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.sessions, session)
	return nil
}

func (b *Backend) Report(ctx context.Context, id int64) (view.Report, error) {
	if id != 1 {
		return view.Report{}, view.ErrNotFound
	}
	return view.Report{ID: 1, StepInID: 1, Markdown: reportMarkdown, DraftedBy: "ollama"}, nil
}
