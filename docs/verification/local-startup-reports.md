# Durable startup failures on the local rollout worker

Apply `0025_local_startup_reports.sql` with the normal `sema-app migrate` command. The local worker
checkpoints its current startup phase on the exact revision's replica row. It records spec validation,
registry pull when configured, worker configuration, artifact verification, container creation, image
verification, mount verification, and application startup through readiness. Docker may pull a public
image during container creation.

When a phase fails, the worker records the phase, a safe reason code, replica ID, and timestamp in
the same transaction that marks the replica failed. A transient write failure keeps the result with
the slot for retry. A stopped application container can supply up to 64 KiB of recent output before
removal. The snapshot remains available after cleanup and is independent of periodic app logs.

When lease expiry or a replacement agent epoch fences a replica that was still starting, PostgreSQL
records `worker_lost` and the last committed phase. The report can be read even if the interrupted
worker supplied no output. The local rollout reconciler fails a staged candidate with a recorded
startup failure and restores the active revision as desired.

## Read the result

`sema-app deployment status --org "$org" --app "$app" --operation "$operation"` and
`sema-app deployment revision --org "$org" --app "$app" --revision "$revision"` return the latest
recorded `startup_failure` for that revision under `apps:read`. The result contains metadata and safe
reason codes such as `phase_failed`, `process_exited`, `startup_timeout`, and `worker_lost`.

`GET /v1/orgs/{org}/apps/{app}/revisions/{revision}/startup-log` returns the same metadata with the
bounded `tail` under `logs:read`. An app-scoped key can read its own app's report. The API returns an
empty tail when the worker did not capture output. Existing failures predating the migration may have
only the original operation status.

## Verification, 2026-11-12

The PostgreSQL test passed five race-enabled runs. It interrupted a checkpointed mount verification
by replacing the worker epoch.
It confirmed that the old epoch could no longer write, the new epoch could confirm orphan cleanup,
and the last phase and `worker_lost` remained visible after cleanup. A previously ready replica
lost during the same epoch change produced no startup report.
[PostgreSQL regression test](../../pkg/directory/appdir/startup_reports_test.go)

The pinned Docker and PostgreSQL rollout passed twice with the race detector. Live WebSockets kept
serving through a corrupt artifact and a separate application exit. The latter emitted over 80 KiB
of output in one line before exit. The report retained the final 64 KiB after confirmed container
removal, including the final error line.
The API exposed metadata to an apps-only key, returned the tail to an app-scoped log key, and refused
the same log key on another app. [Integrated rollout test](../../pkg/appapi/local_rollout_test.go)

The full Go race suite and `go vet ./...` passed. The wrapper confirmed PostgreSQL shutdown, no
remaining labelled Docker containers, and removal of the temporary fixture directory.

The later [runtime secret proof](local-runtime-secrets.md) keeps safe startup metadata for
secret-bearing workers. Workload-specific preparation and load measurements remain open.
