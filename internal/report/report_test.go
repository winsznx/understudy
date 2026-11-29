package report

import (
	"slices"
	"strings"
	"testing"
	"time"
)

func sample() Incident {
	frozen := time.Date(2026, 11, 28, 14, 2, 19, 0, time.UTC)
	return Incident{
		Sprite:        "mason",
		Org:           "personal",
		SpriteID:      "sprite-a04a04b4-0000-0000-0000-000000000000",
		Version:       "v0.0.1-rc48",
		StorageDriver: "sbd",
		FrozenAt:      frozen,
		LastSaveSeq:   213,
		LastSaveAt:    frozen.Add(-8 * time.Second),
		NewSprite:     "mason-understudy",
		Probes: []Probe{
			{Kind: "exec", At: frozen, ElapsedMs: 20000, Error: "timed out after 20s"},
			{Kind: "exec", At: frozen.Add(15 * time.Second), ElapsedMs: 20000, Error: "timed out after 20s"},
			{Kind: "checkpoints", At: frozen.Add(16 * time.Second), ElapsedMs: 10000, Error: "504 Gateway Timeout"},
		},
	}
}

func TestTemplatePassesValidation(t *testing.T) {
	in := sample()
	out, inserted := Validate(Template(in), in)
	if len(inserted) != 0 {
		t.Fatalf("template is missing %v:\n%s", inserted, out)
	}
	if !strings.Contains(out, "Drafted from a template") {
		t.Fatalf("template isn't labelled:\n%s", out)
	}
}

func TestValidateInsertsMissingFields(t *testing.T) {
	in := sample()
	draft := "# mason froze\n\nmason stopped answering. Error: `timed out after 20s`."
	out, inserted := Validate(draft, in)
	want := []string{"error_2", "frozen_at", "last_save_at", "last_save_seq", "org", "sprite_id", "storage_driver", "untouched", "version"}
	if !slices.Equal(inserted, want) {
		t.Fatalf("inserted %v, want %v", inserted, want)
	}
	for _, s := range []string{"## Details", "`504 Gateway Timeout`", UntouchedSentence, "#213", "2026-11-28 14:02:11 UTC", "sprite-a04a04b4"} {
		if !strings.Contains(out, s) {
			t.Errorf("output lacks %q", s)
		}
	}
	if !strings.HasPrefix(out, draft) {
		t.Errorf("draft text must be kept verbatim at the top")
	}
}

func TestValidateAcceptsRFC3339Times(t *testing.T) {
	in := sample()
	in.Probes = nil
	draft := strings.Join([]string{
		"mason personal sprite-a04a04b4-0000-0000-0000-000000000000 v0.0.1-rc48 sbd",
		"froze at 2026-11-28T14:02:19Z, last good save #213 at 2026-11-28T14:02:11Z.",
		UntouchedSentence,
	}, "\n")
	if _, inserted := Validate(draft, in); len(inserted) != 0 {
		t.Fatalf("inserted %v", inserted)
	}
}

func TestUnknownFields(t *testing.T) {
	in := sample()
	in.StorageDriver = ""
	out, _ := Validate("", in)
	if !strings.Contains(out, "Storage driver: unknown") {
		t.Fatalf("missing unknown driver:\n%s", out)
	}
}

func TestIncidentJSONHasNoSurprises(t *testing.T) {
	s, err := sample().JSON()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(s, `"last_save_seq": 213`) {
		t.Fatalf("unexpected JSON:\n%s", s)
	}
}
