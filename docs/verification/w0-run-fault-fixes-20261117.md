# Worker relaunch loop and W0 interrupt fixes (Plan 20, phase 0)

On 2026-11-17 the faults from the [19:58 W0 attempt](staging-w0-20261117-1958.md)
were fixed. Checkout `5e8327f` with working-tree changes. Tests used Go 1.27.4,
PostgreSQL 16.15 in Docker and Python 3.14.2. No cloud resource was used.
Each fix has a test that failed against the old behavior first.

## The 60-second kill was a platform defect

The controller released a dedicated worker as dead when it had no replica
`startup_timeout_s + 30` seconds after its allocation was created
([scaler.go](../../pkg/directory/appdir/scaler.go), `releasable`). That bound is the app's
process startup time. It was applied to the whole worker start: VM boot, Systems Manager
registration, enrollment, image pull and then the app. The W0 fixture declares 30 s, so
every EC2 worker was killed 60 s after create. A GPU worker would fail the same way.

The pass that released a dead worker also started its replacement at once, with no
backoff or bound, and the dead start was not reported anywhere a user could see it.
That was the loop: 36 workers in 47 minutes.

## Fixes

| Fault | Fix | Evidence |
| --- | --- | --- |
| App startup bound applied to VM boot and enrollment | `ScalerConfig.ProvisionGrace` is added to the dead-worker bound. The controller's new `--worker-provision-grace` defaults to 0 for local Docker workers and 10 minutes for EC2 and exec-provider VMs. | `TestPgWorkerProvisionGraceKeepsABootingWorker`, `TestWorkerProvisionGraceDefaultsByProvider` |
| Unbounded relaunch | A revision's consecutive dead starts (workers released as dead that never had a replica) back off 30 s, 1 m, 2 m … up to 10 m. After 3, the revision starts no more workers. A worker that produces a replica resets the count; a new revision or rollback starts afresh. Passes report `start_backoff` and `starts_halted`. | `TestPgDeadWorkerStartsBackOffAndHalt`, `TestPgAReadyWorkerResetsDeadStarts`, `TestDeadStartBackoffDoublesToItsCap` |
| Dead starts invisible | `app status` `recent_failures` and `app diagnostics` now include `worker` failures with reason `never_ready` and the allocation ID. The W0 runner already stops on any recent failure. | Same tests |
| Runner waited on a terminated worker | `wait_online` checks the instance's EC2 state on every poll and fails at once when it is shutting down, terminated, stopping or stopped. A failed lookup counts as unknown, not gone. | `test_w0_worker_wait_stops_when_the_worker_is_gone` (4 states), `test_w0_worker_wait_keeps_polling_a_booting_worker`, `test_w0_worker_wait_survives_a_transient_state_lookup_error` |
| Launcher killed the runner mid-teardown on Ctrl-C | The credential launcher is now tracked at [`infra/validation/aws_profile_launch.py`](../../infra/validation/aws_profile_launch.py). It ignores terminal interrupts, which reach its child directly, forwards SIGTERM, and waits for the child to finish. The local `dist/start-w0-20261116.sh` now calls it. | `test_aws_profile_launch.py`: Ctrl-C, a second Ctrl-C during teardown, and SIGTERM. All three failed against the old `subprocess.run` with exit −15 and no teardown. |
| A second Ctrl-C or a closed terminal could stop teardown | The runner ignores SIGINT, SIGTERM and SIGHUP while teardown runs, and treats SIGHUP like Ctrl-C before it. | `test_w0_teardown_finishes_through_repeated_interrupts`, `test_w0_treats_a_closed_terminal_as_an_interrupt` |

Two existing tests changed with the intended behavior:

- `TestPgAcceptanceFailedCandidateAndRollbackOnDedicatedWorkers`: a dead candidate worker
  now reports `StartBackoff` instead of `SurgeRefused`, and its replacement waits out the
  backoff before the same promotion and rollback steps.
- The diagnostics query reports worker failures only when the directory has revision-bound
  allocations (migration 0027). Test directories without it keep their earlier results.

## Results

- `go test ./...` with `SEMA_TEST_PG` set: all packages passed. `go test -race
  ./pkg/directory/...` passed. `go vet ./...` and `gofmt` were clean.
- `test_staging_w0.py`, `test_staging_evidence.py` and `test_aws_profile_launch.py`: 30
  passed with `SEMA_TEST_CLI` set to the frozen CLI. `test_ec2_run.py`: 23 passed.
- Ruff check and format were clean on the changed Python files.

## Open

- A halted revision recovers only by deploying a new revision or rolling back. `app status`
  shows the three `never_ready` failures but no explicit "halted" field yet.
- The legacy, non-organization scaler path has the provision grace but not the backoff.
- The 10-minute EC2 grace is a judgment, not a measurement. No W0 run has yet recorded a
  worker's boot-to-enrollment time, and GPU AMIs boot more slowly than CPU ones.
- None of this has run against real EC2 yet. The local end-to-end rehearsal (Plan 20)
  comes before the next paid run.
