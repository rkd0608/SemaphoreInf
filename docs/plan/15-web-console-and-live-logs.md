# 15 — Web console and live logs

Proposed 2026-11-11. Start with a small, read-only console on the local CPU path. A customer
should be able to open an app, see whether it is ready, inspect recent output and find its usage.
The [S5 execution cards](13-execution-handover-20261108.md#s5--named-pilot-then-one-week-of-evidence-conditional)
still govern pilot scope. Treat a hosted console as a separate release decision. The original
[Session Economics console](../../console/README.md) remains a later product surface.
The user subsequently prioritized the [production backend plan](16-production-backend.md).
On 2026-11-11 the user deferred the console and directed work to continue on the backend.

The [local organization read APIs](../verification/local-organization-operations.md) are available
for app lists, app detail, stored log snapshots and lifetime usage. They use `apps:read` and
bound lists by app-name cursor. The app list projects operational fields for the console.

## Build sequence

| Slice | Deliverable | Acceptance check |
| --- | --- | --- |
| 1. Local read-only console | In `console/`, build Apps, App Detail and Usage with TypeScript. Reuse the Go API and keep the CLI available. Show app/version, ready and starting replica counts, open sessions, and the session endpoint. Show recent logs by replica with snapshot time, refresh and a clear unavailable state. Show metered sessions and minutes. | Deploy the existing CPU echo app via CLI. Find it in the browser, observe readiness, open a test session, inspect its logs and verify that usage appears after close. A second tenant cannot open the app or its logs. A suspended or failed request leaves visible freshness information. |
| 2. Live logs | Capture container output for the Docker and contained CPU paths and stream it from the API. Add replica and generation labels, pause/resume scrolling, reconnect and a visible gap notice. | See output from a replica during startup, a failed start and a recycle. Disconnect and reconnect through a second API instance. Resume from the last displayed event and show any expired or dropped range. A slow browser or a failed collector leaves the app and its sessions responsive. |
| 3. Pilot reporting | Add a tenant-scoped usage statement with an explicit UTC window, one row per metered session, duration, end reason and totals. Make the same query power the page and CSV. Add a small timeline of safe platform lifecycle events if the pilot needs it. | A CPU test reconciles report totals to the usage ledger for the same window. Cover boundary timestamps, disconnects, foreign tenants and consistent download totals. Confirm reporting and billing rules with the pilot before external use. |
| 4. Customer access and deployment | Agree on sign-in and roles, serve behind TLS, then add an app-spec deploy form using existing validation and deploy APIs. Add destructive actions only with permissions and recorded audit events. | A named pilot user signs in, deploys an app, distinguishes accepted config from replica readiness, finds startup logs, and can export usage. A read-only user is refused mutations. Verify expiry, revocation, access isolation and streaming behavior through the actual ingress. |

Slice 1 can start locally when selected. Use disposable test tenant keys in memory for the local
console. For external access, design short-lived, revocable browser sessions with a same-origin
`Secure`, `HttpOnly` cookie and explicit tenant and role checks. Keep service, agent and operator
credentials on the server. Check browser requests for CSRF before enabling mutations. Use a
server-side allowlist for the console's read projection. The current app-detail response includes
the original spec, so simply hiding env and command fields in the UI is insufficient. Choose an
identity provider and hosting boundary when the external access requirements are known.

The [local usage report](../verification/local-organization-operations.md#windowed-usage-reports)
assigns each settled row to the UTC window containing its end timestamp, using an inclusive start
and exclusive end. JSON and CSV share the same query and totals. Confirm crossing-window and
failed-session treatment with the pilot before using a statement as a billing record. Application
quality and cost per successful session-minute need their own measurements.

## What exists for logs

The [Docker agent](../../cmd/sema-app/durable.go) periodically reads up to 200 lines of combined
container output. It samples on every eighth reconciliation tick. The
[directory](../../pkg/directory/appdir/registry.go) overwrites one tail per replica, caps it at
64 KiB and returns up to 20 replica tails to the owning tenant through
`GET /v1/apps/{app}/logs`. The Docker reader can skip samples during startup or recycle. The
contained agent has no log-shipping callback and its model process output goes to the enclosing
container's stderr. The snapshot table has no time-based expiry. The existing endpoint has
snapshot semantics and the first console should label it accordingly.

## Live log path

```text
Replica stdout/stderr
  -> agent collector with a bounded queue
  -> authenticated agent API with replica ownership and epoch checks
  -> tenant-scoped, short-retention Postgres log batches
  -> API replay and follow
  -> browser log viewer over Server-Sent Events
```

1. **Capture.** Use a common collector interface for a Docker output follower and the contained
   process stdout/stderr sink. Attach before startup. Bind the stream to the agent epoch, replica
   ID and its process incarnation. Allocate the incarnation before each launch and map it to the
   directory generation when that generation becomes ready. This lets failed starts and output
   during recycle retain their own identity. Preserve source timestamps when available and
   stream labels when the source exposes them. Platform lifecycle records should come from the
   component that owns the transition. Keep that typed feed distinct from app-emitted lines.
2. **Ingest.** Batch sanitized, size-capped lines out of band from serving and lease renewal.
   Derive tenant and app from the owned replica in the directory. Reject stale agents and invalid
   incarnations. Deduplicate retried batches by producer identity and batch sequence. Bound
   per-replica queues, tenant ingest rate and retention bytes. If capacity runs out, drop log
   output and report a loss marker with the count when available. Emit collection freshness,
   drops, ingest lag and open-stream counts as operator metrics.
3. **Store and replay.** Start with Postgres and a short expiry plus per-tenant byte limits. Use a
   per-app append cursor whose order matches committed visibility. A per-app cursor row locked
   through the write transaction is one option. Allocation of IDs before independently
   committing concurrent batches can otherwise skip late commits. On first open, send a bounded
   recent backlog and follow from its cursor using the same query. On reconnect, replay records
   after the cursor. If retention or collector loss creates a gap, report it and show the oldest
   retained position. Keep replay and poll sizes bounded.
4. **Deliver.** Propose `GET /v1/apps/{app}/logs/stream` with Server-Sent Events (SSE), a
   one-way HTTP stream. Use event IDs and `Last-Event-ID` to resume, and heartbeats for idle
   connections. A local client using a bearer token can read the same endpoint with streaming
   `fetch`. A same-origin, cookie-authenticated console can use native `EventSource`. Never pass
   a credential in a URL. Recheck tenant access during the stream and close on expiry or
   revocation. Bound streams per tenant and writes per client. Disconnect slow readers so they
   can resume later. Use one shared poller per active app per API instance with bounded fan-out.
   Postgres notifications can later wake the poller, with durable reads still providing catch-up.
   Verify flush, buffering, idle timeouts and reconnect through the selected ingress.
   [SSE protocol](https://html.spec.whatwg.org/multipage/server-sent-events.html)
   [PostgreSQL NOTIFY](https://www.postgresql.org/docs/17/sql-notify.html)

App output can contain arbitrary text. Require an explicit retention and access policy for
customer output, and opt-in before collecting it for the hosted console. Apply the policy to
legacy snapshots as well. Strip known credentials, avoid logging raw payloads and request
headers from platform code, and render app output as plain text. The platform cannot infer every
secret or user-media payload an app prints. Keep console logs separate from the model traffic
path and follow [ADR-008](../adr/0008-no-media-storage.md). Keep infrastructure-only events and
the provider allocation ledger outside tenant views.

## Before a hosted release

- Prove one end-to-end CPU run through the selected ingress with Docker and contained workers.
  Test multiple viewers, replica restart during an active stream, API restart, duplicate batches,
  cursor expiry, tenant access and revocation, and an ingest outage during a live app session.
- Measure generated-line-to-browser latency with a timestamped CPU fixture. Start with a proposed
  p95 target of two seconds at an agreed pilot log rate, and record the rate, connections,
  delivery lag and drops. Set retention and byte limits from the pilot's access and data policy.
- Keep status on a short refresh interval initially. Build richer events, searching across
  days, log drains, alerts, billing and the Session Economics dashboard when real users or
  measured volume justify them. The first slices need the existing Go API and Postgres.
