package saveset

import (
	"slices"
	"testing"
)

func TestNeverCopyDisplay(t *testing.T) {
	got := NeverCopyDisplay()
	for _, want := range []string{"~/.ssh", "~/.claude/.credentials.json", "~/.codex/auth.json", "/.sprite/", "**/.env"} {
		if !slices.Contains(got, want) {
			t.Errorf("missing %q in %v", want, got)
		}
	}
	if slices.Contains(got, "~/.understudy") {
		t.Error("the helper's own folder isn't an owner-facing rule")
	}
}
