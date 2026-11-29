package saveset

import (
	"bytes"
	"regexp"
	"slices"
	"strings"
)

// ScanLimit is the largest file the secret scanner reads. Larger files are
// saved without a scan: they are almost always binaries, archives or data
// sets, and reading them whole would break the helper's memory budget.
const ScanLimit = 5 << 20

// Pattern is one secret the scanner looks for. Name is the stable identifier
// used in redaction markers; Label is what the board shows.
type Pattern struct {
	Name  string
	Label string
	re    *regexp.Regexp
	// needles are literals every match contains. Checking for them first
	// skips the regexp for almost every file, which keeps a base save of a
	// large home folder from spending minutes in the scanner.
	needles []string
	// notPrefix rejects matches that start with this text, so a key that
	// belongs to a more specific pattern is reported once.
	notPrefix string
}

// The F5 AC3 prefixes are extended with a minimum token body. Redaction
// replaces the whole match, so a prefix-only match would leave the secret
// itself in the transcript; the minimum length keeps docs and code that only
// mention a prefix from being skipped.
var patterns = []Pattern{
	{
		Name: "aws_access_key", Label: "AWS access key",
		re:      regexp.MustCompile(`AKIA[0-9A-Z]{16}`),
		needles: []string{"AKIA"},
	},
	{
		Name: "github_token", Label: "GitHub token",
		re:      regexp.MustCompile(`gh[pousr]_[A-Za-z0-9]{36,}|github_pat_[A-Za-z0-9_]{20,}`),
		needles: []string{"ghp_", "gho_", "ghu_", "ghs_", "ghr_", "github_pat_"},
	},
	{
		Name: "anthropic_key", Label: "Anthropic key",
		re:      regexp.MustCompile(`\bsk-ant-[A-Za-z0-9_-]{20,}`),
		needles: []string{"sk-ant-"},
	},
	{
		Name: "openai_key", Label: "OpenAI key",
		re:        regexp.MustCompile(`\bsk-[A-Za-z0-9_-]{40,}`),
		needles:   []string{"sk-"},
		notPrefix: "sk-ant-",
	},
	{
		Name: "slack_token", Label: "Slack token",
		re:      regexp.MustCompile(`\bxox[baprs]-[A-Za-z0-9-]{10,}`),
		needles: []string{"xoxb-", "xoxa-", "xoxp-", "xoxr-", "xoxs-"},
	},
	{
		Name: "stripe_live_key", Label: "Stripe live key",
		re:      regexp.MustCompile(`\bsk_live_[A-Za-z0-9]{16,}`),
		needles: []string{"sk_live_"},
	},
	{
		Name: "private_key_block", Label: "private key block",
		re:      regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY-----(?s:.*?)(?:-----END [A-Z ]*PRIVATE KEY-----|\z)`),
		needles: []string{"PRIVATE KEY-----"},
	},
	{
		Name: "fly_token", Label: "Fly token",
		re:      regexp.MustCompile(`FlyV1 [A-Za-z0-9_,=+/.-]{20,}`),
		needles: []string{"FlyV1 "},
	},
}

// Patterns returns the scanner's patterns in the order they are applied.
func Patterns() []Pattern {
	return append([]Pattern(nil), patterns...)
}

// Label returns the board label for a pattern name, or the name itself when
// it is unknown.
func Label(name string) string {
	for _, p := range patterns {
		if p.Name == name {
			return p.Label
		}
	}
	return name
}

// Scan reports the names of the patterns found in data, in pattern order.
// It never returns the matched text.
func Scan(data []byte) []string {
	var names []string
	for _, p := range patterns {
		if p.matches(data) {
			names = append(names, p.Name)
		}
	}
	return names
}

func (p Pattern) mayMatch(data []byte) bool {
	for _, n := range p.needles {
		if bytes.Contains(data, []byte(n)) {
			return true
		}
	}
	return false
}

func (p Pattern) matches(data []byte) bool {
	if !p.mayMatch(data) {
		return false
	}
	if p.notPrefix == "" {
		return p.re.Match(data)
	}
	for _, loc := range p.re.FindAllIndex(data, -1) {
		if !bytes.HasPrefix(data[loc[0]:], []byte(p.notPrefix)) {
			return true
		}
	}
	return false
}

// Redact replaces every secret in s with a marker naming its pattern and
// returns the names that fired, in pattern order.
func Redact(s string) (string, []string) {
	var names []string
	for _, p := range patterns {
		if !slices.ContainsFunc(p.needles, func(n string) bool { return strings.Contains(s, n) }) {
			continue
		}
		fired := false
		s = p.re.ReplaceAllStringFunc(s, func(m string) string {
			if p.notPrefix != "" && strings.HasPrefix(m, p.notPrefix) {
				return m
			}
			fired = true
			return Marker(p.Name)
		})
		if fired {
			names = append(names, p.Name)
		}
	}
	return s, names
}

// Marker is the text that replaces a redacted secret.
func Marker(name string) string {
	return "[removed by Understudy: " + name + "]"
}

// SecretReason is the Skipped reason for a file that matched names.
func SecretReason(names []string) string {
	labels := make([]string, len(names))
	for i, n := range names {
		labels[i] = Label(n)
	}
	return ReasonSecretPrefix + strings.Join(labels, ", ")
}
