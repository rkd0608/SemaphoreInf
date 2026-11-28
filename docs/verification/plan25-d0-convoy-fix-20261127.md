# Plan 25 D0: the admission convoy fix (local) — 2026-11-27

Local only: loopback PostgreSQL 17.11, no cloud. It fixes the convoy found by the
[harness baseline](./plan25-harness-baseline-20261127.md). Raw results after the fix:
[`plan25-d0-convoy-fix-20261127/`](./plan25-d0-convoy-fix-20261127/).

## Change

1. **Locked is not full** (`pkg/directory/appdir/admit_pipeline.go` `pickWaiting`,
   `sessions.go`). When the `SKIP LOCKED` replica pick returns no row, admission runs one more
   pick in one round trip: `set_config('lock_timeout','200ms',true)`, then the same pick with
   `FOR UPDATE OF r` (no skip), then the timeout is reset. PostgreSQL waits for the admitter
   holding the row to commit, re-checks `held < capacity` on the committed row, and moves on to
   the next candidate if it filled up. With no free slot it returns no row at once, and the
   existing queue path runs. The agent-member lock keeps `SKIP LOCKED`, as its comment requires.
   A `lock_not_available` (55P03) becomes `errReplicasBusy`. The gateway retries that after
   5–20 ms of jitter and **never queues a waiter row for it**, because capacity is not the
   problem.
2. **First come, first served only when scarce** (`behindWaiters`). The older-waiter check now
   counts the waiters ahead. A new arrival queues behind them only when the free slots (a
   lock-free count with the pick's own filter) do not exceed that count. With more free slots
   than waiters, every waiter can still be served, so taking one overtakes nobody. This is one
   extra read, and only when waiters exist.

The warm, uncontended path is unchanged: still 6 round trips (`TestPgGrantAdmissionRoundTrips`).

## Tests written for D0, and shown to fail without it

`pkg/directory/appdir/admission_convoy_test.go`:

- `TestPgLockedReplicaIsBusyNotFull`: another transaction holds the only replica row for 50 ms.
  Admission must succeed in under 500 ms, and a test-local trigger records **every** waiter
  insert, even one deleted again. With D0 disabled it fails: "queued 1 waiter rows".
- `TestPgFirstComeFirstServedOnlyWhenScarce`: with one older waiter and 2 free slots, a newcomer
  is admitted. With 1 free slot it stays in line. With D0 disabled it fails: "2 free slots and
  1 waiter ahead, newcomer refused".

The disabled-fix runs were job `plan25-d0-red2`. The code was restored and verified afterwards.
An earlier attempt (`plan25-d0-red`) failed to compile and tested nothing; it is not counted.

## Harness results, before and after

**L1** (latency proxy, 64 slots), admitted/s and p50:

| Fleet | Quota | Clients | Before | After | Waiting while free, before → after |
| --- | --- | --- | --- | --- | --- |
| 2 × 32 | off | 16 | 9/s, 1,790 ms | **372/s, 17 ms** | 100% → **0%** |
| 2 × 32 | off | 64 | 16/s, 1,979 ms | **353/s, 103 ms** | 100% → **0%** |
| 2 × 32 | on | 16 | 54/s, 154 ms | 190/s, 53 ms | 99% → **0%** |
| 2 × 32 | on | 64 | 13/s, 786 ms | 182/s, 217 ms | 96% → **0%** |
| 32 × 2 | off | 16 / 64 | 487 / 477/s | 482 / 473/s | 0% → 0% (unchanged) |
| 32 × 2 | on | 16 / 64 | 169 / 167/s | 196 / 188/s | 0% → 0% |

**C2** (4 gateways, 200 clients, 6 slots, `-race`):

| Phase | Violations | Admitted/s before → after | Waiting while free |
| --- | --- | --- | --- |
| Org quota 4 | **0** | 13.5 → 43.3 (3.2×) | 598 → 560 of 599 |
| Capacity binds | **0** | 9.2 → 59.7 (6.5×) | 599 → 599 of 599 |

At the end there were no live sessions, `held` was 0 and there were no mismatches.

**F5** (storm) is unchanged, as expected; D0 does not address it. Renewal p99 at 5,000 waiters
was 1,446 → 1,233 ms, and DB load was 17,147 → 16,370 tx/s. Items 2 and 4 address the storm.

## Acceptance against plan 25 item 1b

| Criterion | Result |
| --- | --- |
| P1/P2 hold | ✅ 0 violating snapshots, no leaked slots |
| No waiting while free when capacity does not bind (L1) | ✅ 0% in every cell, from up to 100% |
| C2 capacity phase: 0 waiting-while-free snapshots | ❌ **This criterion was wrong.** C2 runs 200 clients on 6 slots, so real waiters always exist. Each released slot then stays free until a waiter's next 100 ms poll. That is waiter wake-up latency (D4), not the convoy. Throughput rose 6.5×. |
| 2 × 32 within 20% of 32 × 2 (L1) | ❌ **Not met: 77% (16 clients) and 75% (64).** The rest is real row contention. Each admission holds its replica row from pick to commit, 2 round trips through the proxy. Two hot rows therefore cap throughput below 32 spread rows. D1 (one function call, row held for microseconds) is the fix; no D0 tweak removes this. |

The convoy is fixed. The two misses are recorded as open gates for D4 (wake-up) and D1 (lock
hold time); they were not waived.

## Open anomaly (pre-existing, not explained)

In the 10-second L1 cells, a few `Release` calls returned `appdir: member fenced (stale epoch or
lapsed lease)`: 4–21 per high-concurrency cell, before **and** after D0. I suspected the gateway
had self-fenced. A rerun tracking the gateway's epoch and fence state per cell (job
`plan25-fence-probe`, 5-second cells) showed epoch 1 → 1, 0 fenced samples and no `fenced`
outcomes. So the gateway did not rejoin, and the cause is **unidentified**. Next step, with item 2
(liveness): log which fence check fails in `releaseAttachment` (the member `live` check or the
session row lookup).

## Gates (exit codes)

- `go build ./pkg/...`, `go vet ./pkg/directory/appdir`: 0.
- D0 unit tests plus the round-trip test (`-race`, job `plan25-d0-unit`): 0.
- Suite `./pkg/directory/appdir ./pkg/appapi ./pkg/gateway` (`-race`, job `plan25-d0-suite`):
  appdir and gateway 0. appapi 1, with only the known `TestPgHostedArtifactUploadOnMinIO`
  (migration 0073 missing from that fixture).
- Harness after the fix: C2 and the D0 tests (`-race`, job `plan25-d0-c2`) 0; L1 and F5 (job
  `plan25-d0-l1f5`) 0; L1 with fence tracking (job `plan25-fence-probe`) 0. All jobs had cleanup
  confirmed and were settled.
