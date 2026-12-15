# Plan 25 — Production admission: one round trip, safe under pressure

## Completion status

- [ ] Implementation Done
- [ ] Environment Testing Done

Implementation has an opt-in ordinary-grant D1 candidate; full D1 equivalence/qualification
and remaining database maintenance work are open. D6 freeze/runtime/readback is built locally (2026-12-08), with hosted proof
open. Environment testing remains pending for the full local gates and
hosted L2. The bounded local admission proof is recorded in [Plan 28 verification](../verification/plan28-admission-rollout-20261130.md).

**December 14 post-M0 update.** A versioned SQL candidate now implements ordinary organization
grant admission behind explicit `--admission function` / frozen `admission_mode`. Warm local
calls fell from6 directory round trips to1. The Go default and WebRTC/resident fallback remain.
[ADR-139](../adr/0139-versioned-grant-admission-function.md) is the proposed contract;
[local results and open promotion gates](../verification/post-m0-admission-20261214.md) retain
M0's hosted failures. D1 is not fully qualified; no default flip or hosted pass is implied.

Status: **accepted order** (user, 2026-11-27). Item 1 (the harness) is built and has measured
today's admission ([baseline](../verification/plan25-harness-baseline-20261127.md)). It found a
convoy bug that now comes first (item 1b). It follows plan 24 A4 (6 round
trips, [evidence](../verification/plan24-a4-admission-roundtrips-20261127.md)) and replaces the
"collapse into one round trip" line of plan 24 A4. An ADR (§8) must be accepted before code
lands.

## 1. What "production-ready" means here

Admission must stay **correct** and **available** at saturation, during bursts, and through
database failover, lock stalls and gateway loss. It must also be fast when nothing is wrong.
Every target below has a test in §6 that proves or refutes it:

| # | Property | Target |
| --- | --- | --- |
| P1 | No over-admission | `held ≤ capacity` on every replica and org/app quotas never exceeded, at any concurrency, including across gateways |
| P2 | Grants are single-use | one grant → at most one session, including across retries and ambiguous commits |
| P3 | Fair line | grant waiters are admitted in arrival order (per app), within one poll interval |
| P4 | Liveness is never starved | gateway and agent lease renewal is never delayed by admission load; no self-fence caused by load |
| P5 | Bounded waiting | no admission waits on a lock longer than `lock_timeout`; a stuck lock produces fast, typed refusals, not hung sessions |
| P6 | Graceful overload | past capacity, the gateway sheds with a typed refusal and `Retry-After`, and DB load stays flat instead of growing with waiting clients |
| P7 | Failover | an RDS failover costs about its own duration plus ADR-116's ~15 s, with no P1/P2 violation and no stuck sessions afterwards |
| P8 | Latency | warm admission ≤ 2 directory round trips; p50 < 5 ms and p99 < 15 ms in-region at the benchmark's target load |

P8 is the plan 24 target. P1–P7 come first: a fast admission that over-admits or falls over is
worse than a slow one.

## 2. Facts from the current code (2026-11-27)

These are read from the code, not measured under load unless marked.

1. **Round trips:** 6 for a warm granted admission (traced): grant lookup, BEGIN, pre-pick
   batch, replica pick, write batch, COMMIT.
2. **No timeouts on the database side.** There is no `statement_timeout`, `lock_timeout` or
   `idle_in_transaction_session_timeout` anywhere in `pkg`, `cmd` or `infra/migrations`. A row
   lock held by a hung transaction (a stuck migration, a gateway paused mid-transaction) makes
   every admission behind it wait until the client's own deadline.
3. **Waiting is polling.** A waiting session reruns the full admission transaction every
   100 ms (`gateway.go`, quota wait and capacity wait). The grant path also upserts its waiter
   row each attempt, and the waiter trigger writes an event on insert and delete. So database
   load grows linearly with the number of *waiting* clients: 1,000 waiters on one gateway means
   ~10,000 transactions/s, each taking grant and (with limits) quota locks. This is the
   thundering-herd risk.
4. **One pool for everything.** The gateway's lease renewal, sweeps, probes and admissions share
   one `pgpool` (≥ 10 connections, ADR-116). If admissions occupy every connection, renewal waits
   for a slot. If it waits past the lease TTL, the gateway fences itself and **closes every
   session it holds** (`keepLease`/`Run`). The mechanism is in the code; whether real load
   triggers it is **unverified**.
5. **Per-org serialization.** With session limits, every admission of that org takes
   `FOR UPDATE` on its `app_org_session_limits` rows. One org's admissions therefore run one at a
   time, at a throughput of about 1 / (transaction duration). At 6 round trips (~8 ms) that is
   roughly 125 admissions/s per limited org. Orgs without limits do not serialize.
6. **Hot share locks.** Every admission takes `FOR SHARE` on the same few rows: its gateway's
   `app_members` row, the org row and the app's `app_registry` row. Many concurrent share lockers
   on one row make PostgreSQL create MultiXacts, a known contention point at high concurrency
   (`MultiXact*` wait events). **Unmeasured here.**
7. **Writes per admission:** the slot (`app_replicas.held`), the session insert plus its update,
   the grant, the waiter delete, and 1–2 `app_events` rows from triggers (plus a timeline row on
   `held` 0→1). There is no `NOTIFY` on the commit path. Hot tables have no fillfactor or
   autovacuum tuning. `app_replicas` rows are updated on every admission and release.
8. **Ambiguous commits are recovered** (`committedGrantClaim`). That path must survive the
   redesign.
9. **The bench database is burstable** (`db.t4g.medium`). Credit exhaustion changes latency
   mid-run, which breaks fairness rule 4 (plan 23). Production must not be burstable.

### Measured baseline (item 1, local, 2026-11-27)

- **P1/P2 held**: 0 violating snapshots in 1,198 under 4 gateways × 200 clients, and no leaked
  slots.
- **Convoy (new, the worst finding):** when concurrent admitters outnumber replicas, a request
  that finds every candidate row locked (`SKIP LOCKED`) is treated as "no capacity" and queued.
  Every later request then queues behind it for FIFO, and the line drains at about 10/s per app
  on the 100 ms poll. Measured: 2 × 32 slots at 16 clients gives 9 admitted/s with a 1.8 s
  median, against 487/s and 11 ms on 32 × 2. In C2, clients waited while slots were free in
  598–599 of 599 snapshots.
- **Per-org quota cap: about 170 admissions/s** (`Lock:tuple` waits dominate).
- **P6 violated:** DB load grows with waiting clients, 19 → 17,147 transactions/s at 5,000
  waiters.
- **P4 held locally with shrinking margin:** renewal p99 was 1.45 s of the 3.33 s budget at
  5,000 waiters. On RDS this is unverified.
- No `MultiXact*` waits locally; that stays open for L2.

## 3. Failure modes to design against

| Failure | Today | Risk |
| --- | --- | --- |
| Burst of N clients for a full app | N×10 tx/s polling, waiter upserts, quota locks | DB saturation, pool exhaustion → P4 self-fence |
| One org with limits floods | serialized at ~125/s; others share the pool | head-of-line blocking for other orgs on that gateway |
| Lock stall (migration, hung tx) | admissions wait to client deadline | all admissions stuck; pool exhausted; P4 |
| RDS failover | ADR-116 bounds it ~15 s + failover | in-flight admissions fail; retry storm when DB returns |
| Gateway dies mid-admission | lease sweep settles sessions | ambiguous commit; must not leak `held` (P1) |
| Revision change during load | `errRevisionChanged` loop, cache drop | correct; check it does not thrash |
| Many gateways × same app | share-lock MultiXacts on registry/org rows | latency cliff (unmeasured) |
| Table bloat on hot rows | default autovacuum | slow pick/updates over hours |
| **Admitters outnumber replicas (measured)** | locked candidate rows read as "no capacity"; FIFO queues everyone behind one 100 ms poller | free capacity refused as `capacity_busy`; ~10 admissions/s per app |

## 4. Design

### D0. Free capacity is never turned into waiting (fixes the convoy)

1. **"All candidates locked" is not "no capacity".** When the pick returns no row, the same
   transaction runs a lock-free `EXISTS` for a ready, admittable replica with `held < capacity`.
   If one exists, the rows were only busy: the admission retries the pick at once (a few
   attempts with 1–5 ms jittered backoff) instead of queueing.
2. **FIFO only when capacity is scarce.** A new arrival defers to older waiters only when the
   free slots do not exceed the live waiters ahead of it. With more free slots than waiters,
   nobody needs to wait, and fairness is unaffected because every waiter can be served too.
3. **Waiters are woken, not just polled.** Covered by D4. Until then, the poll interval bounds
   how fast a real line drains.

The C2 and L1 runs are the acceptance tests. Clients waiting while a slot is free must be 0 in
the capacity phase. 2 × 32 at 16/64 clients must reach the throughput of 32 × 2 within 20%,
with P1/P2 still holding.

### D1. Admission is one database function call

`sema_admit_v1(...)` is a PL/pgSQL function. It runs the existing admission rules in the existing
order, with the existing locks, and returns one typed outcome row: `admitted` with the lease
fields, `wait_capacity`, `wait_quota`, `queue_full`, `revision_changed`, `unavailable`,
`paused`, `suspended`, `grant_invalid` or `fenced`.

- **One round trip, in autocommit.** The call is the whole transaction: no BEGIN or COMMIT round
  trips, and the grant lookup folds in (the tenant comes from the grant row). Warm admission
  becomes 1 round trip; with the revision-changed retry, rarely 2.
- **Checks fail on the server, not in Go.** Every check Go does today after a statement (for
  example "exactly one grant row consumed") becomes a `RAISE` with a project SQLSTATE inside the
  function. So nothing is ever committed after a failed check. This is why pipelining `COMMIT`
  from Go was unsafe, and why it is safe here.
- **The snapshot rule is kept.** In a `VOLATILE` PL/pgSQL function under READ COMMITTED, each SQL
  statement takes a fresh snapshot. The held count therefore still runs after the quota lock and
  sees a concurrent admitter's committed session. **Not a single CTE**: one statement has one
  snapshot and could over-admit (P1).
- **The replica pick keeps `FOR UPDATE … SKIP LOCKED`**, taken only after every refusal check, as
  now.
- **Lock order is written into the function header and asserted by a test:** member → org →
  registry → revision state → grant → quota rows (org then app) → replica + agent member. Every
  other writer of these rows must follow the same order. §6 C4 audits them.
- **Waiting stays in Go.** The function never sleeps. The queue and wait policy (D4) remains
  in Go, where deadlines and cancellation live.
- **Ambiguous commit.** If the call's result is lost (connection reset after send), Go keeps
  today's `committedGrantClaim` recovery read. The function is otherwise idempotent per
  `(grant, request id)`: a repeat call with the same request ID returns the already-admitted
  session instead of consuming twice. That closes P2 for retries too.
- **Versioned and side by side.** Migrations add `sema_admit_v1`; later changes add
  `sema_admit_v2` and never replace a version in place, so old and new gateways can run during
  a rolling deploy. The old function is dropped one release later.
- **Stage timing survives.** The function returns its own per-stage microsecond timings (locks,
  pick, writes) via `clock_timestamp()`. The A1 `admission` stage keeps its breakdown.

### D2. Every admission has a time limit inside the database

At the top of the function, `SET LOCAL lock_timeout = '500ms'` and `SET LOCAL statement_timeout
= '2s'` (both configurable). A lock stall then becomes a fast `lock_timeout` refusal, mapped to a
typed retryable outcome (P5). The service roles also get `idle_in_transaction_session_timeout =
'10s'`, so a stuck client cannot hold row locks indefinitely. These values are starting points,
to be tuned from the D7 load test.

### D3. Liveness gets its own connections; admission gets a budget

- **Two pools per gateway:** a small liveness pool (2 connections) for lease renewal and fencing
  only, and the main pool for everything else. Renewal can never queue behind admissions (P4).
  The same split applies to the agent.
- **Admission concurrency limit:** at most K concurrent admission calls per gateway (start at
  pool size minus 2). Beyond that, admissions wait in an in-memory queue bounded by the client
  deadline, not the database.
- **Shed early:** when the in-memory queue exceeds its bound, or the database answers
  `lock_timeout` or connection errors repeatedly, the gateway refuses new admissions with a
  typed `overloaded` refusal and `Retry-After`, instead of adding load (P6). A circuit breaker
  (closed → open on error rate → half-open probe) keeps a failing database from being hammered
  during failover (P7).

### D4. Waiting clients are woken by the event, not by polling

Today each waiting session reruns the full admission transaction every 100 ms. That bounds wake-up
latency at 100 ms, but database load grows with every waiter (F5: 17,147 tx/s at 5,000 waiters),
and a freed slot sits idle until some waiter's next poll (C2). Decision (user, 2026-11-27): wake
on the event, using PostgreSQL `LISTEN/NOTIFY` first and Redis pub/sub as the fallback.

**Signal: `NOTIFY app_capacity, '<app>'`.** It is sent inside the transaction that frees or adds
capacity, so it is delivered only if that transaction commits: no wake-up for a rolled-back
change, none lost between commit and publish. The capacity-arrival events are:
- a session release on a reuse app (`held` decreases on a replica that stays `ready`);
- a replica becoming `ready` (`starting → ready`, and `recycling → ready` after a recycle; for
  restart-after-session apps such as voice, this is the event that matters);
- a quota raised or cleared, and a serving revision change.

The admission commit itself never notifies: admissions take capacity, they don't free it.

**Receiver: one `LISTEN` connection per gateway,** held outside the admission pool (on item 2's
liveness pool), so a busy admission pool can never delay it. On a notification for an app, the
gateway wakes that app's poller.

**One poller per (gateway, app), waking one waiter.** Waiting sessions register in gateway memory.
On a wake, the poller tries admission for its **oldest** local waiter only, so N waiters do not
race for one slot (no thundering herd). If it succeeds and the pre-check still shows free
capacity, it tries the next oldest. The global FIFO across gateways stays in `app_waiters`, with
D0's scarce-only rule. Database load becomes proportional to capacity events, not to waiters.

**Cheap pre-check:** before calling admission, the poller runs a lock-free `EXISTS` over
`app_replicas_admit_idx` (a ready, admittable replica with `held < capacity`).

**Safety poll, slow:** every 1–2 s with jitter, the poller also checks without a wake-up. This
covers lost notifications (a dropped `LISTEN` connection loses whatever was sent meanwhile; on
reconnect the poller checks at once), changes that free capacity without notifying, and any
missed event type.

**Known risk, measured before relying on it:** a transaction that sent `NOTIFY` takes a
database-wide lock at commit, to keep the notification queue in commit order. At high commit
rates this is a documented scaling limit. Here only capacity-arrival events notify, about one per
session end or recycle, never per admission. The L1 and F5 harness measures the commit-lock waits
at target rates before the default flips.

**Fallback: Redis pub/sub (or NATS)** carries only the wake-up signal, if L1/F5 show `NOTIFY`'s
commit lock costs measurable latency or throughput at target load. PostgreSQL stays the
authority. Publishing then happens after commit, so it is not transactional, and the slow safety
poll remains the guarantee. It also adds a production dependency (a cluster with failover and
auth), which is why it is second.

**Acceptance (harness):**
- C2: a freed slot is taken in single-digit milliseconds, not about 100 ms (median time from
  release to next admission).
- F5: DB transactions/s stay flat (within 2×) from 500 to 5,000 waiters.
- L1: no throughput loss from `NOTIFY`, with commit-lock waits reported.
- P1–P3 still hold.

### D5. Hot rows and tables

- **Measure MultiXact contention first** (D7: `pg_stat_activity` wait events `MultiXact*`,
  `LWLock` on SLRU). Fix only if it appears. Candidate fix: replace the registry and org
  `FOR SHARE` with a per-app shared transaction-level advisory lock taken by admissions, which
  writers take exclusively. That keeps the same mutual exclusion through the lock manager, with
  no MultiXacts. This needs its own ADR, because it changes how writers serialize.
- **Fillfactor 70** on `app_replicas` and `app_sessions`, plus autovacuum scale factors tuned
  for hot updates, so `held` updates stay HOT (no index churn).
- **Retention:** ended `app_sessions` and old `app_events` move out of the hot tables on a
  schedule (partition by day, or archive and delete). The live indexes are already partial
  (`state <> 'ended'`).

### D6. Production database settings

**Built locally, 2026-12-08; hosted proof open.** M0 requires explicit
`topology.database_class` and `topology.database` connection limits/headroom. Freeze counts
main/renewal pools and optional gateway LISTEN connections; bootstrap applies caps, pins
diagnostics and checks actual RDS and per-service PostgreSQL settings before load. Attached
rows refresh those receipts. [Contract, config and local evidence](../verification/plan25-d6-20261208.md).

A non-burstable instance class for the bench and production (plan 23 rule 4). A connection
budget across services is written down: services × (main + liveness pool) ≤ RDS
`max_connections` minus headroom. Enable `pg_stat_statements` and the Performance Insights wait
events used by D7.

## 5. What stays in Go

Grant parsing, deadlines and cancellation, the wait policy (D4), shedding (D3), the serving-spec
cache (A4), metrics and the recovery read. The database decides admission; Go decides how long
to wait for one.

## 6. Proof: the tests that must pass before the default flips

All local unless marked, against PostgreSQL 17 in `local_job.sh`.

**Correctness (C)**
- **C1 Equivalence.** The full `appdir` + `appapi` suites pass with `--admission=function` and
  with `--admission=go`. Every existing admission, grant, quota, waiter, reroute and resident
  test runs against both.
- **C2 Concurrency invariants.** A stress test runs 4 gateways × 200 goroutines admitting and
  releasing for 60 s on a small fleet (capacity 1–4 per replica), with org and app quotas set.
  It checks continuously, and once at the end, that `held ≤ capacity` (P1), quotas are never
  exceeded (P1), each grant maps to ≤ 1 session (P2), and `held` equals the count of live
  sessions per replica (no leaks). It runs with `-race`.
- **C3 Fairness.** Waiters admitted in arrival order per app, across 2 gateways, within one poll
  interval (P3).
- **C4 Lock-order audit.** Every SQL writer of the rows D1 locks is listed, with the order it
  locks them. A test drives admission concurrently with each writer (revision change, org policy
  update, issuer revoke, gateway rejoin, agent fence, sweep) and fails on any deadlock
  (`40P01`).

**Faults (F)**
- **F1 Lock stall.** A separate transaction holds the quota row (or registry row) lock for 30 s.
  Admissions refuse with the typed retryable outcome within `lock_timeout` and the pool never
  exhausts (P5).
- **F2 Connection killed mid-call** (`pg_terminate_backend` during admission), and the result
  lost after send. There is no double admission and no leaked `held`. The retry returns the same
  session (P2).
- **F3 Gateway killed mid-admission** (process kill). The sweep settles its sessions and `held`
  returns to the true count (P1).
- **F4 Failover.** ADR-116's blackhole reproduction (Linux, iptables) runs during a C2 load.
  Admissions fail typed and bounded, the breaker opens, and after recovery there is no retry storm
  (DB load returns to baseline within one breaker cycle) and no invariant violation (P7).
- **F5 Liveness under storm.** 5,000 waiting clients on one gateway for 120 s. Lease renewal
  latency (p99) stays under TTL/3. There is no self-fence, and DB transactions/s stay flat as
  waiters grow (P4, P6). **This test is the deciding one for D3 and D4.**

**Load and latency (L)**
- **L1 Local with injected latency.** A TCP delay proxy adds 1.3 ms per direction between the
  gateway and Postgres to emulate in-region RDS. Ramp to saturation, then report admission
  p50/p95/p99, admissions/s per org with and without limits, pool wait time, and lock wait
  events (P8 sanity, D5 MultiXact check).
- **L2 Bench (paid, fresh approval, plan 23 Phase 3).** A non-burstable RDS on one stack,
  running the plan 23 campaign plus a saturation ramp, a 10× burst, an RDS failover mid-run
  and one gateway killed mid-run. Gates: P1–P8 all hold, and the `admission` setup stage is
  p50 < 5 ms and p99 < 15 ms.

The default flips to `function` only when C1–C4, F1–F5 and L1 pass locally and L2 passes once.
Any failure means a fix and a rerun of that test, never a waiver.

## 7. Work items, in order

| # | Item | Done when |
| --- | --- | --- |
| 1 | **Harness first:** C2 stress test, F5 storm test, L1 delay proxy, all run against today's Go admission | **Done 2026-11-27** ([baseline](../verification/plan25-harness-baseline-20261127.md)): no self-fence locally; convoy, quota cap and P6 found |
| 1b | **D0 convoy fix** (locked rows ≠ no capacity; FIFO only when scarce) | **Built 2026-11-27** ([evidence](../verification/plan25-d0-convoy-fix-20261127.md)): convoy gone (L1 waiting-while-free 0% in every cell, 2 × 32 at 16 clients 9 → 372/s), P1/P2 hold. Open gates: C2 free-slot idle time waits on D4 wake-up; 2 × 32 reaches 75–77% of 32 × 2, which waits on D1's shorter row hold |
| 2 | D3 liveness pool + admission concurrency limit + overload refusal | **Built 2026-11-29** ([evidence](../verification/plan25-d3-overload-20261129.md)): F5 passes enforced (renewal p99 43 ms, load flat at ~2.7k tx/s to 5,000 waiters); admission now takes `FOR KEY SHARE` on the member row, which ended self-fencing under L1 load. **Circuit breaker built 2026-11-29 (local)**: 5 consecutive database-level failures open it for 2 s, new arrivals get `overloaded`, waiters hold, one half-open probe; `--admission-concurrency` and `--admission-queue` on the durable gateway ([evidence](../verification/plan26-pending-items-20261129.md)) |
| 3 | D2 timeouts (in the Go transaction first: `SET LOCAL`) | **Built 2026-11-29 (local)**: `lock_timeout` 500 ms and `statement_timeout` 2 s set in the admission's first pipelined batch (no extra round trip), mapped to typed `overloaded`; F1 member-row stall refused in under 1 s; `--admission-lock-timeout`/`--admission-statement-timeout`. Migration0081 and pgpool now supply a 5-second idle transaction timeout, proved locally 2026-12-02; hosted application remains open ([evidence](../verification/plan26-pending-items-20261129.md)) |
| 4 | D4 wake on `LISTEN/NOTIFY` (Redis pub/sub fallback), per-app poller waking the oldest waiter, slow safety poll | **Built locally 2026-12-02, default off**: full 120-second F5, C2, queue/reconnect and concurrency invariants pass. L1 ratios 0.970–1.073 retained; hosted qualification and literal zero-loss claim remain open. [Evidence](../verification/plan25-d4-idle-20261202.md) |
| 5 | ADR for D1 (function-based admission, versioning, idempotency key) | User accepts |
| 6 | D1 `sema_admit_v1` + `--admission=function\|go` | C1, C2, C4, F2, F3 pass on both modes; round-trip test ≤ 2 |
| 7 | D5 fillfactor and autovacuum; retention job | L1 run over 2 h shows no pick-latency drift |
| 8 | D5 MultiXact fix, only if L1 shows it (separate ADR) | L1 wait events clean |
| 9 | D6 non-burstable class and connection budget in the bench freeze | Recorded in the next freeze |
| 10 | L2 paid run (fresh approval) | P1–P8 gates pass; default flips to `function` |

Items 1–4 make today's admission production-safe on their own and come before the function.
They also protect any later version. Item 1 comes first because P4 and P6 are the most dangerous
gaps, and today they are unmeasured.

## 8. Decisions needed from the user

1. Accept this plan's order: the safety harness and D2–D4 before D1.
2. An ADR for D1 (item 5): admission logic moves into a versioned PL/pgSQL function. The trade-off
   is one round trip, server-side checks and idempotent retries, against admission rules living
   in SQL with versioned migrations.
3. Later, fresh approval for the L2 paid run.

## 9. Not in scope

Plan 24 A5 (admitting at grant mint) and multi-region admission. Both change the model rather
than harden it, and are revisited after L2.
