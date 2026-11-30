# Plan 28 local prepared lifecycle rehearsal

2026-11-30 ET. Run `LwKz71` passed the prepared CPU rehearsal with all 815 source
identities matched. The harness confirmed the local database, object store, worker
and allocation-labelled Docker resources were clean and settled the job.

| Observation | Single local CPU sample |
| --- | --- |
| Cold allocation | Replica generation 1, worker epoch 4, waited 1.982 s to ready and 4.985 s to a successful gateway-path probe, measured from the replica's cold start. |
| Useful output | The granted WebSocket returned the expected Echo payload 24.602 ms after request start. Admission completed at 20.479 ms. The workload client captured those durations with its monotonic clock. |
| Recycle | The same replica reached admittable generation 2 in 1.508 s from recycle start. The starts endpoint retained the six completed phases and one accepted CPU release check. This fixture had zero GPU memory or process checks. |
| Usage | Exactly one billed PostgreSQL usage row matched the ended session, its original generation, replica, start, end and end reason. It recorded 0.000213 billed session-minutes. |
| Readiness | The original generation was ready before the client request within the declared clock bounds. Full warm eligibility remains unknown and `warm_hit_rate` is null. |

The fixture also verified prepared artifacts and read-only secret mounts. The
dispatcher records scoped checks for session, recycle, capacity and closeout.
Each umbrella case remains blocked while it has open assertions. Run `LwKz71`
also repeated the prepared delivery gate, including all seven dedicated tests,
98 selected Go checks, 56 load tests and 118 Python checks. The optional external
Echo test was skipped.

The paired dial/link and direct/platform timings, HTTP stream and WebRTC cohorts,
full deployment timing, repeated model recycles, capacity arms, real-model soak
and cost reconciliation remain open. All 13 hosted verdicts are blocked.

Report `/private/tmp/p28-lifecycle-01a22df4/campaign-report.json` has SHA-256
`f0a368913ee668a0aca35b2b57b9b2cef12738dd0f154389ae4c892f277dc7f1`.
It hashes the raw worker starts and client timing in `lifecycle.json`, the before
and after readiness snapshots, the join evidence, and the test and cleanup logs.
The lifecycle evidence SHA-256 is
`5e2b76147a057bf7a91ebca43b7b02c800570842ce37274057097cef430deb5d`.

[Prepared delivery evidence](plan28-delivery-rehearsal-20261130.md) and [Plan 28](../plan/28-deployment-recycle-economics.md).
