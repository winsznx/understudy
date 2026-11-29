# Security policy

## Reporting a vulnerability

Please report vulnerabilities privately through GitHub's private vulnerability
reporting: open the repository's **Security** tab and choose **Report a
vulnerability**. Don't open a public issue for a security problem.

You'll get a reply within 72 hours. Include the version (`understudy-helper
version` or the keeper's `/healthz`), what you did, and what happened.

## Scope

In scope: the keeper service and its web routes, the helper, the CLI, the
install script, and the way Understudy handles your files and Sprites.

Out of scope: Fly.io's platform, the Sprites connector gateway, and the
third-party services Understudy calls (Box, TypeSafe, Ollama Cloud, Pushover,
Discourse). Report those to their owners.

## What Understudy promises

- It never copies login keys or files that look like secrets. The rules are in
  [docs/security.md](docs/security.md).
- It never deletes a watched Sprite or a standby. The only Sprites it deletes
  are its own rehearsal Sprites, named `understudy-drill-*`.
- No API key lives in any Sprite. Every third-party call goes through Sprites
  connectors.

A way to break any of these is a vulnerability. Please report it.
