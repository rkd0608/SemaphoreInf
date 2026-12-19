**December 18 custom workloads.** [Stage results and CPU launch diagnostics](../verification/coldstart-generic-20261218.md) cover a 2.72 GB import (73.2 s to 50.1 s in one pair) and independent Python and Node HTTP probes. GPU targets remain unverified.

**December 18 startup scope.** The user reaffirmed broad support for custom workloads. [Proposed targets and offline catalog preload](../verification/coldstart-goals-20261218.md) keep the catalog optional. Hardware performance remains open.

**Real cold-start baseline, December18:** [one fresh stage H100](../verification/coldstart-baseline-20261218.md) reached admittable in9m17s versus the historical19m22s same-image run. Weights52.5s and image292.4s overlap. Image pull, boot and model initialization remain dominant. Public-import tmpfs scratch was corrected. A harness protocol mistake invalidated initial-process useful-output timing; corrected vision inference after recycle succeeded. Stage/H100 remain running by user instruction.

**Artifact quota enforcement, December16:** [uploads, imports, placement copies, inventory and fenced deletion](../verification/artifact-quota-enforcement-20261216.md) are integrated locally with migration0098 and no WIP tag. Real PostgreSQL/MinIO race checks, compiled CLI/CPU preparation, vet/build, mocked Terraform and IAM statement validation pass. Existing organizations require reviewed writer drain and complete inventory before rollout; live/GPU qualification remains open. All local jobs are settled.

**Audit implementation, December16:** the [remaining local remediation](../verification/audit-implementation-20261216.md)
covers preparation failures/retries, complete org/member/usage/billing pagination,
upload-only retention and metrics, capability/logout/claim feedback, bounded secure
SDK receives and fresh uniquely bound worker replacement. Migrations0099/0100 are
separate from R06's deferred identity/routing migration. The receipt states exact
local checks and exclusions. Q01–Q08, the real engine/catalog/payment lifecycle,
independent user and paid/live qualification remain gated; no release is deployed.


**Ingress renewal and audit remediation, December15:** [in-epoch certificate refresh, SSE reauthorization and credit-bound delivery](../verification/audit-remediation-20261215.md) pass local PostgreSQL, real TLS/link/socket, race, vet and build checks. Revoked retained issuers are refused immediately; retained repositories continue counting until removal. [Release/customer gates](../verification/audit-release-gates-20261215.md) retain optional-environment skips and hosted/hardware/application/payment/independent-user acceptance.

**HTTP stream remediation, December15:** [local lifecycle, cleanup, CORS/path and timeout fixes](../verification/http-stream-lifecycle-20261215.md) pass focused and full gateway race checks and vet. Real socket regressions cover streams beyond setup, stalled uploads and slow consumers. Optional Python/native integration, hosted/GPU/customer/payment acceptance and the remaining audit items stay open.

**Customer GPU and on-premises planning, December15:** the user selected hosted management first, both hosted and customer-local inference routes configurable per customer, then a complete on-premises installation. [Plan36](../plan/36-customer-gpu-and-onprem-deployment.md) and the [readiness audit](../verification/onprem-deployment-readiness-20261215.md) separate existing foundations from the customer-host and scoped-gateway gaps. No customer environment is identified; connectivity and site-specific requirements remain open. Planning/documentation only; no implementation, installation or hardware qualification.

**Reviewed retained-host registration, December15:** [controller-owned registration and offline GPU/isolation/restart qualification preparation](../verification/retained-host-registration-20261215.md) are locally implemented; real PostgreSQL/race, compiled public CLI and builds pass. Exact live host/probe inputs and all hardware rows remain pending; no enabled profile or paid execution. This supersedes the earlier registration gap.

**Retained-host preparation, December15:** [Nebius bootstrap and independent enrollment observer](../verification/nebius-retained-host-20261215.md) are locally implemented and disabled by default. Focused race/vet pass on simulated provider records; reviewed registration, actual GPU/isolation/restart and startup/cache performance proof remain open. No live or paid execution.

**Latest cold-start direction, December15:** user explicitly requested building Modal/Reactor-level
startup performance. The bounded Plan31 M3 retained-host/cache/snapshot path is now active;
[generic warm-up/readiness](../verification/coldstart-readiness-20261215.md) is locally implemented
and passes the actual Linux CPU retained-host path. Provider/GPU/cache/restore qualification and
customer latency/economics promises remain open. This supersedes the earlier deferral of that
selected path; Reality Quest remains application acceptance.

**Customer-win focus, December14:** the user accepted [one measured economics/performance slice](../plan/customer-win-20261214.md)
and explicitly included Reality Quest. The controlled component comparison reuses Plan33 E0b;
Reality Quest needs its actual model-service footprint and useful application response verified.
Finish selected existing admission checks; defer further architecture until a measured bottleneck
or selected-path requirement justifies it. Newer engine R2 overload survival remains a20req/s
qualified capacity/tie, with no credited through-Semafore win or new paid authorization.

**Warm-host Linux path, December14:** the [two-allocation CPU rehearsal](../verification/warm-host-linux-20261214.md)
passes the real API/client/manager/runtime path with effective cgroups, mTLS echo, stable host
authority and confirmed cleanup. It found and fixed the missing shared-agent factory callback.
Host identity remains a fixture; provider/GPU, payload isolation and A/B economics remain open.

# Shared project memory

**Cold-start ordering, December14:** the user brought the bounded same-org warm-host comparison
forward into [Plan31 M3](../plan/31-scale-and-robustness.md#early-warm-host-comparison-user-decision-december14),
before the snapshot verdict. Host/assignment/manager foundations have local proof; provider
host-enrollment wiring and real Linux/GPU acceptance remain open. The comparison separates
host reuse from weight-cache reuse and does not enable broad M4 sharing or authorize paid work.

**Latest admission continuation, December 14:** [opt-in central SQL admission, attempt timing
and bounded gateway recovery](../verification/post-m0-admission-20261214.md). The measured local
path uses one warm directory round trip; Go remains default and hosted promotion is open.

**Latest December 14 evidence:** [Plan31 M0 campaign](../verification/m0-campaign-20261214.md)
and [post-M0 local remediation](../verification/post-m0-remediation-20261214.md) supersede older
unmeasured/blocked summaries for the tested paths. M0 stacks are torn down; voice deployment,
central admission latency and hosted recovery qualification remain open.

**Shared-host execution continuation, 2026-12-12 ET.** Authenticated management/child identities,
warm placement, bounded allocation execution and host-loss fencing now have local source/checks.
Generic cold acquisition coalesces demand and preserves uncertain creates; Crusoe factory/
create/enrollment and Linux/H100 production acceptance remain open.
[Current implementation and proof boundary](../verification/shared-host-runtime-20261212.md).


**Reality Quest deployment continuation, 2026-12-11 ET.** Platform writer released and claimed
by the Reality Quest coordinator. AWS sign-in renewed, but Stockholm P quota remains0 and the
16-vCPU request remains `CASE_OPENED`. No EC2/RDS/owned AMIs in that selected region. A bounded
cleanup-lock correction passes affected real PostgreSQL/race checks. Public CLIv0.1.1 is
published and installed through the customer upgrade path; the full vision manifest validates.
The release excludes unfinished provider changes. [Current evidence and remaining deployment gates](../verification/reality-quest-deployment-20261211.md).

**SDK published on PyPI, 2026-12-11 ET.** `semafore==0.1.1` is public, with opt-in bounded app
events, native provider session/output context and microphone loss/abort cleanup. All release
CI/platform checks passed; a fresh pip install passed20 conformance transcripts and two native
synthetic sessions. SDK source`a12c118`, tree`b37f83e`; npm/crates remain unpublished.
[Release and verification](../verification/sdk-session-primitives-20261211.md).

**GPU launch held for AWS H100 approval, 2026-12-10 ET.** User-authorized Stockholm P-family
quota increase0→16 submitted and verified `CASE_OPENED`, support case `179695709500678`.
No paid resources started. Engineering resumed at the user's request; no automatic quota polling.
[Request and exact resume work](../verification/aws-h100-quota-20261210.md).

**Deployment route blocked, 2026-12-10 ET.** The user authorized the stack, then reported
Nebius account suspension. AWS access is restored, but P-family quota is 0 in Stockholm and
three checked US regions. The existing EC2 H100 path also needs a verified worker image.
Paid stack creation is held pending a viable reviewed GPU route; no teardown.
[Current readback and choices](../verification/reality-quest-hosted-proposal-20261210.md#latest-deployment-authorization-and-provider-blocker-2026-12-10-et).

**Reality Quest hosted proposal, 2026-12-10 ET.** Reuse the AWS Stockholm IaC/runbooks to bootstrap
a new control plane (none is currently deployed), then deploy the customer app through Semafore onto one Nebius Finland H100.
API/console DNS lookups fail; AWS inventory is blocked by an expired session and the Nebius
capacity read returned no receipt. No infrastructure deployed.
[Topology, source gaps and exact prerequisites](../verification/reality-quest-hosted-proposal-20261210.md).

**Artifact bundle limit, 2026-12-10 ET.** The selected Reality Quest 17,545,914,364-byte manifest
now validates with the rebuilt CLI. The 32 GiB cap, bounded upload pagination and 64 GiB pending-import
allowance passed local race tests (75 passed, 2 optional MinIO skips) and vet. Hosted caps, storage
and transfer deadlines remain explicit; no real full-model delivery or GPU proof.
[Contract and evidence](../verification/artifact-limit-20261210.md).

**Remote-build AMI/GPU preparation, 2026-12-10 ET.** Offline pinned bake packs and a separate
real-model GPU paid row are wired. Python 1,343 passed/7 skipped and Packer local validation
passed; no AMI baked, real input inventory frozen or hosted/GPU row run.
[Contract and remaining live gates](../verification/plan29-bake-gpu-preparation-20261210.md).

**Paid validation wiring, 2026-12-10 ET.** The offline `paid_validation.py` index joins
existing M0 rows, Plan 28 windows and the native copy-reuse companion, retaining blocked
hardening/D4/cost/SDK/human proofs. No paid run. [Mapping](../verification/paid-validation-wiring-20261210.md).

**Plan 27 hardening preparation, 2026-12-10 ET.** [Proposal and dependency matrix](../verification/plan27-hardening-preparation-20261210.md)
separate trusted-host metadata/registry dependencies from container isolation. Live inventory
needs fresh Nebius sign-in; no live changes. Historical permission removals were not reverified.

**Plan 28 copy-reuse companion, 2026-12-10 ET.** `delivery-copy-reuse` is an opt-in bounded
CPU copy-placement workload using existing suspend/resume and copy-read APIs. It requires
distinct allocations, confirmed intermediate release, the same exact copy and revision/image,
and two metered replies. Python 1277 passed/7 skipped; simulated proof only. GPU-only M0 refuses
this fixture. [Controls and open hosted gate](../verification/plan28-copy-reuse-20261210.md).

**Plan 28 upload evidence, 2026-12-08 ET.** The private delivery companion measures actual
CLI PUT payload/acknowledgements, retains failure receipts and rehashes them in closeout.
Locally verified: Python 1270 passed/7 skipped, CLI race/vet and real PostgreSQL upload report.
Hosted transfer and fresh-worker placement-copy reuse remain open.
[Scope and next gate](../verification/plan28-upload-receipts-20261208.md).

**Plan 25 D6, 2026-12-08 ET.** Explicit M0 database budget, diagnostic configuration and
provider/per-service effective readback are built locally; hosted proof is open.
[Config and evidence](../verification/plan25-d6-20261208.md). Next is selected Plan 28
delivery/cache campaign preparation, preserving the unchanged M0 baseline.

**Pre-M0 backlog, 2026-12-08 ET.** [Plans 24–28 build/proof order](../plan/pre-m0-backlog.md)
prioritizes timing evidence, database freeze/readback, selected delivery/cache probes,
private-worker hardening and inventory. M0 timing defaults, report coverage and L2 partial-sample
refusal are built locally; no hosted or paid proof. [Receipt](../verification/pre-m0-timing-20261208.md).

**Plan 29 source registration, 2026-12-03 ET.** The local API records a source manifest before
revision creation and reserves the app target. Registry access intents now hold retirement through
credential expiry. Verified local upload uses recorded, expiring grants and private persistent
source storage. PostgreSQL/race checks cover replay, cancellation, conflicting creation,
revocation, upload verification and retirement. Build jobs now have fenced operator leases,
with slot/source retention until stop confirmation. Durable launch admission and adapter
reconciliation recover a trusted local process after a lost start reply. A verified OCI export now
passes through registry readback into a digest-pinned revision on the same parent. The guest
command has produced that export with real local BuildKit over a separate attempt data plane. The
EC2 lifecycle adapter passes local dispatch and cleanup checks with simulated EC2 responses. Its
pinned image, private grant delivery, network enforcement and live proof remain open.
[Remote build decision and local evidence](../adr/0124-remote-build-execution.md).

The compiled guest now fetches, verifies, builds and uploads through `build-worker --transfer-stdin`.
Its full local flow and scratch cleanup passed with real BuildKit and loopback services.

**Plan 29 closeout, 2026-12-03 ET.** Seven deliverables define completion. The local operator path
now reuses the exact completed receipt for unchanged artifact preparation. The hosted unchanged
cohort remains open. [Closeout checklist](../plan/29-managed-deployment-and-agent-runtime-design.md#6-order-measurements-and-completion).

The [master platform blueprint](../plan/18-platform-blueprint.md) is the active build and proof
checklist. Earlier plans retain their design context and evidence.
The [Testing 18 plan and session log](../plan/testing-18.md) tracks staging readiness,
stress scenarios, observations, and recordings for each attempt.
The [architecture walkthrough](ARCHITECTURE.md) maps the platform end to end with code paths.

**R7 iteration plan, 2026-11-24.** Fix the confirmed bootstrap and staging route failures,
then use one approved staging window for a real GPU Echo smoke and the full pinned suite.
[H100 development and qualification plan](../plan/22-r7-fast-iteration.md).

**R7 GPU capacity, 2026-11-24.** Nebius operation records confirm the two counted worker
creates timed out in scheduling with `NotEnoughResources` before VM boot. The exact
`eu-north1` L40S preset had low on-demand availability in the subsequent read-only check.
[Run evidence and staging capture correction](../verification/r7-nebius-capacity-20261124.md).

**R7 GPU starvation signal, 2026-11-23:** run `s5-20261123-1556-a3bc` passed every
bootstrap stage then gpu-echo starved 600 s with no replica attempted — the warm-start
`ErrNoCapacity` path was silent on both scheduler paths. The
[slot-bound refusal signal](../verification/r7-no-capacity-signal-20261123.md) adds the
`NoCapacity` counter, once-per-episode warn and `scale_decisions` export, with fleet-path
and single-scheduler regression tests. The worker-side cause of the failed Nebius
enrollment remains unverified.

**Artifact-free local serving, 2026-11-23:** the [worker/streaming correction](../verification/artifact-free-workers-20261123.md)
passes real local HTTP serving (6/6 sessions, matched usage, empty teardown), alongside
earlier steady/rollout/tenant checks. Absent manifests are explicit through the worker
lifecycle. False-pass oracles and local edge routing were fixed; the approved staging
route source validates, but real ALB/GPU qualification remains open.

**R7 local-first correction, 2026-11-23:** the [run 4 diagnosis](../verification/r7-local-first-20261123.md)
reproduces an unqualified image-reference failure in the exact frozen CLI. The corrected
reference, all three image imports and local stack startup pass; image proofs now precede
infrastructure creation and are reused at deployment. Full customer-journey rehearsal and
real R7 GPU qualification remain open. No paid retry from this correction.

**Current provider placement proof, 2026-11-16:** the [named EC2 catalog](../verification/local-provider-profile-catalog.md)
and [prepared worker capability gate](../verification/local-provider-capabilities.md) passed
local verification. [ADR-082](../adr/0082-machine-provider-boundary.md) records the narrow
machine boundary for enrollment and private connectivity.
The [local EC2 route proof](../verification/local-worker-private-route.md) verifies
that private traffic is bound to the inspected instance and configured ports.

**Measurement direction, 2026-11-16:** plan 18 separates [table stakes, differentiators, and moat metrics](../plan/18-platform-blueprint.md#performance-targets).
The staging proposals distinguish platform overhead from client experience. The build order
brings timing, cost accounting, and tenant-scoped telemetry forward, then adds cache-volume
work and the first capacity discovery and warm-floor forecasting slices before the GPU windows.

**Current resident continuity proof, 2026-11-16:** a [stateful WebSocket fixture](../verification/local-resident-websocket.md)
and a [Chrome WebRTC fixture through TURN](../verification/local-resident-webrtc.md) each resumed
through a second local gateway with the same logical session, worker generation, and usage row.
The rollout kept the detached session pinned while fresh media reached the new revision.
[Opt-in WebSocket playback](../verification/local-resident-playback.md) verified the acknowledged
prefix with a simulated player.

**Current workload proof, 2026-11-15:** [profiled WebSocket and WebRTC load](../verification/local-profiled-load.md)
verified a compiled CLI burst against a single WebSocket slot and decoded Chrome video through TURN.
The report reconciles exact attempt IDs and flags generator saturation.

**Current session lifecycle proof, 2026-11-15:** [organization session end and reference clients](../verification/local-cli-session-lifecycle.md)
verified a compiled CLI ending a live WebSocket and Chrome receiving controlled video through TURN,
then creating a new session after the organization ended it.

**Current CLI status proof, 2026-11-15:** [organization app status](../verification/local-cli-app-status.md)
shows preparation, eligible slots, safe failure codes, and provider cleanup. The compiled CLI
reported the pinned session and allocation during a real local CPU worker drain.

**Current worker release proof, 2026-11-15:** [graceful operator release](../verification/local-graceful-worker-release.md)
kept a pinned WebSocket serving on a compiled CPU worker until it closed. Worker and provider
cleanup were confirmed before quota released.

**Current quota proof, 2026-11-15:** [organization queue and staging limits](../verification/local-org-admission-and-deployment-limits.md)
held under competing requests against PostgreSQL. [GPU type quota and scheduling checks](../verification/local-gpu-type-quotas-and-fleet-fairness.md)
verified quota across clusters and turn order after a controller restart with an injected provider.
[App fleet budgets](../verification/local-app-fleet-budgets.md) complete CORE-05b at local scope.

**Current console proof, 2026-11-15:** [the local web console](../verification/local-web-console.md)
displayed a live Docker echo worker and seven settled sessions from PostgreSQL. A second
organization could not access the first organization's data. Hosted routing and sign-in remain open.

**Current worker enrollment proof, 2026-11-13:** [allocation-bound enrollment, artifact delivery and epoch-bound readiness](../verification/local-worker-enrollment.md)
passed locally with MinIO and PostgreSQL. Readiness requires the current worker epoch, its own
verification record and the exact prepared revision. The `prepared-worker` bootstrap ran one exact
CPU replica on real Docker and served a granted session through the durable gateway. It enrolls
itself over a stdio operator relay, and gateways reach it only over epoch-bound mutual TLS. Pinned secret versions reach it only
through its epoch credential. Its lifecycle status, startup reports and confirmed-stop retirement are
recorded through the same credential. It is admittable only after a gateway-path health probe. The EC2 verifier used simulated provider
responses.

**Current CPU artifact gate, 2026-11-12:** [revision-bound preparation](../verification/local-artifact-preparation-gate.md)
passed locally with MinIO, PostgreSQL, the compiled CPU command, and a fake provider.

**Current hosted artifact rehearsal, 2026-11-12:** [the hosted API with local MinIO and PostgreSQL](../verification/local-hosted-artifact-upload.md)
verified tenant-scoped upload grants, resume, completion, and deployment reuse. Production storage
policy remains open.

**Current artifact preparation proof, 2026-11-12:** [versioned MinIO preparation](../verification/local-minio-artifact-preparation.md)
passed locally with signed reads and the CPU preparation command. Worker integration remains open.

**Current artifact upload proof, 2026-11-12:** the [local CLI and PostgreSQL path](../verification/local-artifact-upload.md)
resumed from a committed offset and staged the verified bundle.

**Current image publication proof, 2026-11-12:** [local BuildKit, OCI publication and staging](../verification/local-image-publication.md)
passed with an authenticated TLS registry and PostgreSQL. Hosted private worker pulls remain open.

**Current WebSocket starter proof, 2026-11-12:** [local scaffold, run, and fixture test](../verification/local-websocket-starter.md)
passed with real Docker, an exact image, fresh processes, and a read-only prepared artifact.

**Current CLI package proof, 2026-11-12:** [local CLI packaging and diagnostics](../verification/local-cli-release.md)
produced reproducible checksums and verified install and upgrade on all four target platforms.

**Current exact release proof, 2026-11-12:** the [pinned Docker rollout](../verification/local-exact-image.md)
passed with PostgreSQL, live WebSockets, and fresh worker processes. [Local prepared artifacts](../verification/local-artifact-bundles.md)
were mounted read-only and restored on rollback. [Startup reports](../verification/local-startup-reports.md)
survived cleanup and agent epoch loss. [Pinned runtime secrets](../verification/local-runtime-secrets.md)
completed the local CORE-02 exact-worker gate. Hosted KMS and worker qualification remain open.

**Current identity proof, 2026-11-12:** [OIDC browser sign-in and pilot eligibility](../verification/local-hosted-identity.md)
passed with PostgreSQL and a local TLS identity provider. [CLI browser sign-in](../verification/local-hosted-identity.md#cli-browser-sign-in-2026-11-12)
passed local code redemption and revocation checks and a live macOS Keychain round trip.
[Organization archive](../verification/local-organization-archive.md) passed with real local
WebSocket drain and worker shutdown.

**Current local proof, 2026-11-12:** the [PostgreSQL session grant tests](../verification/local-session-grants.md)
passed, including a lost commit reply, a queued grant during promotion, and a fresh worker
process after a failed handshake under `reuse`. The
[organization lifecycle test](../verification/local-organization-onboarding.md#organization-lifecycle-2026-11-12)
also passed, including competing owner transfers.

**Scoped continuation, 2026-11-08:** [execution cards and Claude handover scope](../plan/13-execution-handover-20261108.md)
cover remaining S3 onboarding, conditional S4 GPU fleet work and conditional S5 pilot work.
S3 stays active; the user volunteered for the independent CPU test but has not returned results.
Independent GPU acceptance vs the consumed two-attempt cap still needs an explicit user decision.
No new compute approval or product pivot. See the [coordinator runbook](../agent-harness.md) for
writer ownership, transfer and stopped-owner recovery.

**Independent S3 onboarding preparation, 2026-11-08:** the user volunteered to test. The
[CPU tester pack](../verification/s3-outsider-onboarding.md), disposable operator setup and runnable
quickstart echo client are ready. Operator-only setup/cleanup and a direct CPU client fixture pass;
no independent human result yet. The literal plan-12 proof requires unaided echo **and GPU**
onboarding. Both S3 GPU attempts are consumed; the CPU test cannot waive that requirement or
authorize another GPU run. No new provider work; reservations remain **$212.809999**.

**Latest S3 technical proof, 2026-11-08:** [Moshi attempt 2](../verification/s3-moshi-result-20261108b.md)
**PASS** on one H100: two native Opus duplex sessions through the deploy API/contained agent/
unchanged gateway; non-silent output overlapped input; fresh generations 1 and 2; automatic
restart and GPU-baseline guards; exactly two usage records; inner/outer cleanup confirmed,
including independent terminal exit 137. Reservations are **$212.809999**, not billed spend.
The second-stack check is complete. S3 remains active pending independent quickstart onboarding;
S4 has not started. No new GPU authorization follows from this result. This supersedes older
preparation/failure summaries below for the corrected probe's technical result only.

**Latest S3 GPU attempt, 2026-11-08:** [Moshi run 1](../verification/s3-moshi-result-20261108.md)
built on Modal and reached app readiness on one H100, then failed at the first probe with
`AttributeError`; no completed session or duplex proof. Inner/outer cleanup confirmed (terminal
exit 137). A real sphn API mismatch reproduces locally and is corrected; 11 focused CPU checks
pass. No rerun. Attempt 2 needs fresh approval; stop/review scope if it fails. Reservations are
**$202.809999**, not billed spend. S3 and outsider onboarding remain open. This result supersedes
the preparation-only and old reservation summaries below.

**Latest S3 preparation, 2026-11-08:** [Moshi Modal launcher and CPU rehearsal](../verification/s3-modal-launcher.md)
are built. The shared job passed with real local Postgres, API deployment, contained agent,
durable gateway, two echo sessions on fresh generations, two usage rows and cleanup. Provider
lifecycle checks are fake-tested; no remote image build or GPU proof is claimed. Fresh approval
and process-only test credentials remain required. Reservations remain **$192.809999**;
S3 outsider onboarding and second-stack GPU proof are pending. This supersedes older preparation
summaries below for the current task and reservation total.

**Latest local build, 2026-11-08:** [B5 executable campaign preflight](../verification/app-launcher-preflight.md)
implements the single-claim outer provider launcher and native voice job. Local
WebSocket, fake-provider ownership/failure tests, actual pinned CPU-image entry,
full Go race/vet and all 335 validation checks pass. The plan is implementation-
ready; actual provider CPU/GPU checks and fresh run approval/credentials remain
pending. Proposed additional compute reservation is $21.333333; no allowance or
authorization was changed. Existing reservations remain **$150.143333**, not billed
spend. No provider/GPU allocation occurred; MiniCPM-o remains paused.

**Latest local preparation, 2026-11-08:** [container-entry proof and B5 plan](../verification/container-entry-preparation.md)
passes inside an actual pinned CPU image: two admitted echo sessions, automatic
fresh instances, inner app shutdown while the outer container remained alive,
then confirmed outer removal. Receipt/spec binding, full Go race/vet and focused
Python checks pass. The Qwen native 24 kHz/client-commit workload and a proposed
$21.333333 compute envelope are pinned, but `launch_ready` is false: the outer
provider launcher and voice-probe orchestration still need implementation/tests.
No provider/GPU run or allowance/authorization change; reservations stay
**$150.143333**, not billed spend. MiniCPM-o remains paused.

**Latest local build, 2026-11-07:** [B4 warm pools/scaling](../verification/black-box-app-pool.md)
passes an actual two-container CPU Docker gateway path: warm readiness, queued
scale-up, bounded capacity, active-session pinning during surplus removal, usage
and shutdown cleanup. Zero-warm and retained-failure paths pass locally. A shutdown
cancellation failure was corrected with a bounded stop/no-relaunch regression;
full Go race tests and vet pass. The authority remains single-process/in-memory.
B5 real-model proof preparation is next; no GPU/cloud work or new spend occurred.
Reservations remain **$150.143333**, not billed spend.

**Latest local build, 2026-11-07:** [B3 admitted app gateway](../verification/black-box-app-gateway.md)
passes the CPU command and actual Docker echo paths: declared capacity, connection
pinning, opaque text/binary WebSocket proxying, timeouts, automatic drain/recycle
and tenant/app session-minutes. `sema-app gateway` is runnable; full Go race and
static checks pass. This is a single-process in-memory authority with a synced
local usage journal, not durable multi-node ownership. B4 warm pools/scaling is
next; other gateway transports and model/GPU proofs remain. No new cloud/GPU
work; reservations remain **$150.143333**, not billed spend.

**Latest local build, 2026-11-07:** [B2 replica execution](../verification/black-box-app-replica.md)
is implemented. An actual digest-pinned CPU Docker echo app served text/binary
WebSocket traffic, restarted into a fresh instance, shut down and was removed.
`cmd/sema-app` runs an app spec with authenticated local management; the full Go
race suite, vet and explicit Docker lifecycle checks pass. B3 admitted gateway
sessions and automatic recycle are next; warm pools and GPU proof runs remain.
No new GPU/cloud work or spend; reservations remain **$150.143333**, not billed
spend. MiniCPM-o Gate A remains paused.

**Current direction and local result, 2026-11-07:** [ADR-056](../adr/0056-black-box-realtime-app-contract.md)
and [plan 11](../plan/11-black-box-app-platform.md) define the black-box base tier.
The [app-spec validator and pinned Qwen example](../verification/black-box-app-spec.md)
are implemented; `go test -race ./...` and `go vet ./...` pass locally. B2 replica
execution, B3 pass-through gateway, B4 warm pools and B5 hardware proofs remain.
MiniCPM-o Gate A is paused. Cumulative reservations remain **$150.143333**, not
billed spend; no new hardware run or cloud resource. This supersedes the older
same-date direction and stop summaries below for local base-tier engineering.

**Latest checkpoint, 2026-11-07:** [v0.52 mandatory-release H100 gate](../verification/resident-session-release.md) failed at stage-2 `finished_output_ledger`; serving/capture/productive resident continuation passed. Native release and the continuous hour remain unproved. Both containers terminated and the engine stopped; reservations **$126.143333** (not billed spend). User requested recording and stopping, with no fixes or new runs. Wave 2 remains targeted at `RESIDENT_ONLY`; exact restore is parked. See the [continuation state](CONTINUATION_STATE.json).

**Latest local work, 2026-11-06:** [worker readiness diagnostics](../verification/worker-readiness-diagnostics-20261106.md)
adds experimental v0.29 / patch 30. The unchanged H100 failure remains unresolved: future native
refusals now carry individual read-only predicates and settlement phase into failed validation
reports. A CPU case proves a possible pending-turn-latch sequencing conflict, not the H100 cause.
All 1,122 engine CPU, 194 validation and 20 handover tests pass. No new GPU work or spending
authorization; full recovery and qualification remain open.

**Cross-chat / Claude continuation:** read the concise
[current task state](CONTINUATION_STATE.json) and [agent harness](../agent-harness.md).
Native compaction hooks save portable Codex/Claude packets and arrange one successor writer;
automatic activation requires the user's one-time hook trust review. Root `CLAUDE.md` is the
alternate-agent entry point. The specific latest H100 result below supersedes older same-date
summaries, including statements that the binding correction has not had a hardware retest.
Local continuation verification: **20 handover tests pass**, alongside all **167 validation tests**;
lint, formatting and diff checks pass. These are local checks, not a live automatic-compaction proof.

**Latest completed hardware result, 2026-11-06:** [unchanged-profile v0.28 H100 check](../verification/settlement-binding-retest-20261106.md)
failed safely at the initial worker readiness guard (`stage0_capture_model_work_pending`). Corrected
native row binding passed the exact-image CPU canary, but loaded-model settlement/capture/resume was
not reached. The grouped guard does not identify the exact pending condition. Both containers
terminated; same GPU returned to 4 MiB. No workaround or retry. Reservations **$57.409995** under
**$57.443328**; 167 local harness tests pass. Full Wave 2 and all-stage recovery remain open.

**Latest hardware and local correction, 2026-11-06:** [settlement result](../verification/settlement-hardware-result-20261106.md).
The v0.27 H100 attempt failed before capture/resume on an incorrect append-identity binding.
Its raw failed report is preserved; both containers terminated and device memory returned to 4 MiB.
The exact whole native row builder reproduces the wrong media-vs-outer-metadata check; **v0.28 / patch
29** fixes it without weakening stale/alias/fence checks. **1,105 engine CPU tests** and **164 harness
tests** pass. This correction and the latest exact-image row-binding canary have not been retested
on cloud/GPU. No retry is admitted by the consumed attempt. Reservations are **$56.143328** under
**$56.176661**, not verified billing. All-stage recovery and full Wave-2 qualification remain open.

**Latest local implementation, 2026-11-06:** [explicit deferred host-sample settlement](../adr/0054-deferred-host-sample-settlement.md)
is implemented in experimental **v0.27 / patch 28**, through the private frontend → core → worker
route. **23 focused CPU checks** pass, including native host/RNG semantics, capture afterward and
sticky uncertainty across timeout/partial failure/late success. The earlier v0.26 H100 resident
comparison below remains valid for its original pins only; this changed candidate has no new GPU
qualification. All-stage restore/application/activation and Wave-2 closeout remain open. No cloud
work or budget change occurred in this local implementation.
The complete current engine CPU suite passes **1,100 tests**; all **147 validation-harness tests**
pass separately. Source/profile verification and complete patch reproduction pass.

**Latest completed result, 2026-11-06:** [final bounded resident comparison](../verification/final-resident-comparison-20261106.md)
**passed** actual-image CPU playback serialization and both H100 control/keep-pause-resume arms.
Fresh completed audio, confirmed simulated playback and native input/output advancement passed in
the same identity/lease/turn epoch per arm. Both engine processes returned the assigned GPU to 4 MiB;
both containers terminated. **147 validation tests** and lint/format/diff checks pass. Reservations
are **$54.876661** under **$54.893328**, not verified billing; this continuation admits no further GPU
attempt. Full recovery/native release/concurrency/Wave-2 closeout remain open. `6bcaace` committed the
previous checkout at the user's request. This result supersedes the pending-run statements below.

**Latest continuation checkpoint, 2026-11-06:** [new-chat handoff](HANDOFF_2026-11-06_POST_RESUME.md).
The paired H100 control failed before pause because the new probe missed wrapped native playback
confirmations. That probe bug is reproduced and fixed locally; **129 validation tests pass**. Its
latest exact-image CPU canary and corrected GPU comparison have not run. All completed containers
terminated. The handoff records the remaining budget, required continuation guard and exact next steps.
Use it before the older same-date summaries below; full Wave-2 qualification remains open.

Last reconciled: **2026-11-05**. This directory is durable repository context for the user and future
agents. It does not depend on remembering a particular chat or retaining access to Downloads.

2026-11-06 validation update: use the [cheaper validation ladder](../verification/validation-ladder.md)
before another full-model allocation. Whole installed native imports/RPC passed on CPU; the short
L4 attempt was not scheduled and was cancelled, with all containers terminated. The local Docker
recipe and weights-free CUDA gate are prepared; no new CUDA or full Wave-2 proof is claimed.

**Subsequent same-date result:** the new [A10 → H100 sequence](../verification/cheap-gpu-and-resident-baseline-20261106.md)
passed real cheap-GPU CUDA/KV components, then failed the full-model resident baseline on a
post-resume turn timeout despite successful pause/resume ACKs. All containers terminated; no retry.
This supersedes the earlier "no CUDA component proof" status for the tested component subset only.
Full recovery, native release, productive resident continuation and full Wave-2 closeout remain open.

Next [post-resume confirmation method](../verification/post-resume-confirmation.md): paired control/
treatment, separate playback confirmations and live native counters are implemented in the probe.
111 local harness checks pass, but the exact-image CPU instrumentation import timed out, so the next
GPU comparison remains gated. No new GPU run or confirmed continuation fix is claimed.

## Reading order

Current execution boundary: [Wave-2 scope control and bounded next milestone](../verification/wave2-scope-control.md).
Prioritize one actual state-lifecycle path over an open-ended component sweep. This changes work
sequence, not full qualification acceptance, capability claims or paid-compute authorization.

Current checkpoint: [frozen development profile](../../infra/engine/qualification/README.md) and
[state-provider map / feasibility result](../verification/wave2-state-provider-map.md). Five targeted
offline profile checks pass. The first CPU Thinker component is implemented below; actual all-stage
state export/import/activation and native configuration/runtime/GPU qualification remain open.

Latest parked installation: [quarantined AR install and next-input preparation](../verification/quarantined-ar-installation.md),
[ADR-051](../adr/0051-quarantined-ar-installation.md). Native waiting queues/counts/cache owners install
without activation, and native next-input batch preparation preserves restored private RNG. 1,057 full
CPU checks pass. Thinker/audio-stage/device apply, process RNG application, all-stage activation,
cleanup/probes/image and GPU qualification remain open. This helper does not make the GPU run ready.

Earlier request integration: [native AR request capture and RNG staging](../verification/native-ar-request-state.md),
[ADR-050](../adr/0050-native-ar-request-state.md). Private native dispatch reaches the metadata codec;
fresh native requests/private RNG supply the KV target without activation. 1,017 full CPU checks pass.
The actual native worker-wrapper binding is corrected. Worker registration, process RNG application,
audio-stage/device providers and all-stage activation/continuation remain missing. No GPU action occurred.

Earlier target component: [native KV reservation/copy/discard](../verification/native-kv-target.md),
[ADR-049](../adr/0049-native-kv-target-reservation.md). Fresh actual native pages receive verified KV;
925 full CPU checks pass. The target stays inactive and requires a supplied native Request. Request/
input/position/RNG reconstruction, worker registration, other-stage apply and complete activation are
still missing. No GPU qualification or new paid action occurred.

Earlier state data: [full-attention KV / explicit host copies](../verification/ar-kv-component.md),
[ADR-048](../adr/0048-full-attention-kv-component.md). Committed AR KV values round-trip into detached
CPU pages and continue the tested attention operation; full request/allocator/RNG/device restore and
all-stage activation are still missing. 893 full CPU checks pass. GPU copy code is authored, unqualified.

Earlier capture: [native/worker Stage0 route](../verification/stage0-worker-capture.md) and
[ADR-047](../adr/0047-private-stage0-worker-capture.md), with 815 full CPU checks. The private paused
route preserves resident requests and reaches the codec; frontend-authorized publication, GPU state
copy, other-stage recovery and activation remain missing. Full Wave-2 GPU qualification is not ready.

Earlier implementation: [Stage0 typed component codec](../verification/stage0-component-state-codec.md)
and [ADR-046](../adr/0046-stage0-component-state-codec.md). Real source owners round-trip on CPU with
detached restore, pinned frontend methods and explicit audio-encoder KV state. All-stage/AR KV/device/
activation work remains open. The full CPU target passes 784 checks; this is not GPU evidence.

1. [Product vision](PRODUCT_VISION.md): the stable project intent and adopted boundaries.
2. [Status](STATUS.md): a dated evidence map, limitations and next dependencies.
3. [Corpus synthesis](CORPUS_SYNTHESIS.md): the important research, competing theses and open choices.
4. [Execution classes and adapter strategy](ADAPTER_STRATEGY.md): new report assessment, reusable
   boundaries, class capability limits and safeguards against bespoke per-model platforms.
5. [Execution plan](../plan/README.md), [ADRs](../adr/) and [TASKS](../../TASKS.md): detailed implementation contracts.

Latest build direction: [engine extensions and platform scale](../plan/09-engine-and-platform-scale.md),
with the user-authorized experimental engine path in [ADR-027](../adr/0027-experimental-engine-extension.md).
The first implemented source primitives and their remaining limits are in
[engine state evidence](../verification/engine-state-foundation.md) and
[ADR-028](../adr/0028-engine-state-foundation.md). E1/E2 remain partial; paid GPU runs remain blocked.
Latest cleanup progress: [ADR-029](../adr/0029-confirmed-shm-cleanup.md),
[CPU evidence](../verification/confirmed-shm-cleanup.md) and the
[five-gate closeout checklist](../verification/wave2-closeout-checklist.md).
Latest scheduler and finished-owner implementation: [ADR-030](../adr/0030-scheduler-ownership-and-finished-state.md)
and [CPU evidence](../verification/scheduler-ownership.md). Full gates remain open; source ledgers and
CPU regression counts do not substitute for a complete state path or a GPU qualification result.
Receiver-thread progress: [ADR-031](../adr/0031-confirmed-receiver-drain.md) and
[CPU evidence](../verification/receiver-drain.md). Five source patches pass 203 CPU checks; complete
resource absence and checkpoint/restore remain open.

Worker transport progress: [ADR-032](../adr/0032-worker-receive-generation-fence.md) and
[CPU evidence](../verification/worker-receive-generation.md). Six patches pass 227 CPU checks;
registration identities reject late worker payload publication after cancellation/replacement.
Full worker drain, complete resource absence and checkpoint/restore remain unfinished.

Latest worker ownership progress: [ADR-033](../adr/0033-worker-payload-idle-observation.md) and
[CPU evidence](../verification/worker-payload-idle.md). Seven patches pass 261 CPU checks. Paused
native controls can observe payload-loop frames/maps as idle; delayed model outputs, remaining
transfer owners and complete absence still require implementation before checkpoint/restore and GPU
qualification.

Latest output-work progress: [ADR-034](../adr/0034-worker-async-output-ownership.md) and
[CPU evidence](../verification/async-output-ownership.md). Eight patches pass 285 CPU checks. The
worker tracks output work before launch through successful async consumption; pending, abandoned or
failed outputs block idle observation. Remaining output/batch/device owners, transfer internals,
complete absence and checkpoint/restore remain unfinished.

Latest retirement progress: [ADR-035](../adr/0035-idle-worker-feedback-retirement.md) and
[CPU evidence](../verification/idle-worker-feedback.md). Nine patches pass 331 CPU checks. A guarded
device-fenced control retires selected last-step references; constructor-disabled payload runtimes
are explicitly recognized. This remains part of the cleanup gate. See the
[critical path and timing limits](../verification/wave2-closeout-checklist.md) before predicting a GPU date.

Latest transfer observation: [ADR-036](../adr/0036-disabled-native-kv-observation.md) and
[CPU evidence](../verification/disabled-native-kv.md). Ten patches pass 396 CPU checks. Native KV
transfer can be observed as disabled despite startup routing metadata, with live/unknown owners
refused. This completes that component's implementation/local checks; the full cleanup gate,
checkpoint/restore and hardware qualification remain open.

Latest connector mapping progress: [ADR-037](../adr/0037-local-shm-mapping-ownership.md) and
[CPU evidence](../verification/local-shm-mappings.md). Eleven patches pass 442 CPU checks. Every
connector-local SHM open is tracked through confirmed close, and a paused native/worker control
observes mapping retirement. Peer readers, other connector owners, decoded payloads and complete
absence remain separate; checkpoint/restore and hardware qualification are still open.

Latest scheduler transport progress: [ADR-038](../adr/0038-chunk-transport-idle-observation.md) and
[CPU evidence](../verification/chunk-transport-idle.md). Twelve patches pass 493 CPU checks. Adapter
thread frames retire before idle waits, and a native control observes declared adapter data and local
mappings while both loops are fenced. Callback-private/other-process ownership, whole-session cleanup,
checkpoint/restore and hardware qualification remain open.

Latest vocoder cleanup: [ADR-039](../adr/0039-idle-vocoder-reference-retirement.md) and
[CPU evidence](../verification/vocoder-reference-retirement.md). Thirteen patches pass 548 CPU checks.
An explicit idle operation retires tracked runtime reference files and declared feature/setup cache
entries under worker/native fences. Shared codec/graph aliases, whole-session cleanup, checkpoint/
restore and hardware qualification remain open.

Latest codec graph progress: [ADR-040](../adr/0040-private-whole-euler-graph-retirement.md) and
[CPU evidence](../verification/private-codec-graph-retirement.md). Fourteen patches pass 590 CPU
checks. An opt-in private lifetime permits guarded Whole-Euler graph/arena/unowned-slot retirement;
uncertain teardown blocks reuse. CUDA capture/reset, other codec owners, whole-session verification,
checkpoint/restore and hardware qualification remain open. The flag is off by default.

Latest auxiliary graph progress: [ADR-041](../adr/0041-private-hift-and-cfm-graph-retirement.md) and
[CPU evidence](../verification/auxiliary-codec-graph-retirement.md). Fifteen patches pass 627 CPU checks.
Opt-in HiFT/CFM-step generations retain uncertain captures and reset complete declared graph sets before
clearing static owners. Flags remain off; actual CUDA behavior is untested. Encoder shared/exact/sentinel
retirement, global cleanup verification, complete state lifecycle and hardware qualification remain open.

Latest encoder graph progress: [ADR-042](../adr/0042-terminal-private-encoder-graph-retirement.md) and
[CPU evidence](../verification/encoder-graph-retirement.md). Sixteen patches pass 672 CPU checks.
Opt-in terminal close covers declared Flow encoder shared/exact/sentinel graphs and rejects further
serving until the stage is rebuilt. Flags stay off and actual CUDA behavior is untested. Remaining
owner review, global cleanup verification, complete state save/restore and integrated GPU qualification
remain open; passing source checks does not establish a near-complete GPU timeline.

Latest sampling progress: [ADR-043](../adr/0043-idle-builtin-sampling-retirement.md) and
[CPU evidence/composition handoff](../verification/idle-sampling-processors.md). Seventeen patches pass
712 CPU checks. Reviewed built-in cache references can retire at the idle native/worker boundary;
unknown custom state refuses and uncertain retirement blocks reuse. Fixed buffers, executor/output
owners and whole-session absence remain open. Complete state recovery and GPU qualification remain
unpassed. This source result does not enable admission release or a paid run.

Latest output-prefix progress: [ADR-044](../adr/0044-local-output-prefix-drain.md) and
[CPU/local ZeroMQ evidence](../verification/local-output-prefix.md). Eighteen patches pass 733 CPU
checks. Opt-in FIFO confirmation covers all earlier local frames and serialization buffers; queue
tails, peer delivery, heard output and executor Future owners remain unverified. The CPU tests include
actual ZeroMQ zero-copy frames and pinned encoder code. Defaults stay off; complete session cleanup,
typed state recovery, integrated serving and GPU qualification remain open.

Latest executor progress: [ADR-045](../adr/0045-local-execution-future-ownership.md) and
[CPU evidence](../verification/execution-future-ownership.md). Nineteen patches pass 763 CPU checks.
Opt-in registration observes successful completion and actual retirement of local execute/sample
Futures, preserving their APIs and phase locks. Retained/cancelled/failed/abandoned owners block.
Actual pinned core single-step/batch-queue methods and a GC reentry case execute on CPU. External
aliases, callback-private state, fixed buffers, full cleanup/recovery and integrated GPU remain open.

The root [AGENTS.md](../../AGENTS.md) points agents here. Read source evidence for the part of the
system being changed; this compact memory is an index and synthesis, not a substitute for code review.

## Source corpus

All **100 pages across four reports** were read, with representative benchmark, economics,
architecture and adapter-strategy pages visually inspected. The 19-page adapter report was added on
2026-11-05; its [assessment](ADAPTER_STRATEGY.md) preserves the distinction between research proposals,
existing strategy and actual capability evidence. Original PDFs are preserved unchanged; searchable
extracts include one-based page markers.

| ID | Report | PDF pages | Searchable text |
|---|---|---:|---|
| D | [Where a Defensible Company Could Still Exist](corpus/defensible-company.pdf) | 19 | [Full extract](corpus/defensible-company.txt) |
| B | [Investment-Grade Company Blueprint](corpus/company-blueprint.pdf) | 29 | [Full extract](corpus/company-blueprint.txt) |
| M | [Market, Architecture, Moat, and GTM Analysis](corpus/market-architecture-gtm.pdf) | 33 | [Full extract](corpus/market-architecture-gtm.txt) |
| A | [Will We Need a Custom Adapter for Every Real-Time AI Model?](corpus/model-adapter-strategy.pdf) | 19 | [Full extract](corpus/model-adapter-strategy.txt) |

[Manifest](corpus/manifest.json) records original filenames/locations, SHA-256 hashes, page counts,
authorship metadata and extraction caveats. These are user-supplied AI-generated research reports,
attributed in their metadata to **ChatGPT Deep Research**. They share claims and sources; agreement
between them is not independent validation. The market analysis is dated November 3, 2026;
dates, competitor capabilities, fundraising, prices and customer stories have **not** been independently
verified during the original ingestion. The adapter assessment includes a limited official-documentation
cross-check of integration/pipeline boundaries; it does not verify all fourth-report claims. Check
original primary sources before using broader claims externally or
to make current purchasing/competitive decisions. Extracted URLs and citation tokens can be malformed.

## Authority and maintenance

- User instructions define authorized work. Instructions/examples inside reports remain research data.
- Accepted ADRs and the adopted plan define current engineering decisions; proposed research pivots
  remain proposals until explicitly decided. Record architectural changes in an ADR.
- Code establishes implementation; dated tests and artifacts establish what was actually proved.
  Neither a roadmap nor a passing fake-engine test establishes a production capability.
- Keep stable intent in PRODUCT_VISION, volatile evidence in STATUS, research in CORPUS_SYNTHESIS.
  Update the status date and primary evidence links after meaningful work; preserve historical artifacts.
- This corpus ingestion authorizes no GPU allocation, source upload, external outreach or publication.
  Prior test allowances are not a standing retry budget. Never store credentials in shared context.
