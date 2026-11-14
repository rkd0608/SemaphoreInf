# Local cold-start ledger verification (CORE-06 measurement prerequisite)

On 2026-11-14 the cold-start ledger passed locally on macOS (Docker 29.5.3, PostgreSQL 17.11) on
top of `744c860` with the uncommitted CORE-05e and CORE-03b work in the tree. No cloud resource
was used. The timings below come from a CPU echo container on a laptop. They prove the ledger,
not any hosted, GPU or model start time.

## What it records

- **Timeline.** [Migration 0035](../../infra/migrations/0035_replica_timeline.sql) adds the
  append-only `app_replica_timeline`. Triggers on `app_replicas` append one row for each startup
  phase, state change, passed gateway probe at the current generation and first held session
  (`held` 0 to above 0) of an organization replica. The directory's own clock stamps every row,
  so durations never mix worker and control-plane clocks, and every writer is covered without
  changing its code. A repeated phase report or a failed probe adds nothing. Rows hold only
  fixed platform codes.
- **Timed starts.** [`startTimings`](../../pkg/directory/appdir/start_timings.go) splits a
  replica's timeline into cold starts (from `starting`) and recycles (from `recycling`). Each
  has per-step seconds, time to ready, time to admittable (passed gateway probe) and the warm
  idle time before the first session. A failed or lost start keeps the steps it reached, and a
  running step has no duration.
- **Operator view.** The per-allocation status (`GET /v1/worker-enrollment/{allocation}/status`)
  now carries `starts` per replica: the four most recent, read from at most 1,024 events.

## Evidence

| Check | Result |
|---|---|
| Unit: cold start then recycle, failed start, open start, replica without a gateway path | Pass |
| PostgreSQL: phases, states, gateway probe, first session, recycle to generation 2, failed start | Pass |
| Status over the operator API times a failed start up to its last phase | Pass |
| Real compiled workers on Docker (`TestPgDockerPreparedFleetRealWorkers`): every cold-start step timed, steps sum to the admittable time within 1 ms, recycle timed to the next generation | Pass (job `core06-ledger-real-1`) |
| `go test -race` for `pkg/directory/...`, `pkg/appapi`, `cmd/sema-app` with PostgreSQL and MinIO (appdir re-run alone after the last test edit) | Pass (jobs `core06-ledger-pg-1`, `-2`) |
| Mutation: no gateway-probe event | Caught (`core06-mut-1`) |
| Mutation: repeated phase reports duplicated | Caught (`core06-mut-2`) |
| `golangci-lint run` on `pkg/directory/appdir` and `pkg/appapi` | No finding in touched files |

The full repository race suite was not re-run for this change.

## First measurement (local echo container, one run)

| Start | Ready | Admittable | Largest steps |
|---|---|---|---|
| Cold start, generation 1 | 1.45 s | 1.53 s | application startup 0.58 s, secret delivery 0.46 s over two reports, mount verification 0.30 s |
| Recycle to generation 2 | 6.34 s | 6.43 s | recycle 6.34 s |
| Recycle to generation 3 | 6.16 s | 6.22 s | recycle 6.16 s |

**Finding.** On this fixture a recycle took about four times as long as a cold start, which
led to the investigation below.

## Recycle stop time (investigated and fixed, 2026-11-14)

**Cause.** The app ran as PID 1 in its container. The kernel does not apply a signal's default
action to PID 1, so an app that installs no SIGTERM handler ignores the stop signal and is
killed only when the 5-second grace runs out. Every recycle of such an app paid the whole
grace. Direct Docker timing on the pinned Python image:

| Container | `docker stop --time 5` | Exit code |
|---|---|---|
| App as PID 1, no handler | 5.20 s | 137 (killed) |
| With `--init`, no handler | 0.19 s | 143 (SIGTERM) |
| With `--init`, handler that flushes for 2 s | 2.20 s | 0, output flushed |

**Fix.** App containers are now created with `--init`
([`createContainer`](../../pkg/agent/app_replica.go)). The grace stays 5 seconds (now the named
`appStopGrace`), so an app that handles SIGTERM keeps its graceful shutdown. The worker image
recipe runs one `--init` container at build time and fails the build if the runtime has no
init binary ([provision.sh](../../infra/worker-ami/provision.sh)).

| Recycle on real compiled workers | Before | After |
|---|---|---|
| To generation 2, admittable | 6.43 s | 1.19 s |
| To generation 3, admittable | 6.22 s | 1.19 s |

| Check | Result |
|---|---|
| `TestAppReplicaDockerRecycleDoesNotWaitOutTheStopGrace` failed before the change (no init process) | Fail as expected (job `core06-stop-red-1`) |
| Same test after: init present, recycle 0.69 s, echo served | Pass (job `core06-stop-green-1`) |
| All real-Docker agent tests and `TestPgDockerPreparedFleetRealWorkers` | Pass (same job) |
| Image recipe test requires the build-time `--init` check | Failed first, then pass |
| `go test -race ./pkg/agent/`, lint on `pkg/agent` | Pass, no finding in touched files |

**Limits.** The app is no longer PID 1, which an image that must be PID 1 (for example one
running its own init system) would notice; there is no spec opt-out. The handler case was
timed with Docker directly, not through the agent. The AMI check has not run on a real build.
The EC2 run draft pins the previous `provision.sh` hash and must be re-pinned at freeze, as
already planned. The remaining 1.2 s is split into steps in the extension below.

## Launch chain and split recycle (extension, 2026-11-14)

- **Launch chain.** [Migration 0036](../../infra/migrations/0036_allocation_timeline.sql) adds
  `app_allocation_timeline`, written by triggers on `app_allocations` and
  `app_worker_enrollment`: allocation state changes, challenge issued, credential redeemed,
  agent joined, artifact grants issued and artifact verified. The status now carries `launch`:
  the first occurrence of each milestone after the recorded intent, plus the first replica
  claim and the first admittable replica, each with seconds since intent and since the
  previous milestone. Later epochs repeat the join and verification and are not part of it.
- **Split recycle.** The worker reports each recycle step as it begins (`recycle_phase` on the
  prepared-worker agent API, accepted only for the epoch's own recycling replica and only for
  fixed codes): artifact verification, app stop, device baseline, container replacement and
  application startup. The report only times the recycle; a failed report is logged and never
  fails it. Migration 0035 gained `org_recycle_phase` and its trigger.

One real-worker run on the local echo fixture (job `core06-ledger2-real-1`):

| Launch milestone | Since intent |
|---|---|
| Provider running | 0.005 s |
| Challenge issued | 0.030 s |
| Credential redeemed | 0.037 s |
| Agent joined | 0.042 s |
| Artifact grants issued | 0.051 s |
| Artifact verified | 0.100 s |
| Replica claimed | 0.217 s |
| Admittable | 2.220 s |

The provider here is a local process, so the launch, boot and download figures are near zero
and say nothing about a real VM. The chain is what was verified.

| Recycle step (generation 2) | Seconds |
|---|---|
| Artifact verification | 0.02 |
| App stop | 0.13 |
| Device baseline | 0.00 |
| Container replacement | 0.42 |
| Application startup | 0.53 |
| Gateway path probe | 0.12 |
| Admittable after | 1.22 |

| Check | Result |
|---|---|
| Unit: reported recycle steps replace the single step; launch milestones ordered, first occurrence only, partial and missing-intent launches | Pass |
| Unit: the supervisor reports stop, baseline, replacement and startup in order, and no replacement step without a preparation | Failed to compile first, then pass |
| PostgreSQL: a recycle step is refused outside a recycle, for an unknown code and for a superseded epoch | Pass |
| PostgreSQL through the operator API: launch has each milestone once, in order, with no admission before a probe | Pass |
| Real compiled workers: recycle split into the six steps above; launch timed to admission | Pass (job `core06-ledger2-real-1`) |
| `go test -race ./pkg/... ./cmd/...` with PostgreSQL and MinIO | Pass (job `core06-ledger2-pg-2`) |
| Real-Docker agent tests | Pass (job `core06-ledger2-real-1`) |
| `golangci-lint run` on the four touched packages | No new finding; older findings remain in untouched test code |

No mutation was run against the 0036 triggers or the recycle-step trigger. The Python suites
were not run.

## Not covered

- Real VM launch and boot times. The launch chain exists, but only a local process provider
  has exercised it. Time inside the guest before the challenge is one undivided gap.
- Artifact download is not separated from verification: both fall between grants issued and
  artifact verified.
- First session output. `session:held` marks admission, not the first useful output.
- A per-revision summary (p50 and p95 per step) and a CLI view.
- Retention: timeline rows are removed only with their replica or allocation row.
- Launches after the first (a rejoin at a later epoch) are not timed as a chain.
- Hosted, EC2 and GPU timings.
