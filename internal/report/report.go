// Package report builds the support report for Fly.io from an incident
// record. Ollama Cloud drafts it; code validates the draft and inserts any
// required fact the draft left out, so the facts never depend on the model.
package report

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"
)

// UntouchedSentence must appear in every report (F12 AC2).
const UntouchedSentence = "The Sprite has been left untouched for inspection."

// TemplateLabel marks a report drafted without Ollama (F12 AC3).
const TemplateLabel = "drafted from a template"

// Probe is one probe result, with the error copied verbatim.
type Probe struct {
	Kind      string    `json:"kind"`
	At        time.Time `json:"at"`
	OK        bool      `json:"ok"`
	ElapsedMs int64     `json:"elapsed_ms"`
	Status    int       `json:"status,omitempty"`
	Error     string    `json:"error,omitempty"`
}

// TimelineEntry is one line of "What happened".
type TimelineEntry struct {
	At   time.Time `json:"at"`
	What string    `json:"what"`
}

// Incident is the record sent to Ollama as JSON and used by the template.
// It never contains file contents.
type Incident struct {
	Sprite          string             `json:"sprite"`
	Org             string             `json:"org"`
	SpriteID        string             `json:"sprite_id"`
	Version         string             `json:"version"`
	StorageDriver   string             `json:"storage_driver"`
	Region          string             `json:"region,omitempty"`
	FrozenAt        time.Time          `json:"frozen_at"`
	LastSaveSeq     int64              `json:"last_save_seq"`
	LastSaveAt      time.Time          `json:"last_save_at"`
	NewSprite       string             `json:"new_sprite"`
	Decision        string             `json:"decision"`
	Probabilities   map[string]float64 `json:"probabilities,omitempty"`
	Probes          []Probe            `json:"probes"`
	Timeline        []TimelineEntry    `json:"timeline"`
	LastHeartbeatAt *time.Time         `json:"last_heartbeat_at,omitempty"`
	WritePendingMs  int64              `json:"write_pending_ms,omitempty"`
}

// JSON returns the record as the Ollama user message.
func (in Incident) JSON() (string, error) {
	b, err := json.MarshalIndent(in, "", "  ")
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// Errors returns each distinct probe error, in order of first appearance.
func (in Incident) Errors() []string {
	seen := map[string]bool{}
	var out []string
	for _, p := range in.Probes {
		if p.Error != "" && !seen[p.Error] {
			seen[p.Error] = true
			out = append(out, p.Error)
		}
	}
	return out
}

func utc(t time.Time) string {
	if t.IsZero() {
		return "unknown"
	}
	return t.UTC().Format("2006-01-02 15:04:05 UTC")
}

func orUnknown(s string) string {
	if strings.TrimSpace(s) == "" {
		return "unknown"
	}
	return s
}

// Title is the report's title line.
func (in Incident) Title() string {
	return fmt.Sprintf("Sprite %s stopped answering at %s (running, but exec and API calls time out)", in.Sprite, utc(in.FrozenAt))
}

// requirement is one fact F12 AC2 says the report must contain.
type requirement struct {
	field string
	label string
	value string
	// present reports whether the draft already states the fact.
	present func(draft string) bool
}

func (in Incident) requirements() []requirement {
	contains := func(v string) func(string) bool {
		return func(d string) bool { return v != "" && strings.Contains(d, v) }
	}
	reqs := []requirement{
		{"sprite", "Sprite", in.Sprite, contains(in.Sprite)},
		{"org", "Org", orUnknown(in.Org), contains(orUnknown(in.Org))},
		{"sprite_id", "Sprite ID", orUnknown(in.SpriteID), contains(orUnknown(in.SpriteID))},
		{"version", "Version", orUnknown(in.Version), contains(orUnknown(in.Version))},
		{"storage_driver", "Storage driver", orUnknown(in.StorageDriver), contains(orUnknown(in.StorageDriver))},
		{"frozen_at", "Stopped answering (UTC)", utc(in.FrozenAt), containsTime(in.FrozenAt)},
		{"last_save_at", "Last good save (UTC)", utc(in.LastSaveAt), containsTime(in.LastSaveAt)},
		{"last_save_seq", "Last good save number", fmt.Sprintf("#%d", in.LastSaveSeq), containsSeq(in.LastSaveSeq)},
		{"untouched", "", UntouchedSentence, contains(UntouchedSentence)},
	}
	for i, e := range in.Errors() {
		reqs = append(reqs, requirement{
			field:   fmt.Sprintf("error_%d", i+1),
			label:   "Error",
			value:   "`" + e + "`",
			present: contains(e),
		})
	}
	return reqs
}

// containsTime accepts the time written as RFC 3339 or as "2006-01-02 15:04:05",
// because models format times either way.
func containsTime(t time.Time) func(string) bool {
	return func(d string) bool {
		if t.IsZero() {
			return strings.Contains(d, "unknown")
		}
		u := t.UTC()
		for _, f := range []string{time.RFC3339, "2006-01-02T15:04:05", "2006-01-02 15:04:05", "15:04:05 UTC on 2006-01-02"} {
			if strings.Contains(d, u.Format(f)) {
				return true
			}
		}
		return false
	}
}

func containsSeq(seq int64) func(string) bool {
	return func(d string) bool {
		for _, s := range []string{fmt.Sprintf("#%d", seq), fmt.Sprintf("save %d", seq), fmt.Sprintf("number %d", seq), fmt.Sprintf("sequence %d", seq)} {
			if strings.Contains(d, s) {
				return true
			}
		}
		return false
	}
}

// Validate checks a draft against F12 AC2 and appends any missing fact under
// a "Details" heading. It returns the final Markdown and the names of the
// fields it inserted.
func Validate(draft string, in Incident) (string, []string) {
	var missing []requirement
	for _, r := range in.requirements() {
		if !r.present(draft) {
			missing = append(missing, r)
		}
	}
	if len(missing) == 0 {
		return strings.TrimSpace(draft) + "\n", nil
	}
	var b strings.Builder
	b.WriteString(strings.TrimSpace(draft))
	b.WriteString("\n\n## Details\n\n")
	inserted := make([]string, 0, len(missing))
	for _, r := range missing {
		inserted = append(inserted, r.field)
		if r.label == "" {
			fmt.Fprintf(&b, "%s\n\n", r.value)
			continue
		}
		fmt.Fprintf(&b, "- %s: %s\n", r.label, r.value)
	}
	sort.Strings(inserted)
	return strings.TrimSpace(b.String()) + "\n", inserted
}

// Template renders the report without a model, in the structure the forum
// prompt asks for. It always passes Validate unchanged.
func Template(in Incident) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# %s\n\n", in.Title())
	fmt.Fprintf(&b, "_%s._\n\n", strings.ToUpper(TemplateLabel[:1])+TemplateLabel[1:])

	b.WriteString("## What happened\n\n")
	for _, e := range in.Timeline {
		fmt.Fprintf(&b, "- %s: %s\n", utc(e.At), e.What)
	}
	if len(in.Timeline) == 0 {
		fmt.Fprintf(&b, "- %s: %s stopped answering.\n", utc(in.FrozenAt), in.Sprite)
	}

	b.WriteString("\n## What I checked\n\n")
	for _, p := range in.Probes {
		result := "succeeded"
		if !p.OK {
			result = "failed"
		}
		fmt.Fprintf(&b, "- %s at %s: %s after %d ms", p.Kind, utc(p.At), result, p.ElapsedMs)
		if p.Error != "" {
			fmt.Fprintf(&b, ": `%s`", p.Error)
		}
		b.WriteString("\n")
	}

	b.WriteString("\n## Current state\n\n")
	fmt.Fprintf(&b, "%s\n\n", UntouchedSentence)
	fmt.Fprintf(&b, "- Sprite: %s\n- Org: %s\n- Sprite ID: %s\n- Version: %s\n- Storage driver: %s\n",
		in.Sprite, orUnknown(in.Org), orUnknown(in.SpriteID), orUnknown(in.Version), orUnknown(in.StorageDriver))
	if in.Region != "" {
		fmt.Fprintf(&b, "- Region: %s\n", in.Region)
	}

	b.WriteString("\n## Last good copy\n\n")
	fmt.Fprintf(&b, "- Last good save (UTC): %s\n- Last good save number: #%d\n", utc(in.LastSaveAt), in.LastSaveSeq)

	b.WriteString("\n## What I'd like\n\n")
	fmt.Fprintf(&b, "Please inspect %s. If a storage fork would help, the last good save was at %s.\n", in.Sprite, utc(in.LastSaveAt))
	return b.String()
}
