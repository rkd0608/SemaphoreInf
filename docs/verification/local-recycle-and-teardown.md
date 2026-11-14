# Confirmed recycle and observed teardown (CORE-05d, part 1)

On 2026-11-13 and 14, the dedicated-worker recycle and release paths were checked against
CORE-05d and two gaps were closed. The checkout was `c8be775` with the uncommitted CORE-05a part 2
changes. Tests used PostgreSQL 17.11, MinIO, Docker 29.5.3 on darwin/arm64 and compiled CPU
workers. No cloud resource was used.

## Already in place

These were confirmed before any change:

- Recycle starts only from `draining` with no held session.
- It re-verifies the artifact bundle and stops the process.
- It waits for the recorded GPU idle baseline (`EngineSupervisor.awaitBaseline`).
- It advances the replica generation only after readiness.
- Gateways must probe the new generation, and worker ingress refuses an older one.
- An allocation whose worker has no usable replica after the startup timeout is released as dead.

## Gap 1: a recycle carried one session's files into the next

A recycle restarted the same Docker container (`docker start --attach <id>`), so its writable
layer survived. A file written by one session, in `/tmp`, `/root` or the app's working
directory, was visible to the next session on that replica.

A new [Docker test](../../pkg/agent/app_replica_scratch_test.go) failed on this before the fix:
"recycle restarted the previous container instead of replacing it".

Now, after the process stops and the device baseline is back, the
[replica](../../pkg/agent/app_replica.go) removes the stopped container and creates a fresh
one from the pinned image. The replacement repeats every create-time check: image identity,
read-only bundle mount and secret mount. It joins the replica's existing internal network under
the same alias, and the runtime secrets are re-seeded before start. A forced restart does the
same. Only an app that declares `reuse` keeps its process between sessions.

Evidence:

- The Docker test writes marker files, recycles, and requires a new container ID with the files
  gone. It covers a forced restart too, then confirms that `Close` leaves nothing.
- The [real-worker fleet test](../../pkg/appapi/prepared_fleet_test.go) uses the production path:
  internal network, runtime secret, exact image and verified bundle. A file the B session left
  in its container is gone after the recycle, the container ID changed, and the next session is
  served.
- Reverting the fix fails both tests.

## Gap 2: a released worker's own cleanup was never observed

The scaler retired a stale allocation's replicas itself and released it in the same pass.
`Release` revokes the worker credential before termination. So even a healthy worker could
never confirm that it had stopped its own containers, and the ledger recorded only the
provider's outer termination.

Now:

- **Graceful stale release.** With `ScalerConfig.StaleGrace` (two minutes by default under
  `RunScaler`; zero keeps the immediate path), a stale allocation's live worker gets the grace
  period, counted from when the allocation stops holding any session. In that time it stops and
  confirms its own replicas, which it already does for non-current replicas within one tick.
  The allocation is released as soon as none remains live. The controller falls back to
  retiring them itself when:
  - the worker's lease has lapsed;
  - the grace period expires; or
  - the allocation becomes non-stale again (its `stale_since` mark is cleared).
- **Stop receipts.** [Migration 0033](../../infra/migrations/0033_worker_stop_receipts.sql) adds
  `app_replicas.stop_confirmed`. It is set only by the worker's own `ConfirmStopped`,
  `ConfirmReaped` or its own transition to `removed`, never by the controller.
- **Inner cleanup on the ledger.** When a prepared allocation's termination is confirmed, the
  allocation records `inner_cleanup`. It is `confirmed` when the worker confirmed stopping every
  replica it ran, and `unobserved` when only the outer termination was verified (lapsed lease,
  grace expiry or a forced release). The operator's worker status view shows it.

| Test | Observed result |
| --- | --- |
| [Stale release](../../pkg/directory/appdir/scaler_prepared_test.go) | A held session kept the stale worker, and the grace did not start. Once empty, the live worker was not released while its replica was live. After it confirmed the stop, the next pass released it as `confirmed`. With a lapsed lease the controller retired the worker at once (`unobserved`). After the grace expired with a live but idle worker, it did the same (`unobserved`). |
| Real-worker fleet | After the A session ended, passes changed nothing until the A worker had retired its own replica ("replica retired"). Then A was released, its process exited, no Docker resource remained, the listing confirmed termination, and `inner_cleanup` was `confirmed`. The operator's forced release of B was `unobserved`. |
| Mutation | Skipping the grace period failed both tests. In the fleet test, A was then `unobserved` instead of `confirmed`. |

The full `go test -race ./...` passed with PostgreSQL, MinIO, Docker and the rebuilt binary. Every
PostgreSQL and Docker run used the registered local job wrapper with cleanup confirmed. The one
exception was the first, failing run of the new Docker test, which ran directly; it closed its
container, and no labelled container or volume remained afterwards.

## Findings

- A released worker still exits with status 1. Its final `Leave` (or stop receipt) is refused with
  401, because `Release` revokes the credential first. Inner cleanup is now recorded separately,
  so that exit status carries no information the ledger lacks.
- The `SEMA_TEST_EXACT_IMAGE_PROOF` Docker tests stay skipped in these runs. The echo image's
  registry proof is not in the repository, and the WebSocket starter's proof does not match the
  echo image. The exact-image recycle path is covered by the real-worker tests instead.

## Not covered yet

- **GPU recycle.** The baseline wait exists, but nothing has run on a GPU worker in this path.
  That needs an approved GPU run.
- **Graceful operator release.** An explicit operator `Release` still revokes the worker before
  it can confirm, so it records `unobserved`.
- **Long sessions.** The stale grace counts from when the allocation is empty. A worker that keeps
  a session for hours is kept for that time, which is intended but not yet bounded by an operator
  policy.
