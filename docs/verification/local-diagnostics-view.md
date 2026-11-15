# OPS-03 slice 2: recycle failure reports and the tenant diagnostics view (local)

On 2026-11-15 the second OPS-03 slice ([ADR-067](../adr/0067-diagnostics.md)) passed locally on
macOS (PostgreSQL 17.11, MinIO, Docker 29.5.3), on top of `28bd293` with the uncommitted OPS-04
work and OPS-03 slice 1 ([local-diagnostics-output.md](local-diagnostics-output.md)) in the
tree. No cloud resource was used.

## What is built

- **Recycle failure reports**
  ([migration 0040](../../infra/migrations/0040_recycle_failure_reports.sql),
  [store](../../pkg/directory/appdir/diagnostics.go)).
  - A failed recycle is stored like a failed start: one guarded update ends the member's own
    recycling replica as `failed`, together with the last recycle step it reached, a fixed
    reason and a bounded, redacted output tail.
  - Reasons are `process_exited`, `startup_timeout`, `recycle_cancelled` and `recycle_failed`.
    The step says where it failed, for example `device_baseline`.
  - Free text, a non-recycling replica and a superseded epoch are refused.
  - A `recycling → failed` transition with no report still records `recycle_failed` and the
    step, on both the local and the prepared-worker directories.
- **Agent.** A failed recycle sends one report, carrying the reason and the replica's last
  output; the report itself ends the replica. Prepared workers send it over the worker API
  (`recycle_failure`). Generic agents keep a plain failed transition.
- **Tenant diagnostics view.**
  - `GET /v1/orgs/{org}/apps/{app}/diagnostics` needs `logs:read`. It returns:
    - the output setting;
    - the app's last 200 platform events, oldest first, with fixed codes only (replica
      states, startup and recycle steps, gateway probes, first held session, and allocation
      milestones on dedicated workers), each keyed by revision, allocation, replica and
      generation;
    - its last 20 startup and recycle failures, newest first, with the app's output in a
      separate `untrusted_app_output` field, redacted again on read.
  - `?format=text` returns plain text (`no-store`, `nosniff`). Events and failures come
    first; each failure's output follows under an "untrusted app output" marker, with control
    and escape characters escaped.
  - CLI: `sema-app app diagnostics --org ORG --name APP [--text]`.

## Evidence

| Check | Result |
|---|---|
| Unit: recycle reasons are fixed codes; free text refused | Pass; failed to compile first |
| Unit: the text view keeps output apart, marks it untrusted, and escapes escape, bell and bidirectional characters | Pass |
| Unit: the agent's failed recycle sends one report with reason `startup_timeout` and the output tail, and no second failed transition | Pass |
| PostgreSQL ([test](../../pkg/directory/appdir/diagnostics_test.go)): <ul><li>one replica serves a session, then fails its recycle at `device_baseline`; refusals outside a recycle, for free text and from a superseded epoch</li><li>a second replica fails to start; a third fails its recycle with no report</li><li>the view has every expected event in time order for the active revision, three failures with the right step, reason, generation and redacted output, and nothing for another organization</li></ul> | Pass (job `ops03s2-pg-2`). A first run failed in the test's setup: the local rollout worker's slot limit refused a new claim while a failed replica still held its slot. The test now removes failed replicas before reuse, as a worker does (`ops03s2-pg-1`). |
| PostgreSQL, fleet acceptance and prepared-fleet tests, whose stuck-baseline scenario now goes through the recycle failure path | Pass (job `ops03s2-pg-1`) |
| PostgreSQL API: the view as JSON and as text; bad format 400; another organization 404; a deploy-only key 403 | Pass (job `ops03s2-pg-3`) |
| PostgreSQL API, compiled worker (`TestPgHostedArtifactUploadOnMinIO`): a prepared worker's recycle report over HTTP is refused outside a recycle, for free text and from the stale epoch, then stored with the step and a redacted tail | Pass (job `ops03s2-pg-4`) |
| CLI: `app diagnostics` with and without `--text`; refuses missing `--org` or `--name`, and `--text` on other commands | Pass; failed first |
| Mutation: recycle step not stored | Caught (job `ops03s2-mut-1`) |
| Mutation: text view not escaped | Caught |
| Mutation: the agent skips the report | Caught |
| Mutation: the worker API drops recycle reports | Caught (`replica state conflict`, job `ops03s2-mut-4`) |
| `golangci-lint` on the touched packages | No finding in changed code |
| Full `go test -race ./...` with PostgreSQL, MinIO, Docker and the compiled agent (`SEMA_TEST_DOCKER=1`, `SEMA_TEST_APP_BINARY`) | Pass, 24 packages (job `ops03s2-full-race-1`, cleanup confirmed) |

## OPS-03 against its checklist text

| OPS-03 asks for | Where |
|---|---|
| Typed phase events keyed by verified revision, allocation and generation | Timelines (0035, 0036), now readable by tenants in the view |
| Bounded, scrubbed startup and cleanup tails | Startup failure tail (existing), recycle failure tail (0040); both redacted and bounded at one write point |
| Tenant-authorized, opt-in app output with retention | Slice 1 (0039, `app-output`) |
| App lines untrusted and separate from platform events | Separate field and marked text section |
| Redact known credentials; render plain text | Redactor at the write point and on read; `PlainText` for the text view |
| Leases, admission and media stay responsive | Output shipping off the agent loop (slice 1); diagnostics are read on the API; the purge is one bounded statement a minute |

Scope: local. Hosted retention and the purge run against the staging database in the first
staging window (STAGE-03). Redaction is pattern-based.
