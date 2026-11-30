# Security

Understudy reads the files on your Sprites and can create, wake and checkpoint Sprites in
your org. This page says what it copies, what it holds, what leaves your Sprites and how
each risk is handled. To report a problem, see [SECURITY.md](../SECURITY.md).

## What Understudy never does

- It never copies login keys or secret-looking files. See the never-copy list and the
  secret scanner below.
- It never deletes a watched Sprite or a standby. The only Sprites it deletes are its own
  rehearsal Sprites, named `understudy-drill-*`. The rule lives in `internal/sprites`
  and is unit-tested: a delete for any other name fails before a request is made.
- It never deletes a save you didn't delete. Retention only targets
  `/<root>/<sprite>__<id>/saves/` and always keeps the newest base save
  (property-tested in `internal/retention`). The Box connector refuses deletes anyway,
  so today every save stays in Box and the board tells you what you can remove.
- It keeps no third-party key in any Sprite. Box, TypeSafe, Ollama Cloud, Pushover and
  Discourse are reached through Sprites connectors, and a gateway call made from outside
  a Sprite gets 401.
- It never posts anything for you. The forum post needs your click and a confirm dialog
  that shows the exact text and destination.

## The Sprites token

Fly refuses a Custom API connector whose base URL is the Sprites API, so the keeper calls
`https://api.sprites.dev` directly with a Sprites token for your org. The token lives in
`/home/sprite/.understudy/sprites.token`, mode 0600, on the keeper Sprite only. It isn't
in the keeper service's environment, because a service's environment is readable
through the Sprites API.

The token can call every Sprites API path, including delete. That's why the no-delete
rule is enforced in code: the only delete call refuses any name that doesn't start with
`understudy-drill-`. Anyone who can run commands on the keeper Sprite can read the token.
In practice that means members of your Fly org, who could already manage your Sprites.

## Never copied

These paths are never saved, and the list can't be shortened in Settings:

- `~/.ssh/`, `~/.gnupg/`, `~/.aws/`, `~/.config/gcloud/`, `~/.docker/config.json`,
  `~/.netrc`, `~/.git-credentials`, `~/.config/gh/hosts.yml`
- `~/.claude/.credentials.json`, `~/.codex/auth.json`, and the credential files of the
  other agents preinstalled on Sprites (Gemini CLI, Antigravity, Cursor, Pi, Grok)
- `**/.env`, `**/.env.*` (except `.env.example`), `*.pem`, `*.key`, `id_rsa*`,
  `id_ed25519*`
- `/.sprite/`, which the platform manages

`~/.claude.json` is copied by allowlist. Only `mcpServers` and `projects` are kept. The
rest, including the sign-in session, is dropped.

## Secret scanner

Every other file up to 5 MiB is scanned before upload for AWS access keys, GitHub
tokens, Anthropic keys, OpenAI keys, Slack tokens, Stripe live keys, private key blocks
and Fly tokens. A matching file is skipped and listed on the Sprite's page under Never
copied, with the pattern's name and never the match.

Files over 5 MiB are saved without a scan. They are almost always binaries, archives or
data sets, and reading them whole would break the helper's memory budget.

Claude Code and Codex transcripts are scanned the same way. A transcript with a match is
still saved, with each match replaced by `[removed by Understudy: <pattern>]`, because
losing the conversation would defeat the purpose. The board says when this happened.

If the scanner flags a real source file, you can allow that path in the Sprite's
settings. The board warns you when you do.

## What leaves your Sprites

| Service | What it receives |
|---|---|
| Box (your account) | Your files, minus the never-copy list and scanner hits |
| TypeSafe (Jev) | Signals only: heartbeat ages, memory, load, write latency, probe results. No file contents or paths. |
| Ollama Cloud | The incident record: times, probe results and errors. No file contents. |
| Pushover | Short messages like "mason froze. You're on mason-understudy." |
| Discourse | The report, only when you post it |

## Public pages

The keeper's URL is public because it has its own sign-in. Without a session it serves
two pages. The landing page explains Understudy and shows a live strip of demo Sprites.
`/demo` is a read-only board of Sprites labelled `understudy-demo`. Neither shows any
other Sprite, and the keeper never serves file contents to anyone.

## Threat model

| Asset | Threat | Control |
|---|---|---|
| Your code and files | Leak through the keeper's public URL | Every owner route needs a session from a one-time sign-in link. The keeper never serves file contents: files live in Box, and the board links there. `/demo` and the landing page show only Sprites labelled `understudy-demo`. |
| Secrets inside watched Sprites | Copied into Box | Never-copy list, secret scanner, transcript redaction. Skipped files are listed by name. |
| Third-party API keys | Stolen from a Sprite | No keys in any Sprite. Calls from outside a Sprite get 401 from the gateway. |
| The Sprites token | Read or misused | A 0600 file on the keeper only, never in service env, logs or backups. Deletes are limited in code to `understudy-drill-*`. |
| Watched Sprites | Deleted or broken by Understudy | No code path deletes a non-drill Sprite (unit-tested allowlist). Connector access policies can't restrict by HTTP method, so this is enforced in code. |
| The heartbeat channel | Forged heartbeats hide a freeze | Per-Sprite HMAC-SHA256 keys, a 300 s timestamp window, monotonic sequence numbers per helper boot, rate limits. |
| Your keeper session | CSRF, XSS | `SameSite=Strict` cookies, a CSRF token on every change, a strict CSP with no inline script, `html/template` escaping. The report preview is Markdown sanitised with bluemonday's UGC policy. |
| Forum posts | Posting without consent | A confirm dialog with a one-time token valid for 5 minutes. |
| Box contents | Deleted by a retention bug | Retention only deletes under `saves/` and never the newest base. Property-tested. The Box connector refuses deletes today. |
| The keeper | Its data is lost | Hourly backups of its database to Box, and `understudy restore-keeper`. |
| Freeze tools | Run on a real Sprite | `scripts/freeze-repro` refuses unless the target carries `understudy-demo` and you pass `--i-understand-this-freezes-the-sprite`. `understudy simulate-freeze` refuses any Sprite without `understudy-demo` and needs `--i-understand-this-is-a-simulated-freeze`. |

## Sign-in

`understudy login` prints a link with a 256-bit random token. It works once, expires
after 10 minutes, and only its SHA-256 hash is stored. The session cookie is
`HttpOnly; Secure; SameSite=Strict` with a 12-hour sliding expiry.

Each helper's HMAC key travels in its Sprite Service's environment, and the platform
shows a service's environment to anyone who can run commands in that Sprite or read its
services. Those are the same people who can already read the Sprite's files. A step-in
strips Understudy's variables from every service it recreates, and `restore-keeper`
gives every helper a new key.

The keeper's master key (32 random bytes, mode 0600) encrypts each watched Sprite's HMAC
key in the keeper's database. It never leaves the keeper, so a keeper backup in Box
can't be used to forge heartbeats.

## Logs

Logs are structured JSON on stdout, in `/.sprite/logs/services/<name>.log`. They never
contain file contents, secret matches, HMAC keys, the Sprites token, session or sign-in
tokens, or your Pushover user key. Paths are logged only for skipped files.
