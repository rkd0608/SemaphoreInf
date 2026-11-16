# Testing 18

Standing plan and session log for [Plan 18](18-platform-blueprint.md). Use disposable
staging workloads and real client connections. Freeze the release, run the agreed
scenarios, and record what happened. The [campaign plan](../verification/stress-campaign-plan-20261114.md)
defines the proposed load profiles and thresholds. This document governs how sessions
are run and keeps the record across releases.

## What you need to do

| When | Your part |
| --- | --- |
| Now | Identify the staging AWS account and preferred region. Use an account designated for staging. |
| Now | Choose the public API and TURN hostnames, for example `api.staging.example.com` and `turn.staging.example.com`. Confirm which public Route 53 hosted zone can serve them. The staging deployment will create the scoped records and certificates once authorized. [Route 53 hosted zones](https://docs.aws.amazon.com/Route53/latest/DeveloperGuide/AboutHZWorkingWith.html) |
| After choosing the API hostname | Register a staging OIDC web client. Its HTTPS issuer must advertise PKCE `S256`. Register `https://<api-host>/v1/auth/callback`, confirm the issuer URL and client ID, and identify the test sign-in account. Keep the client secret for process injection at run time. [Hosted sign-in contract](../verification/local-hosted-identity.md) |
| At W0 launch | Make a temporary AWS role session and the Auth0 client secret available to the run process. Keep credentials out of chat, the repo, and recordings. [AWS temporary credentials](https://docs.aws.amazon.com/IAM/latest/UserGuide/id_credentials_temp.html) |
| During W0 | Complete one browser sign-in when the staging endpoint is ready. For the independent onboarding session, follow the written quickstart and record where it works or where you get stuck. |
| Before W2 | Confirm the GPU workload and arrange the EC2 GPU quota in the chosen region. W0 and W1 use CPU workers. |

The first handoff is the account and region, the two hostnames and hosted zone,
and the OIDC issuer and client ID when available. The staging build and run
operator owns Terraform, the fixture images and data, release pins, test identities
and grants, credentials wiring, load generation, evidence capture, and teardown.

**Staging inputs received, 2026-11-16.** The account, region, public zone, API and
TURN hostnames, and Auth0 web client configuration have been supplied. Public DNS
queries returned the delegated Route 53 name servers and no destination for either
hostname. The Auth0 discovery document confirmed HTTPS issuer and PKCE `S256`.
The user confirms the API callback is registered. The API and relay deployment
will create destination and certificate validation records in the delegated zone.
The API uses ACM at the load balancer. TURN terminates TLS on the relay with its
own publicly trusted certificate.

**W0 authorization, 2026-11-16.** The user authorized proceeding toward the
AWS bring-up and directed that W0 omit a spending cap. Freeze the release,
test scope, time limit and teardown before launch. Record estimated and
actual AWS cost with the session evidence.

The operator will provide the approved run command with a masked prompt for
`SEMA_OIDC_CLIENT_SECRET`. Use the existing [hosted runner pattern](../../infra/hosted-run/README.md)
to deliver it through stdin to a run-scoped SSM `SecureString` for the API role.
Remove the parameter with the window's teardown. Keep the value out of the
frozen packet and Terraform inputs and state.

## What we can exercise today

The local column is a source of executable scenarios. The AWS column is the
corresponding end-to-end proof to collect in staging.

| Area | Evidence available now | AWS session |
| --- | --- | --- |
| Developer to live endpoint | Local sign-in and org authorization, image publication, artifacts and sealed revision, prepared CPU worker, scoped session grant, usable WebSocket and decoded WebRTC. [Local identity](../verification/local-hosted-identity.md) · [Image publication](../verification/local-image-publication.md) · [Artifact and worker proof](../verification/local-worker-enrollment.md) · [Client proof](../verification/local-cli-session-lifecycle.md) | W0 guided workflow. W1 includes a separate recorded independent onboarding attempt when the hosted quickstart is ready. |
| Provider and private network | AWS orchestration and Terraform checked offline. Instance identity and SSM tested with simulated responses. PostgreSQL and Docker exercised verified route binding and the CPU worker path. [AWS draft](../verification/ec2-cpu-worker-run-draft-20261113.md) · [Route proof](../verification/local-worker-private-route.md) | W0 real EC2, SSM, private TLS ingress, public TURN, and owned-resource teardown. |
| Load, isolation and lifecycle | Local compiled load generation, fail and deny accounting, fleet limits and reconciliation, two-gateway resident reconnect, detached rollout, and browser media. [Profiled load](../verification/local-profiled-load.md) · [Fleet acceptance](../verification/local-fleet-acceptance.md) · [Resident WebSocket](../verification/local-resident-websocket.md) · [Resident WebRTC](../verification/local-resident-webrtc.md) | W1 both transports under load, burst beyond capacity, competing tenants, faults, rollout, rollback and soak. |

**Current readiness, 2026-11-16.** The [W0 runner and launch instructions](../../infra/terraform/staging/README.md#run-w0)
are ready for the first AWS attempt. Launch needs the temporary AWS role,
the tester's Auth0 user ID and the Auth0 secret at the masked prompt. W1 follows W0 and needs two gateways, functioning load generators,
and the chosen fleet and fault controls. W2–W4 cover the later GPU and comparison
work in Plan 18. Local, simulated, CPU staging, and GPU staging evidence each
carry their environment label in the session log.

The [staging network, TURN, API edge, PostgreSQL, ECR and role startup](../../infra/terraform/staging/README.md)
passed offline checks. The runner passed a simulated rehearsal and a failure
case, and its WebRTC evidence fields passed a real local Chrome and TURN
test. The live test and teardown evidence will be recorded in this log.

## Session rules

1. **Freeze before starting.** Record the Git revision, infra and migration
   versions, worker AMI, app images and artifact digests, fixture and client versions,
   region and topology, capacity and queue settings, load seed and schedule, named fault
   injections, expected outcomes, timing limits, planned retained resources, and cost estimates.
   Tie every scenario to evidence available from the frozen candidate.
2. **Observe during the run.** Product failures stand as results. Preserve the failing
   data and record which dependent scenarios became blocked. Keep the release, workload,
   topology, thresholds, timeouts, and tuning frozen. Run planned fault injections
   one at a time. Rollout and rollback in W1 use the predeclared revisions.
3. **Fix only unforeseen execution errors that prevent a valid observation.**
   A broken capture mount or an unrelated failure of a load generator can qualify.
   A valid observation of failed admission, dropped media, a leak, or bad billing
   stands even when the product behavior was unexpected. Capture the original
   evidence first, record the affected case as blocked or invalid as appropriate,
   and log the smallest correction with the time, reason, and changed input. Any
   repeat gets a new attempt entry and must fit the window's frozen authorization.
   A product release change belongs to a later frozen run.
4. **Close the session.** Stop affected work on loss of observability, a safety
   invariant breach, or the frozen time limit. Capture the evidence and
   run the teardown even if an earlier step failed. Check the provider's actual
   inventory against run tags and the explicit retention list. Log pending cleanup
   and invoice reconciliation as open until the evidence is available.

Use `pass` or `fail` for a valid observation against a frozen criterion,
`blocked` when a prerequisite prevents execution, `invalid` when the evidence
cannot support a verdict, and `not run` when the case was outside the attempt or
was skipped. Give the reason and evidence for each. A generator-bound measurement
can describe the generator and is invalid for a platform capacity verdict.

## W0 · AWS bring-up rehearsal

Run a single CPU session per transport. The fixtures are the WebSocket echo app
and the [WebRTC media fixture](../../apps/fixtures/webrtc-media). Capture the
timeline from sign-in and clean deploy through client close and infrastructure removal.

| Case | Pass evidence |
| --- | --- |
| W0-01 · Sign-in and release | Browser-backed CLI login reaches the intended organization. The frozen image and artifact are accepted, prepared, and staged against the expected revision. |
| W0-02 · Worker boot and readiness | A real private EC2 worker bootstraps, enrolls through SSM, verifies the pinned artifact, starts the exact container and passes the gateway-path mutual TLS probe before it admits a session. Record allocation and instance identities and phase times. The runner writes a direct inspection and termination receipt for each instance. |
| W0-03 · WebSocket from client to worker | A scoped grant reaches the public gateway, the echo returns the matching tagged payload, and close settles one usage row. Confirm the worker can return to ready with the expected generation change. |
| W0-04 · WebRTC through public TURN | A browser proves a relay-selected connection, decodes a frame, sends a distinct control and decodes the changed frame. Capture ICE path, timing and a sanitized visual record. Close the session, confirm relay teardown, and find exactly one settled usage row. |
| W0-05 · Measurement and cleanup | Join each client attempt to its logical session, revision, replica and allocation, settled usage, and phase cost observation. Show the timing and estimate provenance and the tenant timing ingest receipt. Confirm zero unsettled test sessions or holds and no unexpected owned AWS resources after teardown. |

## W1 · CPU fleet stress test

Freeze a safe ceiling and measure actual capacity `C` for each workload before the
load steps. Keep CPU voice-shaped echo and synthetic video results labeled by
transport and fixture. Run same-region clients for paired transport comparisons.
Use the production-shaped arrival schedule and separate load phases recorded in
the [campaign plan](../verification/stress-campaign-plan-20261114.md#4-windows).

| Case | Workload and observation |
| --- | --- |
| W1-01 · Warm admission and ramp | Step through 0.5×, 0.8× and 1.0× measured capacity. Capture offered and admitted throughput, queue wait, first useful output, cadence, successful and failed minutes, and generator headroom. |
| W1-02 · Burst and recovery | Push to 1.5× then 2× capacity. Observe bounded queues, explicit refusals, goodput, recovery, scale-out, and safe return to warm floor. Count held slots and live allocations against their caps throughout. |
| W1-03 · Two-tenant isolation | Drive abusive demand from one test organization while the other runs a healthy workload. Track each tenant's admission tail and service quality, and verify cross-tenant read and admission attempts are denied. |
| W1-04 · Deploy and revert under load | Promote and roll back the pinned revisions. Verify connected and detached sessions stay on the original worker generation, fresh sessions reach the selected revision, and old workers retire after their holds settle. |
| W1-05 · Faults and reconnect | Exercise gateway drain/crash, controller restart, DB failover, worker loss, relay loss, and reconnect bursts as individual cases. Check same-session useful output for eligible resident reconnects, explicit state loss when the worker is gone, one owner, and one settlement per logical session. |
| W1-06 · Soak and reconciliation | Run the two-hour production-shaped load and four-hour soak at 0.6× capacity as budgeted in the frozen schedule. Observe drift in memory, goroutines, DB state, cadence and leases. Reconcile usage, provider costs and tagged teardown after load. |
| W1-07 · Independent developer journey | A tester follows the pinned hosted quickstart through sign-in, deploy, first useful output, diagnostics, rollback, usage export, and teardown. Record elapsed time and each point that required help. |

Use `sema-app load` for repeatable offered load and scoped usage reconciliation.
Use the resident reference-client scenarios for same-session reconnect and retain
the worker generation and distinct follow-up output as evidence. The load
generator's fresh reconnect case measures a separate, replacement session.
[Load command and report](../verification/local-profiled-load.md)

**Measure separately.** Record client-observed latency and cadence, plus the platform
contribution using matched direct-to-container and through-platform samples. Separate
WebSocket admission and WebRTC admission, signaling, ICE, and decoded media.
Report platform-added jitter against the matched source or direct run. Use a private
baseline path and report one-way results only with bounded clock or instrumentation
error. Record sample counts, percentiles, missing samples and uncertainty. Report
raw client duration and each documented billing adjustment before calculating usage
drift. Report estimated, reserved and invoiced cost separately. Compare measured
targets with [Plan 18's proposals](18-platform-blueprint.md#performance-targets);
monthly availability and GPU economics have their own observation windows.

## Session log

Append one row and one record per attempt, including an aborted session. Keep the
summary and recording links in this document. Store detailed dated reports and
sanitized machine-readable outputs in [verification](../verification/), for example
`staging-w1-YYYYMMDD-01.md` and its JSON companion. Link larger
screen recordings or raw captures from the approved private storage location.
Record the browser's decoded output and the CLI transcript where useful, with
credentials, grants, customer content and private identifiers removed. Use fixture
IDs in the shared record and preserve the attempt-to-session join.

| Attempt | Date and UTC interval | Window and frozen release | Result | Recordings, report and cleanup |
| --- | --- | --- | --- | --- |

| w0-20261116-1821-d15c | 2026-11-16, 18:22–18:42 UTC | W0 · `4ac9d14a8d14ecf24cb471210b0fa01e11a25c70710d1878fc8f7cb60fb05131` | Failed during AWS provisioning. EC2 denied the controller launch because of the regional Standard On-Demand vCPU quota. | Terraform state empty. The AWS tagging index still returned deleted resources when the runner wrote its report. Direct AWS checks later confirmed teardown. |

### W0 attempt 1 · provisioning failure

No browser sign-in, fixture sessions, or latency measurements ran. The existing
topology needs 14 Standard On-Demand EC2 vCPUs in us-east-1 at peak while both
fixture workers remain warm. The applied quota checked after the failure was 8.
The next packet freeze checks the applied quota before Terraform can provision
anything. The launcher now reports stage transitions and when cleanup begins.
The first quota request was for 12 vCPUs, which covers infrastructure and one
fixture worker. AWS allows one open request per quota and rejected the follow-up
request for 14 while the first was pending.

For the next attempt, W0 captures the WebSocket session and recycle evidence,
then suspends that fixture and verifies the worker has terminated before
starting WebRTC. The builder is also confirmed terminated before the fixture
workers start. The revised run fits within 12 vCPUs. Both sessions still join to
the final usage export. The cleanup verifier checks the owning EC2 APIs when
the tagging index still lists resource types observed in the first teardown.

The new packet also captures the WebRTC worker's terminal status after recycle
and relay closure. The [phase cost join](../verification/local-worker-phase-cost.md)
uses directory timestamps and prices each observed worker interval once at the
frozen estimate. This estimate excludes the shared staging infrastructure and the
actual bill.

The runner's original report is retained in the private local run directory.
The later teardown verification found no live tagged EC2 instances, EBS volumes,
VPC endpoints, or security group rules. The tagged NAT gateway was deleted and
RDS reported the database absent. The runner independently verified empty worker,
image, snapshot, parameter, and Terraform state listings. AWS cost is unreconciled.

### Record template

```markdown
### <window>-<YYYYMMDD>-<attempt>

- UTC start/end, operator and observers
- Frozen packet and release, environment, workload hash and seed, load/fault schedule
- Frozen time limit, stop events, estimated and invoiced cost, reservation if applicable
- Evidence links for recording with timestamps, client report, release and worker
  timeline, metrics, settled usage, and tagged inventory

| Case | Frozen criterion | Observed result and timestamp | Status | Evidence |
| --- | --- | --- | --- | --- |

- Unforeseen execution errors and corrections, if any, with before/after evidence
- Teardown and retained resources, plus date of invoice reconciliation
- Follow-up findings for a future build or session
```
