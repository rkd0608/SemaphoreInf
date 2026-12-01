# Plan 28 local worker-path faults

2026-11-30 ET. This bounded `P28-FAULT` and ADR-120 check uses real PostgreSQL,
MinIO, a compiled CPU prepared worker and Docker. Both dial and link modes run
the same prepared WebSocket Echo release. The provider is a local-process fixture;
it is not an AWS or Nebius provider observation.

Each arm first opens a granted session, verifies its persisted allocation,
revision, replica, generation and gateway epoch, then orderly stops the gateway.
The client must receive Going Away and the session must settle with
`gateway_shutdown`. The fixture recreates the ingress client and gateway. Link
mode also closes the link listener and its held links, rebinds the same address,
and waits for the existing worker to reconnect itself. A fresh session must Echo
on the original worker generation under a newer gateway epoch. Orderly shutdown
is explicitly a normal end for reuse in the directory policy.

Next, the fixture opens another session and sends SIGKILL to the compiled worker.
The client must observe termination without a normal success close. Its durable
session must end as `upstream_disconnected` or `replica_lost`, and usage must match
the exact session lifetime, replica and reason. This case does not restore the
interrupted session.

A process kill leaves the app and secret-helper containers running. The test
records those owned leftovers, removes only resources labelled for that
allocation, and independently verifies their absence. This models outer machine
destruction in the fixture. Provider reconciliation must record the allocation
as terminated with `inner_cleanup=unobserved`; fixture cleanup cannot count as
a worker-confirmed inner stop. The scaler then starts a distinct allocation of
the same prepared revision. A newly granted session must Echo there, settle,
and the replacement must pass graceful release and provider confirmation.

All four sessions per arm require exactly one matching usage row. Three repeated
directory sweeps and allocator reconciliations must preserve the complete
session/usage snapshots. The campaign receipt checks those rows against the
captured epoch-bound worker/replica status and release pins, and requires both
unskipped Go arms plus cleanup covering the exact allocations.

This is a single local fault sample per mode, without a recovery SLO claim.
Abrupt gateway process loss, controller restart, the corrected RS-01 load cohort,
database failover, real-model state, hosted networking and actual provider cleanup
remain open. The hosted `P28-FAULT` verdict and paid-launch gate remain blocked.

The initial run `OnhFgs` passed both runtime arms and all selected regressions,
with independently confirmed cleanup. Campaign assembly refused its receipt
because the first validator expected `agent_epoch` on session rows. The schema
stores that epoch on replicas. The corrected validator joins the captured
worker/replica status and additionally refuses mismatched epochs. The initial
campaign report is retained as failed evidence.

Final run `0XB0Dx` passed both fault arms and campaign receipt validation.

| Local recovery observation | Dial | Link |
| --- | ---: | ---: |
| Orderly gateway stop to fresh verified Echo | 1.060 s | 1.254 s |
| Worker SIGKILL to replacement's verified Echo, including fixture cleanup | 6.635 s | 7.328 s |
| Gateway epoch before / after | 1 / 2 | 1 / 2 |
| Orphan containers removed for the killed allocation | 2 | 2 |

The killed sessions ended as `upstream_disconnected`; both lost allocations
retained `inner_cleanup=unobserved`. All eight fault/recovery sessions settled
once, with unchanged receipts after three settlement rechecks. These single
observations include local Docker scheduling and are not recovery SLOs.

The wrapper repeated the deployment, WebSocket, SSE and prepared lifecycle
checks. Its selected regression suites passed 98 Go, 56 load-test and 147 Python
tests; one external Echo load test remained explicitly skipped. All 821 source
identities remained unchanged during the run. Cleanup independently checked
eleven allocations and worker PIDs, removed the owned registry and relay, stopped
PostgreSQL/MinIO, and settled the registered local job.

The report is `/private/tmp/p28-worker-faults-final/campaign-report.json`, SHA-256
`25073063b17f556a5fc94210d395dcd7bf3b47985fa3c89096feb224b2ae70b3`.
Raw evidence is under
`/private/tmp/p28-worker-faults-final/sema-public-import-verification.0XB0Dx`.
Its source inventory SHA-256 is
`c2dec9a3692941a17a2b507db7210fc59dc339c071863f347f5ee4d3591467fe`.
The report hashes both fault receipts, Go events and cleanup/runtime inputs.

After the run, the wrapper's storage preflight command was restored to remove
two unused positional arguments introduced while expanding failure-log output.
The recorded storage test had passed. That wrapper-only correction passed
`bash -n` and diff checks; the compiled worker, fault fixture and receipt validator
are unchanged from the final run. Refresh the complete source freeze before
any paid campaign.

[Plan 28](../plan/28-deployment-recycle-economics.md),
[ADR-120](../adr/0120-worker-dial-out-link.md), and
[SSE comparison](plan28-sse-comparison-20261130.md).
