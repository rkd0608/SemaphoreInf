# Local prepared-worker fleet logic (CORE-05b/c, part 1)

On 2026-11-13, the dedicated-worker scaler gained candidate warming, revision-aware demand and
release, and a probe-gated promotion. Tests on real PostgreSQL 17.11 drove these changes with
an injected provider. The checkout was `2ef63a0` with the working-tree changes. No cloud resource was used.
Real compiled CPU workers have not yet run this path; that is the next step.

## What changed

Before this change, the prepared scaler only allocated workers for the active revision. A
staged candidate on a dedicated-worker provider therefore never warmed and could not be
promoted. Its worker would also have been released as stale, because staleness compared spec
digests.

- **Explicit surge.** `AllocateCandidateSurge` starts exactly one worker for a staged candidate
  ([allocator](../../pkg/directory/appdir/allocator.go)). The active revision is limited to
  `max_replicas` and the candidate to one. The app as a whole may use `max_replicas` plus one,
  and draining revisions count against that total. If the cluster budget has no room, the pass
  reports `SurgeRefused` and creates nothing.
- **Role recheck under the allocation lock.** Scale-out requires the revision to be active.
  A surge requires a staged desired revision that differs from the active one. Both also require
  an active, unsuspended app. A promotion, cancellation or supersession that lands after the
  scaler reads demand therefore cannot start a stale worker.
- **Revision-aware release.** A prepared worker is stale once its revision is neither active nor
  the staged candidate, or once its app is gone, inactive or suspended
  ([scaler](../../pkg/directory/appdir/scaler.go)). It is released only when empty.
  Legacy workers keep the spec-digest rule.
- **Revision-aware demand.** Held sessions count only on the active revision. Sessions pinned
  to an older revision drain in place and never cause new allocations. A paused app keeps its warm floor.
  Idle retirement selects replicas of the active revision only
  ([prepared scaler](../../pkg/directory/appdir/scaler_prepared.go)).
- **Probe-gated promotion.** Candidate readiness now uses the same ingress gate as admission.
  A worker-bound candidate needs a gateway-path probe at its current generation before it can
  be promoted ([deployments](../../pkg/directory/appdir/deployments.go)).
- **Settled release.** Released workers stay `terminating`, and count against quota, until a
  reconcile observes the provider's terminal state. This behavior was already present and is
  now exercised for prepared workers.

## Evidence

[The fleet tests](../../pkg/directory/appdir/scaler_prepared_test.go) use real PostgreSQL. They
seed the real starter image proof, record finished artifact preparations, and admit replicas
through the readiness trigger with enrolled, artifact-verified epochs.

| Scenario | Observed result |
| --- | --- |
| Warm floor | One worker for the active revision, then nothing more. |
| Staged candidate | Exactly one surge worker was created for the exact candidate revision, and it was not released as stale. A second surge returned `ErrNoCapacity`. A surge for the active revision and a scale-out for the candidate were refused. |
| Promotion gate | Refused with no ready candidate, then refused again with a ready candidate before its gateway-path probe. Succeeded after the probe. |
| Pinned session through promotion | With one session on each revision, the new revision's demand stayed at one and the old worker was kept. Once both were empty, only the old worker was released, terminated and confirmed. |
| Supersession and cancellation | The superseded candidate's worker was released and the new one warmed in the same pass. Cancelling released the candidate's worker, and later passes started nothing. |
| Surge refusal | At the cluster budget the pass reported one refused surge and the provider received no create. |
| Pause, suspend, resume | Pause kept the warm worker. Suspend drained and released it. Resume restored exactly the warm floor. |
| Queued demand and idle retirement | Three waiters on one-session replicas scaled to `max_replicas` and stopped there. Nothing was retired while sessions waited. Afterwards, one idle surplus worker was retired and released. |

The test fails under a mutation that counts held sessions on every revision: the pass then
allocates an extra worker for sessions pinned to the drained revision. Both fleet tests passed
with the race detector. Every PostgreSQL run used the registered local job wrapper, with
cleanup confirmed and the job settled.

## Not covered yet

- Real compiled CPU workers. The next step is two or more `sema-app prepared-worker` processes
  with Docker replicas, MinIO artifacts, worker ingress and a live WebSocket session pinned
  through promotion.
- CORE-05a: provider pagination, authoritative absence and duplicate quarantine beyond the
  existing reconcile.
- CORE-05d recycle and device-baseline checks, and the CORE-05e fault matrix.
- Per-organization queue, rate and cost limits beyond the cluster cap and `max_replicas`.
