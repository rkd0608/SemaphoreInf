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
| w0-20261117-0102-595c | 2026-11-17, 01:03–01:31 UTC | W0 · 8 Standard vCPUs · `dd6c3c7dccb692985b3e685111d49ff39776ebbe58e4ba779b425a9b012aa16a` | Provisioning and worker AMI passed. Role startup failed writing the API runtime parameter. No fixture ran. | Teardown confirmed with direct RDS and EC2 snapshot checks. [Resolved configuration and observations](../verification/staging-w0-20261117-0102.md). |
| w0-20261117-0134-bc5b | 2026-11-17, 01:34–02:08 UTC | W0 · 8 Standard vCPUs · `0b5c1376d38c83abeba2b7ff2f5f9e3250c1088402988146220a883af82b3266` | Infrastructure, AMI and role startup passed. Browser sign-in timed out before either fixture. | Teardown verified with direct RDS checks. [Retry measurements and configuration](../verification/staging-w0-20261117-0134.md). |
| w0-20261117-0409-6f79 | 2026-11-17, 04:12 UTC | W0 · 8 Standard vCPUs | Hosted role startup passed. The public CLI login request failed before browser sign-in. | Subnet absence verified directly. [Configuration and result](../verification/staging-w0-20261117-0409.md). |
| w0-20261117-0446-aba9 | 2026-11-17, 04:46–05:12 UTC | W0 · 8 Standard vCPUs · `aaa687805a865887364b4b39e879a58f1ccbb029a67686900043506ecca48128` | Hosted role startup passed. The public CLI login preflight failed the TLS handshake (`curl` 35). Later diagnosis found a web filter on the launcher's network blocking the staging domain by name; it also explains the two previous sign-in failures. The domain checks pass from the launcher after the change. | Teardown verified: the exact RDS snapshot lookup returned `DBSnapshotNotFound` at 17:40 UTC, with no retained backups or run-tagged resources. [Result and network diagnosis](../verification/staging-w0-20261117-0446.md). |
| Not frozen | 2026-11-17, 17:43 UTC | W0 · default 12-vCPU profile | Freeze refused: the profile needs 12 Standard vCPUs and the applied quota is 8. The operator had omitted `--standard-vcpus 8`. | No plan, resources or registration created. |
| w0-20261117-1745-3d6a | 2026-11-17, 17:45–18:25 UTC | W0 · 8 Standard vCPUs · `202a49a00b8cd4e4bd4bbd18383cb5a386570e388a54b89df9391599dd4b49ee` | Login preflight passed for the first time. Auth0 recorded a successful code exchange by the API, then the API callback refused the sign-in (HTTP 401) and the CLI timed out. The tester's email was unverified in Auth0 at the time and has since been verified. | Teardown verified directly, including the RDS snapshot (`DBSnapshotNotFound` at 18:26 UTC). [Result, sign-in diagnosis and teardown](../verification/staging-w0-20261117-1745.md). |
| w0-20261117-1833-b196 | 2026-11-17, 18:33–19:07 UTC | W0 · 8 Standard vCPUs · `23450009740020454cf0feab5f65a951ff8c3be431c65cbe70853b07cd76ac35` | First hosted browser sign-in passed, confirming the earlier unverified-email cause. Organization creation then failed: the runner passes `--json`, which the frozen CLI rejects (exit 2); its option is `--output json`. Runner execution error; no request reached the API. Corrected with a real-CLI argument test, which also found and fixed a usage-window timestamp format the CLI would have rejected. | Runner teardown verified; direct checks confirmed instances terminated and listed resources absent. [Result, runner fault and teardown](../verification/staging-w0-20261117-1833.md). |
| w0-20261117-1921-c878 | 2026-11-17, 19:22–19:54 UTC | W0 · 8 Standard vCPUs · `ec7a6fd5f7c2ec5d4abb3e33c99be8f11965b405322ebde5fc8eb199f848b960` | Hosted sign-in and organization creation passed with the corrected runner. The WebSocket fixture was blocked before a session: the launcher's Docker daemon was not running, so the image load failed (`docker image exited 1`). Docker is now running. | Runner teardown verified; direct reads at 19:55 UTC found no remaining resources. [Result and teardown](../verification/staging-w0-20261117-1921.md). |
| w0-20261117-1958-b78f | 2026-11-17, 19:58–21:28 UTC | W0 · 8 Standard vCPUs · `ab755da920b6e49f052ccac09b04d402be2cdc5c51be6d7b06c44a1c3df008c4` | Sign-in, organization, image publish and deploy passed. WebSocket failed: each worker was terminated by a service instance about 60 s after launch and relaunched in a loop (36 workers, no reported failure); the runner waited on the first, terminated worker. Stopped with Ctrl-C at about 21:15. | The credential wrapper killed the runner during teardown. The runner's teardown was rerun against the packet and returned verified empty at 21:27; direct reads found no remaining resources. [Result and teardown](../verification/staging-w0-20261117-1958.md). |
| w0-20261121-0333-053b | 2026-11-21, 03:38 UTC | W0 · 8 Standard vCPUs (t2.small) · `08f700e8650ac3b76813b8cea37dcc7f6a420206d72849e6c1932cdff4577f61` | Infrastructure failed before creating anything: Terraform could not read the `aws login` (`login_session`) profile. Fixed with the `w0-run` `credential_process` profile, which refreshes on demand. | Teardown verified empty; nothing was created. |
| w0-20261121-0431-e355 | 2026-11-21, 04:31–05:00 UTC | W0 · 8 Standard vCPUs (t2.small) · `08cf5e2cc4aaf4fda09713c4f81d5a5f332a5370a715b62f2406d68cf336afa7` | Infrastructure, worker AMI and role startup passed; the organization sign-in preflight failed the TLS handshake (`curl` 35) from the launcher's network, as on 2026-11-17. Changed networks. | Teardown verified empty. |
| w0-20261121-0508-916d | 2026-11-21, 05:08–06:00 UTC | W0 · 8 Standard vCPUs (t2.small) · `9659dedbb74ea620c6159a558e069eb3ae1602652899346599660e3b1cbd3f11` | Infrastructure, AMI and role startup passed, including the relay's first Let's Encrypt certificate (ADR-114); the device sign-in was not approved within 320 s. | Runner listed only the RDS automatic snapshot (deleted by AWS minutes later); direct reads found every resource gone; registry entry resolved with the user's approval. |
| w0-20261121-1244-342a | 2026-11-21, 12:44–13:35 UTC | W0 · 8 Standard vCPUs (t2.small) · `fccd7787403f8265ca61189e0a8bce65449e53f651d63c73f7ec62f79f6cc238` | **All seven stages passed**: infrastructure, AMI `ami-03c091ea377ad9a2a`, role startup (TURN with Let's Encrypt, API, gateways, controller), organization, WebSocket and WebRTC sessions settled with exact usage and recycled workers, evidence joins recorded. Status `fail` only because the teardown check ran before AWS removed the RDS automatic snapshot. | Direct reads found no RDS snapshot, instance or backup, no running instances, NAT, volumes, snapshots, images, endpoints, addresses, VPC, load balancer or ACM certificate. |
| s5-20261121-1409-81dd | 2026-11-21, 14:10–15:13 UTC | R2 suite · 7 of 8 Standard vCPUs (t2.small, 2 gateways, 2 workers) · `eb901b250389e23a1fe0db38c1a158a3394f3183e91397c97a3150a35995d959` | Infrastructure, AMI `ami-0d3a5dadfb1570a77` and role startup passed; all six workloads ran to the end (runner status `complete`), but **gates failed**: worker-kill `sessions requested after the fault are served` (after-fault 30 ok, 2 `connection_lost`; victim released 58.3 s, replacement ready 80.2 s; usage exact, no open sessions or held slots); console live contract 18 pass / 8 fail, every organization read refused with `organization action not permitted`; team 29/29 checks pass but its report failed (`AttributeError: 'float' object has no attribute 'pop'`); gateway-restart 7/7 and controller-restart 8/8 pass; tenants ran (16 sessions, usage reconciled) and records no gate checks. Causes not yet diagnosed. Also: the runner reports `complete` for workloads with failed checks. | Teardown verified empty on the first attempt; registry entry resolved by the runner. |
| s5-20261121-1616-4f1c | 2026-11-21, 16:16–~16:45 UTC | R3 MVP data · 8 of 8 Standard vCPUs (t2.small, 2 gateways, 2 workers, ClickHouse analytics host) · `83493b8977578d8ddfba845cfa6072998c0202c61c00b53bb42342610170678c` | **Failed in infrastructure**: the `w0-console` `aws login` session (signed in that morning) expired minutes after launch, and Terraform got `ExpiredToken` creating the RDS instance. No stage ran; no R3 workload or ClickHouse code was exercised. The pre-launch identity check passed because the session was still briefly valid. | **Teardown was falsely reported empty**: the suite target skipped the runner's teardown because `up()` never finished, so 141 Terraform resources (7 t2.small instances, RDS, NAT, load balancers) kept running. Found when attempt 2 hit the vCPU quota; torn down with `--attach --teardown-only` (verified empty, 16:49 UTC). Fixed: the target always delegates to the runner's teardown. |
| s5-20261121-1631-90cc | 2026-11-21, 16:32–16:48 UTC | R3 rerun · `4e907ebbc343a8de1a5263a69c4d83879762cd4256c31876791954d8bb98fd45` | **Failed in infrastructure**: EC2 vCPU limit creating the relay, because attempt 1's instances were still running. | Same false 'verified empty'; 126 resources (one instance) destroyed with `terraform destroy` from its state; direct describe calls found no instances, RDS or NAT. |
| s5-20261121-1656-0e9b | 2026-11-21, 16:56–~17:55 UTC | R3 attempt 3 · `1649677eba4edeed17e9a9478a9e3649fe0e49d790021c2af890a40ec9da7694` | **All passed**: infrastructure (incl. the ClickHouse analytics host), worker AMI, role startup; cold-start; cost 4/4; budget-alert 6/6; app-output 6/6; console-reads 5/5 (incl. ClickHouse = PostgreSQL on staging). | Teardown verified empty; direct describe found no instances or RDS; registry resolved. Leftover SSM parameters of attempts 1-2 deleted. |
| s5-20261121-2001-b7fb | 2026-11-21, 20:44–~22:15 UTC | R4 concurrency suite · 8 Standard vCPUs (t2.small, 2 gateways, 2 workers, ClickHouse analytics host), pack `dist/w0-assets-20261121-r4` (commit 18f70a4) · `8fdcd293a93ece6a949118dda0bb0f9ac961689647db71191f52d087a54041b2` | **CM-01..CM-08 all passed** (8+9+9+9+7+7+12+4 checks; CM-03 oldest first after the ADR-090 amendment). **CM-09 not judged**: the harness read settled usage over the whole 30-min window in one call and the API refused it (HTTP 422, more than 1000 sessions; 2400 churn sessions). The client report shows 2400/2400 ok and its own reconciliation matched 2400, none missing or duplicated; the stability gates (Prometheus) never ran. Harness fix: read usage in slices under 1000 sessions. | Teardown verified empty by the suite; independent CLI describe (w0-run) found no running instances, RDS, load balancers, NAT, volumes or own AMIs; 113 stale tagging-API entries checked by ID (instances terminated, the rest gone). AWS MCP server credentials were invalid, so the CLI was used. |
| s5-20261122-0100-e1bc | 2026-11-22, 01:00–~01:56 UTC | R5 resilience suite · same topology as R4 (Multi-AZ RDS), pack `dist/w0-assets-20261121-r5` (commit e8e2e22) · `137a93c324b4552a395ee984a90318bdc4d71631b3b5867f282d08f02900ae87` | Infrastructure, AMI, role startup passed. **RS-02 gateway-restart 7/7 and RS-03 controller-restart 9/9 passed** (warm floor restored). **RS-04 postgres-restart FAILED (platform finding):** RDS failover started 01:45:26 and completed 01:46:05 (40 s, RDS events), but the API never recovered: from the failover every request hung until the client gave up (API journal: 62 `context canceled`/`context deadline exceeded` 01:45:44–01:49:48), 28/40 sessions failed at grant issuance, the client usage read got HTTP 503, and every later workload (rs-05, turn-outage, rs-08, pl-12, worker-kill) failed on its first `org list` with a 30 s timeout, 01:50–01:54, so they were **not judged**. Likely cause (unverified): both pgx pools use defaults (no connect or TCP user timeout, `pkg/directory/appdir/store.go:78`, `pkg/directory/pg.go:35`), so connections to the old primary hang. Harness: a failed client usage read stops the workload instead of recording it. | Teardown verified empty by the suite; independent CLI describe (w0-run) found no instances, RDS, load balancers, NAT, volumes, AMIs, EBS or RDS snapshots, or run SSM parameters. Service journals are gone with the hosts. |
| s5-20261122-0234-bac2 | 2026-11-22, 02:34–~05:55 UTC | R5 rerun · pack `dist/w0-assets-20261122-r5` (commit 1532453, ADR-116 bounded pools) · `5feb64ecc8b7f28eb216d60c0834144c8605fa639caea6255dc6ca41fc60bbb4` | **RS-04 postgres-restart now PASSES** (7/7: every process survives the Multi-AZ failover, sessions settle once, the app serves again), confirming ADR-116 on AWS. RS-02 7/7, RS-03 9/9, RS-05 7/7, RS-06 2/2, RS-08 10/10 pass. **PL-12 not judged:** the harness's fixed 3600 s load timeout killed the 2 h soak at 04:34, the `TimeoutExpired` text read as a network failure and the soak ran again, killed again at 05:38 (fixed locally: budgets from the plan, graceful stop, no retry; `docs/verification/local-load-budgets-20261122.md`). **RS-01 worker-kill FAILED** as in R2: 2 of 32 after-fault sessions `disconnected: connection_lost`. | Teardown verified empty by the suite; independent CLI describe (w0-run) found no instances, RDS, load balancers, NAT, volumes, AMIs, EBS or RDS snapshots, or run SSM parameters. |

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

The parameterized launcher adds an 8-vCPU option. It keeps the two gateways
and separate API and controller roles on four one-vCPU `t2.small` hosts.
The relay and the builder or fixture worker use `t3.small`. The 12-vCPU option
uses `t3.small` for all roles. AWS offering checks happen when freezing either
option. Record the resolved configuration from `run/result.json` for every
attempt and label any timing comparison by instance type.
[Launch parameters](../../infra/terraform/staging/README.md#capacity-parameters)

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
