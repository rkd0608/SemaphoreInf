# Dedicated-worker fleet acceptance matrix (CORE-05e, local)

On 2026-11-14 the CORE-05e acceptance criteria were mapped to tests, and the gaps were closed
with new acceptance scenarios on dedicated workers. The checkout was `744c860` with the
working-tree changes. Tests used PostgreSQL 17.11 and an injected provider; the real-worker rows
also used MinIO, Docker and compiled CPU workers. No cloud resource or GPU was used.

## How the acceptance tests work

[The acceptance tests](../../pkg/directory/appdir/acceptance_test.go) run the dedicated-worker
scaler and reconciler against a fault-injecting provider. It pages its listing, can lag, fail
pages, lose create replies and report every phase. It also records launch profiles, supports
direct inspection, owns volumes and interfaces, and can leak or refuse to delete a child.

After every pass the tests check four invariants:

- **No duplicate allocation:** each allocation is created at most once, and no provider
  resource has two live ledger owners.
- **No oversubscription:** the app's live allocations stay within `max_replicas` plus one, the
  active revision within `max_replicas`, each candidate at one surge worker, and the cluster
  within its cap. The organization stays within its fleet limit, no replica holds more sessions
  than its capacity, and no worker runs two replicas.
- **No premature release:** a terminated or absent allocation has no live resource and no
  remaining child of its own. Every live provider resource has a ledger owner with a cleanup
  path.
- **No stale promotion:** every promotion attempt succeeds exactly when the candidate has a
  ready replica, probed at its generation, on a running allocation with a live worker.

## Matrix

| Criterion | Evidence |
| --- | --- |
| Lost creates | Ambiguous creates are never retried and are resolved only by observation (`TestPgAmbiguousCreateIsNeverRetriedAndResolvedOnlyByObservation`). Absence needs a complete listing and an empty inspection after grace (`TestPgIncompleteListingConcludesNothing`). **New:** on dedicated workers a lost scale-out create counts as supply until concluded absent, then is replaced by a new allocation, each created once. |
| Delayed inventory and pagination | A failed or repeating page concludes nothing; a lagging fresh resource stays uncertain; a shutting-down one does not confirm (`TestPgIncompleteListingConcludesNothing`, `TestPgListingLagNeedsDirectInspection`). The EC2 launcher follows `NextToken`. **New:** a lagging fresh worker on the fleet is not ended. |
| Controller death | A restarted controller fences the old epoch and resumes from the ledger (`TestPgControllerRestartFencesTheOldOneAndResumesFromTheLedger`). **New:** the controller dies after an ambiguous surge create. The dead controller's next write is refused. The new controller counts the unknown surge as supply, creates no second one, and adopts the resource the lost reply made. |
| Late enrollment | A released allocation refuses a worker join, and the enrollment challenge binds only the provider reference recorded after create (`TestPgHostedArtifactUploadOnMinIO`, `TestPgDockerPreparedFleetRealWorkers`). |
| Stale readiness | A superseded epoch, a forged spec, revision or ingress identity, or a cleared verification epoch cannot report readiness (`TestPgHostedArtifactUploadOnMinIO`). |
| Failed candidates | **New:** a surge worker that never becomes ready is refused promotion, then released as dead past its startup bound. Its unconfirmed release still holds the candidate's single surge slot; once confirmed, a fresh worker warms, is probed and is promoted. |
| Pending termination | A failed termination stays visible and is retried (`TestPgFailedTerminationStaysVisibleAndIsRetried`), and a shutting-down instance holds quota (`TestPgListingLagNeedsDirectInspection`). **New:** an organization limit of one keeps the warm floor waiting until the previous release is confirmed. |
| Partial attachment deletion | Detached children are deleted, a detaching interface holds the release, and an inventory failure confirms nothing (`TestPgReleaseWaitsUntilNoOwnedChildRemains`). **New:** a refused volume deletion is reported, retried and observed gone before the release is confirmed. |
| Stuck device-baseline check | A device that does not return to its idle baseline fails the restart (`TestRestartRefusesWhenTheGPUDoesNotReturnToBaseline`, injected sampler). **New:** on the fleet, a worker whose recycle failed is released as dead and replaced only after confirmation, never above the cluster cap. No GPU hardware ran this path. |
| Warm floor | `TestPgPreparedFleetWarmsCandidatePromotesAndDrains`, `TestPgDockerPreparedFleetRealWorkers` |
| Bounded queued scale-up | `TestPgPreparedFleetScalesOnWaitersAndRetiresIdleSurplus` |
| Saturation | **New:** queued demand beyond the cluster cap stops at the cap. |
| Surge refusal | At the cluster cap no surge is created (`TestPgPreparedFleetWarmsCandidatePromotesAndDrains`; **new** under saturation). |
| Safe idle removal | One empty surplus worker at a time, never while sessions wait (`TestPgPreparedFleetScalesOnWaitersAndRetiresIdleSurplus`), after the cooldown (`TestPgIdleRetirementWaitsForTheCooldown`) |
| Rollback | Local workers: `TestPgLocalRolloutAndTrafficControls`. **New** on dedicated workers: rollback stages a fresh revision with the original release. Promotion is refused until it is probed, the old worker drains, and one worker remains. |
| Suspend | `TestPgPreparedFleetWarmsCandidatePromotesAndDrains`; with real workers `TestPgHostedArtifactUploadOnMinIO` |
| Delete | Organization archive drains local workers (`TestPgOrganizationArchiveWaitsForConfirmedCleanup`). **New** on dedicated workers: a pinned session keeps the worker, and the release then waits for the leaked volume. The archive completes only once the release is confirmed. |
| WebSocket pinning through promotion | `TestPgDockerPreparedFleetRealWorkers`: a live session stays on the old revision through promotion while new sessions reach the new one. |
| WebRTC pinning through promotion | **Not covered.** It needs the WebRTC signaling contract (CORE-03b). |

Three mutations were each caught by an acceptance invariant or report:

- Promotion ignoring the gateway-path probe was reported as a stale promotion.
- Quota usage ignoring unsettled releases was caught by the changed scale report.
- Surge demand ignoring unknown creates was also caught, but differently. The allocation
  transaction's own one-surge-per-candidate bound still refused the second surge, so no
  duplicate worker was created, and the changed report failed the test.

The full `go test -race ./...` passed with PostgreSQL, MinIO, Docker and the compiled binary.
Every run used the registered local job wrapper with cleanup confirmed.

## Not covered

- WebRTC pinning (CORE-03b).
- Faults on real cloud and GPU hardware: provider timing, IAM evaluation and a real device
  baseline. These belong to the approved hosted runs (CORE-06).
- A separate per-app delete for organization apps: deletion happens through organization
  archive.
