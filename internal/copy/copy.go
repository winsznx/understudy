// Package copy holds every status sentence and phone notification Understudy
// shows, word for word from the PRD (sections 10.3, 10.6 and 10.12). The
// board, the CLI and Pushover all render from here, so a sentence reads the
// same everywhere.
package copy

import (
	"fmt"
	"strings"
	"time"

	"github.com/winsznx/understudy/internal/view"
)

// Facts are the values a sentence can mention. Unused fields are ignored.
type Facts struct {
	Sprite  string
	Standby string
	Now     time.Time
	// Location formats clock times for the owner. Nil means UTC.
	Location *time.Location

	FilesDone, FilesTotal int
	BytesDone, BytesTotal int64
	PackagesDone          int
	PackagesTotal         int

	LastSaveAt     time.Time
	LastGoodSaveAt time.Time
	LateFor        time.Duration
	WriteLatency   time.Duration
	CPUPct         float64
	PFrozen        float64
	FrozeAt        time.Time
	SaveLeadBefore time.Duration
	Error          string
	Differences    int
	ResetAt        time.Time
	StepName       string
	SaveSeq        int64
	Attempt, Of    int
	LastAppliedSeq int64
	LogTail        string
	// Manual is set when the owner moved the Sprite with Step in now, so
	// nothing "froze" and the stepped-in line doesn't say it did.
	Manual bool
}

func (f Facts) clock(t time.Time) string {
	loc := f.Location
	if loc == nil {
		loc = time.UTC
	}
	return t.In(loc).Format("15:04:05")
}

// Count formats an integer with thousands separators: 1,904.
func Count(n int64) string {
	neg := n < 0
	if neg {
		n = -n
	}
	s := fmt.Sprintf("%d", n)
	var b strings.Builder
	pre := len(s) % 3
	if pre > 0 {
		b.WriteString(s[:pre])
	}
	for i := pre; i < len(s); i += 3 {
		if b.Len() > 0 {
			b.WriteByte(',')
		}
		b.WriteString(s[i : i+3])
	}
	if neg {
		return "-" + b.String()
	}
	return b.String()
}

// Bytes formats a size the way the board does: 41 MB, 260 MB, 1.2 GB.
func Bytes(n int64) string {
	const (
		kb = 1000
		mb = kb * 1000
		gb = mb * 1000
	)
	switch {
	case n >= 10*gb:
		return fmt.Sprintf("%d GB", n/gb)
	case n >= gb:
		return fmt.Sprintf("%.1f GB", float64(n)/gb)
	case n >= mb:
		return fmt.Sprintf("%d MB", n/mb)
	case n >= kb:
		return fmt.Sprintf("%d KB", n/kb)
	default:
		return fmt.Sprintf("%d bytes", n)
	}
}

// Seconds formats a short duration as "12 s".
func Seconds(d time.Duration) string {
	return fmt.Sprintf("%d s", int(d.Round(time.Second)/time.Second))
}

// Latency formats a write latency: "4 ms" below a second, "3.1 s" above.
func Latency(d time.Duration) string {
	if d < time.Second {
		return fmt.Sprintf("%d ms", d.Milliseconds())
	}
	return fmt.Sprintf("%.1f s", d.Seconds())
}

// Percent formats a probability as "71%".
func Percent(p float64) string {
	return fmt.Sprintf("%d%%", int(p*100+0.5))
}

// Ago formats how long ago something happened: "2 h ago", "12 s ago".
func Ago(now, t time.Time) string {
	d := now.Sub(t)
	switch {
	case d < time.Minute:
		return Seconds(d) + " ago"
	case d < time.Hour:
		return fmt.Sprintf("%d min ago", int(d/time.Minute))
	case d < 48*time.Hour:
		return fmt.Sprintf("%d h ago", int(d/time.Hour))
	default:
		return fmt.Sprintf("%d days ago", int(d/(24*time.Hour)))
	}
}

// Status renders a card's status line (PRD 10.3).
func Status(s view.CardState, f Facts) string {
	switch s {
	case view.StateFirstSave:
		return fmt.Sprintf("Saving %s for the first time: %s of %s files (%s of %s).",
			f.Sprite, Count(int64(f.FilesDone)), Count(int64(f.FilesTotal)), Bytes(f.BytesDone), Bytes(f.BytesTotal))
	case view.StateBuildingStandby:
		return fmt.Sprintf("Building %s: installing %d of %d packages.", f.Standby, f.PackagesDone, f.PackagesTotal)
	case view.StateProtectedAwake:
		return fmt.Sprintf("%s: saved %s ago · disk writes %s · standby asleep.", f.Sprite, Seconds(f.Now.Sub(f.LastSaveAt)), Latency(f.WriteLatency))
	case view.StateProtectedAsleep:
		return fmt.Sprintf("%s is asleep. Last save %s. Nothing to do.", f.Sprite, f.clock(f.LastSaveAt))
	case view.StateLate:
		return fmt.Sprintf("No word from %s for %s. Checking it now.", f.Sprite, Seconds(f.LateFor))
	case view.StateBusy:
		return fmt.Sprintf("%s is busy (CPU %d%%, disk writes %s), but it's answering. Not moving anything.", f.Sprite, int(f.CPUPct+0.5), Latency(f.WriteLatency))
	case view.StateAsking:
		return fmt.Sprintf("%s may be frozen (Jev: frozen %s). Step in now?", f.Sprite, Percent(f.PFrozen))
	case view.StateSteppingIn:
		return fmt.Sprintf("%s stopped answering at %s. Moving you to %s: restoring files (%s of %s).",
			f.Sprite, f.clock(f.FrozeAt), f.Standby, Count(int64(f.FilesDone)), Count(int64(f.FilesTotal)))
	case view.StateSteppedIn:
		if f.Manual {
			return fmt.Sprintf("You're on %s. Files from %s.", f.Standby, f.clock(f.LastSaveAt))
		}
		return fmt.Sprintf("You're on %s. Files from %s (%s before %s froze).", f.Standby, f.clock(f.LastSaveAt), Seconds(f.SaveLeadBefore), f.Sprite)
	case view.StatePlatformTrouble:
		return "The Sprites API is failing for several Sprites. Understudy won't move anything until it recovers."
	case view.StateHelperStopped:
		return fmt.Sprintf("%s is answering, but Understudy's helper on it stopped. Restarting it.", f.Sprite)
	case view.StateSaveFailing:
		if f.LastGoodSaveAt.IsZero() {
			return fmt.Sprintf("Saves to Box are failing for %s: %s. No save has finished yet.", f.Sprite, f.Error)
		}
		return fmt.Sprintf("Saves to Box are failing for %s: %s. Your last good save is from %s.", f.Sprite, f.Error, f.clock(f.LastGoodSaveAt))
	case view.StateStandbyMissing:
		return fmt.Sprintf("%s is missing. Building a new standby.", f.Standby)
	case view.StateRehearsalFailed:
		return fmt.Sprintf("Last rehearsal found %d differences. Open it to see which files.", f.Differences)
	case view.StateGone:
		return fmt.Sprintf("%s no longer exists. Stop watching it?", f.Sprite)
	}
	return ""
}

// HelperWontStart is the follow-up when a helper restart fails (E3).
func HelperWontStart(f Facts) string {
	return fmt.Sprintf("Understudy's helper on %s won't start: %s", f.Sprite, f.LogTail)
}

// StillSlow is shown when an evaluation gives up after 10 minutes.
func StillSlow(sprite string) string {
	return fmt.Sprintf("%s is still slow but answering", sprite)
}

// AnsweringAgain is shown when an ask is withdrawn.
func AnsweringAgain(sprite string) string {
	return fmt.Sprintf("%s is answering again. Nothing moved.", sprite)
}

// Badge returns the badge and tone for a card state.
func Badge(s view.CardState) (view.Badge, view.Tone) {
	switch s {
	case view.StateFirstSave, view.StateBuildingStandby:
		return view.BadgeSettingUp, view.ToneNeutral
	case view.StateProtectedAwake, view.StateProtectedAsleep:
		return view.BadgeProtected, view.ToneCalm
	case view.StateLate, view.StateHelperStopped:
		return view.BadgeChecking, view.ToneAmber
	case view.StateBusy:
		return view.BadgeBusy, view.ToneAmber
	case view.StateAsking:
		return view.BadgeNeedsYou, view.ToneRed
	case view.StateSteppingIn:
		return view.BadgeSteppingIn, view.ToneRed
	case view.StateSteppedIn:
		return view.BadgeMoved, view.ToneCalm
	case view.StatePlatformTrouble:
		return view.BadgeWaiting, view.ToneAmber
	case view.StateSaveFailing, view.StateStandbyMissing, view.StateRehearsalFailed, view.StateGone:
		return view.BadgeAttention, view.ToneAmber
	}
	return view.BadgeChecking, view.ToneNeutral
}

// Attention reports whether a card sorts first on the board.
func Attention(s view.CardState) bool {
	switch s {
	case view.StateProtectedAwake, view.StateProtectedAsleep, view.StateFirstSave, view.StateBuildingStandby, view.StateSteppedIn:
		return false
	}
	return true
}

// JevLine renders "Jev: frozen 93% · busy 6% · asleep 0% · platform 1%".
func JevLine(p map[string]float64) string {
	if len(p) == 0 {
		return ""
	}
	return fmt.Sprintf("Jev: frozen %s · busy %s · asleep %s · platform %s",
		Percent(p["frozen"]), Percent(p["busy"]), Percent(p["asleep"]), Percent(p["platform_trouble"]))
}

// RehearsalFooter is the card footer's rehearsal line.
func RehearsalFooter(now, at time.Time, took time.Duration, differences int) string {
	if at.IsZero() {
		return "No rehearsal yet"
	}
	return fmt.Sprintf("Last rehearsal %s · %s · %d differences", Ago(now, at), Seconds(took), differences)
}

// RehearsalFailedFooter is the footer when the last rehearsal couldn't run.
func RehearsalFailedFooter(now, at time.Time) string {
	return fmt.Sprintf("Last rehearsal %s couldn't finish", Ago(now, at))
}

// SavesFooter is the card footer's saves line.
func SavesFooter(bases, deltas int, bytes int64) string {
	base := "bases"
	if bases == 1 {
		base = "base"
	}
	delta := "deltas"
	if deltas == 1 {
		delta = "delta"
	}
	return fmt.Sprintf("Saves: %d %s + %d %s · %s in Box", bases, base, deltas, delta, Bytes(bytes))
}

// BoardError is the board's line when the Sprites API can't be reached.
func BoardError(status string) string {
	return fmt.Sprintf("Understudy can't reach the Sprites API: %s. Your saves keep going; the board will refresh when it's back.", status)
}

// NotificationsPaused is the board banner after Pushover's monthly limit.
func NotificationsPaused(f Facts) string {
	return fmt.Sprintf("Phone notifications paused until %s", f.ResetAt.In(locOrUTC(f.Location)).Format("2 Jan 15:04"))
}

// ScanModeLine is shown when inotify ran out of watches (E21).
const ScanModeLine = "Some folders are checked every 60 s instead of live (too many folders)"

func locOrUTC(l *time.Location) *time.Location {
	if l == nil {
		return time.UTC
	}
	return l
}
