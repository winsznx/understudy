# Architecture

Understudy has three parts, all on Sprites in your Fly.io org:

- **The keeper** (`understudy-keeper`), a Go service on port 8080 with a SQLite
  database. It serves the board, receives heartbeats, decides when a Sprite is
  frozen and runs step-ins and rehearsals.
- **The helper** (service `understudy` on each watched Sprite), a static Go
  binary. It saves changed files to Box every 30 seconds, sends a heartbeat
  every 10 seconds and times a disk write every 5 seconds.
- **The standby** (`<name>-understudy`), a Sprite built with the same packages
  and labels, then left asleep until it's needed.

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
  KS -- probes, create, exec, services, fs, checkpoint --> GW
  R -- download saves --> GW
  GW --> API
  GW --> Box
  GW --> Jev
  GW --> Oll
  GW --> PO
  GW --> Disc
  PO --> Phone
  Browser -- HTTPS + session --> KS
```

## Who decides what

Code measures. Jev answers one question, "frozen, busy, asleep, or platform
trouble?", with a probability for each. Code acts only past fixed thresholds,
and hard vetoes in code override Jev:

- never move if any exec probe succeeded in the last 20 s;
- never move if the API says the Sprite is `warm` or `cold`;
- never move during platform trouble;
- never move without at least 2 failed exec probes 15 s apart;
- never move without at least one complete save.

With no veto, p(frozen) ≥ 0.85 steps in on its own; 0.50 to 0.85 (or "Ask me
first") asks you on your phone; below 0.50 keeps watching. If Jev can't be
reached, a fixed rule decides and the board says so. Ollama writes the report.
You send it.

## Saves

The first save is a full copy (a base save): a tar stream, zstd-compressed,
split into parts and uploaded to Box. After that, every 30 seconds, the helper
uploads only what changed (a delta save) plus a list of deletions. Every save
starts with `manifest.json`, which lists each file's size, mode, time and
SHA-256. The helper builds saves in memory and never writes to the watched
Sprite's disk while doing it, so it keeps working when the disk has stopped
completing writes.

A new base save runs every 6 hours of awake time or after 1 GiB of deltas.
Retention keeps the two newest bases and every delta after the older one.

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

## Step-in

A step-in is a persisted state machine. Each step is written to the database
before it starts and after it ends, and every step is idempotent, so a keeper
restart resumes where it stopped:

`confirm → last_checkpoint_old → wake_standby → restore_files → packages →
services → sessions → checkpoint_new → rebuilds_started → notify → report →
watch_new → done`

Restore applies the newest base, then each delta in order, checking every
file's SHA-256. It refuses to restore past a gap in sequence numbers and
reports the last save it applied instead.

## Keeping Sprites asleep

The helper only runs while its Sprite is awake, and outbound heartbeats don't
wake anything. The keeper wakes when a heartbeat arrives. It holds itself
awake with a Sprites Task (`PUT /v1/tasks/watch`, 2-minute expiry) only while
a heartbeat is late, a decision is being made, or a step-in, rehearsal or
standby build is running. Otherwise it releases the task and sleeps.

## Code layout

| Package | Responsibility |
|---|---|
| `internal/gateway` | The one HTTP client for connector calls, with discovery, timeouts and retries |
| `internal/sprites` | Typed Sprites API calls, and the delete allowlist |
| `internal/box` | Box folders, uploads, versions, downloads, retention deletes |
| `internal/jev`, `internal/ollama`, `internal/pushover`, `internal/discourse` | The other connectors |
| `internal/tasks` | The Tasks API on `/.sprite/api.sock` |
| `internal/store` | SQLite schema, migrations, queries, online backup |
| `internal/decide` | Heartbeat states, rules, vetoes, the Jev call and the fallback rule |
| `internal/stepin`, `internal/standby`, `internal/rehearse` | Step-in, standby builds and rehearsals |
| `internal/report` | The incident record, report validation and the template |
| `internal/web` | Screens, SSE, sign-in, CSRF, rate limits, security headers |
| `internal/saveset`, `internal/pack`, `internal/restore` | What gets saved, packing saves, restoring them |
| `internal/watch`, `internal/probe`, `internal/beat`, `internal/envscan` | The helper's file watcher, probes, heartbeats and environment manifest |
| `cmd/keeper`, `cmd/helper`, `cmd/understudy` | The binaries |
