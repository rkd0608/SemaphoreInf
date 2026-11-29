# Plan 25 item 2 (D3): renewal never starves, load stays flat, overload is refused, local, 2026-11-29

Local only: PostgreSQL 17 in a throwaway Docker container (`max_connections=400`), macOS arm64.
No cloud, no new authorization. It builds [Plan 25](../plan/25-production-admission.md) item 2,
"D3 liveness pool + admission concurrency limit + overload refusal", whose gate is F5 on the Go
path. Part of Plan 26 M2.

## What was built

1. **A dedicated lease-renewal pool.** `appdir.Open` now also prepares a 2-connection pool
   (`pgpool.NewSized`) used only by `Store.Renew`, so renewal never waits for a connection behind
   admissions. It connects only when a member first renews.
2. **A per-gateway admission limit** (`admission_limit.go`). At most K admission calls run
   against the database at once (default: the pool size minus 2, so 8 for the production pool of
   10). Others wait in an in-memory queue of 32 per slot (256 by default), each bounded by its
   own deadline (or the scale-reaction window without one). `GatewayConfig.AdmissionConcurrency`
   and `AdmissionQueue` override them.
3. **A typed overload refusal.** When the queue is full, a **new** session is refused at once with
   `appcontrol.ErrOverloaded` ("gateway overloaded"): HTTP 503 with `Retry-After`, metrics label
   `overloaded`. A session already waiting in line is never shed, so it keeps its place.
4. **Renewal no longer waits on admissions' row lock** (found by this work). F5 with items 1–3
   still failed P4: renewal p99 1.2–2.6 s. Sampling `pg_stat_activity` during a storm showed the
   renewal `UPDATE` waiting on `Lock:transactionid` (120 samples) and `Lock:tuple` (62): every
   admission held `FOR SHARE` on the gateway's `app_members` row, and a steady stream of them
   starved the update. Admission (`sqlMemberLive`, `live`) now takes **`FOR KEY SHARE`**:
   - it still conflicts with a rejoin, which locks the row `FOR UPDATE` before bumping the epoch;
   - it no longer conflicts with renewal, a non-key update that only extends the lease
     (`member_id` is the table's only key);
   - `Leave`, which shortens the lease, now locks the row `FOR UPDATE` first, so it still waits
     for in-flight admissions as before.

## Evidence

### F5 (5,000 waiters on one held slot, production pool 10, lease TTL 10 s, gates enforced)

| Waiters | Renewal p50 / p99 | Failures / fenced | DB tx/s | Outcomes |
| --- | --- | --- | --- | --- |
| 0 | 3.3 / 34.8 ms | 0 / 0 | 19 | – |
| 500 | 1.4 / 6.6 ms | 0 / 0 | 2,944 | 264 waited to their deadline, 236 overloaded |
| 2,000 | 1.7 / 17.0 ms | 0 / 0 | 2,792 | 264 waited, 1,736 overloaded |
| 5,000 | 1.4 / **43.3 ms** | 0 / 0 | **2,694** | 264 waited, 4,736 overloaded |

`SEMA_HARNESS_ENFORCE=1`: **pass** (P4: p99 < TTL/3 = 3,333 ms, no failure or fence; P6: load
at 5,000 within 2× of 500). Baseline (2026-11-27): p99 1,446 ms and 17,147 tx/s at 5,000. No
over-admission at any level. The 264 that waited are the 8 running plus 256 queued; the slot was
held throughout, so they were refused at their own deadline, as before.

Intermediate result, kept for the record: with the pool and limiter but `FOR SHARE`, F5 failed P4
(p99 1,229.6 ms at 500 with 3 renewal failures, 2,643.6 ms at 2,000) while load was already flat.

### L1 (admission throughput, 1.3 ms injected latency per direction), same database, 2026-11-29

| Cell (clients 16 / 64) | HEAD (`6b0d7e4`, `git archive`) | This change, K=10 | This change, default K=8 |
| --- | --- | --- | --- |
| 2×32, no quota | 248 / 234 /s, **7 / 28 fenced** | 260 / 251 /s, 0 fenced | 257 / 255 /s, 0 fenced |
| 2×32, quota | 141 / 135 /s, p99 223 / 1,004 ms, **3 / 21 fenced** | 148 / 152 /s | 146 / 148 /s, p99 110 / 429 ms |
| 32×2, no quota | 324 / 300 /s | 325 / 327 /s | 333 / 328 /s |
| 32×2, quota | 143 / 133 /s, p99 121 / 912 ms, **3 / 20 fenced** | 149 / 143 /s | 146 / 144 /s, p99 107 / 483 ms |

- **The limiter costs no throughput** (K=8 against K=10 is within noise).
- **On HEAD the gateway fenced itself under load**, so admissions failed `fenced`. With this
  change it never fenced. This is the P4 failure plan 25 warned of, reproduced locally.
- All absolute rates are lower than the 2026-11-27 D0 record (for example 487/s at 32×2), in
  both arms: that is this machine and run, not this change.
- Waiting while a slot was free: 0% in every cell.

### Other checks

| Check | Result |
| --- | --- |
| `admission_limit_test.go` (4 tests: cap, shed only new arrivals, wait limit, defaults), `-race -count=3` | pass |
| C2 concurrency invariants (4 gateways), `-race` | pass: 0 violating snapshots, 0 held mismatch, final held 0 |
| `go test -race` `./pkg/directory/appdir` (PostgreSQL), `./pkg/gateway`, `./pkg/pgpool`, `./pkg/appcontrol` | pass (appdir 114.1 s) |

## Limits and open items

- **D4 is still needed.** Waiting sessions still poll every 100 ms. The limiter caps what that
  costs the database, but with many long waiters (for example a cold start), their polls fill the
  queue, and new arrivals are then refused as overloaded until it drains.
- **The circuit breaker** (D3's last bullet: open on database errors, half-open probe) is not
  built. Refusal today is on queue length only.
- `durable-gateway` has no flags for the two limits yet; the defaults follow its pool.
- Hosted behaviour (RDS latency, a burstable class) is unverified until plan 25 L2.
