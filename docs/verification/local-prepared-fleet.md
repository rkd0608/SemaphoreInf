# Local prepared-worker fleet logic (CORE-05b/c, part 1)

On 2026-11-13, the dedicated-worker scaler gained candidate warming, revision-aware demand and
release, and a probe-gated promotion. Tests on real PostgreSQL 17.11 drove these changes with
an injected provider. The checkout was `2ef63a0` with the working-tree changes. No cloud resource was used.
Later the same day the path ran on real compiled CPU workers; see
[Real compiled workers](#real-compiled-workers-core-05-part-2).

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

## Real compiled workers (CORE-05, part 2)

On 2026-11-13 the same scaler drove real compiled workers on a local Docker host, checked out at
`3d9c98f` with the working-tree changes. The setup used PostgreSQL 17.11, a versioned MinIO
bucket, Docker 29.5.3 on darwin/arm64 and Go 1.25.0. No cloud resource was used.

[The test](../../pkg/appapi/prepared_fleet_test.go) `TestPgDockerPreparedFleetRealWorkers`
includes an in-test `localProcessProvider` that implements `appdir.PreparedRevisionProvider`.
Each create starts one compiled `sema-app prepared-worker --identity local-test --enroll-stdio`
process. It has its own artifact store, replica port and mutual TLS ingress port. The provider
reference is the identity the worker proves. After each pass, the operator step enrolls new
workers through the compiled `sema-app worker-relay`. It runs then because the challenge binds the
provider reference recorded when the create settles. `Terminate` sends SIGTERM. The listing
reports a resource as running until the process has exited and no container with the
allocation's label remains.

Every step ran through `appdir.ScaleOnce`, then `enrollPending` and `Allocator.Reconcile`, and
each pass's report was asserted exactly. Both revisions use the hosted chain from the artifact
test. The artifact went to MinIO in object chunks, and the compiled `prepare-artifacts --job`
CPU job prepared it. Each revision pins one runtime secret version, and the starter image proof
pins the image. Sessions ran through a durable gateway with a worker-ingress client certificate,
and the gateway probed every replica.

| Step | Observed result |
| --- | --- |
| Warm floor on A | `{Allocated: 1}` started one worker. It enrolled over the relay, verified the bundle, started the exact container, became ready and passed the gateway-path probe. The next pass changed nothing. |
| Session pinned to A | A granted WebSocket session through the gateway and the worker's mutual TLS ingress echoed on the A replica. With the session held, the pass changed nothing. |
| Stage B | Before preparation the pass reported `{Unallocatable: 1}`. After the compiled preparation job it reported `{CandidateAllocated: 1}`: one surge worker with a different allocation. Promotion returned `ErrCandidateUnready` until that worker served. |
| B warms | The surge worker became ready and passed the gateway-path probe. The A session kept echoing, and the pass changed nothing. |
| Promote | Promotion through the API returned 200. The A session echoed after promotion. A new session reached the B replica. The next pass changed nothing: the busy A worker was kept and B's demand needed no new worker. The A session echoed again afterwards. |
| A drains | After the A session ended, the pass reported `{ReleasedStale: 1}`. The A worker process exited and left no container (app or secret helper), volume or network. Reconciliation moved the allocation to `terminated` with "termination confirmed by provider listing". The B session kept echoing. |
| B serves on | After its session the B replica recycled to a new generation, passed the probe again and served the next new session. |
| Totals | The provider saw exactly two creates, one per revision, with no duplicate allocation ID. The ledger held two rows and no orphans. |
| Release B | The operator released the last worker. It stopped with nothing left behind, and termination was confirmed the same way. |

After every pass the test also checked that no replica held more sessions than its capacity, no
worker had more than one live replica, no replica had more live sessions than its capacity, and
no replica belonged to another revision than its allocation. The test passed with the race detector
in 29.7 s, under the registered local job wrapper, with cleanup confirmed and the job settled.
A mutation that counts held sessions on every revision fails the test at the post-promotion
pass: with one session on each revision, the pass returned `{Allocated: 1}` instead of nothing.
That run was also a registered, settled job, and the source was restored byte for byte afterwards.

Findings:

- **A released worker exits with status 1.** `Allocator.Release` revokes the worker credential
  before the provider terminates it, by design. The worker's shutdown path still closes every
  replica with a fresh two-minute context, so its containers, secret volumes and networks are
  removed. It then cannot record its stop receipt or leave: both calls return 401, and the
  process exits with `agent api stopped: 401 Unauthorized`. The control plane relies on the
  provider listing instead. The test accepts this exit only with that message, and it still
  requires the process exit, zero Docker resources and the confirmed listing. On EC2 the
  instance is terminated, so the exit status is not observable.
- **An in-flight retirement can be cut short by SIGTERM.** When the stale A worker was released
  while it was retiring its replica, the retirement's `docker` call was killed with the run
  context ("replica cleanup unconfirmed; slot held"). The shutdown path closed the replica again
  and removed it. Nothing leaked, but the log line looks like a failure.

The fixture work also produced shared test helpers. They are used by the existing
compiled-bootstrap and artifact tests as well:
[compiled worker and gateway helpers](../../pkg/appapi/compiled_worker_test.go) and the
[hosted artifact fixture](../../pkg/appapi/hosted_artifact_fixture_test.go).

## Not covered yet

- Real workers on EC2 or another cloud provider. The local provider proves the control-plane
  path, not provider listing, pagination or instance identity.
- CORE-05a: provider pagination, authoritative absence and duplicate quarantine beyond the
  existing reconcile.
- CORE-05d recycle and device-baseline checks, and the CORE-05e fault matrix.
- Per-organization queue, rate and cost limits beyond the cluster cap and `max_replicas`.
