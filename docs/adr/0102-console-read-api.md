# ADR-102 — The console read API

Accepted, 2026-11-19 ([Plan 22](../plan/22-mvp-backend-and-providers.md) P22-A2).
Builds on [ADR-101](0101-clickhouse-for-console-time-series.md) (events and time series).

## Context

The console needs real numbers for an organization: what is live now, charts over a window,
sessions and their timelines, the worker fleet and its timelines, and recent activity. The
mockup is not approved yet, so the API serves general, small reads rather than one call per
screen. Every read must be scoped to the caller's organization and, for an app-scoped service
key, to that app.

## Decision

Read-only `GET` endpoints under `/v1/orgs/{org}`, authorized like every organization read
(`apps:read`; viewers included), with an optional `app` filter. App-scoped service keys hold
only logs or usage scopes today, so they are refused; the scope guard still holds any future
app-scoped reader to its app.

| Endpoint | Source | What |
| --- | --- | --- |
| `summary` | PostgreSQL | Live sessions (waiting to connect, connected), workers by phase, apps serving |
| `series?window=1h\|6h\|24h\|7d` | ClickHouse rollups | Counts per bucket of a fixed set of event kinds, zero-filled |
| `sessions?state=live\|ended&cursor=` | PostgreSQL | Newest first, keyset pages of 50 |
| `sessions/{session}` | PostgreSQL | The session and its events |
| `workers` | PostgreSQL | Workers that are up, and those that stopped in the last hour |
| `workers/{worker}` | PostgreSQL | The worker, its replicas' state and their events |
| `activity?before=` | PostgreSQL outbox | Newest events first, pages of 50 |

- **Truth for "now" is PostgreSQL**; ClickHouse only serves windows. If ClickHouse is not
  configured or down, `series` answers 503 and everything else still works.
- **Timelines read the outbox**, so they cover the outbox retention (7 days). Older timelines
  come from ClickHouse later if the console needs them.
- **Event fields are projected**: internal names (gateway, cluster) are removed before a reply.
- **ClickHouse queries use server-side parameters**, never string building; window and bucket
  come from a fixed table, so a request cannot ask for an unbounded scan.
- A worker's phase is derived from its ledger state and its replica: launching, starting,
  ready, idle, draining, suspect, stopping, stopped, failed, lost.

## Consequences

- The console can be built on these reads once the mockup is approved; a screen that needs a
  number these do not give adds a field, not a new data path.
- Cold start by step, first output, latency and cost arrive with A4 and A5.
