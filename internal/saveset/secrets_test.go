package saveset

import (
	"slices"
	"strings"
	"testing"
)

// Samples are assembled at run time so this file never holds a string the
// scanner (or a push-protection hook) would flag.
func join(parts ...string) string { return strings.Join(parts, "") }

var (
	sampleAWS       = join("AKIA", "IOSFODNN7EXAMPLE")
	sampleGHP       = join("ghp_", strings.Repeat("aB3dE", 8))
	sampleGHPat     = join("github_", "pat_", "11ABCDEFG0123456789_abcdefghijkl")
	sampleAnthropic = join("sk-", "ant-api03-", strings.Repeat("Zx9_-", 12))
	sampleOpenAI    = join("sk-", "proj-", strings.Repeat("Qw3rTy", 8))
	sampleSlack     = join("xox", "b-123456789012-1234567890123-AbCdEfGhIjKl")
	sampleStripe    = join("sk_", "live_", strings.Repeat("51HxYz", 5))
	samplePrivKey   = join("-----BEGIN ", "RSA PRIVATE KEY-----\nMIIEowIBAAKCAQEA\n-----END RSA ", "PRIVATE KEY-----")
	sampleFly       = join("Fly", "V1 fm2_lJPECAAAAAAAAMxDdW5,fm2_lJPETnUoQ3xyz/abc+def==")
)

func TestPatternsPositiveAndNegative(t *testing.T) {
	cases := []struct {
		pattern  string
		positive []string
		negative []string
	}{
		{
			pattern:  "aws_access_key",
			positive: []string{sampleAWS, "key=" + sampleAWS + "\n"},
			negative: []string{join("AKIA", "iosfodnn7example"), join("AKIA", "1234"), join("ASIA", "IOSFODNN7EXAMPLE")},
		},
		{
			pattern:  "github_token",
			positive: []string{sampleGHP, join("gho_", strings.Repeat("x", 36)), join("ghs_", strings.Repeat("9", 40)), sampleGHPat},
			negative: []string{join("ghp_", "short"), join("ghx_", strings.Repeat("a", 36)), join("github_", "pat_"), join("github_", "pat_tooShort")},
		},
		{
			pattern:  "anthropic_key",
			positive: []string{sampleAnthropic, `"` + sampleAnthropic + `"`},
			negative: []string{join("sk-", "ant-"), join("sk-", "ant-short"), join("task-", "ant-", strings.Repeat("a", 30))},
		},
		{
			pattern:  "openai_key",
			positive: []string{sampleOpenAI, join("sk-", strings.Repeat("A1b2C3", 8)), "OPENAI_API_KEY=" + join("sk-", strings.Repeat("z", 40))},
			negative: []string{join("sk-", "abc"), join("disk-", strings.Repeat("usage", 10)), sampleAnthropic},
		},
		{
			pattern:  "slack_token",
			positive: []string{sampleSlack, join("xox", "p-1234567890-abcdef")},
			negative: []string{join("xox", "z-1234567890-abcdef"), join("xox", "b-12")},
		},
		{
			pattern:  "stripe_live_key",
			positive: []string{sampleStripe},
			negative: []string{join("sk_", "test_", strings.Repeat("51HxYz", 5)), join("sk_", "live_short")},
		},
		{
			pattern:  "private_key_block",
			positive: []string{samplePrivKey, join("-----BEGIN ", "OPENSSH PRIVATE KEY-----"), join("-----BEGIN ", "PRIVATE KEY-----\n")},
			negative: []string{join("-----BEGIN ", "PUBLIC KEY-----"), join("-----BEGIN ", "CERTIFICATE-----"), "PRIVATE KEY"},
		},
		{
			pattern:  "fly_token",
			positive: []string{sampleFly, "FLY_API_TOKEN=" + sampleFly},
			negative: []string{join("Fly", "V1"), join("Fly", "V2 ", strings.Repeat("a", 30)), join("Fly", "V1 short")},
		},
	}
	seen := map[string]bool{}
	for _, c := range cases {
		seen[c.pattern] = true
		for _, s := range c.positive {
			if got := Scan([]byte(s)); !slices.Contains(got, c.pattern) {
				t.Errorf("%s: Scan(positive sample %d bytes) = %v, want it to contain %s", c.pattern, len(s), got, c.pattern)
			}
		}
		for _, s := range c.negative {
			if got := Scan([]byte(s)); slices.Contains(got, c.pattern) {
				t.Errorf("%s: Scan(negative sample %q) = %v", c.pattern, s, got)
			}
		}
	}
	for _, p := range Patterns() {
		if !seen[p.Name] {
			t.Errorf("pattern %s has no samples", p.Name)
		}
	}
}

func TestAnthropicKeyIsNotAlsoAnOpenAIKey(t *testing.T) {
	got := Scan([]byte("ANTHROPIC_API_KEY=" + sampleAnthropic))
	if !slices.Equal(got, []string{"anthropic_key"}) {
		t.Fatalf("Scan = %v, want [anthropic_key]", got)
	}
	red, names := Redact("k=" + sampleAnthropic)
	if red != "k="+Marker("anthropic_key") || !slices.Equal(names, []string{"anthropic_key"}) {
		t.Fatalf("Redact = %q %v", red, names)
	}
}

func TestScanReturnsNamesOnly(t *testing.T) {
	data := []byte(sampleAWS + " " + sampleStripe)
	got := Scan(data)
	if !slices.Equal(got, []string{"aws_access_key", "stripe_live_key"}) {
		t.Fatalf("Scan = %v", got)
	}
	for _, n := range got {
		if strings.Contains(sampleAWS, n) || strings.Contains(sampleStripe, n) {
			t.Fatalf("name %q leaks part of the match", n)
		}
	}
}

func TestRedactRemovesWholeToken(t *testing.T) {
	for _, s := range []string{sampleAWS, sampleGHP, sampleGHPat, sampleAnthropic, sampleOpenAI, sampleSlack, sampleStripe, samplePrivKey, sampleFly} {
		red, names := Redact("before " + s + " after")
		if len(names) != 1 {
			t.Errorf("Redact fired %v for a %d-byte sample", names, len(s))
			continue
		}
		if want := "before " + Marker(names[0]) + " after"; red != want {
			t.Errorf("Redact = %q, want %q", red, want)
		}
	}
}

func TestSecretReasonUsesLabels(t *testing.T) {
	if got := SecretReason([]string{"github_token"}); got != "secret pattern: GitHub token" {
		t.Fatalf("SecretReason = %q", got)
	}
	if got := SecretReason([]string{"aws_access_key", "fly_token"}); got != "secret pattern: AWS access key, Fly token" {
		t.Fatalf("SecretReason = %q", got)
	}
}
