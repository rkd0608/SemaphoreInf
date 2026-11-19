# ADR-101 — ClickHouse holds the console's time series; PostgreSQL stays the truth

Accepted, 2026-11-19 (user decision, [Plan 22](../plan/22-mvp-backend-and-providers.md)).
Related: [ADR-066](0066-platform-metrics.md) (fixed metric labels), [ADR-100](0100-one-control-plane-regional-edges.md).

## Context

The console needs charts per organization, app and revision: sessions, waiting, refused, first
output, cold start by step, end reasons, GPU use and cost, over an hour to a week. Prometheus
metrics carry only fixed codes (ADR-066), so they cannot serve per-app charts. PostgreSQL
holds the platform's state and its exactly-once usage; it should not also absorb a growing
stream of timing samples. ClickHouse already runs in the dev stack.

## Decision

- **PostgreSQL remains the source of truth** for every decision and every bill: organizations,
  apps, revisions, sessions, allocations, admission, usage.
- **Every state change writes an event in the same PostgreSQL transaction** (an outbox table):
  session admitted, waiting, refused, moved, connected, ended; worker launched, enrolled,
  ready, suspect, draining, lost; deployment and scaling decisions. Each event carries the
  organization, app and revision, plus fixed-code fields only.
- **A shipper copies events to ClickHouse** in batches, exactly once by event ID, and removes
  them from the outbox after a retention window. If ClickHouse is down, the console's charts
  lag; nothing else stops.
- **Measurements that are not state changes** (per-session first output, turn latency and gaps
  from the gateway; GPU use and memory from the worker agent) go to ClickHouse through the
  same shipper, reported to the API by the service that measured them.
- **ClickHouse tables:** the raw events, plus per-minute rollups by organization, app and
  revision built by materialized views. The console reads rollups for charts and raw events
  for a session's or worker's timeline.
- **The live stream** (server-sent events) reads the PostgreSQL outbox, so it works even while
  ClickHouse is behind.
- **Every read is scoped** by the caller's organization and role in the API; ClickHouse is never
  reachable from a browser.
- Staging and production run ClickHouse beside the control plane (managed or one machine,
  chosen at STAGE-01); local and tests use the dev container.

## Implementation notes (2026-11-19)

- The outbox is filled by PostgreSQL triggers rather than by each code path, so bulk
  settlements and sweeps emit too. Optional columns are read through `to_jsonb(NEW)`.
- "Exactly once" is exact counting, not exactly-one delivery: a crash between the ClickHouse
  insert and the outbox mark re-sends the batch. Raw rows fold by event ID (ReplacingMergeTree,
  read with `FINAL`), and the per-minute rollups store `uniqExactState(event_id)`, so counts are
  exact whatever is re-sent. The same holds when two controllers ship at once.
- Every controller runs the shipper; without `--clickhouse-url` it only prunes the outbox.
- **Order.** Event IDs are taken at insert and become visible at commit, so a lower ID can appear
  after a higher one. The shipper marks each row and never uses a high-water ID, so a late
  commit still ships. Events of one subject (a session, a replica, a worker) are in order,
  because their row lock serializes the changes; across subjects there is no global order, and
  readers sort by `at` (one clock: PostgreSQL's) within a subject's timeline. The live stream
  (A3) must resume by visibility, not by "IDs after N", for the same reason.
- **Late events** land in their own minute: rollups are aggregate states, so an old minute
  simply gains a row.
- **Bad data.** ClickHouse answers HTTP 400 when it refuses a value. A refused batch is retried
  row by row while ClickHouse answers a ping; a row refused on its own is quarantined
  (`quarantined_at`, `ship_error`) so it cannot block the rest. If every row of a larger batch is
  refused, the fault is ours, not the data's, and nothing is set aside. An outage (no answer,
  5xx) never quarantines. Clearing `quarantined_at` re-queues a row.
- **Deletions.** No code deletes sessions, replicas or workers; a deletion would still write a
  `.deleted` event.
- **Bounds.** Shipped events stay 7 days (for the stream); anything older than 30 days is pruned
  even if unshipped, so an outbox whose ClickHouse never returns cannot fill the database.

## Consequences

- Charts can cover many apps and long windows without loading the transactional database.
- Billing never depends on ClickHouse: usage still settles in PostgreSQL.
- One more database to operate, back up and secure in staging and production.
