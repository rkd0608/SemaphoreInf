# Plan 25 item 1: admission harness and today's baseline (local) — 2026-11-27

Local only: loopback PostgreSQL 17.11 on the operator Mac, no cloud. This measures today's Go
admission (with plan 24 A4) under pressure, before any plan 25 change. Raw results:
[`plan25-harness-baseline-20261127/`](./plan25-harness-baseline-20261127/) (`c2-…`, `l1-…`,
`f5-…` JSON).

## The harness

The tests are heavy and run only when asked:

```
SEMA_ADMISSION_HARNESS=1 SEMA_TEST_PG=<dsn> go test ./pkg/directory/appdir -run TestPgHarness -v
```

Optional settings: `SEMA_HARNESS_OUT=<dir>` writes JSON; `SEMA_HARNESS_SCALE` scales durations
and client counts; `SEMA_HARNESS_RTT` sets the injected round trip; `SEMA_HARNESS_ENFORCE=1`
turns the P4/P6 gates into failures.

| Test | File | What it does |
| --- | --- | --- |
| C2 | `admission_stress_test.go` | 4 gateways (each its own 10-connection pool, running its real lease loop) and 200 clients admit and release against 2 replicas × 3 slots for 60 s. Phase A has an org quota of 4, so the quota binds; phase B has no quota, so capacity binds. Every 50 ms a single-statement (consistent) snapshot checks: held ≤ capacity, held = live sessions, quota, grant reuse, grantless sessions, orphaned grants. It also counts snapshots where clients wait while a slot is free. |
| L1 | `admission_load_test.go` | Admission through a TCP proxy that adds latency (target 1.3 ms round trip; measured `SELECT 1` p50 1.69 ms), at 1/4/16/64 clients. Two fleet shapes with the same 64 slots (2 × 32 and 32 × 2), with and without the quota path. It samples pool waits, DB transactions/s and `pg_stat_activity` wait events. |
| F5 | `admission_storm_test.go` | One connected session holds the only slot. 0/500/2,000/5,000 clients wait for it on one gateway with the production pool (10 connections) and lease (10 s TTL, renewal bound TTL/3 = 3.33 s). It measures lease-renewal latency on that pool, self-fence, DB transactions/s and pool waits. |

The shared fixture, latency proxy, invariant snapshot and outcome counter are in
`admission_harness_test.go`. Extra serving replicas are cloned in SQL, each on its own live
agent, because a local rollout holds one replica per revision.

## Results

### C2: correctness held, but the line stalls

| Phase | Violating snapshots | Waiting while a slot was free | Admitted/s | Admission p50 / p99 | Outcomes |
| --- | --- | --- | --- | --- | --- |
| Org quota 4 binds | **0** / 599 | **598 / 599** | 13.5 | 990 / 1,054 ms | 418 admitted, 5,229 refused `capacity_busy`, 38 refused quota |
| Capacity binds | **0** / 599 | **599 / 599** | 9.2 | 925 / 985 ms | 286 admitted, 5,579 refused `capacity_busy` |

At the end there were no live sessions, `held` summed to 0, and there were no mismatches.
**P1 and P2 held** under `-race`. But clients were refused "capacity busy" in nearly every
snapshot while slots sat free.

### L1: a convoy when admitters outnumber replicas

Admitted/s, p50 ms, and the share of snapshots where clients waited while a slot was free:

| Fleet (64 slots) | Quota path | 1 client | 4 | 16 | 64 |
| --- | --- | --- | --- | --- | --- |
| 2 × 32 | off | 22/s, 15 ms, 0% | 66/s, 11 ms, 50% | **9/s, 1,790 ms, 100%** | **16/s, 1,979 ms, 100%** |
| 2 × 32 | on | 22/s, 16 ms, 0% | 119/s, 11 ms, 0% | 54/s, 154 ms, 99% | 13/s, 786 ms, 96% |
| 32 × 2 | off | 23/s, 15 ms, 0% | 115/s, 11 ms, 0% | 487/s, 11 ms, 0% | 477/s, 73 ms, 0% |
| 32 × 2 | on | 23/s, 15 ms, 0% | 118/s, 11 ms, 0% | **169/s**, 56 ms, 0% | **167/s**, 230 ms, 0% |

- **Few replicas, many admitters: throughput collapses.** With 2 replicas, 16 clients get
  9 admissions/s with a 1.8 s median, against 487/s and 11 ms for the same capacity spread over
  32 replicas.
- **The quota path caps one org at about 170 admissions/s** (fact 5 predicted ~125/s). Its wait
  events are dominated by `Lock:tuple` (2,359 samples) and `Lock:transactionid` (885) at
  64 clients: the per-org `FOR UPDATE` serialization.
- **Pool:** at 64 clients, mean pool acquire wait reached 34 ms (no quota) and 93 ms (quota),
  with the 10-connection production pool.
- **No `MultiXact*` wait events** appeared at this scale on a local database. That fact (6)
  stays unproven either way until L2 runs on RDS.

### F5: renewal slows and DB load grows with waiters

| Waiters | Renewal p50 / p99 / max | Renewal failures | Fenced | DB tx/s | Pool wait (mean) |
| --- | --- | --- | --- | --- | --- |
| 0 | 1.2 / 5.0 / 5.0 ms | 0 | 0 | 19 | 0.1 ms |
| 500 | 0.7 / 80 / 80 ms | 0 | 0 | 7,883 | 1.6 ms |
| 2,000 | 23 / 661 / 661 ms | 0 | 0 | 13,798 | 111 ms |
| 5,000 | 74 / **1,446** / 1,446 ms | 0 | 0 | **17,147** | 279 ms |

- **P6 is violated today.** Database load grows with the number of *waiting* clients: 19 →
  17,147 transactions/s, all spent on clients who are only waiting.
- **P4 held locally, with shrinking margin.** At 5,000 waiters the renewal p99 is 1.45 s, 43% of
  the 3.33 s budget, on a fast local database. No renewal failed and the gateway never fenced.
  On RDS (network latency, a burstable class) the margin is likely smaller. That is
  **unverified** until L2.
- Every waiter was refused at its own deadline, as expected with the slot held. No
  over-admission at any level.

## Root cause of the convoy (code, confirmed by L1's shape A/B)

1. Concurrent admitters lock the few replica rows `FOR UPDATE … SKIP LOCKED`
   (`pickReplica`). A request that finds every candidate row locked gets **no rows**, and
   `admit` treats that as **no capacity**. It then queues a waiter
   (`queueGrant`, `waitCapacity`), although slots are free.
2. Every later request sees an older waiter ahead (`sqlOlderWaiter`) and queues behind it to
   keep FIFO, even when free slots outnumber the waiters ahead.
3. Waiters retry only on their own 100 ms poll, and each round only the oldest proceeds. The
   line drains at about 10/s per app: L1 measured 9–16/s, C2 9–13.5/s.

So a burst on an app with few replicas (multi-session GPU replicas, a small fleet) turns free
capacity into "capacity busy" refusals. This is a production bug that exists today, independent
of the plan 25 redesign.

## Gates (exit codes)

- `go vet ./pkg/directory/appdir`: 0. The harness tests skip without `SEMA_ADMISSION_HARNESS`.
- C2 (`-race`, job `plan25-c2-full`): 0. L1 and F5 (no race, so timings are not distorted;
  job `plan25-l1-f5-full`): 0. F5 was rerun after fixing the holder (job `plan25-f5-full2`): 0.
  All jobs had cleanup confirmed and were settled.
- **First F5 run discarded:** its holder was never connected, so the gateway's
  abandoned-handshake sweep ended it and freed the slot. The JSON in the evidence directory is
  the corrected rerun. The fix calls `BeginUpstream` and `Connected` for the holder.
