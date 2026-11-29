package saveset

import (
	"encoding/json"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"
)

func readContent(t *testing.T, tr Transform, in string) (string, []string) {
	t.Helper()
	cr := Content(tr, strings.NewReader(in))
	out, err := io.ReadAll(cr)
	if err != nil {
		t.Fatalf("read content: %v", err)
	}
	return string(out), cr.Redacted()
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestTranscriptRedactionKeepsJSONLValid(t *testing.T) {
	clean := mustJSON(t, map[string]any{"type": "user", "message": map[string]any{"content": "hello <world> & \"quotes\"", "n": 1.50}})
	lines := []string{
		clean,
		mustJSON(t, map[string]any{"type": "assistant", "message": map[string]any{"content": []any{
			map[string]any{"type": "text", "text": "use " + sampleAnthropic + " for the API"},
			map[string]any{"type": "tool_result", "content": "export AWS_KEY=" + sampleAWS + "\nexport GH=" + sampleGHP},
		}}}),
		// A private key read by a tool arrives with escaped newlines.
		mustJSON(t, map[string]any{"toolUseResult": map[string]any{"stdout": samplePrivKey + "\ntrailing"}}),
		// Escapes the encoder never produces, written by hand.
		`{"text":"AKIA` + sampleAWS[4:] + `","kéy":"café"}`,
		mustJSON(t, map[string]any{sampleStripe: "secret as a key"}),
		`{"unicode":"日本語 🎉","stripe":"` + sampleStripe + `"}`,
	}
	in := strings.Join(lines, "\n") + "\n" + clean // last line has no newline
	out, names := readContent(t, TransformRedactJSONL, in)

	outLines := strings.Split(out, "\n")
	if len(outLines) != len(lines)+1 {
		t.Fatalf("got %d lines, want %d", len(outLines), len(lines)+1)
	}
	for i, l := range outLines {
		var v any
		if err := json.Unmarshal([]byte(l), &v); err != nil {
			t.Fatalf("line %d is not valid JSON after redaction: %v\n%s", i+1, err, l)
		}
		if got := Scan([]byte(l)); len(got) > 0 {
			t.Errorf("line %d still matches %v", i+1, got)
		}
	}
	if outLines[0] != clean || outLines[len(outLines)-1] != clean {
		t.Error("a line without secrets was rewritten")
	}
	for _, m := range []string{"anthropic_key", "aws_access_key", "github_token", "private_key_block", "stripe_live_key"} {
		if !strings.Contains(out, Marker(m)) {
			t.Errorf("output has no marker for %s", m)
		}
	}
	if !strings.Contains(outLines[2], `\ntrailing`) {
		t.Errorf("text after the key block was lost: %s", outLines[2])
	}
	want := []string{"aws_access_key", "github_token", "anthropic_key", "stripe_live_key", "private_key_block"}
	if !slices.Equal(names, want) {
		t.Fatalf("Redacted = %v, want %v", names, want)
	}
}

func TestTranscriptLineTooLong(t *testing.T) {
	in := `{"t":"` + strings.Repeat("a", maxTranscriptLine) + `"}` + "\n"
	_, err := io.ReadAll(Content(TransformRedactJSONL, strings.NewReader(in)))
	if !errors.Is(err, ErrTooLong) {
		t.Fatalf("err = %v, want ErrTooLong", err)
	}
}

func TestClaudeJSONAllowlist(t *testing.T) {
	in := mustJSON(t, map[string]any{
		"oauthAccount":  map[string]any{"accessToken": "opaque-session"},
		"userID":        "u-123",
		"primaryApiKey": sampleAnthropic,
		"mcpServers": map[string]any{
			"github": map[string]any{"command": "gh-mcp", "env": map[string]any{"GITHUB_TOKEN": sampleGHP}},
		},
		"projects": map[string]any{"/home/sprite/app": map[string]any{"hasTrustDialogAccepted": true}},
	})
	out, names := readContent(t, TransformClaudeJSON, in)
	var got map[string]json.RawMessage
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("output is not JSON: %v", err)
	}
	keys := make([]string, 0, len(got))
	for k := range got {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	if !slices.Equal(keys, []string{"mcpServers", "projects"}) {
		t.Fatalf("keys = %v", keys)
	}
	if strings.Contains(out, "opaque-session") || strings.Contains(out, sampleAnthropic) || strings.Contains(out, sampleGHP) {
		t.Fatalf("dropped or secret data survived: %s", out)
	}
	if !strings.Contains(out, "hasTrustDialogAccepted") || !strings.Contains(out, Marker("github_token")) {
		t.Fatalf("kept data missing: %s", out)
	}
	if !slices.Equal(names, []string{"github_token"}) {
		t.Fatalf("Redacted = %v", names)
	}
}

func TestClaudeJSONIsDeterministic(t *testing.T) {
	in := `{"projects":{"b":1,"a":2},"mcpServers":{}, "x":1}`
	a, _ := readContent(t, TransformClaudeJSON, in)
	b, _ := readContent(t, TransformClaudeJSON, in)
	if a != b {
		t.Fatal("two reads of the same file differ")
	}
}

func TestClaudeJSONMalformed(t *testing.T) {
	_, err := io.ReadAll(Content(TransformClaudeJSON, strings.NewReader("{not json")))
	if err == nil {
		t.Fatal("malformed ~/.claude.json was accepted")
	}
}

func TestNoTransformPassesBytesThrough(t *testing.T) {
	in := "raw " + sampleAWS
	out, names := readContent(t, TransformNone, in)
	if out != in || names != nil {
		t.Fatalf("got %q %v", out, names)
	}
}
