# OPS-01: settled usage export (local)

On 2026-11-15 the buildable part of OPS-01 ([ADR-068](../adr/0068-usage-export.md)) passed
locally on macOS (PostgreSQL 17.11, MinIO, Docker 29.5.3), on top of `28bd293` with the
uncommitted OPS-04 and OPS-03 work in the tree. No cloud resource was used.

## What existed

The organization usage report (`GET /v1/orgs/{org}/usage/report` and `report.csv`): settled
sessions by end time in a half-open UTC window of at most 31 days, from one ordered read for
both JSON and CSV, totals included, spreadsheet-safe CSV text. Settlement inserts usage once per
session in the statement that ends it, and fences superseded owners (CORE-01e/f).

## What is built

- **Revision and organization on every record**, in JSON (`org_id`, `revision_id`) and CSV.
  The two CSV columns are appended last, so existing column positions are unchanged.
- **Diagnostics for admissions that never connected.** They appear in the same window by end
  time, with their end reason and zero minutes, never in the totals: `unconnected_count` and
  `unconnected` in JSON, `record_type=unconnected` rows in CSV. They are bounded like
  sessions, and [migration 0041](../../infra/migrations/0041_usage_export.sql) indexes them.
- **CLI:** `sema-app app usage --org ORG --from T --to T [--name APP] [--csv]`. It refuses
  half a window, a window without `--org`, non-UTC timestamps, `--csv` without a window,
  `--after` with a window, and these flags on other commands.
- **The billing treatment written down for the pilot** (ADR-068).

## Evidence

| Check | Result |
|---|---|
| PostgreSQL ([test](../../pkg/directory/appdir/usage_report_test.go)): <ul><li>a gateway's lease lapses with one connected session open; the sweep settles it as `gateway_lost`, carrying the organization, revision, replica and minutes</li><li>an admission that ended as `handshake_failed` before connecting is listed with zero minutes, its admission time and revision, outside the totals</li><li>a second sweep settles nothing, and replaying the settlement insert changes nothing; the export is byte-identical</li></ul> | Pass (job `ops01-pg-1`) |
| PostgreSQL: the existing usage-window test (limit, ordering) | Pass |
| PostgreSQL API: the broad window has one settled session with organization and revision, and the failed handshake as the only unconnected record. The CSV has the appended columns, an `unconnected` row with 0 and 0, and totals equal to the session's | Pass (job `ops01-pg-2`) |
| CLI: export paths for JSON, CSV and one app; paged usage without a window; five refusals | Pass; failed first |
| Mutation: diagnostics include connected sessions | Caught (job `ops01-mut-1`) |
| Mutation: revision dropped | Caught (job `ops01-mut-2`) |
| Mutation: the CSV bills an unconnected row | Caught (job `ops01-mut-3`) |
| Mutation: the sweep re-settles ended sessions | Caught (job `ops01-mut-4`), earlier than the second sweep: re-ending the never-connected session drove the replica's held count below zero and the database refused the first sweep |
| `golangci-lint` on the touched packages | No finding in changed code |
| Full `go test -race ./...` with PostgreSQL, MinIO, Docker and the compiled agent (`SEMA_TEST_DOCKER=1`, `SEMA_TEST_APP_BINARY`) | Pass, 24 packages (job `ops01-full-race-1`, cleanup confirmed) |

## Why OPS-01 stays unchecked

- **Reconnect** must keep one record including the held grace period. That needs CORE-04;
  today a dropped client ends its session.
- **The pilot** must confirm the crossing-window and failure treatment (ADR-068 table) before
  invoicing.
