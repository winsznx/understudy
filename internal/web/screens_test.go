package web

import (
	"errors"
	"net/http"
	"regexp"
	"strings"
	"testing"
	"text/template"
	"time"

	copytext "github.com/winsznx/understudy/internal/copy"
	"github.com/winsznx/understudy/internal/view"
)

// esc is how html/template writes plain text into a page; unlike
// text/template it also escapes "+".
func esc(s string) string {
	return strings.ReplaceAll(template.HTMLEscapeString(s), "+", "&#43;")
}

var (
	styleAttr = regexp.MustCompile(`\sstyle=`)
	eventAttr = regexp.MustCompile(`\son[a-z]+=`)
	scriptTag = regexp.MustCompile(`<script[^>]*>`)
)

// checkPage asserts the CSP-relevant rules every page keeps: scripts only
// from files, no style attributes, no inline event handlers.
func checkPage(t *testing.T, name, body string) {
	t.Helper()
	for _, tag := range scriptTag.FindAllString(body, -1) {
		if !strings.Contains(tag, `src="/static/`) {
			t.Errorf("%s: inline script %s", name, tag)
		}
	}
	if styleAttr.MatchString(body) {
		t.Errorf("%s: style attribute", name)
	}
	if eventAttr.MatchString(body) {
		t.Errorf("%s: inline event handler", name)
	}
	if strings.Contains(body, "<style") {
		t.Errorf("%s: style element", name)
	}
}

type screenCase struct {
	name   string
	setup  func(h *harness)
	path   string
	opts   []reqOpt
	status int
	want   []string
	absent []string
}

func runScreens(t *testing.T, cases []screenCase) {
	t.Helper()
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h := newHarness(t)
			if c.setup != nil {
				c.setup(h)
			}
			opts := c.opts
			if opts == nil {
				opts = []reqOpt{withSession()}
			}
			w := h.get(c.path, opts...)
			want := c.status
			if want == 0 {
				want = http.StatusOK
			}
			body := w.Body.String()
			if w.Code != want {
				t.Fatalf("status %d, want %d: %s", w.Code, want, body)
			}
			if ct := w.Header().Get("Content-Type"); ct != "text/html; charset=utf-8" {
				t.Fatalf("content type %q", ct)
			}
			for _, s := range c.want {
				if !strings.Contains(body, s) {
					t.Errorf("missing %q", s)
				}
			}
			for _, s := range c.absent {
				if strings.Contains(body, s) {
					t.Errorf("unexpected %q", s)
				}
			}
			checkPage(t, c.name, body)
		})
	}
}

var allCardStates = []view.CardState{
	view.StateFirstSave, view.StateBuildingStandby, view.StateProtectedAwake, view.StateProtectedAsleep,
	view.StateLate, view.StateBusy, view.StateAsking, view.StateSteppingIn, view.StateSteppedIn,
	view.StatePlatformTrouble, view.StateHelperStopped, view.StateSaveFailing, view.StateStandbyMissing,
	view.StateRehearsalFailed, view.StateGone,
}

func TestBoardCardStates(t *testing.T) {
	var cases []screenCase
	for _, st := range allCardStates {
		c := makeCard("mason", st)
		want := []string{esc(c.Status), ">" + string(c.Badge) + "<", `data-state="` + string(st) + `"`, "tone-" + string(c.Tone), esc(c.Footer[0]), esc(c.Footer[1])}
		var absent []string
		switch st {
		case view.StateAsking:
			want = append(want, esc(c.Jev), "Step in now", "Keep waiting")
		case view.StateSteppedIn:
			want = append(want, `href="/incidents/7"`, "Open incident")
		case view.StatePlatformTrouble:
			want = append(want, `href="https://status.flyio.net/"`)
		}
		if st != view.StateAsking {
			absent = append(absent, `data-action="step-in-now" data-name="mason">`)
		}
		cases = append(cases, screenCase{
			name:   string(st),
			setup:  func(h *harness) { h.backend.board = view.Board{Cards: []view.Card{c}} },
			path:   "/",
			want:   append(want, "Your Sprites", `<meta name="csrf-token" content="csrf-token-xyz">`),
			absent: append(absent, `<section class="hero" data-field="hero" aria-labelledby="hero-title">`),
		})
	}
	runScreens(t, cases)
}

func TestBoardScreens(t *testing.T) {
	runScreens(t, []screenCase{
		{
			name: "hero when nothing is watched",
			path: "/",
			want: []string{
				"When your Sprite stops answering, your work moves to a standby.",
				esc("Understudy saves your Sprite's files to Box every 30 seconds and keeps a standby Sprite asleep."),
				"No Sprites watched yet. Pick a Sprite and Understudy will save its files and build a standby for it.",
				`data-action="watch-open"`,
				`<section class="hero" data-field="hero" aria-labelledby="hero-title">`,
			},
		},
		{
			name:  "loading skeleton",
			setup: func(h *harness) { h.backend.boardBlock = true; h.s.boardWait = 10 * time.Millisecond },
			path:  "/",
			want:  []string{"Loading your Sprites…", `class="cards is-skeleton"`, "data-loading", `<div class="loading" data-field="loading">`},
		},
		{
			name:  "error line",
			setup: func(h *harness) { h.backend.boardErr = errors.New("502 Bad Gateway") },
			path:  "/",
			want:  []string{esc(copytext.BoardError("502 Bad Gateway")), "data-retry"},
		},
		{
			name: "error from the keeper's board",
			setup: func(h *harness) {
				h.backend.board = view.Board{Cards: []view.Card{makeCard("mason", view.StateProtectedAwake)}, Error: copytext.BoardError("503 upstream down")}
			},
			path: "/",
			want: []string{esc(copytext.BoardError("503 upstream down"))},
		},
		{
			name: "banner and scan mode",
			setup: func(h *harness) {
				h.backend.board = view.Board{Cards: []view.Card{makeCard("mason", view.StateProtectedAwake)}, Banner: "Phone notifications paused until 1 Dec 00:00", ScanMode: true}
			},
			path: "/",
			want: []string{"Phone notifications paused until 1 Dec 00:00", copytext.ScanModeLine},
		},
		{
			name: "attention first",
			setup: func(h *harness) {
				h.backend.board = view.Board{Cards: []view.Card{
					makeCard("alpha", view.StateProtectedAwake),
					makeCard("bravo", view.StateAsking),
				}}
			},
			path: "/",
			want: []string{`data-card="bravo"`},
		},
		{
			name: "watch blocked by a connector",
			setup: func(h *harness) {
				h.backend.setup.Rows[1].State = view.ConnMissing
				h.backend.setup.Rows[1].Message = "Box isn't connected. Understudy saves your files there."
			},
			path: "/",
			want: []string{esc("Box isn't connected. Understudy saves your files there. Finish Setup first."), "disabled"},
		},
		{
			name: "watch picker copy",
			path: "/",
			want: []string{
				"Loading the Sprites in your org…",
				"No Sprites to watch. Create one with <code>sprite create</code>, then come back.",
				"Save every", "seconds",
				"When it stops answering:", "Step in on its own", "Ask me first",
				"Also skip these folders (one per line)",
				"Rehearse:", "daily, on days it was used", "weekly", "only when I ask",
				`data-watch-label="Watch %s"`,
			},
		},
	})

	h := newHarness(t)
	h.backend.board = view.Board{Cards: []view.Card{makeCard("alpha", view.StateProtectedAwake), makeCard("bravo", view.StateAsking)}}
	body := h.get("/", withSession()).Body.String()
	if a, b := strings.Index(body, `data-card="alpha"`), strings.Index(body, `data-card="bravo"`); b < 0 || a < b {
		t.Fatalf("attention card not first: alpha at %d, bravo at %d", a, b)
	}
	if h.backend.sweeps.Load() == 0 {
		time.Sleep(50 * time.Millisecond)
	}
	if h.backend.sweeps.Load() != 1 {
		t.Fatalf("board open swept %d times, want 1", h.backend.sweeps.Load())
	}
}

func detailFixture() view.Detail {
	c := makeCard("mason", view.StateProtectedAwake)
	return view.Detail{
		Card: c,
		Timeline: []view.TimelineEntry{
			{At: testNow.Add(-time.Minute), Plain: "Saved 3 changed files (delta #213).", Kind: "save"},
			{At: testNow.Add(-time.Hour), Plain: "Rehearsal passed: 0 differences.", Kind: "rehearsal"},
		},
		Signals: []view.Signal{
			{Name: "Disk writes", Unit: "ms", Summary: "Disk writes: median 4 ms, worst 9.1 s at 13:58.", Points: []float64{4, 5, 4, 9100, 4, 3}},
			{Name: "Available memory", Unit: "MB", Summary: "Available memory: 1.2 GB now, lowest 310 MB at 13:40.", Points: []float64{1200, 900, 310, 1200}},
			{Name: "Open files", Unit: "", Summary: "Open files: 1,204 now.", Points: []float64{1204}},
		},
		Saves: []view.SaveRow{
			{Seq: 213, Kind: "delta", Files: 3, Bytes: 41_000, At: testNow.Add(-12 * time.Second), BoxLink: "https://app.box.com/file/1", Status: "uploaded"},
			{Seq: 1, Kind: "base", Files: 1904, Bytes: 260_000_000, At: testNow.Add(-48 * time.Hour), Status: "uploaded"},
		},
		Standby:    view.StandbyInfo{Name: "mason-understudy", State: "asleep", Packages: 41, LastRefreshed: testNow.Add(-3 * time.Hour)},
		Rehearsals: []view.RehearsalRow{{ID: 9, At: testNow.Add(-2 * time.Hour), Summary: "restored in 41 s, 0 differences", Status: "passed"}},
		Skipped:    []view.SkippedRow{{Path: ".env", Reason: "never-copy list"}, {Path: "notes/token.txt", Reason: "secret pattern: GitHub token"}},
		Redacted:   []view.SkippedRow{{Path: "~/.claude/projects/app/1.jsonl", Reason: "secret pattern: AWS key"}},
		Settings:   view.SpriteSettings{SaveIntervalS: 30, AutoStepIn: true, SkipPaths: []string{"tmp", "dist"}, AllowPaths: []string{"fixtures/fake.pem"}, Rehearse: "weekly"},
	}
}

func TestDetailScreens(t *testing.T) {
	withDetail := func(mod func(*view.Detail)) func(*harness) {
		return func(h *harness) {
			d := detailFixture()
			if mod != nil {
				mod(&d)
			}
			h.backend.details["mason"] = d
		}
	}
	runScreens(t, []screenCase{
		{
			name:  "detail",
			setup: withDetail(nil),
			path:  "/sprites/mason",
			want: []string{
				"<h1 class=\"card-name\" data-field=\"name\">mason</h1>",
				esc(makeCard("mason", view.StateProtectedAwake).Status),
				"Step in now", "Run a rehearsal", "Stop watching",
				esc("Move to mason-understudy now? mason will be left as it is."),
				"Saved 3 changed files (delta #213).",
				`<time datetime="2026-11-28T14:01:30Z" title="2026-11-28 14:01:30 UTC" data-local="time">14:01:30 UTC</time>`,
				`role="img" aria-labelledby="signal-0"`, `id="signal-0">Disk writes: median 4 ms, worst 9.1 s at 13:58.</p>`,
				"Open files: 1,204 now.",
				"#213", "1,904", "260 MB", `href="https://app.box.com/file/1"`,
				"mason-understudy", "asleep",
				`href="/rehearsals/9"`, "restored in 41 s, 0 differences",
				"<code>.env</code>", "never-copy list", "secret pattern: GitHub token", "secret pattern: AWS key",
				"Settings for this Sprite", `value="30"`, "tmp\ndist", "fixtures/fake.pem",
				`value="weekly" checked`,
				`To also delete the standby, type its name: mason-understudy`,
				esc("To also delete the saves in Box, type the Sprite's name: mason"),
			},
			absent: []string{`aria-labelledby="signal-2"`, `data-stepin=`},
		},
		{
			name: "empty detail",
			setup: withDetail(func(d *view.Detail) {
				d.Timeline, d.Signals, d.Saves, d.Rehearsals, d.Skipped, d.Redacted = nil, nil, nil, nil, nil, nil
			}),
			path: "/sprites/mason",
			want: []string{"Nothing has happened yet.", "No heartbeats in the last hour.", "No saves yet.", "No rehearsals yet.", "Nothing skipped."},
		},
		{
			name: "stepping in, running",
			setup: withDetail(func(d *view.Detail) {
				d.Card = makeCard("mason", view.StateSteppingIn)
				st := runningStepIn()
				d.StepIn = &st
			}),
			path: "/sprites/mason",
			want: []string{
				`data-stepin="42"`, `data-outcome="running"`, "Moving mason to mason-understudy", "Step 4 of 11",
				"Confirmed mason is frozen (2 checks failed, Jev: frozen 93%)",
				esc("Tried a last checkpoint of mason: it didn't answer (expected)"),
				"Woke mason-understudy",
				"Restored files: save #213 (14:02:11), 1,904 files, all checksums match",
				`<li class="step" data-status="done">`, `<li class="step" data-status="doing">`, `<li class="step" data-status="waiting">`,
				"1.3 s", "3.9 s",
				"Drafted the report for Fly support",
			},
		},
		{
			name: "stepping in, success",
			setup: withDetail(func(d *view.Detail) {
				d.Card = makeCard("mason", view.StateSteppedIn)
				st := doneStepIn()
				st.NewURL = "https://mason-understudy-abcd.sprites.app"
				d.StepIn = &st
			}),
			path: "/sprites/mason",
			want: []string{
				`data-outcome="done"`, esc("You're on mason-understudy."),
				"<code data-field=\"console\">sprite console -s mason-understudy</code>",
				"Your Claude conversation: <code>cd ~/app &amp;&amp; claude --resume</code>. Understudy never copies login keys, so sign in to Claude once on this Sprite when it asks.",
				`href="https://mason-understudy-abcd.sprites.app"`, "2.0 s",
			},
		},
		{
			name: "stepping in, failed",
			setup: withDetail(func(d *view.Detail) {
				st := failedStepIn()
				d.StepIn = &st
			}),
			path: "/sprites/mason",
			want: []string{
				`data-outcome="failed"`, `<li class="step" data-status="failed">`, "Box returned 503 for save #212",
				"Step-in stopped at step 4. Your saves are safe in Box. mason-understudy has files up to save #211. Run a rehearsal or try <strong>Step in now</strong> again.",
			},
		},
		{
			name: "stepping in, retrying",
			setup: withDetail(func(d *view.Detail) {
				st := runningStepIn()
				st.Message = copytext.StepInRetrying(4, "Box returned 503 for save #212", 2, 5)
				d.StepIn = &st
			}),
			path: "/sprites/mason",
			want: []string{"Stopped at step 4: Box returned 503 for save #212. Retrying (attempt 2 of 5)."},
		},
		{
			name: "asking on detail",
			setup: withDetail(func(d *view.Detail) {
				d.Card = makeCard("mason", view.StateAsking)
			}),
			path: "/sprites/mason",
			want: []string{"Jev: frozen 71%", `data-action="keep-waiting" data-name="mason">`},
		},
		{
			name:   "unknown Sprite",
			path:   "/sprites/nobody",
			status: http.StatusNotFound,
			want:   []string{"Nothing here. Go to your Sprites."},
		},
		{
			name: "keeper starting",
			setup: func(h *harness) {
				h.backend.detailErr = view.ErrStarting
			},
			path:   "/sprites/mason",
			status: http.StatusServiceUnavailable,
			want:   []string{"Understudy is waking up (about 2 seconds).", `data-reload-ms="2000"`},
		},
		{
			name:   "keeper error",
			setup:  func(h *harness) { h.backend.detailErr = errors.New("database is locked") },
			path:   "/sprites/mason",
			status: http.StatusInternalServerError,
			want:   []string{"Understudy couldn&#39;t load this page"},
			absent: []string{"database is locked"},
		},
	})
}

func incidentFixture() view.Incident {
	note, cmd := copytext.OldSpriteNote("mason")
	return view.Incident{
		ID: 7, Old: "mason", New: "mason-understudy", FrozeAt: testNow.Add(-10 * time.Minute),
		Summary:        []string{"Disk writes stalled for 11 s, then two checks failed.", "Understudy moved you to mason-understudy in 1 min 4 s."},
		CarriedOver:    []string{"1,904 files, last saved 14:02:11", "2 packages", "2 services: web, worker", "Claude Code and Codex sessions"},
		NotCarriedOver: []string{"Running processes and memory (Sprite checkpoints don't carry these either)", "About 3 files changed after the last save", "node_modules (rebuilding with `npm ci`)"},
		ReportID:       5,
		ReportMarkdown: "# mason froze\n\n- Sprite: `mason`\n- Storage driver: sbd\n\n<script>alert(1)</script>\n\n[click](javascript:alert(1))\n",
		DraftedBy:      "ollama",
		ForumConnected: true,
		ForumUser:      "winsznx",
		OldSpriteNote:  note,
		DestroyCommand: cmd,
		StepIn:         doneStepIn(),
	}
}

func TestIncidentScreens(t *testing.T) {
	withIncident := func(mod func(*view.Incident)) func(*harness) {
		return func(h *harness) {
			inc := incidentFixture()
			if mod != nil {
				mod(&inc)
			}
			h.backend.incidents[7] = inc
		}
	}
	runScreens(t, []screenCase{
		{
			name:  "incident with the forum connected",
			setup: withIncident(nil),
			path:  "/incidents/7",
			want: []string{
				"mason froze", "Disk writes stalled for 11 s, then two checks failed.",
				"Carried over", "1,904 files, last saved 14:02:11", "Not carried over",
				esc("Running processes and memory (Sprite checkpoints don't carry these either)"),
				"node_modules (rebuilding with <code>npm ci</code>)",
				"Report draft", "Drafted by Ollama Cloud.",
				"<h1>mason froze</h1>", "<code>mason</code>",
				"Copy report", "Post to the Fly forum…", "Download INCIDENT.md",
				"Post this to community.fly.io in Questions / Help as winsznx?",
				`data-action="post-open" data-report="5"`,
				"mason is left as it was, so Fly support can look at it. When you&#39;re done, delete it yourself:",
				"<code>sprite destroy -s mason</code>",
				`data-stepin="42"`,
			},
			absent: []string{"<script>alert", `href="javascript:`},
		},
		{
			name: "incident without the forum, template report",
			setup: withIncident(func(i *view.Incident) {
				i.ForumConnected, i.DraftedBy = false, "template"
			}),
			path:   "/incidents/7",
			want:   []string{esc("Drafted from a template, because Ollama Cloud didn't answer."), `href="https://community.fly.io/c/questions-and-help/11"`, "Copy report"},
			absent: []string{"Post to the Fly forum…", `id="post-dialog"`},
		},
		{
			name:   "incident already posted",
			setup:  withIncident(func(i *view.Incident) { i.PostedURL = "https://community.fly.io/t/mason-froze/31337" }),
			path:   "/incidents/7",
			want:   []string{"Posted:", `href="https://community.fly.io/t/mason-froze/31337"`},
			absent: []string{"Post to the Fly forum…"},
		},
		{
			name:   "unknown incident",
			path:   "/incidents/99",
			status: http.StatusNotFound,
			want:   []string{"Nothing here. Go to your Sprites."},
		},
		{
			name:   "bad incident id",
			path:   "/incidents/abc",
			status: http.StatusNotFound,
		},
	})

	h := newHarness(t)
	h.backend.reports[5] = view.Report{ID: 5, StepInID: 42, Markdown: "# mason froze", DraftedBy: "ollama"}
	w := h.get("/api/v1/reports/5", withSession())
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"stepin_id":42`) || !strings.Contains(w.Body.String(), `"markdown":"# mason froze"`) {
		t.Fatalf("report: %d %s", w.Code, w.Body)
	}
	if w := h.get("/api/v1/reports/6", withSession()); w.Code != http.StatusNotFound {
		t.Fatalf("unknown report: %d", w.Code)
	}
}

func TestRehearsalScreens(t *testing.T) {
	const passed = "Rehearsal for mason, 14:20: restored save #219 into understudy-drill-mason-202611281420 in 41 s. 1,904 files, 0 differences. 2 repos match their last commit and working tree. Drill Sprite deleted."
	runScreens(t, []screenCase{
		{
			name: "passed",
			setup: func(h *harness) {
				h.backend.rehearsals[9] = view.Rehearsal{ID: 9, Sprite: "mason", Summary: passed, Status: "passed"}
			},
			path:   "/rehearsals/9",
			want:   []string{"Rehearsal for mason", passed, `data-status="passed"`, `href="/sprites/mason"`},
			absent: []string{"data-refresh-ms", "What differs"},
		},
		{
			name: "differences",
			setup: func(h *harness) {
				h.backend.rehearsals[9] = view.Rehearsal{ID: 9, Sprite: "mason", Summary: "Rehearsal for mason, 14:20: 3 differences.", Status: "differences",
					Differences: []view.Difference{{Path: "src/app.go", What: "SHA-256 differs"}, {Path: "repo app", What: "git status differs"}}}
			},
			path: "/rehearsals/9",
			want: []string{"Differences", "Path", "What differs", "<code>src/app.go</code>", "SHA-256 differs"},
		},
		{
			name: "running",
			setup: func(h *harness) {
				h.backend.rehearsals[9] = view.Rehearsal{ID: 9, Sprite: "mason", Summary: "Restoring save #219 into understudy-drill-mason-202611281420.", Status: "running"}
			},
			path: "/rehearsals/9",
			want: []string{`data-refresh-ms="5000"`},
		},
		{
			name: "drill not deleted",
			setup: func(h *harness) {
				h.backend.rehearsals[9] = view.Rehearsal{ID: 9, Sprite: "mason", Summary: passed, Status: "failed",
					DeleteHint: "Delete understudy-drill-mason-202611281420 yourself: `sprite destroy -s understudy-drill-mason-202611281420`"}
			},
			path: "/rehearsals/9",
			want: []string{"Delete understudy-drill-mason-202611281420 yourself: <code>sprite destroy -s understudy-drill-mason-202611281420</code>"},
		},
	})
}

func TestSetupScreens(t *testing.T) {
	rows := []view.ConnectorRow{
		{Role: roleSprites, Name: "Sprites API", UsedFor: "Reads and wakes your Sprites.", State: view.ConnOK},
		{Role: roleBox, Name: "Box", UsedFor: "Holds your saves.", State: view.ConnMissing, Message: "Box isn't connected. Understudy saves your files there.", SetupURL: "https://fly.io/dashboard/personal/connectors/new?provider=box"},
		{Role: "ollama", Name: "Ollama Cloud", UsedFor: "Drafts reports.", State: view.ConnNotAllowed, Message: "Ollama Cloud is connected, but its access policy doesn't include this keeper. Add the label `understudy-keeper` to the policy.", SetupURL: "https://fly.io/dashboard/personal/connectors/ollama"},
		{Role: "typesafe", Name: "TypeSafe", UsedFor: "Decides frozen or busy.", State: view.ConnTestFailed, Message: "TypeSafe answered 401 Unauthorized. Check the API key in the connector.", SetupURL: "https://fly.io/dashboard/personal/connectors/typesafe"},
		{Role: rolePushover, Name: "Pushover", UsedFor: "Tells your phone.", State: view.ConnOK},
		{Role: roleDiscourse, Name: "Discourse", UsedFor: "Posts reports.", State: view.ConnOptionalOff, Optional: true, SetupURL: "https://fly.io/dashboard/personal/connectors/new?provider=discourse"},
	}
	runScreens(t, []screenCase{
		{
			name: "every row state",
			setup: func(h *harness) {
				h.backend.setup = view.Setup{Rows: rows, PushoverKeySet: true, Usage: "3 of 10 Sprites in use.", UsageWarning: "A standby would bring you to the Free plan limit.", CheckedAt: testNow}
			},
			path: "/setup",
			want: []string{
				"Checking your connectors…",
				"✓</span> connected and allowed", "✗</span> not set up",
				esc("set up but this Sprite isn't allowed"),
				"test call failed", "optional, not set up",
				esc("Box isn't connected. Understudy saves your files there."),
				"Set up Box", `href="https://fly.io/dashboard/personal/connectors/new?provider=box"`,
				"Add the label <code>understudy-keeper</code> to the policy.", "Fix Ollama Cloud",
				"TypeSafe answered 401 Unauthorized. Check the API key in the connector.", "Fix TypeSafe",
				"Set up Discourse",
				"Your Pushover user key (from pushover.net, not the app token)", "Send test notification",
				`data-ok="Sent. Check your phone."`, "Check connectors again", `href="/setup?recheck=1"`,
				"3 of 10 Sprites in use.", "A standby would bring you to the Free plan limit.",
				"A key is saved.",
			},
			absent: []string{"Everything Understudy needs is connected."},
		},
		{
			name: "all good",
			path: "/setup",
			want: []string{"Everything Understudy needs is connected.", "Go to your Sprites"},
		},
		{
			name: "pushover missing blocks the test",
			setup: func(h *harness) {
				h.backend.setup.Rows[2].State = view.ConnMissing
				h.backend.setup.Rows[2].Message = "Pushover isn't connected. Understudy tells your phone through it."
				h.backend.setup.AllGood = false
			},
			path: "/setup",
			want: []string{esc("Pushover isn't connected. Understudy tells your phone through it. Finish Setup first."), `aria-describedby="test-blocked"`},
		},
		{
			name: "checklist error",
			setup: func(h *harness) {
				h.backend.setupErr = &view.UserError{Code: "gateway", Message: "Understudy can't reach the Sprites API: 502 Bad Gateway."}
			},
			path: "/setup",
			want: []string{esc("Understudy can't reach the Sprites API: 502 Bad Gateway.")},
		},
	})

	h := newHarness(t)
	h.get("/setup?recheck=1", withSession())
	if len(h.backend.calls) != 1 || h.backend.calls[0] != "setup-recheck" {
		t.Fatalf("recheck didn't reach the keeper: %v", h.backend.calls)
	}
}

func TestSettingsScreen(t *testing.T) {
	runScreens(t, []screenCase{
		{
			name: "settings",
			setup: func(h *harness) {
				h.backend.settings = view.Settings{
					PushoverKeyMasked: "u•••••••••••••••••••••••••QwE", QuietFrom: "22:00", QuietTo: "07:00",
					DefaultSaveInterval: 30, NeverCopyDefaults: []string{".env", "*.pem", "~/.ssh/**"}, NeverCopyExtra: []string{"secrets/"},
					BoxRoot: "Understudy", ReportModel: "gpt-oss:120b", LastKeeperBackup: "14:00",
				}
			},
			path: "/settings",
			want: []string{
				"Current key: u•••••••••••••••••••••••••QwE", "Quiet hours (no non-urgent notifications)",
				`value="22:00"`, `value="07:00"`, `value="30"`,
				"<code>*.pem</code>", "secrets/", `value="Understudy"`, "gpt-oss:120b",
				"Keeper backups: last backed up to Box 14:00", "Save settings",
			},
		},
		{
			name: "settings before anything is set",
			path: "/settings",
			want: []string{"Not set", "Keeper backups: not backed up to Box yet"},
		},
	})
}

func TestErrorAndSignInScreens(t *testing.T) {
	runScreens(t, []screenCase{
		{name: "404", path: "/nothing/here", opts: []reqOpt{}, status: http.StatusNotFound, want: []string{"Nothing here. Go to your Sprites.", `href="/"`}, absent: []string{"csrf-token"}},
		{name: "session expired", path: "/settings", opts: []reqOpt{}, status: http.StatusUnauthorized, want: []string{esc("You've been signed out. Run ") + "<code>understudy login</code> on the keeper to get a new link."}},
		{name: "sign in", path: "/auth/login", opts: []reqOpt{}, want: []string{"Open the sign-in link that <code>understudy login</code> printed. Links work once and expire after 10 minutes."}},
	})
}

func TestDemoBoardLeaksNothing(t *testing.T) {
	h := newHarness(t)
	demo := makeCard("understudy-demo-1", view.StateSteppingIn)
	demo.Demo = true
	secret := makeCard("secret-sprite", view.StateAsking)
	h.backend.demo = view.Board{
		Cards:  []view.Card{demo, secret},
		Banner: "secret-sprite banner",
		Error:  "secret-sprite error",
	}
	w := h.get("/demo")
	body := w.Body.String()
	if w.Code != http.StatusOK {
		t.Fatalf("demo: %d", w.Code)
	}
	checkPage(t, "demo", body)
	for _, s := range []string{textDemoBanner, "understudy-demo-1", esc(demo.Status), `data-events="/api/v1/demo/events"`} {
		if !strings.Contains(body, s) {
			t.Errorf("demo missing %q", s)
		}
	}
	for _, s := range []string{"secret-sprite", "<button", "<form", "<dialog", "csrf-token", `href="/sprites/`, `href="/incidents/`, "data-action="} {
		if strings.Contains(body, s) {
			t.Errorf("demo contains %q", s)
		}
	}
}

func TestInlineHTML(t *testing.T) {
	cases := map[string]string{
		"Run `understudy login` now.":         "Run <code>understudy login</code> now.",
		"try **Step in now** again.":          "try <strong>Step in now</strong> again.",
		"<b>x</b> & `<i>`":                    "&lt;b&gt;x&lt;/b&gt; &amp; <code>&lt;i&gt;</code>",
		"an odd ` backtick":                   "an odd ` backtick",
		"**unclosed":                          "**unclosed",
		`"quoted" 'single'`:                   "&#34;quoted&#34; &#39;single&#39;",
		"`a` and `b`":                         "<code>a</code> and <code>b</code>",
		"no marks at all":                     "no marks at all",
		"**`x`**":                             "**<code>x</code>**",
		"`cd ~/app && claude --resume` works": "<code>cd ~/app &amp;&amp; claude --resume</code> works",
	}
	for in, want := range cases {
		if got := string(inlineHTML(in)); got != want {
			t.Errorf("inlineHTML(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestSparkline(t *testing.T) {
	if got := sparkline(view.Signal{Points: []float64{1}}, 0); got != "" {
		t.Fatalf("one point drew a chart: %s", got)
	}
	got := string(sparkline(view.Signal{Points: []float64{1, 2, 3}}, 4))
	if !strings.Contains(got, `aria-labelledby="signal-4"`) || !strings.Contains(got, `points="3.0,33.0 80.0,18.0 157.0,3.0"`) {
		t.Fatalf("sparkline: %s", got)
	}
	flat := string(sparkline(view.Signal{Points: []float64{5, 5}}, 0))
	if !strings.Contains(flat, `points="3.0,18.0 157.0,18.0"`) {
		t.Fatalf("flat sparkline: %s", flat)
	}
}

func TestStepDuration(t *testing.T) {
	for d, want := range map[time.Duration]string{
		0:                       "",
		310 * time.Millisecond:  "310 ms",
		4200 * time.Millisecond: "4.2 s",
		41 * time.Second:        "41 s",
		125 * time.Second:       "2 min 5 s",
	} {
		if got := stepDuration(d); got != want {
			t.Errorf("stepDuration(%v) = %q, want %q", d, got, want)
		}
	}
}
