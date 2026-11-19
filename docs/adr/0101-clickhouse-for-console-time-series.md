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

## Consequences

- Charts can cover many apps and long windows without loading the transactional database.
- Billing never depends on ClickHouse: usage still settles in PostgreSQL.
- One more database to operate, back up and secure in staging and production.
