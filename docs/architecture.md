# Architecture

Understudy has three parts, all Sprites in your Fly.io org:

- **The keeper** (`understudy-keeper`) is a Go service on port 8080 with a SQLite
  database. It serves the landing page, the board and the read-only `/demo` board,
  receives heartbeats, decides when a Sprite is frozen and runs step-ins and rehearsals.
- **The helper** (service `understudy` on each watched Sprite) is a static Go binary. It
  saves changed files to Box every 30 seconds, sends a heartbeat every 10 seconds and
  times a disk write every 5 seconds.
- **The standby** (`<name>-understudy`) is a Sprite built with the same packages and
  labels as the one it covers, then left asleep until it's needed.

```mermaid
flowchart LR
  subgraph Owner
    Phone[(Phone: Pushover)]
    Browser[Browser: board]
  end
  subgraph Fly["Fly.io org"]
    subgraph K["Sprite: understudy-keeper"]
      KS[Keeper service :8080<br/>Go, SQLite]
    end
    subgraph W["Sprite: mason (understudy-watched)"]
      H[Helper service 'understudy']
      Work[Your files, services,<br/>Claude Code]
    end
    subgraph SB["Sprite: mason-understudy (asleep)"]
      R[Helper in restore mode]
    end
    GW[Sprites connector gateway]
    API[Sprites API]
  end
  Box[(Box: /Understudy/...)]
  Jev[TypeSafe Jev]
  Oll[Ollama Cloud]
  PO[Pushover]
  Disc[community.fly.io]

  H -- heartbeat + alarms, HMAC over HTTPS --> KS
  H -- saves --> GW
  KS -- probes, create, exec, services, files, checkpoints<br/>Sprites token --> API
  KS -- Box, Jev, Ollama, Pushover, Discourse --> GW
  R -- download saves --> GW
  GW --> Box
  GW --> Jev
  GW --> Oll
  GW --> PO
  GW --> Disc
  PO --> Phone
  Browser -- HTTPS + session --> KS
```

The keeper reaches the Sprites API directly with a Sprites token, because Fly refuses a
Custom API connector whose base URL is its own API. Every other third-party call goes
through the connector gateway, which holds the credential and checks the calling
Sprite's labels. [connectors.md](connectors.md) has the details.

## Who decides what

Code measures. Jev answers one question, "frozen, busy, asleep, or platform trouble?",
with a probability for each. Code acts only past fixed thresholds, and hard vetoes in
code overrule Jev:

- never move if any exec probe answered in the last 20 s
- never move if the API says the Sprite is `warm` or `cold`
- never move during platform trouble, meaning the Sprites API itself is failing or two or
  more watched Sprites fail probes at once
- never move without at least 2 failed exec probes 15 s apart
- never move without at least one complete save

With no veto, p(frozen) of 0.85 or more steps in on its own. From 0.50 to 0.85, or when
the Sprite is set to "Ask me first", Understudy asks you on your phone. Below 0.50 it
keeps watching. If Jev can't be reached, a fixed rule decides and the board says so. It
needs at least 3 failed exec probes spanning 45 s, more than 60 s without a heartbeat,
and either stalled disk writes or no heartbeat at all. An automatic
step-in that fails isn't retried on its own for an hour. You can still press Step in now.

Ollama writes the report. Code checks the draft against the incident record and adds
any fact the draft left out. Without Ollama, the report comes from a template built from
the same record and is labelled "drafted from a template". You decide whether to post it.

## Saves

The first save is a full copy, the base save: a tar stream, zstd-compressed, split into
parts and uploaded to Box. After that, every 30 seconds, the helper uploads only what
changed (a delta save) plus a list of deletions. Every save starts with
`manifest.json`, which lists each file's size, mode, time and SHA-256. The helper builds
saves in memory and never writes to the watched Sprite's disk while doing it, so it keeps
working when the disk has stopped completing writes.

A new base save runs every 6 hours of awake time or after 1 GiB of deltas. Retention
keeps the two newest bases and every delta after the older one. The Box connector
refuses deletes, so in practice retention keeps every save and tells you once which
`base-*` folders you can delete in Box yourself.

```
/Understudy/
  _keeper/state-2026-11-28T14-00-00Z.sqlite
  mason__a04a04b4/
    index.json            every save: seq, kind, base, parts, SHA-256
    STATE.md              last save, file count, repos with unpushed commits
    env/manifest-000007.json
    saves/base-00000001/part-001.tar.zst
    saves/00000002.tar.zst
    incidents/2026-11-28T14-02-19Z/INCIDENT.md
```

`STATE.md` and the incident reports are plain files in your Box account, so you can read
them on your phone even while Fly is having trouble.

## Step-in

A step-in is a persisted state machine. Each step is written to the database before it
starts and after it ends, and every step is idempotent, so a keeper restart resumes where
it stopped:

`confirm → last_checkpoint_old → wake_standby → restore_files → packages →
services → sessions → checkpoint_new → rebuilds_started → notify → report →
watch_new → done`

Restore applies the newest base, then each delta in order, checking every file's
SHA-256. It refuses to restore past a gap in sequence numbers and reports the last save
it applied instead. The old Sprite gets one last checkpoint attempt and the
`understudy-frozen` label. Nothing else touches it.

## Rehearsals

A rehearsal restores the latest saves into a new Sprite named `understudy-drill-*` with
the same restore code a step-in uses. It checks that the files, the Claude Code sessions
folder and a test service came through, reports the time taken and any differences, and
deletes the drill. These are the only Sprites Understudy ever deletes.

## Simulated freezes

A real freeze, where the API says `running` but exec and API calls hang, is a platform
bug that doesn't reproduce on demand. `understudy simulate-freeze <sprite>` runs only on
Sprites labelled `understudy-demo`. It pauses the helper for real, so heartbeats stop,
and holds the Sprite awake with a Task, so the API really says `running`. Only the
keeper's exec and checkpoint probes for that Sprite are faked: each waits its real
timeout, then reports `timed out ... (simulated freeze)`. Detection, Jev, the vetoes, the
step-in, the restore and the report all run for real, and every record says
"simulated freeze".

## Keeping Sprites asleep

The helper only runs while its Sprite is awake, and outbound heartbeats don't wake
anything. The keeper wakes when a heartbeat arrives. Each accepted heartbeat holds the
keeper awake with a Sprites Task (`watch`, 2-minute expiry), and running work (an
evaluation, step-in, rehearsal or standby build) renews it every 60 s. When neither
applies, the keeper deletes the task and can sleep.

The keeper backs up its database to Box every hour, and `understudy restore-keeper`
brings the newest backup back.

## Code layout

| Package | Job |
|---|---|
| `cmd/keeper`, `cmd/helper`, `cmd/understudy` | The keeper service, the helper and the CLI |
| `internal/keeper` | The agent: heartbeat intake, the monitor, standbys, step-ins, rehearsals, housekeeping, simulated freezes |
| `internal/gateway` | The one HTTP client for connector calls and the direct Sprites API calls, with discovery, timeouts and retries |
| `internal/sprites` | Typed Sprites API calls, probes, and the delete allowlist |
| `internal/box` | Box folders, uploads, versions and downloads |
| `internal/jev`, `internal/ollama`, `internal/pushover`, `internal/discourse` | The other connectors |
| `internal/tasks` | The Tasks API on `/.sprite/api.sock` |
| `internal/decide` | Heartbeat states, thresholds, vetoes and the fallback rule |
| `internal/stepin` | The step-in state machine runner |
| `internal/retention` | Which saves to prune, gap detection, when to start a new base |
| `internal/report` | The incident record, report validation and the template |
| `internal/store` | SQLite schema, migrations, queries and backups |
| `internal/saveset`, `internal/pack`, `internal/restore` | What gets saved, packing saves, restoring them |
| `internal/watch`, `internal/probe`, `internal/beat`, `internal/envscan` | The helper's file watcher, probes, heartbeats and environment record |
| `internal/proto` | Wire types and signing shared by keeper and helper |
| `internal/web`, `internal/view`, `internal/copy` | Screens and routes, the data behind them, and every user-facing sentence |
| `internal/control` | The keeper's local socket that the CLI talks to |
| `internal/config` | Settings from the environment |
