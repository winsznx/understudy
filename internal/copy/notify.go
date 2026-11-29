package copy

import "fmt"

// Kind names a phone notification (PRD 10.12).
type Kind string

const (
	NotifySteppedIn       Kind = "stepped_in"
	NotifyAsking          Kind = "asking"
	NotifyStepInFailed    Kind = "stepin_failed"
	NotifyAnsweringAgain  Kind = "answering_again"
	NotifyPlatformTrouble Kind = "platform_trouble"
	NotifyKeeperDown      Kind = "keeper_down"
	NotifySaveFailing     Kind = "save_failing"
	NotifyTest            Kind = "test"
)

// Pushover's limits (F11 AC1).
const (
	MaxTitle    = 250
	MaxMessage  = 1024
	MaxURL      = 512
	MaxURLTitle = 100
)

// Notification is one phone message.
type Notification struct {
	Kind     Kind
	Priority int
	Title    string
	Message  string
	URL      string
	URLTitle string
}

// NotifyFacts are the values notifications mention.
type NotifyFacts struct {
	Facts
	ChecksFailed int
	StoppedAt    string
	BoardURL     string
}

// Notify renders the notification for kind.
func Notify(kind Kind, f NotifyFacts) Notification {
	n := Notification{Kind: kind}
	switch kind {
	case NotifySteppedIn:
		n.Priority = 1
		n.Title = fmt.Sprintf("%s froze. You're on %s.", f.Sprite, f.Standby)
		n.Message = fmt.Sprintf("Files from %s (%s before it stopped answering). Claude session restored. %s is left untouched for Fly support. Open: sprite console -s %s",
			f.clock(f.LastSaveAt), Seconds(f.SaveLeadBefore), f.Sprite, f.Standby)
	case NotifyAsking:
		n.Priority = 1
		n.Title = fmt.Sprintf("%s may be frozen", f.Sprite)
		n.Message = fmt.Sprintf("Jev says frozen %s. %s checks failed. Step in now?", Percent(f.PFrozen), spell(f.ChecksFailed))
		n.URL = f.BoardURL
		n.URLTitle = "Open Understudy"
	case NotifyStepInFailed:
		n.Priority = 1
		n.Title = fmt.Sprintf("Step-in for %s stopped", f.Sprite)
		n.Message = fmt.Sprintf("Stopped at %s: %s. Your saves are safe in Box.", f.StoppedAt, f.Error)
	case NotifyAnsweringAgain:
		n.Title = fmt.Sprintf("%s is answering again", f.Sprite)
		n.Message = "Nothing moved."
	case NotifyPlatformTrouble:
		n.Title = "Sprites API trouble"
		n.Message = "Several Sprites aren't answering. Understudy won't move anything until the API recovers."
	case NotifyKeeperDown:
		n.Priority = 1
		n.Title = "Understudy's keeper isn't answering"
		n.Message = "Your Sprites aren't being watched until it's back."
	case NotifySaveFailing:
		n.Title = fmt.Sprintf("Saves for %s are failing", f.Sprite)
		if f.LastGoodSaveAt.IsZero() {
			n.Message = fmt.Sprintf("%s. No save has finished yet.", f.Error)
		} else {
			n.Message = fmt.Sprintf("%s. Last good save %s.", f.Error, f.clock(f.LastGoodSaveAt))
		}
	case NotifyTest:
		n.Title = "Understudy test"
		n.Message = "Notifications work. You'll hear from Understudy here when a Sprite needs you."
	}
	if n.URL == "" && f.BoardURL != "" && kind != NotifyTest {
		n.URL = f.BoardURL
		n.URLTitle = "Open Understudy"
	}
	return n.Fit()
}

// Fit trims every field to Pushover's limits, ending trimmed text with "…".
func (n Notification) Fit() Notification {
	n.Title = clip(n.Title, MaxTitle)
	n.Message = clip(n.Message, MaxMessage)
	n.URLTitle = clip(n.URLTitle, MaxURLTitle)
	if len([]rune(n.URL)) > MaxURL {
		n.URL = ""
		n.URLTitle = ""
	}
	return n
}

func clip(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max-1]) + "…"
}

func spell(n int) string {
	words := []string{"No", "One", "Two", "Three", "Four", "Five", "Six", "Seven", "Eight", "Nine"}
	if n >= 0 && n < len(words) {
		return words[n]
	}
	return fmt.Sprintf("%d", n)
}
