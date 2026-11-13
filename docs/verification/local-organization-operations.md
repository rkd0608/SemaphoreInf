# Local organization operations

Verified 2026-11-11 for the first read-only slice of [Gate C](../plan/16-production-backend.md).
The local organization API uses the same scoped `apps:read` permission for app lists, status,
log snapshots and usage. Use the current `sema-app migrate` before starting the loopback API.

```sh
sema-app app list --org "$sema_local_org"
sema-app app status --org "$sema_local_org" --name echo
sema-app app logs --org "$sema_local_org" --name echo
sema-app app usage --org "$sema_local_org" --name echo
```

| API path under `/v1/orgs/{org}` | Result |
| --- | --- |
| `GET /apps` | App names, active and desired revisions, traffic phase, ready and starting replicas, open sessions, available slots and session path. |
| `GET /apps/{app}` | The same operational fields and the existing active secret version references. |
| `GET /apps/{app}/logs` | Up to 20 recent stored tails from revision-bound workers, with replica ID, current worker state and snapshot timestamp. An empty list means no snapshot has been recorded. |
| `GET /usage` | Lifetime settled session counts and minutes by app, including apps with zero usage. Use `?app=echo` to select one app. |

App and usage lists return up to 100 items. Pass `next_after` back as `?after=...` or use
`--after` with the corresponding CLI command. Available slots count the ready active revision
only while admissions are open. App lists omit secret references. App list and status responses
omit the runtime command, environment and credential values. Treat app-emitted log text as
customer data and render it as text.

The PostgreSQL isolation test created two organizations with distinct worker snapshots and
settled sessions. It checked read and deploy-only scopes, revoked credentials, cross-organization
app guesses, pagination, ready and occupied slots, and usage totals against the ledger. A legacy
replica without an organization revision binding stayed out of the log response. A replacement
agent epoch could not overwrite the old epoch's snapshot. Snapshot text handling accepted
invalid UTF-8 and NUL bytes by replacing them before storing the tail.

The real CPU echo rollout test closed five WebSockets across promotion, rollback, pause,
suspend and resume. The scoped usage endpoint reported five metered sessions. The log test
seeded fixture output through the directory's actual snapshot writer. Live log capture and
replay remain separate backend work. The user deferred browser wiring on 2026-11-11.

The API, directory, CLI and gateway suites passed three race-enabled runs against a private
socket-only PostgreSQL 17 instance. The instance was stopped afterward.

## Windowed usage reports

Use the current migration set and an `apps:read` credential. Request JSON at
`GET /v1/orgs/{org}/usage/report` or a CSV download at `GET /v1/orgs/{org}/usage/report.csv`.
Both accept `from` and `to` as RFC 3339 UTC timestamps ending in `Z`, with an optional `app`
filter. For example, use `?from=2026-11-11T00:00:00Z&to=2026-11-12T00:00:00Z&app=echo`.

The report assigns a whole metered session to the window containing its end time. `from` is
inclusive and `to` is exclusive, at microsecond precision. Each row has the session, app and
replica IDs, UTC start and end, end reason, and metered minutes. The response totals the rows
in the same query result. CSV uses `session` records followed by one `total` record and escapes
text that spreadsheets could interpret as formulas. Each request reads the ledger at request
time, so a later request can include a late-settled row.

Windows are limited to 31 days and 1,000 settled rows. An oversized response returns HTTP 422
and asks for a narrower window or app filter. The database operation has a five-second deadline.
These are operational usage reports. Pilot billing rules and provider charges remain separate.

PostgreSQL tests checked exact endpoint timestamps, sessions that started before the window,
disconnects, failed handshakes, replayed release, foreign app guesses, revoked credentials,
stable ordering, and the exact row limit. JSON and CSV reconciled with the same stored ledger.
The affected API, directory, CLI and gateway suites passed three race-enabled runs. The private
PostgreSQL instance was stopped afterward.
