# Security policy

Understudy reads your files and can create, wake and checkpoint Sprites in your org. We
treat a way to misuse that as a vulnerability.

## Reporting a vulnerability

Report it privately through GitHub's private vulnerability reporting:
<https://github.com/winsznx/understudy/security/advisories/new>. You can also open the
repository's Security tab and choose "Report a vulnerability". Please don't open a public
issue, pull request or discussion for a security problem.

Include:

- the version (`understudy version` on the keeper, `understudy-helper version` on a
  watched Sprite, or the keeper's `/healthz`)
- what you did, step by step
- what happened, and what you expected

## What happens next

- You'll get a reply within 72 hours confirming we have the report.
- We'll tell you whether we can reproduce it and how we plan to fix it.
- We aim to ship a fix within 30 days of confirming the problem, and we'll agree a
  disclosure date with you. The advisory is published when the fix is out, or after
  90 days, whichever comes first.
- We credit you in the advisory unless you'd rather stay anonymous.

Only the latest commit on `main` is supported. There are no releases.

## Scope

In scope: the keeper service and its web routes, the helper, the CLI, the install and
setup scripts, and the way Understudy handles your files, your keys and your Sprites.

Out of scope: Fly.io's platform, the Sprites connector gateway, and the third-party
services Understudy calls (Box, TypeSafe, Ollama Cloud, Pushover, Discourse). Report
those to their owners.

## What Understudy promises

A way to break any of these is a vulnerability:

- It never copies login keys or files that look like secrets. The rules are in
  [docs/security.md](docs/security.md).
- It never deletes a watched Sprite or a standby. The only Sprites it deletes are its own
  rehearsal Sprites, named `understudy-drill-*`.
- No third-party API key lives in any Sprite. Box, TypeSafe, Ollama Cloud, Pushover and
  Discourse are reached through Sprites connectors. The keeper holds one Sprites token,
  in a 0600 file on the keeper Sprite.
- Nobody without a sign-in link from `understudy login` can see your board or change
  anything. The public `/demo` board shows only Sprites labelled `understudy-demo`.
