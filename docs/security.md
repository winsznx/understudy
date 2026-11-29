# Security

## What Understudy never does

- **Copy login keys or secret-looking files.** See the never-copy list and the
  secret scanner below.
- **Delete a watched Sprite or a standby.** The only Sprites it deletes are its
  own rehearsal Sprites, named `understudy-drill-*`. The rule lives in
  `internal/sprites` and is unit-tested: a delete for any other name fails
  before a request is made.
- **Delete a save you didn't delete.** Retention only touches
  `/<root>/<sprite>__<id>/saves/` and always keeps the newest base save
  (property-tested in `internal/retention`).
- **Keep a third-party key in a Sprite.** Box, TypeSafe, Ollama Cloud,
  Pushover and Discourse are all reached through connectors, and a gateway
  call made from outside a Sprite gets 401. The one exception is the Sprites
  API itself: the platform refuses a connector pointing at it, so the keeper
  (and only the keeper) holds a Sprites token, in a 0600 file.
- **Post anything for you.** The forum post needs your click and a confirm
  dialog that shows the exact text and destination.

## Never copied

These paths are never saved, and the list can't be shortened in Settings:

- `~/.ssh/`, `~/.gnupg/`, `~/.aws/`, `~/.config/gcloud/`, `~/.docker/config.json`,
  `~/.netrc`, `~/.git-credentials`, `~/.config/gh/hosts.yml`
- `~/.claude/.credentials.json`, `~/.codex/auth.json`, and the credential files
  of the other agents preinstalled on Sprites (Gemini CLI, Antigravity, Cursor,
  Pi, Grok)
- `**/.env`, `**/.env.*` (except `.env.example`), `*.pem`, `*.key`, `id_rsa*`,
  `id_ed25519*`
- `/.sprite/` (managed by the platform)

`~/.claude.json` is copied by allowlist: only `mcpServers` and `projects` are
kept. The rest, including the sign-in session, is dropped.

## Secret scanner

Every other file up to 5 MiB is scanned before upload for AWS access keys,
GitHub tokens, Anthropic keys, OpenAI keys, Slack tokens, Stripe live keys,
private key blocks and Fly tokens. A matching file is skipped and listed on the
Sprite's page under **Never copied**, with the pattern's name and never the
match.

Claude Code and Codex transcripts are scanned the same way. A transcript with a
match is still saved, with each match replaced by
`[removed by Understudy: <pattern>]`, because losing the conversation would
defeat the purpose. The board says when this happened.

If the scanner flags a real source file, you can allow that path in the
Sprite's settings. The board warns you when you do.

## What leaves your Sprites

| Service | What it receives |
|---|---|
| Box (your account) | Your files, minus the never-copy list and scanner hits |
| TypeSafe (Jev) | Signals only: heartbeat ages, memory, load, write latency, probe results. No file contents or paths. |
| Ollama Cloud | The incident record: times, probe results and errors. No file contents. |
| Pushover | Short messages like "mason froze. You're on mason-understudy." |
| Discourse | The report, only when you post it |

## Threat model

| Asset | Threat | Control |
|---|---|---|
| Your code and files | Leak through the keeper's public URL | Every owner route needs a session from a one-time sign-in link. The keeper never serves file contents: files live in Box, and the board links there. `/demo` shows only Sprites labelled `understudy-demo`. |
| Secrets inside watched Sprites | Copied into Box | Never-copy list, secret scanner, transcript redaction. Skipped files are listed by name. |
| Third-party API keys | Stolen from a Sprite | No keys in any Sprite. Calls from outside a Sprite get 401 from the gateway. |
| Watched Sprites | Deleted or broken by Understudy | No code path deletes a non-drill Sprite (unit-tested allowlist). The platform's connector rules can't restrict by HTTP method, so this is enforced in code. |
| The heartbeat channel | Forged heartbeats hide a freeze | Per-Sprite HMAC-SHA256 keys, a 300 s timestamp window, monotonic sequence numbers per helper boot, rate limits. |
| Your keeper session | CSRF, XSS | `SameSite=Strict` cookies, a CSRF token on every change, a strict CSP with no inline script, `html/template` escaping. The report preview is Markdown sanitised with bluemonday's UGC policy. |
| Forum posts | Posting without consent | A confirm dialog with a one-time token valid for 5 minutes. |
| Box contents | Deleted by a retention bug | Retention only deletes under `saves/` and never the newest base. Property-tested. |
| The keeper | Its data is lost | Hourly backups of its database to Box, and `understudy restore-keeper`. |
| The freeze reproduction | Run on a real Sprite | Refuses unless the target carries `understudy-demo` and you pass `--i-understand-this-freezes-the-sprite`. |

## Sign-in

`understudy login` prints a link with a 256-bit random token. It works once,
expires after 10 minutes, and only its SHA-256 hash is stored. The session
cookie is `HttpOnly; Secure; SameSite=Strict` with a 12-hour sliding expiry.

Each helper's HMAC key travels in its Sprite Service's environment, and the
platform shows a service's environment to anyone who can run commands in
that Sprite or read its services (checked 2026-11-29). That's the same
people who can already read the Sprite's files. A step-in strips
Understudy's variables from every service it recreates, and
`restore-keeper` gives every helper a new key.

The keeper's master key (32 random bytes, mode 0600) encrypts each watched
Sprite's HMAC key in the keeper's database. It never leaves the keeper, so a
keeper backup in Box can't be used to forge heartbeats. `restore-keeper` issues
new keys to every helper.

## Logs

Logs are structured JSON on stdout, in `/.sprite/logs/services/<name>.log`.
They never contain file contents, secret matches, HMAC keys, session or sign-in
tokens, or your Pushover user key. Paths are logged only for skipped files.

## Reporting a problem

See [SECURITY.md](../SECURITY.md).
