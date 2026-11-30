# Understudy

When your Fly.io Sprite stops answering, Understudy moves your work to a standby Sprite:
your files, services and Claude Code session.

It saves each Sprite's files to your Box folder every 30 seconds, keeps a standby Sprite
asleep, and steps in when the first one freezes. It never copies your login keys and
never deletes your Sprites. It's a personal agent that runs on its own Sprite.

[demo film: 2 minutes](#demo) · [live demo board](#live-demo-board) · [field trial results](docs/field-trials.md)

## The problem

When a Sprite freezes, everything inside it is stuck with it: unpushed commits, installed
tools, running services and the coding agent's conversation. Its checkpoints are stuck too,
because they belong to that one Sprite and hang when its API calls hang.

- [Sprites becoming non-responsive after usage](https://community.fly.io/t/sprites-becoming-non-responsive-after-usage/27137) ("I also cannot create a new checkpoint")
- [Unreachable sprite hangs indefinitely](https://community.fly.io/t/unreachable-sprite-hangs-indefinitely/27876) ("restore hangs, exec hangs, proxy hangs")
- [Sprite with actual work unresponsive, even checkpoints](https://community.fly.io/t/sprite-with-actual-work-unresponsive-even-checkpoints/28387) ("This happens quite often btw")

## How it works

```mermaid
sequenceDiagram
  participant H as Helper on mason
  participant K as Keeper
  participant J as Jev (TypeSafe)
  participant B as Box
  participant U as mason-understudy
  participant P as Your phone
  H->>B: changed files, every 30 s
  H->>K: heartbeat every 10 s (stops, or "disk writes stalled")
  K->>K: two exec probes fail, 15 s apart
  K->>J: frozen, busy, asleep or platform trouble?
  J-->>K: frozen 93%
  K->>U: wake, restore saves, packages, services, sessions
  K->>P: "mason froze. You're on mason-understudy."
```

1. **You pick a Sprite to watch.** Understudy installs a small helper on it, saves its files
   to your Box folder, and builds a standby Sprite with the same packages and labels. Then it
   lets the standby sleep.
2. **While you work**, the helper saves changed files to Box every 30 seconds and checks
   that the disk still finishes writes.
3. **If the Sprite stops answering**, the keeper confirms it with two failed checks. TypeSafe's
   Jev model says whether it's frozen, busy, asleep or hit by platform trouble, with a
   probability for each. Fixed rules in code decide whether to act, and hard vetoes in code
   override Jev.
4. **Understudy steps in.** It wakes the standby, restores your latest save, reinstalls
   packages, recreates your services and restores your Claude Code and Codex sessions. Then it
   takes a checkpoint of the new Sprite.
5. **Your phone buzzes.** Ollama Cloud drafts a support report in the shape the Fly forum asks
   for. You decide whether to post it. The frozen Sprite is left untouched for Fly support.

Rehearsals restore your saves into a throwaway Sprite on a schedule, so you know they work
before you need them.

Code measures, Jev judges frozen-or-busy, code acts only past fixed thresholds, Ollama writes
the report, and you send it.

## What it uses

| Capability | Sprites feature or connector | Code |
|---|---|---|
| Runs the agent and its board | Sprite Service `keeper` with `--http-port 8080`, public URL with its own sign-in | [cmd/keeper](cmd/keeper), [internal/web](internal/web) |
| Runs the helper on each watched Sprite | Sprite Service `understudy`, filesystem API to install it | [cmd/helper](cmd/helper), [internal/keeper](internal/keeper) |
| Watching, probing, building standbys, stepping in | Sprites API, called directly by the keeper (the platform refuses a connector to its own API) | [internal/sprites](internal/sprites), [internal/gateway](internal/gateway) |
| Saves and restores | **Box connector** | [internal/box](internal/box), [internal/pack](internal/pack), [internal/restore](internal/restore) |
| Frozen or busy? | **TypeSafe connector** (Jev) | [internal/jev](internal/jev), [internal/decide](internal/decide) |
| The support report | **Ollama Cloud connector** | [internal/ollama](internal/ollama), [internal/report](internal/report) |
| Telling you | **Pushover connector** | [internal/pushover](internal/pushover) |
| Posting the report (optional, on your click) | **Discourse connector** | [internal/discourse](internal/discourse) |
| Staying awake only while needed | Tasks API on `/.sprite/api.sock` | [internal/tasks](internal/tasks) |
| Undo after a step-in | Checkpoints | [internal/sprites](internal/sprites) |
| Access control | Labels on Sprites, label policies on connectors | [docs/connectors.md](docs/connectors.md) |

## Field trial results

From live runs on 2026-11-30, on Sprites labelled `understudy-demo` ([all results and misses](docs/field-trials.md)):

- **Step in now:** 12 of 12 steps, 202 files restored with every checksum matching, 99 s end to end.
- **Simulated freeze, automatic step-in:** Jev said frozen 96 %, the vetoes passed, and the step-in took 145 s with 247 files, the latest commit, an uncommitted edit and the Claude session file all on the standby. Detection took 139 s against a 45 s target; the cause is fixed.
- A real "running but hung" freeze didn't reproduce on demand (the forum recipe and a low memory limit both ended in a restart), so the automatic run uses a labelled simulation: heartbeats really stop and the Sprite really reports running; only the keeper's exec probes are made to time out.

## Install and run

1. Create the connectors (Box, TypeSafe, Ollama Cloud, Pushover) as in [docs/connectors.md](docs/connectors.md), or put their keys in `.env` and run `scripts/setup-connectors.sh`.
2. Then:

```bash
sprite create understudy-keeper --label understudy-keeper --label understudy-box --skip-console
sprite exec -s understudy-keeper -- bash -c "curl -fsSL https://raw.githubusercontent.com/winsznx/understudy/main/scripts/install-keeper.sh | bash"
sprite exec -s understudy-keeper --stdin -- bash -c 'umask 077; cat > ~/.understudy/sprites.token' < sprites-token.txt
sprite exec -s understudy-keeper -- understudy login
# open the printed link, then: Watch a Sprite
sprite config update --label understudy-watched --label understudy-box mason   # only if the board asks
```

The install script builds from source on the keeper (there are no release binaries) and
checks the Go download against go.dev's published SHA-256.

## Live demo board

`https://<keeper-url>/demo` shows only Sprites labelled `understudy-demo`, read-only.

## Architecture

See [docs/architecture.md](docs/architecture.md): the keeper, the helper, the standby, the
decision rules, the save format and the step-in state machine.

## Security

- Never copied: `~/.ssh/`, `~/.aws/`, `~/.claude/.credentials.json`, `~/.codex/auth.json`,
  other agents' credential files, `.env` files, keys and more. Every other file up to 5 MiB is
  scanned for secrets before upload. Claude transcripts are saved with secrets removed.
- No third-party key lives in any Sprite; connectors hold them. The keeper alone holds a Sprites token, in a 0600 file, because the platform won't proxy its own API.
- The only Sprites Understudy deletes are its own `understudy-drill-*` rehearsal Sprites,
  enforced in code.

Details, the threat model and what each service receives: [docs/security.md](docs/security.md).

## Limits

- Edits made in the last 30 seconds before a freeze can be lost.
- Running processes and memory don't move. Services restart and agent sessions resume from
  their files.
- Login keys are never copied, so you sign in to Claude (or Codex) once on the new Sprite.
- A Sprite that freezes within about 10 seconds of waking, before its first heartbeat, is
  noticed when you next open the board.
- When the Sprites API itself is down, Understudy waits instead of moving anything.

## Demo

The demo film will be linked here.

## Licence

[MIT](LICENSE)
