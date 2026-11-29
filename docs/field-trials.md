# Field trials

All trials run on Sprites labelled `understudy-demo`, never on real work Sprites. Each
result records the date, helper version, Jev model version, storage driver and region,
with every miss shown. Headline numbers in the README come only from these tables.

**Status: not run yet.** The trials need live Sprites and connectors.

| Trial | What | n | Measured |
|---|---|---|---|
| T1 | Freeze following the 2026-11-13 forum report: fill free memory while 4 threads write and `fsync` (`scripts/freeze-repro`). A writer appends a sequence number every 100 ms to `~/proof/seq.log`. | 20 | Whether it froze, detection time, decision probabilities, step-in time, lost writes, emergency save success, misses |
| T2 | Busy loads that look like freezes: `cargo build --release`, `pnpm install` of a large monorepo, a CPU and IO stress run | 20 | False step-ins (target 0), asks, Jev probabilities |
| T3 | Induced freeze: a low memory limit through the resources policy, then a memory thrash. Labelled "induced". | 10 | Same as T1 |
| T4 | Sleep: an idle Sprite with and without the helper, time from last activity to `warm` | 10 + 10 | Difference (target ≤ 5 s) |
| T5 | Rehearsals at about 50 MB, 500 MB and 2 GB | 10 | Restore time, differences |
