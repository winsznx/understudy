package copy

import (
	"fmt"
	"strings"
)

// Step names, in the order of the step-in state machine (PRD 15.6). The
// confirm step is the decision itself; watch_new runs after the owner has
// been told, so it isn't on the screen list.
const (
	StepConfirm           = "confirm"
	StepLastCheckpointOld = "last_checkpoint_old"
	StepWakeStandby       = "wake_standby"
	StepRestoreFiles      = "restore_files"
	StepPackages          = "packages"
	StepServices          = "services"
	StepSessions          = "sessions"
	StepCheckpointNew     = "checkpoint_new"
	StepRebuildsStarted   = "rebuilds_started"
	StepNotify            = "notify"
	StepReport            = "report"
	StepWatchNew          = "watch_new"
)

// StepOrder is the full state machine order.
var StepOrder = []string{
	StepConfirm, StepLastCheckpointOld, StepWakeStandby, StepRestoreFiles, StepPackages,
	StepServices, StepSessions, StepCheckpointNew, StepRebuildsStarted, StepNotify, StepReport, StepWatchNew,
}

// StepFacts are the values the step list sentences mention.
type StepFacts struct {
	Sprite        string
	Standby       string
	ChecksFailed  int
	PFrozen       float64
	ByRule        bool
	CheckpointOK  bool
	SaveSeq       int64
	SaveClock     string
	Files         int
	ChecksumsOK   bool
	PackagesAdded int
	Services      []string
	Rebuilds      []string
}

// StepText renders the sentence for a step on the stepping-in screen (10.6).
func StepText(step string, f StepFacts) string {
	switch step {
	case StepConfirm:
		if f.ByRule {
			return fmt.Sprintf("Confirmed %s is frozen (%d checks failed, decided by rule (Jev unreachable))", f.Sprite, f.ChecksFailed)
		}
		return fmt.Sprintf("Confirmed %s is frozen (%d checks failed, Jev: frozen %s)", f.Sprite, f.ChecksFailed, Percent(f.PFrozen))
	case StepLastCheckpointOld:
		if f.CheckpointOK {
			return fmt.Sprintf("Tried a last checkpoint of %s: done", f.Sprite)
		}
		return fmt.Sprintf("Tried a last checkpoint of %s: it didn't answer (expected)", f.Sprite)
	case StepWakeStandby:
		return fmt.Sprintf("Woke %s", f.Standby)
	case StepRestoreFiles:
		sums := "all checksums match"
		if !f.ChecksumsOK {
			sums = "checking checksums"
		}
		return fmt.Sprintf("Restored files: save #%d (%s), %s files, %s", f.SaveSeq, f.SaveClock, Count(int64(f.Files)), sums)
	case StepPackages:
		return fmt.Sprintf("Installed %d %s added since the standby was built", f.PackagesAdded, plural(f.PackagesAdded, "package", "packages"))
	case StepServices:
		if len(f.Services) == 0 {
			return "Recreated 0 services"
		}
		return fmt.Sprintf("Recreated %d %s: %s", len(f.Services), plural(len(f.Services), "service", "services"), strings.Join(f.Services, ", "))
	case StepSessions:
		return "Restored Claude Code and Codex sessions"
	case StepCheckpointNew:
		return fmt.Sprintf("Checkpointed %s", f.Standby)
	case StepRebuildsStarted:
		if len(f.Rebuilds) == 0 {
			return "No skipped folders to rebuild"
		}
		return "Started rebuilding skipped folders in the background: " + strings.Join(f.Rebuilds, ", ")
	case StepNotify:
		return "Sent the notification to your phone"
	case StepReport:
		return "Drafted the report for Fly support"
	case StepWatchNew:
		return fmt.Sprintf("Watching %s, with a new standby", f.Standby)
	}
	return step
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

// StepInSuccess is the success message under the step list.
func StepInSuccess(standby string) (message, console, resume string) {
	return fmt.Sprintf("You're on %s.", standby),
		fmt.Sprintf("sprite console -s %s", standby),
		"Your Claude conversation: `cd ~/app && claude --resume`. Understudy never copies login keys, so sign in to Claude once on this Sprite when it asks."
}

// StepInRetrying is shown while a failed step retries.
func StepInRetrying(stepNumber int, err string, attempt, of int) string {
	return fmt.Sprintf("Stopped at step %d: %s. Retrying (attempt %d of %d).", stepNumber, err, attempt, of)
}

// StepInStopped is shown after the last retry.
func StepInStopped(stepNumber int, standby string, lastSeq int64) string {
	return fmt.Sprintf("Step-in stopped at step %d. Your saves are safe in Box. %s has files up to save #%d. Run a rehearsal or try **Step in now** again.", stepNumber, standby, lastSeq)
}

// StepNumber is the 1-based position of a step on the screen.
func StepNumber(step string) int {
	for i, s := range StepOrder {
		if s == step {
			return i + 1
		}
	}
	return 0
}

// AlreadyRunning is the reply to a second step-in request (E14).
func AlreadyRunning(sprite string) string {
	return fmt.Sprintf("A step-in for %s is already running.", sprite)
}

// StepInConfirm is the confirm dialog text for Step in now.
func StepInConfirm(sprite, standby string) string {
	return fmt.Sprintf("Move to %s now? %s will be left as it is.", standby, sprite)
}

// OldSpriteNote is shown under the frozen Sprite on the incident page.
func OldSpriteNote(sprite string) (note, command string) {
	return fmt.Sprintf("%s is left as it was, so Fly support can look at it. When you're done, delete it yourself:", sprite),
		fmt.Sprintf("sprite destroy -s %s", sprite)
}
