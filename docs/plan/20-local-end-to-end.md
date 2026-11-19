# Plan 20 — Observe the whole platform end to end, locally first

Status: **accepted, 2026-11-17.** Phase 0 is done; phase 1 is in progress.

## Purpose

Run the whole platform, wired as it is hosted, under realistic workloads, and **observe** it:
where time goes, what saturates first, how it reacts to load and faults. The output is
measurements that guide optimization. It is not a promise of any target.

Run it locally first, where a run is free and repeatable. Run the same workloads, dashboards
and reports in the cloud later, so local and cloud numbers compare directly.

Background: on 2026-11-17 eight paid W0 attempts each stopped at a new fault, because the
pieces had only been tested against simulations of each other. The fixes are in
[the phase 0 record](../verification/w0-run-fault-fixes-20261117.md).

## Decisions (user, 2026-11-17)

| Topic | Decision |
| --- | --- |
| Goal | Measure and observe to plan optimization. No pass/fail promise. |
| Scope | The full platform and the web console. The Python runner and model adapters come later. |
| Workers | Local serving workers: real workers as Docker containers, as MinIO stands in for S3. |
| GPU | Faked. Workers run CPU apps that declare a fake GPU type, so GPU quota and fleet rules still run. |
| Sign-in | The real Auth0 tenant for interactive sign-in. |
| HTTPS | A throwaway local test CA, trusted only by the test processes. No keychain change. |
| EC2 path | An EC2-timing simulator provider, for fault and timing scenarios. |

## The stack

Every hosted component is the real binary with its hosted configuration. Only the
infrastructure beneath it is local.

| Hosted | Local |
| --- | --- |
| ALB with TLS | TLS edge proxy in Docker, test-CA certificates |
| RDS PostgreSQL | PostgreSQL in Docker, TLS `verify-full`, `pg_stat_statements` on |
| S3, ECR | MinIO, an authenticated local OCI registry |
| API, 2 gateways, controller, TURN | `sema-app api`, `durable-gateway` ×2, `controller`, `turn-relay` |
| GPU worker VMs | Docker containers from the controller's Docker provider, running the real host agent |
| Customer machine | The real CLI, the load generator, Chrome for WebRTC, the console |

### Phase 1 building blocks (2026-11-17)

Organization apps run only on a *prepared-worker* provider, and only EC2 had one. The hosted
API also accepted only EC2 worker identities. Two additions close that gap:

- **`controller --provider local`** ([local_worker_provider.go](../../cmd/sema-app/local_worker_provider.go)):
  each allocation is a real `sema-app prepared-worker` process running the app in Docker. The
  provider performs the enrollment relay that Systems Manager carries on EC2, retrying until
  the allocation's provider reference is recorded. Boot grace defaults to 2 minutes.
- **`SEMA_WORKER_LOCAL_IDENTITY=1`** on `sema-app api`: accepts those workers' proof only when
  the API and object storage are both on numeric loopback.

The hosted organization API needs an OIDC issuer, so the local stack signs in through the real
Auth0 tenant from phase 1. Its callback URL is `https://api.sema.localhost:8443/v1/auth/callback`.

The harness acts as the operator, as the W0 runner does: it runs artifact preparation after
each deploy.

**Finding, 2026-11-17: organization deploys were CPU-only.** The deploy check written for
the two-slot local rollout agent (no GPU, at most one warm replica) also guarded hosted
deploys, so no organization could deploy a GPU app or keep two workers warm, although the
dedicated-worker scaler, GPU quotas and providers already supported both. Hosted deploys now
use `ParseOrgSpec`; only the local rollout agent and a local-organizations API keep the old
limits. Tested at the parser, API and scaler (a GPU app with `min_warm` 2 starts two workers).

**Finding, 2026-11-17: a second unbounded relaunch path.** The first full local run created
about 170 workers in five minutes. Each was refused at enrollment and exited, and the scaler
replaced it on the next pass: the dead-start backoff counted only workers the controller
released as dead, not workers that exited on their own. Failed starts now include any worker
that ended unexpectedly (terminating or terminated with no release reason) without having
had a replica. They share the same backoff, halt and `exited_before_ready` status report.
A create concluded absent is not counted; provider create failures have their own accounting.

**Finding, 2026-11-17: local enrollment needs unprofiled workers.** A profiled allocation must
enroll with a verified private route, and loopback is not private, so the API refused every
local worker (401). The local provider now declares no launch profile, as the real-worker
tests do, and the API uses the local verifier directly. The local and EC2 identities cannot
be enabled together.

The harness also found two of its own faults, both fixed: the preparation directory must
exist before `prepare-artifacts`, and `check` must not start a workload.

## What we observe

All of it lands on one timeline per run.

| Source | What it shows | State |
| --- | --- | --- |
| Controller metrics | Launch and start time, scaling decisions, pass time, uncertain and pending workers, lease loss | Exists |
| Gateway metrics | Admission latency, time to first response, upgrade time, app gaps, setup failures, live sessions | Exists |
| Relay and agent metrics | Media relay, alerts, worker state | Exists |
| Cold-start ledger | Time per step from launch to admittable | Exists |
| Session timing store | Per-hop client path timing per session | Exists |
| Usage records | Session minutes per organization and app | Exists |
| Load generator report | Client-side latency, echo timing, outcomes | Exists |
| Prometheus and Grafana | Collect and chart all of the above | **New** |
| Container stats | CPU, memory and network per component and worker | **New** |
| PostgreSQL statistics | Slowest and most frequent queries, locks, connections | **New** |

## Workloads

Each is a reusable profile for the existing load generator, plus scripted platform actions:

- **Steady:** a fixed session rate on one app. The baseline for every comparison.
- **Ramp and burst:** demand rising slowly, then a sudden spike to the cluster cap.
- **Cold start:** from zero workers, the time until the first session is served.
- **Churn:** many short sessions, connect and disconnect.
- **Long sessions:** sessions held for their maximum duration.
- **Scale down:** load removed; idle retirement and cooldown.
- **Rollout under load:** deploy, promote and roll back while sessions run.
- **Mixed tenants:** several organizations and apps competing under quotas.
- **Both transports:** each of the above over WebSocket and WebRTC through TURN.
- **Faults during load:** a worker killed, the controller or a gateway restarted, PostgreSQL
  slowed or restarted, MinIO or the registry unavailable, a worker that never enrolls.

## The run report

Every run writes one report into its run directory and a short summary into
`docs/verification/`:

- Configuration: commit, workload profile, component counts and versions
- Latency percentiles (p50, p95, p99): admission, first response, cold start by step,
  scale-up reaction, recycle, controller pass
- Resource use per component and per session
- The slowest database queries
- A timeline of platform events against load
- Run integrity: the run completed, no error was hidden, and teardown left nothing. These
  checks exist only so the numbers can be trusted.

Reports are kept per commit, so a change can be compared with the run before it.

## What local numbers mean

Meaningful locally: the platform's own overhead and behavior. That covers control-plane
decisions, gateway admission, scheduling, database load, scaling dynamics and fault reaction.

Not meaningful locally: VM boot time, real network latency, GPU and model performance, and
anything that depends on Mac hardware. Those come from cloud runs with the same report.

## Phases

| Phase | Delivers |
| --- | --- |
| 0 | **Done.** Fix the faults the 2026-11-17 W0 runs found. |
| 1 | The local stack with one command up and down, signed in through the real Auth0 tenant; Prometheus, Grafana and container stats; the steady workload; the first run report |
| 2 | The remaining workloads and both transports; PostgreSQL statistics; the console against the stack. **Done 2026-11-18** ([results](../verification/local-suite-20261118.md)): every workload over WebSocket and WebRTC, and the console on the API's origin (every page reviewed by the tester). |
| 3 | The organization and team journeys, with more Auth0 test users. **Done 2026-11-18:** 29 of 29 checks ([results](../verification/local-suite-20261118.md)); one finding, quota refusals losing their place, fixed the same day |
| 4 | Fault workloads and the EC2-timing simulator. **Done 2026-11-18:** worker, gateway, controller and PostgreSQL faults 30 of 30 checks; EC2 timing, never-enroll, MinIO, registry, edge and TURN outages 27 of 27 ([results](../verification/local-suite-20261118.md)). Finding: the exec-provider protocol has no inspect call |
| 5 | The same workloads and report on AWS staging, then a side-by-side comparison. Planned 2026-11-18 ([below](#phase-5-aws-staging)); no paid run approved yet |

## Phase 5: AWS staging

Run the local workloads against the hosted staging topology, with the same report, so the
numbers compare directly. Every paid window needs the user's explicit approval for that run.

### Starting point

- **No W0 window has ever finished on staging.** Each of the eight 2026-11-17 attempts
  stopped at a new fault. Phase 0 and the local phases fixed every one found, but the
  hosted path itself is unproven since.
- **The applied Standard vCPU quota is 8.** Four `t2.small` service hosts (1 vCPU each), a
  `t3.small` TURN host and one `t3.small` worker use all 8. Only one worker can run at a
  time, but most workloads need 2 to 4.
- **Staging collects no metrics.** The services expose `/metrics` only on private subnets,
  and nothing scrapes them.
- **The workloads assume local access**: `stack.sql` reads PostgreSQL directly, and faults
  stop Docker containers and kill processes.

### Built 2026-11-18

The harness runs against a **target** ([target.py](../../infra/localstack/target.py)). Local
and staging are its two implementations. A later production target would allow load,
the read-only checks and observation, but no faults.

- Workloads call only the target. Each fault workload declares the capability it needs and is
  skipped, with the reason, on a target that does not allow it. App caps are clamped to the
  target's worker count, and waits get its boot allowance (6 minutes on staging).
- The checks after load are operator reads that work without database access:
  - `GET /v1/operator/integrity`: open sessions, held slots, doubly owned resources.
  - `GET /v1/operator/database/statements` and `POST .../reset`: the slowest statements,
    or 409 when `pg_stat_statements` is not loaded.
  - The allocation listing also gives each allocation's release reason.
- [staging_target.py](../../infra/localstack/staging_target.py) drives the W0 `StagingRun`
  (apply, worker image, boot, verified teardown).
  - Operator calls go through an allowlisted `call` in `operator.sh`.
  - Faults: an instance terminated, a unit killed on its host, an RDS reboot with failover.
  - Metrics: Prometheus through Systems Manager port forwards, which needs the Session
    Manager plugin. CloudWatch covers RDS, the load balancer and every instance, including t2
    CPU credits. Each worker's launch, registration and enrollment are timed.
- `staging_freeze.py --suite` freezes a packet for three `t2.small` workers and two gateways in
  8 vCPUs, pinning the harness. [staging_suite.py](../../infra/localstack/staging_suite.py)
  validates the packet offline, and with `--run` creates staging, runs the workloads and tears
  down.

**Finding, 2026-11-18: nothing enrolls an EC2 worker by itself.** An operator runs
`worker-relay` (Systems Manager) for each new worker. The local provider relays its own
workers; the EC2 provider does not. In production a scale-up would wait unenrolled until the
provision grace released it. This is how the W0 runs got stuck.

**Fixed 2026-11-18 ([ADR-091](../adr/0091-worker-self-enrollment.md)):** workers enroll
themselves. A worker claims its own challenge with a provider proof bound to its allocation,
its recorded machine and its key, then redeems the challenge as before.
- EC2 user data and the local provider both launch self-enrolling workers.
- The runners and the staging target only watch; nothing relays.
- Local run `20261118-1421-346d`: 6 workloads, 30 of 30 checks, teardown verified.
  - 17 workers enrolled themselves, including the replacement after a worker kill and slow
    booting workers.
  - The 3 never-enroll workers had every claim refused (HTTP 401).

**First staging suite run, 2026-11-18 (`s5-20261118-1441-ebe9`): partial, teardown verified.**
- The six capacity workloads passed on AWS: steady, cold start, ramp, burst, churn and long
  sessions.
- 11 EC2 workers enrolled themselves, a median of 18 s after they first appeared and at most
  65 s.
- The eleven remaining workloads failed within a minute, starting 29.5 minutes after sign-in:
  the hosted CLI session had expired (HTTP 401). Fixed in
  [ADR-092](../adr/0092-long-lived-cli-sessions.md): a CLI session lasts 14 idle days, renews
  while it is used, and is capped at 90 days. The suite also signs in again after 15 minutes.
- Rerun the same day (`s5-20261118-1555-2ffd`): 7 more workloads ran, with the network lost
  mid-run and the run resumed with `--attach`. Findings are in the
  [verification record](../verification/local-suite-20261118.md).
- **Built 2026-11-18 (local, not yet on AWS):** every finding of the two runs has a fix on
  `main`: never-connected sessions move once and unreachable replicas leave admission at once
  ([ADR-093](../adr/0093-never-connected-session-reroute.md)); gateways leave the load balancer
  before stopping ([ADR-094](../adr/0094-gateway-readiness-and-drain.md)); clients retry
  refusals that name no session ([ADR-095](../adr/0095-client-upgrade-retry.md)); the API
  serves the console ([ADR-096](../adr/0096-console-served-by-the-api.md)); sessions can be
  listed and revoked ([ADR-097](../adr/0097-hosted-session-revocation.md)); the harness waits
  out network loss, finishes its teardown, and reports exact counts. The local edge now routes
  like the ALB, with no retry of its own. Details in the
  [verification record](../verification/local-suite-20261118.md).
- **Next:**
  1. Done 2026-11-19: the full suite ran locally against the ALB-like edge, 17 of 17
     complete; gateway-restart's 3 refused upgrades were each retried and served.
  2. The approved staging rerun (`s5-20261119-0012-0f6b`) stopped at role startup on a
     bootstrap allowlist mismatch, fixed with a guard test. Next: with the user's approval,
     the same rerun again.

### Build first (free, local): the original plan

1. **A staging stack adapter.** It gives `workloads.py` the same interface as the local
   `Stack`, backed by staging:
   - API and CLI through the public hostname.
   - `prepare` and `operator` through the operator API.
   - `sql` as read-only queries run on the API host through Systems Manager.
   - `kill` and `restart` as `systemctl` on the service hosts through Systems Manager.
   - A worker kill as `TerminateInstances` on that worker.
2. **Metrics.** Prometheus on the Mac scrapes each service through a Systems Manager port
   forward, so infrastructure stays unchanged. The report then has the same metrics as
   locally, plus CloudWatch for RDS and the load balancers.
3. **A fault map.** Skip the faults AWS manages for us, and run the rest as real events:

   | Local fault | On staging |
   | --- | --- |
   | Worker killed | `TerminateInstances` on one worker |
   | Gateway, controller, TURN restarted | Their service killed and restarted on the host |
   | PostgreSQL restarted | RDS reboot with Multi-AZ failover (more realistic than locally) |
   | EC2 timing | Real EC2: no simulator needed |
   | Never enrolls | A worker launched with enrollment disabled |
   | MinIO, registry, edge outage | Skipped: S3, ECR and the ALB are managed services |

4. **A dry run of the adapter against the local stack**, so harness faults surface for free.

### Windows (each one needs approval)

Each window creates staging, runs its workloads in one go, then verifies teardown. Setup and
teardown take about 35 minutes. The infrastructure costs well under $1 an hour (NAT gateway,
two load balancers, Multi-AZ RDS, small hosts). The cost of a failure is mostly time.

| Window | Runs | Needs |
| --- | --- | --- |
| A, smoke | Steady over WebSocket and WebRTC, one worker | Current quota |
| B, everything else | The phase 2 suite, the team journeys and the mapped faults | Quota raised to about 24 Standard vCPUs (four workers) |

Window A comes first because the hosted path is unproven. A fault there costs one short
window instead of a full-suite window. If A passes cleanly, window B runs the rest end to end.

### Then

A side-by-side report, local against staging, per workload: admission, cold start by step,
scale reaction, controller pass time and database load. The differences show what local
numbers can and cannot predict.

## Cleanup

Every container, network, volume and process carries one run label. Teardown removes them by
label and requires empty listings.
