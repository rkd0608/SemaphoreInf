# OPS-03 slice 1: redaction, opt-in app output, retention and non-blocking shipping (local)

On 2026-11-15 the first OPS-03 slice ([ADR-067](../adr/0067-diagnostics.md)) passed locally on
macOS (PostgreSQL 17.11, MinIO, Docker 29.5.3), on top of `28bd293` with the uncommitted OPS-04
work in the tree. No cloud resource was used.

## What is built

- **Redactor** ([pkg/diagnostics](../../pkg/diagnostics/redact.go)). It replaces with
  `[REDACTED]`:
  - the platform's own credentials (`sg_`, `wa_`, `at_`, `sk_`, `svc_`, `cli_` tokens);
  - bearer tokens and JSON Web Tokens;
  - AWS access key IDs;
  - credentials in URLs;
  - PEM private key blocks, including one cut off by the bound;
  - the values of `password`, `secret`, `token`, `api_key`, `access_key`, `private_key` and
    `credential` pairs.

  Ordinary output and platform identifiers (`org_`, `req_`) are unchanged.
- **One write point.** `boundedReplicaLog`, which every stored tail passes (app output, local
  and prepared-worker startup failures), now redacts, then bounds. Organization log reads redact
  again, for output stored before this change.
- **Plain text rendering.** `diagnostics.PlainText` escapes C0 and C1 controls, DEL, terminal
  escape sequences and bidirectional overrides, keeping newlines and tabs. Slice 2's text views
  use it. The CLI's JSON output is already escaped by the JSON encoder.
- **Opt-in app output with retention**
  ([migration 0039](../../infra/migrations/0039_app_output_opt_in.sql),
  [store](../../pkg/directory/appdir/diagnostics.go)).
  - `app_org_app_output` holds an organization app's retention, 1 to 720 hours. No row means
    off.
  - A `BEFORE INSERT OR UPDATE` trigger on `app_replica_logs` silently refuses output of an
    organization replica whose app has not opted in, so every writer is covered. Legacy tenant
    replicas are unchanged.
  - Reads return only output inside the retention window.
  - `app_purge_app_output()` deletes expired or opted-out output. The controller calls it at
    most every minute (`ScalerConfig.OutputPurgeEvery`).
  - Turning output off deletes the app's stored output in the same transaction.
- **API and CLI.** `GET` and `PUT /v1/orgs/{org}/apps/{app}/app-output`
  (`{"retention_hours": N}`). Reading needs `logs:read`; changing needs `deploy:write` and is
  audited as `app_output.retention`. An out-of-range value answers 400. The CLI command is
  `sema-app app output --org ORG --name APP [--retention-hours N]`.
- **Shipping off the reconcile loop.** The agent ships output from its own goroutine on its own
  ticker and waits for it before shutdown. A slow or hung log read no longer delays starts,
  recycles or retirements.

## Evidence

| Check | Result |
|---|---|
| Redactor: 16 credential forms removed and marked; ordinary output and identifiers unchanged; control, escape and bidirectional characters escaped | Pass; failed to compile first |
| `boundedReplicaLog` redacts before storing and removes NUL | Pass |
| PostgreSQL ([test](../../pkg/directory/appdir/diagnostics_test.go)): <ul><li>nothing stored before opt-in, whoever writes it; default setting 0</li><li>out-of-range values refused</li><li>a `logs:read` key cannot turn output on</li><li>after opt-in: stored redacted, readable by `logs:read`, audited</li><li>past retention: hidden at once, deleted by the purge</li><li>turning it off deletes stored output, and nothing more is stored</li></ul> | Pass (jobs `ops03-pg-1`, `-3`, `-4`) |
| PostgreSQL: the controller purges expired output on its own schedule | Pass (job `ops03-pg-3`) |
| PostgreSQL API: both existing operations and service-key tests updated to opt in first. Owner sets retention over HTTP; a `logs:read` key reads it but gets 403 setting it; 721 and an empty body get 400 | Pass (job `ops03-pg-2`) |
| Agent: with a log read that hangs, the session still ends with the replica's recycle. The same test failed on the old code: the recycle never happened in 20 s (job `ops03-red-2`) | Pass after the change (job `ops03-green-1`) |
| CLI: `app output` reads with GET and sets with PUT; refuses missing `--org` or `--name`, 721, and `--retention-hours` on other commands | Pass; failed first |
| Mutation: no redaction at the write point | Caught |
| Mutation: the trigger never refuses | Caught (`output stored before the app opted in`) |
| Mutation: opting out keeps stored output | Caught (`output kept after opting out`, job `ops03-mut-3b`) |
| Mutation: reads ignore retention | Caught (`expired output still readable`, job `ops03-mut-4b`) |
| `golangci-lint` on the touched packages | No finding in changed code (two ST1018 notes in the new test fixed) |
| Full `go test -race ./...` with PostgreSQL, MinIO, Docker and the compiled agent (`SEMA_TEST_DOCKER=1`, `SEMA_TEST_APP_BINARY`) | Pass, 24 packages (job `ops03-full-race-1`, cleanup confirmed) |

**A mistake in the first mutation run, corrected.** The first script passed a file list as one
unsplit zsh word. Its backups were never made, and the four mutations accumulated in the
source. Only the first two results were valid. The last two failed for the second mutation's
reason. Each edit was reversed exactly; `git diff` then showed only the intended changes, and
the tests passed on the restored code (job `ops03-pg-4`). The last two mutations were rerun
one at a time with a verified byte-for-byte restore (`-3b`, `-4b`).

## Behavior change

Organization app output is no longer stored by default. An organization that relied on
`app logs` must opt in with `sema-app app output --retention-hours N`.

## Not covered (slice 2)

- Recycle failure reports with a bounded, redacted tail.
- The tenant diagnostics endpoint with typed platform events and failure reports, as JSON and
  plain text, and its CLI view.
- Redaction is pattern-based: a credential in an unknown format is not caught. Apps with
  runtime secrets still run without a log driver, so their output is never captured.
