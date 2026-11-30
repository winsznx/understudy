package copy

import (
	"strings"
	"testing"
	"time"

	"github.com/winsznx/understudy/internal/view"
)

var allStates = []view.CardState{
	view.StateFirstSave, view.StateBuildingStandby, view.StateProtectedAwake, view.StateProtectedAsleep,
	view.StateLate, view.StateBusy, view.StateAsking, view.StateSteppingIn, view.StateSteppedIn,
	view.StatePlatformTrouble, view.StateHelperStopped, view.StateSaveFailing, view.StateStandbyMissing,
	view.StateRehearsalFailed, view.StateGone,
}

func prdFacts() Facts {
	now := time.Date(2026, 11, 28, 14, 2, 23, 0, time.UTC)
	return Facts{
		Sprite: "mason", Standby: "mason-understudy", Now: now,
		FilesDone: 312, FilesTotal: 1904, BytesDone: 41_000_000, BytesTotal: 260_000_000,
		PackagesDone: 23, PackagesTotal: 41,
		LastSaveAt: now.Add(-12 * time.Second), LastGoodSaveAt: time.Date(2026, 11, 28, 13, 40, 2, 0, time.UTC),
		LateFor: 28 * time.Second, WriteLatency: 4 * time.Millisecond, CPUPct: 100, PFrozen: 0.71,
		FrozeAt: time.Date(2026, 11, 28, 14, 2, 19, 0, time.UTC), SaveLeadBefore: 8 * time.Second,
		Error: "503 Service Unavailable", Differences: 3,
	}
}

func TestStatusMatchesPRD(t *testing.T) {
	f := prdFacts()
	want := map[view.CardState]string{
		view.StateFirstSave:       "Saving mason for the first time: 312 of 1,904 files (41 MB of 260 MB).",
		view.StateBuildingStandby: "Building mason-understudy: installing 23 of 41 packages.",
		view.StateProtectedAwake:  "mason: saved 12 s ago · disk writes 4 ms · standby asleep.",
		view.StateLate:            "No word from mason for 28 s. Checking it now.",
		view.StateAsking:          "mason may be frozen (Jev: frozen 71%). Step in now?",
		view.StateHelperStopped:   "mason is answering, but Understudy's helper on it stopped. Restarting it.",
		view.StateStandbyMissing:  "mason-understudy is missing. Building a new standby.",
		view.StateRehearsalFailed: "Last rehearsal found 3 differences. Open it to see which files.",
		view.StatePlatformTrouble: "The Sprites API is failing for several Sprites. Understudy won't move anything until it recovers.",
	}
	for s, w := range want {
		if got := Status(s, f); got != w {
			t.Errorf("%s:\n got %q\nwant %q", s, got, w)
		}
	}
	busy := f
	busy.WriteLatency = 3100 * time.Millisecond
	if got := Status(view.StateBusy, busy); got != "mason is busy (CPU 100%, disk writes 3.1 s), but it's answering. Not moving anything." {
		t.Errorf("busy: %q", got)
	}
	moved := f
	moved.LastSaveAt = time.Date(2026, 11, 28, 14, 2, 11, 0, time.UTC)
	if got := Status(view.StateSteppedIn, moved); got != "You're on mason-understudy. Files from 14:02:11 (8 s before mason froze)." {
		t.Errorf("stepped in: %q", got)
	}
	moved.FilesDone = 1204
	if got := Status(view.StateSteppingIn, moved); got != "mason stopped answering at 14:02:19. Moving you to mason-understudy: restoring files (1,204 of 1,904)." {
		t.Errorf("stepping in: %q", got)
	}
}

func TestEveryStateRendersCleanly(t *testing.T) {
	for _, s := range allStates {
		got := Status(s, prdFacts())
		if got == "" || strings.Contains(got, "%!") || strings.Contains(got, "{{") {
			t.Errorf("%s renders %q", s, got)
		}
		if b, _ := Badge(s); b == "" {
			t.Errorf("%s has no badge", s)
		}
	}
}

func TestStepTextRendersCleanly(t *testing.T) {
	f := StepFacts{Sprite: "mason", Standby: "mason-understudy", ChecksFailed: 2, PFrozen: 0.93, SaveSeq: 213, SaveClock: "14:02:11", Files: 1904, ChecksumsOK: true, PackagesAdded: 2, Services: []string{"web", "worker"}, Rebuilds: []string{"node_modules (npm ci)"}}
	want := map[string]string{
		StepConfirm:         "Confirmed mason is frozen (2 checks failed, Jev: frozen 93%)",
		StepRestoreFiles:    "Restored files: save #213 (14:02:11), 1,904 files, all checksums match",
		StepPackages:        "Installed 2 packages added since the standby was built",
		StepServices:        "Recreated 2 services: web, worker",
		StepRebuildsStarted: "Started rebuilding skipped folders in the background: node_modules (npm ci)",
	}
	for step, w := range want {
		if got := StepText(step, f); got != w {
			t.Errorf("%s: %q", step, got)
		}
	}
	for _, step := range StepOrder {
		if got := StepText(step, f); strings.Contains(got, "%!") || got == step {
			t.Errorf("%s renders %q", step, got)
		}
	}
}

func TestNotificationsFitPushover(t *testing.T) {
	long := strings.Repeat("a-very-long-sprite-name-", 20)
	f := NotifyFacts{Facts: prdFacts(), ChecksFailed: 2, StoppedAt: "restoring files", BoardURL: "https://understudy-keeper-abcd.sprites.app/"}
	f.Sprite, f.Standby, f.Error = long, long+"-understudy", strings.Repeat("x", 2000)
	for _, k := range []Kind{NotifySteppedIn, NotifyAsking, NotifyStepInFailed, NotifyAnsweringAgain, NotifyPlatformTrouble, NotifyKeeperDown, NotifySaveFailing, NotifyTest} {
		n := Notify(k, f)
		if len([]rune(n.Title)) > MaxTitle || len([]rune(n.Message)) > MaxMessage || len(n.URL) > MaxURL || len([]rune(n.URLTitle)) > MaxURLTitle {
			t.Errorf("%s exceeds limits: title %d, message %d", k, len([]rune(n.Title)), len([]rune(n.Message)))
		}
		if n.Title == "" || n.Message == "" || strings.Contains(n.Title+n.Message, "%!") {
			t.Errorf("%s renders %q / %q", k, n.Title, n.Message)
		}
	}
}

func TestNotificationsMatchPRD(t *testing.T) {
	f := NotifyFacts{Facts: prdFacts(), ChecksFailed: 2}
	f.LastSaveAt = time.Date(2026, 11, 28, 14, 2, 11, 0, time.UTC)
	n := Notify(NotifySteppedIn, f)
	if n.Title != "mason froze. You're on mason-understudy." || n.Priority != 1 {
		t.Errorf("title %q priority %d", n.Title, n.Priority)
	}
	if n.Message != "Files from 14:02:11 (8 s before it stopped answering). Claude session restored. mason is left untouched for Fly support. Open: sprite console -s mason-understudy" {
		t.Errorf("message %q", n.Message)
	}
	if a := Notify(NotifyAsking, f); a.Message != "Jev says frozen 71%. Two checks failed. Step in now?" {
		t.Errorf("asking %q", a.Message)
	}
}

func TestFormatters(t *testing.T) {
	cases := map[string]string{
		Count(0): "0", Count(999): "999", Count(1904): "1,904", Count(1234567): "1,234,567",
		Bytes(41_000_000): "41 MB", Bytes(310_000_000): "310 MB", Bytes(1_200_000_000): "1.2 GB",
		JevLine(map[string]float64{"frozen": 0.93, "busy": 0.06, "asleep": 0, "platform_trouble": 0.01}): "Jev: frozen 93% · busy 6% · asleep 0% · platform 1%",
		SavesFooter(1, 212, 310_000_000): "Saves: 1 base + 212 deltas · 310 MB in Box",
	}
	for got, want := range cases {
		if got != want {
			t.Errorf("got %q want %q", got, want)
		}
	}
}

func TestSaveFailingBeforeAnySave(t *testing.T) {
	f := prdFacts()
	f.LastGoodSaveAt = time.Time{}
	if got := Status(view.StateSaveFailing, f); got != "Saves to Box are failing for mason: 503 Service Unavailable. No save has finished yet." {
		t.Errorf("status %q", got)
	}
	if n := Notify(NotifySaveFailing, NotifyFacts{Facts: f}); n.Message != "503 Service Unavailable. No save has finished yet." {
		t.Errorf("message %q", n.Message)
	}
}

func TestManualStepInDoesntSayFroze(t *testing.T) {
	f := prdFacts()
	f.Manual = true
	f.LastSaveAt = time.Date(2026, 11, 28, 14, 2, 11, 0, time.UTC)
	if got := Status(view.StateSteppedIn, f); got != "You're on mason-understudy. Files from 14:02:11." {
		t.Errorf("got %q", got)
	}
	if got := RehearsalFailedFooter(f.Now, f.Now.Add(-53*time.Minute)); got != "Last rehearsal 53 min ago couldn't finish" {
		t.Errorf("got %q", got)
	}
}
