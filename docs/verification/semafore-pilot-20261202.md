# Semafore pilot-shaped run, 2026-12-02 (s5-20261202-1923-165c)

Real AWS stack in us-east-1 behind api.semafore.app and console.semafore.app: 2 gateways, controller,
API, relay, analytics, Multi-AZ RDS PostgreSQL 17 (db.t4g.medium), 2 CPU workers (t3.small).
CLI signed in through console.semafore.app (device code). Plan 84cf3b15f76c, status **partial**:
16 of 18 workloads passed. The stack was kept up after the run.

Times are milliseconds, p50 / p95. "Wait" is admission queue time; "first" is the first useful reply
after admission. Deploy is seconds from `sema-app deploy` to ready.

| Workload | Result | Sessions | Wait p50 / p95 | First reply p50 / p95 | Deploy s |
| --- | --- | --- | --- | --- | --- |
| steady-reuse | complete | 30, outcomes {'ok': 30} | 175 / 8,311 | 24 / 34 | 55.07 |
| cold-start | complete | 1, outcomes {'ok': 1} | 68,111 / 68,111 | 51 / 51 | 2.71 |
| ramp | complete | 24, outcomes {'ok': 22, 'generator_limited': 2} | 41,870 / 65,772 | 32 / 62 | 33.52 |
| burst | complete | 12, outcomes {'ok': 12} | 40,950 / 66,552 | 26 / 35 | 31.02 |
| churn | complete | 200, outcomes {'ok': 200} | 185 / 309 | 30 / 63 | 25.3 |
| long-sessions | complete | 8, outcomes {'ok': 8} | 538 / 546 | 36 / 38 | 24.55 |
| http-stream | failed | - | - | - | - |
| rollout | complete | 40, outcomes {'ok': 40} | 173 / 6,294 | 27 / 85 | 24.49 |
| tenants | complete | 16, outcomes {'ok': 16}; 15, outcomes {'ok': 15}; 15, outcomes {'ok': 15} | 65,181 / 121,899 | 25 / 39 | 20.14 |
| webrtc-steady | complete | 12, outcomes {'ok': 12} | 76 / 11,157 | 281 / 338 | 22.24 |
| webrtc-burst | complete | 6, outcomes {'ok': 6} | 22,242 / 35,154 | 257 / 406 | 24.34 |
| console | complete | 10, outcomes {'ok': 10} | 181 / 229 | 29 / 36 | 24.36 |
| team | failed | 4, outcomes {'refused': 4} | - | - | 24.63 |
| worker-kill | complete | 40, outcomes {'ok': 38, 'disconnected': 2} | 6,188 / 6,249 | 26 / 37 | 28.61 |
| gateway-restart | complete | 40, outcomes {'ok': 38, 'disconnected': 2} | 172 / 7,898 | 24 / 36 | 26.32 |
| controller-restart | complete | 40, outcomes {'ok': 40} | 30,720 / 39,838 | 43 / 117 | 22.79 |
| postgres-restart | complete | 40, outcomes {'ok': 36, 'connect_error': 4} | 220 / 2,996 | 27 / 54 | 24.35 |
| turn-outage | complete | 2, outcomes {'refused': 2}; 3, outcomes {'ok': 3} | 126 / 336 | 236 / 522 | 23.4 |

## Failures

- **http-stream**: `KeyError: 'http_stream'`. The release pack has no HTTP-streaming fixture
  (`staging_target.py` reads `plan["fixtures"]["http_stream"]`; the pack holds websocket and webrtc only).
  A harness packing gap; the product path was not exercised.
- **team**: the "second person" acted like the owner's own account: they could read the organization
  before joining, and redeeming the invitation sent to the second email returned 404, so every role
  check after it failed. Most likely the second browser profile reused the owner's sign-in (not yet
  confirmed by comparing subjects). The quota step was refused with HTTP 503
  for all 4 sessions; its cause is not yet checked.

## Reading the numbers

- Once a worker is warm, first reply is about 25-35 ms p50 for WebSocket and 260-280 ms for WebRTC.
- Admission waits of 40-68 s (cold-start, ramp, burst, tenants, controller-restart) are new CPU workers
  launching (controller launch p50 45 s). Warm capacity, not the gateway, sets the wait under bursts.
- Faults: a worker kill and a gateway restart each dropped 2 of 40 live sessions; a PostgreSQL failover
  gave 4 of 40 connect errors; a controller restart and a TURN outage lost none that were admitted.

Raw reports: `dist/semafore-pilot-20261202/work-2/<workload>/report.md` (not in git).

## Retained CPU pilot follow-up

`http-stream-01-ca` completed on the existing `us-east-1` stack at 6:40 p.m. ET. At concurrency
three, the load client received 12 reads on each of six successful requests, with 611–629 ms of
healthy streaming per request. All six usage records matched. The integrity read found zero open
sessions, held slots and duplicate provider owners. Suspension was acknowledged and the app's
allocation ledger emptied in 62.7 seconds. A separate EC2 read found zero instances in pending,
running, stopping or stopped state under the pilot's exact worker cluster tag. The stack stayed up.

The original HTTP failure and the `http-stream-01` local TLS setup interruption both remain in
`work-2/result.json`. The first setup stopped before a workload started. Its Python interpreter
had no default CA bundle, and the system bundle restored normal certificate verification. The
completed attempt used the original frozen CLI and Python image archive with a supplemental
weights-free fixture spec. SSM read the running API binary as `2e92a701…` and both gateways and
controller as `d00e5619…`. The original plan digest applies to the original freeze. The result's
`pilot_evidence.entries` carries the new fixture, runner and role digests for the attached attempt.
[Single pilot result](../../dist/semafore-pilot-20261202/work-2/result.json) ·
[Hosted stream and release observation](../../dist/semafore-pilot-20261202/work-2/pilot-attempts/http-stream-01-ca/http-stream/observation.json).

The original run still records 16 of 18 complete. With the HTTP rerun, 17 of the original 18
workloads have a passing observation. The separate second-user identity and quota investigation
remains open.

`private-delivery-01` resumed a two-file upload after the first 49 bytes were committed. The
worker verified the full 99-byte bundle and produced the first metered reply in 21.919 seconds
from invocation. The unchanged upload was already complete. The harness then requested another
preparation job for the active, ready revision and received HTTP 409. The preparation endpoint
refuses to replace a finished job. This attempt did not measure an unchanged reply or changed
promotion. App release was verified in 62.9 seconds and the stack stayed up.
[Private delivery observation](../../dist/semafore-pilot-20261202/work-2/pilot-attempts/private-delivery-01/prepared-delivery/observation.json).

## Full retained-stack rerun

`original-matrix-01` started at 6:52 p.m. ET with a 150-minute window under the operator's exact
approval. It uses the same 18 workload names and order as the baseline, with a new test organization
and attempt-specific app and image identities. The team case requires a distinct Auth0 subject. The
window includes the original fault injections, capped at two concurrent `t3.small` workers, and the
stack remains retained. The existing result is the destination for final statuses and metrics.
[Approved scope](../../dist/semafore-pilot-20261202/work-2/pilot-attempts/original-matrix-01-review/scope.json).

## Plan 28 historical GPU comparisons

## Final CPU rerun analysis, December 3

The matrix completed all 18 workloads in approximately 69 minutes. Its recorded verdict is
partial, with 15 complete and three failed. The 518 client attempts comprise 510 OK outcomes,
four disconnects during injected faults, one generator-limited ramp attempt, one no-media
outcome during RDS failover and two expected TURN refusals. These mixed scenarios do not define
a production availability percentage. Every primary workload app had verified release.

| Metric | Original pilot | Completed rerun |
| --- | ---: | ---: |
| Steady admission p50 / p95 | 175 / 8,311 ms | 171 / 8,225 ms |
| Steady first useful output p50 / p95 | 24 / 34 ms | 25 / 38 ms |
| Cold-start admission | 68.11 s | 20.13 s |
| Ramp admission p95 | 65.77 s | 65.78 s |
| Burst admission p95 | 66.55 s | 60.87 s |
| Churn admission p95 | 309 ms | 262 ms |
| WebRTC steady first useful output p50 / p95 | 281 / 338 ms | 264 / 289 ms |
| Rollout completed sessions | 40 / 40 | 40 / 40 |
| Churn completed sessions | 200 / 200 | 200 / 200 |

The rerun median API-deploy-to-ready time was 22.3 seconds across 18 workloads, excluding
earlier image publication and upload. Suspension to confirmed app release had median 64.45
seconds and maximum 214.3 seconds. That includes provider release and polling and has a different
boundary from GPU replica recycle. Repeated measurements on a kept environment can have different
caches and worker state, so these changes do not establish an isolated optimization speedup.

Worker loss and gateway restart each disconnected two of 40 sessions. Both served all 32 sessions
requested after the fault. The lost worker allocation released in 121.9 seconds and replacement
readiness took 141.9 seconds. Controller restart served all 40 sessions, respected the two-worker
cap and restored its warm floor. Its admission p95 was 39.99 seconds. TURN correctly refused
both outage attempts and served all three after recovery.

RDS failover took 92.2 seconds to return available. All platform processes survived and integrity
ended at zero open sessions, held slots and duplicate live owners. Clients saw 39 OK sessions
and one session with no useful output. Usage matched all 40 client sessions, but also contained
unattributed session `70c9eae27d602e4fc74b7b852d609035`. Its complete observation records
`session_minutes` as `0`, equal admitted and ended timestamps and `end_reason` as `replica_lost`.
Reconciliation failed. This record does not establish an extra monetary charge or explain the
additional admission. The no-output session has a different ID.

Tenant load failed deploying helper app `tenantb`, before its traffic measurements. Team passed
all 26 identity, role, key, quota and audit checks, including four quota sessions served in order,
then failed deploying helper app `toarchive`. Both helpers returned HTTP 409. The earlier pilot
used those same names, while the rerun used new organizations. The runner isolated primary app
names but kept these two helpers fixed. The registry's global name ownership guard rejects
cross-organization reuse. This source-supported explanation still needs a fresh-name rerun for
tenant load and archive coverage.

The running API was `2e92a701…`, with controller and gateways at `d00e5619…`. These observations
belong to that mixed release. The separate private-delivery preparation conflict remains open.
This CPU fixture campaign leaves Plan 25 non-burstable RDS L2, Plan 27 private Nebius, and current
Plan 28 GPU recycle, capacity, soak and cost qualification open.

The saved teardown log records successful destruction of 147 Terraform resources. Continuation
state records the later scoped absence checks and a KMS key pending deletion. The workload result
retains its earlier kept-stack closeout, and teardown is recorded separately. The landing and
installer remain retained. This analysis used saved records without new provider calls.
[Completed attempt and original observations](../../dist/semafore-pilot-20261202/work-2/result.json) ·
[Teardown log](../../dist/semafore-pilot-20261202/teardown-manual.log).

## Historical GPU detail

These completed L40S measurements ran on separate stacks. Each case in the pilot result links its
source freeze, release, topology, observation and exact attempt, including the successful resumed
Phase 2 recycle case. Each TTFT row has 110 measured pairs after 10 warmups, with 128 tokens per
request at concurrency one. Recycle times are from hang-up to the next admission.

| Historical arm | Run | Paired TTFT overhead p50 / p95 / p99, ms | Proxied tokens/s p50 | Echo / vLLM recycle p50, s |
| --- | --- | ---: | ---: | ---: |
| Phase 2 | `s5-20261127-2004-39c4` | 60.57 / 87.18 / 106.27 | 110.01 | 8.0 / 61.3 |
| Phase 2b `directory` | `s5-20261128-1319-1094` | 15.78 / 23.14 / 47.02 | 111.30 | 10.52 / 65.4 |
| Phase 2b `local` | `s5-20261128-1605-1fd2` | 0.29 / 5.92 / 10.17 | 110.85 | 10.51 / 65.4 |

Phase 2 ran on `db.t4g.medium`. Both Phase 2b arms used `db.m6i.large`, two AWS Stockholm gateways,
an in-region driver, and the same Nebius Stockholm L40S preset `1gpu-8vcpu-32gb`. The recycle tails
included 111.9 s and 123.7 s vLLM waits, with 29 of 31 ready samples per arm. Those observations
predate the local reduction from four Docker inspections to one for the replacement checks, and
the release timing, counter and residue instrumentation. Hosted timing for those changes is pending.
[Phase 2](bench-phase2-20261127.md) · [Phase 2b](bench-phase2b-20261128.md) ·
[Replacement checks](plan28-recycle-inspection-20261129.md) · [Release measurements](plan28-measurements-20261129.md).

## Remaining qualification for Plans 28, 27 and 25

| Scope | Evidence and next gate |
| --- | --- |
| Plan 28 current matched GPU comparison | The current L40S release rebuild verified the historical L40S app specs and model bundle hashes. The locally validated bake proposal pins one L40S for up to two hours and the same source image and runtime OCI digests. Nebius reports `compute.image.count` usage `5` against limit `5` in `eu-north1`. A free image slot, exact-diff review and fresh approval are required for the bake. Platform catalog and project quota readings leave schedulable GPU capacity unverified. |
| Plan 28 GPU recycle, capacity and soak | Pending. Run on the selected GPU placement with one release across the scoped windows. Collect hang-up to re-admission, release phases and residue for the 31-session recycle cohorts, warm-floor admission and capacity economics, and a continuous hour of cadenced model output. Pricing and invoice reconciliation remain open. |
| Plan 28 hosted CPU delivery and identity | The retained stack can exercise private upload and rollout. Public import requires an allowed source on the deployed API. Console and load observations above belong to the original retained topology. The second-user test needs a verified distinct login. |
| Plan 27 private Nebius worker | Local outbound-link and isolation fixtures are available. Hosted proof requires the approved worker IAM and destination policy, no public worker address or ingress, the dial-out topology with gateway server certificates, and allowed/denied destination, epoch and release receipts. The retained pilot uses EC2 CPU workers. |
| Plan 25 admission L2 | The live pilot database is `db.t4g.medium`, PostgreSQL 17.12 Multi-AZ. Existing pilot ramp, burst and fault results qualify their observed workload only. L2 requires the non-burstable stack, P1–P8, saturation ramp and 10× burst, in-load RDS failover and gateway kill, and the admission stage limits of p50 <5 ms and p99 <15 ms. The hosted D4 boundary stays open. |

[Plan 28](../plan/28-deployment-recycle-economics.md) · [Plan 27](../plan/27-private-worker-networking.md) ·
[Plan 25](../plan/25-production-admission.md) · [Local D4 proof](plan25-d4-idle-20261202.md).
