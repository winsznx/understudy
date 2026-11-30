# Field trials

Every trial ran on Sprites labelled `understudy-demo`, never on real work. Each row
gives the date, what ran, the result and every miss. Numbers in the README come only
from this page.

Setup for every run below: org on Fly.io's Free plan, keeper on `understudy-keeper`
(x86_64, Ubuntu 26.04.1, storage driver `sbd`), helper and keeper built from this repo,
Jev `jev-1.14.0` through the TypeSafe connector, saves in Box through the Box connector.

## Live runs, 2026-11-30

| # | What | Result |
|---|---|---|
| 1 | Step in now (manual) on `understudy-demo-1`, 00:25 UTC | 12 of 12 steps done. 202 files restored from save #2, every SHA-256 matched. Git commit and both edits present on the standby. 99 s from start to finish, including the report and watching the new Sprite. Old Sprite: one checkpoint and the `understudy-frozen` label, nothing else. Phone notified. |
| 2 | Simulated freeze on `understudy-demo-1-understudy`, 01:50 UTC (see below) | Understudy stepped in on its own. Helper paused at +12 s. Decision at +139 s: Jev frozen 96 % (busy 4 %), answered in 412 ms. Vetoes passed, method `jev`. Step-in 145 s (01:52:21 to 01:54:46): 247 files from save #6, every SHA-256 matched. The last commit, an uncommitted edit and the Claude session file were all on the standby. Phone notified. Report drafted from the template, because Ollama needs paid credits. |
| 3 | Rehearsal into a drill Sprite, 01:21 UTC | Restored save #2 in 55 s and deleted the drill. Reported 2 git differences. They were a false alarm: it compared against an environment record older than the save. Fixed the same night. |

### Misses in run 2

- Detection took 139 s, against a 45 s target. Two of the probe rounds were held back as
  "platform trouble" because the keeper's own API check paged through every Sprite inside
  a 10 s budget while the API was slow. Fixed: the check is now one request.
- The final step, watching the new Sprite, was skipped. The Sprite had dozed off after its
  restore and missed the first exec. Fixed: it now makes a few tries, as it does when
  waking a standby. The watch was finished by hand.

## Why run 2 is a simulated freeze

The freeze Understudy exists for, where the API says `running` but exec and API calls
hang, is a platform bug that didn't reproduce on demand:

| Attempt | Result |
|---|---|
| The 2026-11-13 forum recipe: fill memory while 4 threads write and `fsync` (`scripts/freeze-repro`), 01:38 UTC | Disk writes stalled (one heartbeat showed a write pending 22 s), then the Sprite restarted and went `cold`. Understudy saw "asleep" and correctly moved nothing. |
| Induced: 256 MB memory limit, then the same workload (T3), 01:29 UTC | Same: restart, then `cold`. No running-but-hung state. |

So the demo uses a labelled simulation, allowed only on demo Sprites
(`understudy simulate-freeze`). The helper is paused for real, so heartbeats really
stop. A Task keeps the Sprite running, so the API really says `running`. Only the
keeper's exec and checkpoint probes for that one Sprite are made to time out, after
their real timeouts. Detection, Jev, the vetoes, the step-in, the restore and the report
all run for real, and every record says "simulated freeze".

## Planned trials still to run

| Trial | What | n | Status |
|---|---|---|---|
| T2 | Busy loads that look like freezes (`cargo build`, `pnpm install`, CPU and IO stress) | 20 | Not run yet |
| T4 | Sleep with and without the helper, time to `warm` | 10 + 10 | Not run yet |
| T5 | Rehearsals at about 50 MB, 500 MB and 2 GB | 10 | Not run yet |
| Repeat of run 2 | Simulated freeze, for a median | 10 | Not run yet |
