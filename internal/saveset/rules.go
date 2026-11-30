package saveset

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
)

// Skipped reasons, worded as the board shows them.
const (
	ReasonNeverCopy    = "never-copy list"
	ReasonSecretPrefix = "secret pattern: "
	ReasonSocket       = "socket"
	ReasonFIFO         = "fifo"
	ReasonDevice       = "device"
	ReasonSkipFolder   = "skip folder"
	ReasonUnreadable   = "unreadable"
	ReasonTooLong      = "too large to scan"
)

// neverCopyHome is the F5 AC1 list, relative to the home folder. A folder
// entry covers everything below it.
var neverCopyHome = []string{
	".ssh",
	".gnupg",
	".aws",
	".config/gcloud",
	".docker/config.json",
	".netrc",
	".git-credentials",
	".config/gh/hosts.yml",
	".claude/.credentials.json",
	".codex/auth.json",

	// Credential files of the other agents preinstalled on Sprites. These are
	// the likely locations; the real ones are pending live check V-6d.
	".gemini/oauth_creds.json",
	".gemini/google_accounts.json",
	".config/cursor/auth.json",
	".cursor/auth.json",
	".grok/auth.json",
	".config/grok/auth.json",
	".pi/auth.json",
	".antigravity/auth.json",
	".config/antigravity/auth.json",

	// The helper's own folder holds its signing key and index.json. index.json
	// changes after every save, so saving it would make every save cause
	// another one.
	".understudy",
}

// neverCopyAbs is platform-managed and never belongs to the owner.
var neverCopyAbs = []string{"/.sprite"}

// DefaultNeverCopy returns the never-copy paths for home as absolute paths.
// The list is a fresh copy: changing it has no effect on any Set, and Config
// can only add to it.
func DefaultNeverCopy(home string) []string {
	out := make([]string, 0, len(neverCopyHome)+len(neverCopyAbs))
	for _, p := range neverCopyHome {
		out = append(out, filepath.Join(home, p))
	}
	return append(out, neverCopyAbs...)
}

// isNeverCopyName applies the F5 AC1 glob rules, which match a base name at
// any depth: **/.env, **/.env.* except .env.example, *.pem, *.key, id_rsa*,
// id_ed25519*.
func isNeverCopyName(name string) bool {
	switch {
	case name == ".env":
		return true
	case strings.HasPrefix(name, ".env.") && name != ".env.example":
		return true
	case strings.HasSuffix(name, ".pem"), strings.HasSuffix(name, ".key"):
		return true
	case strings.HasPrefix(name, "id_rsa"), strings.HasPrefix(name, "id_ed25519"):
		return true
	}
	return false
}

// skipFolderNames are rebuilt or cached folders skipped at any depth (15.3).
var skipFolderNames = map[string]bool{
	"node_modules": true,
	".venv":        true,
	"venv":         true,
	"__pycache__":  true,
	"target":       true,
	".next":        true,
	".cache":       true,
}

// skipFolderHome are caches skipped only at these places in the home folder.
var skipFolderHome = []string{
	".npm",
	".cache",
	".cargo/registry",
	".rustup",
	".local/share/uv",

	// Coding agents Fly preinstalls on every Sprite (checked on a fresh
	// Sprite, 2026-11-30: 2.4 GB of the 2.6 GB home). The standby has its
	// own copies. Their launchers in ~/.local/bin are skipped too: a saved
	// link to a version folder the standby doesn't have would break
	// `claude --resume` there. Session files and settings are still saved.
	".local/share/claude",
	".local/share/cursor-agent",
	".codex/packages",
	".grok/downloads",
	".grok/bin",
	".pi/agent/bin",
	".local/bin/agy",
	".local/bin/copilot",
	".local/bin/muse",
	".local/bin/claude",
	".local/bin/codex",
	".local/bin/agent",
	".local/bin/cursor-agent",
	".local/bin/gemini",
	".local/bin/grok",
	".local/bin/pi",
}

// preinstalledBinPrefixes are versioned launchers in ~/.local/bin that come
// with every Sprite, such as muse-bin-1.4.14-R7309.1.
var preinstalledBinPrefixes = []string{"muse-bin-"}

// claudeJSONKeys are the only top-level keys of ~/.claude.json that are
// saved (F5 AC2). The rest includes the OAuth session.
var claudeJSONKeys = []string{"mcpServers", "projects"}

// underOrAt reports whether p is dir or lies below it.
func underOrAt(p, dir string) bool {
	return p == dir || strings.HasPrefix(p, dir+string(filepath.Separator))
}

func underAny(p string, dirs []string) bool {
	for _, d := range dirs {
		if underOrAt(p, d) {
			return true
		}
	}
	return false
}

// insideGit reports whether p is a .git folder or below one.
func insideGit(p string) bool {
	sep := string(filepath.Separator)
	return strings.HasSuffix(p, sep+".git") || strings.Contains(p, sep+".git"+sep)
}

// isRepo reports whether dir holds a .git folder. A folder called target or
// dist that is itself a repository is the owner's project, not build output.
func isRepo(dir string) bool {
	_, err := os.Lstat(filepath.Join(dir, ".git"))
	return err == nil
}

// hasBuildScript reports whether dir/package.json defines scripts.build, the
// condition under which a sibling dist/ is build output.
func hasBuildScript(dir string) bool {
	data, err := os.ReadFile(filepath.Join(dir, "package.json"))
	if err != nil {
		return false
	}
	var pkg struct {
		Scripts map[string]string `json:"scripts"`
	}
	if json.Unmarshal(data, &pkg) != nil {
		return false
	}
	return strings.TrimSpace(pkg.Scripts["build"]) != ""
}
