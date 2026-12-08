# Plan 28 — Deployment time, recycle time and session economics

## Completion status

- [ ] Implementation Done
- [ ] Environment Testing Done

The implementation still needs the remaining campaign adapters, executable hosted dispatch and
complete resource metering and freeze inputs. Environment testing remains pending for the
complete rehearsal and hosted campaign. The sections below track the completed local proofs.

Status — approach agreed with the user on 2026-11-29. This document specifies the implementation
sequence and a combined paid validation campaign. Detailed interfaces, workload pins, runtime and
cost estimates are prepared before the campaign freeze. Measurement foundations for slice 1 are
built locally. Public/local artifact reuse and bounded retention, the first inspection cleanup
improvement and offline slice-4 capacity controls are also built. Complete campaign data collection,
broader local rehearsal, optimization measurements and hosted verification remain open.
[Measurement evidence](../verification/plan28-measurements-20261129.md).

This advances Plan 26 M2/M4, Plan 24 B/C and Plan 23 Phase 3. Plan 27 and ADR-120 continue to own
private worker networking. Plan 25 owns admission hardening.

## 1. Decisions and evidence

The user agreed to support both public model sources and private/local weights, optimize the
common lifecycle across engines and modalities, and compare short, medium and long sessions.
Delivery, caching, cleanup and warm-capacity tuning come first. Checkpoint and reset research
follow in a subsequent workstream. Measure cost versus waiting before choosing new defaults.
The next paid campaign should validate the accumulated changes together with this work.

The historical ~~2-of-32 worker-kill defect~~ is resolved by the accepted fault interpretation
and RS-01 correction. Its regression coverage remains in the campaign.
[Worker-kill decision](../verification/plan26-m2-worker-kill-analysis-20261129.md).

| Observation | Evidence and limitation |
| --- | --- |
| About 22 minutes uploading weights from the operator laptop | Phase 2 report. A laptop sleep interrupted an upload. Deployment timing started after upload, so the published 164–282 seconds excludes this step. |
| LLM deploy-to-ready 208 seconds in Phase 2b's local-serving-check mode | One deployment sample. First deploy and cached redeploy distributions remain unmeasured. |
| Echo hang-up to next admission 10.5 seconds p50 | About 4.46 seconds device baseline and 4.80 seconds application startup. Thirty measured waits per arm. |
| LLM hang-up to next admission 65.4 seconds p50 | About 56.9 seconds application startup and 4.49 seconds device baseline. Maximum waits 111.9 and 123.7 seconds remain unexplained. |
| Warm LLM paired TTFT overhead 0.29 ms p50 and 10.2 ms p99 | 110 measured pairs at concurrency one. Broader traffic and saturation need separate results. |
| Usage reconciliation and cost attribution exist | R4 reconciled 2,400 sessions. Provider invoice reconciliation and complete shared-service costs remain open. |

[Phase 2](../verification/bench-phase2-20261127.md),
[Phase 2b](../verification/bench-phase2b-20261128.md) and
[campaign review](../verification/staging-campaign-review-20261125.md).

## 2. Measurement contract

Record app incarnation, revision, artifact digest, placement, worker epoch, replica generation,
attempt, outcome and cache condition with each measurement. Gateway and agent code treat app
payloads as opaque bytes. Workload clients determine useful output and application quality.
Record failed attempts, timeouts and generator saturation alongside successful samples.

| Metric | Boundary |
| --- | --- |
| End-to-end deployment | Invocation of deploy through the first successful workload probe. Include CLI build, push and upload. |
| Platform deployment | API acceptance through first successful workload probe. Also retain ready and admittable timestamps. |
| Preparation | Source transfer, verification, image preparation and placement copy, each timed with bytes transferred and reused. |
| Worker startup | Allocation intent, provider acceptance, boot, enrollment, local download, verification, container start, app health and gateway readiness. |
| Recycle | Session end through next ready and admittable generation. Export each cleanup and startup phase, including failed or incomplete starts. |
| Capacity wait | Request through admission, with warm/cold/recycling/quota/overload reasons and final outcome. |
| GPU use | Provisioned GPU-seconds partitioned into startup, ready idle, serving, recycle and release. Serving is the union of session intervals on a GPU. |
| Successful session-minutes | Sum of client-observed intervals meeting a workload's frozen output, quality and cadence rules. |
| Cost per successful minute | Attributable infrastructure cost divided by successful session-minutes over the same measured window. |

Keep billing session-minutes and successful session-minutes as separate fields. A session that
connects without producing useful output contributes no successful minutes. The workload's
frozen rule states how it treats partial success before a failure. If the denominator is zero,
report the cost and an undefined ratio.

Report first population, identical redeploy, changed-file redeploy, fresh worker with prepared
placement content, and reusable worker cache as separate cohorts. A pre-pulled benchmark image
gets its own cohort. Preserve sample counts and missing milestones. The small paid samples will
support comparisons and diagnosis, with tail estimates labeled by their sample size.

The existing LLM benchmark now requires at least 100 matched first-attempt
TTFT pairs after warm-up. A fixture with 100 usable streams in each arm and
only 90 matching pairs fails before writing a benchmark result. Both archived
Phase 2b reports still pass an offline replay with 110 matched pairs each.

## 3. Deployment work

### D1 — Trace the complete deploy

Extend existing CLI deploy steps and allocation/start timelines into one correlated report.
Use monotonic elapsed timers within each process and correlation IDs across processes.
Export raw samples and phase durations before cleanup. A successful health check is followed
by the fixture's useful-output probe. This exposes the portion the current deploy-to-ready
number omits.

Acceptance — local CLI-to-worker tests reconcile phase boundaries with a known delayed fixture,
record a failed transfer, and distinguish a ready container from useful output.

The local CPU rehearsal correlates the compiled CLI build, publish and weight upload
with API acceptance, preparation, worker launch and the fixture's delayed useful response.
It also records a failed weight transfer, an unchanged deploy and a staged changed-file
replacement. Repeated hosted timing remains open.
[Deploy and redeploy timing evidence](../verification/plan28-delivery-cohorts-20261130.md).

**2026-12-08 local companion preparation.** The existing private delivery workload now retains
per-invocation CLI upload receipts, including failures, and verifies acknowledged payload counts
for resumed, unchanged and changed-file cohorts. Native closeout rehashes their raw receipts.
This closes the offsets-only measurement gap, not hosted transfer or fresh-worker placement-copy
reuse. [Scope and evidence](../verification/plan28-upload-receipts-20261208.md).

### D2 — One verified store for both source paths

Local and versioned-object-store preparation cores built 2026-11-29 ET; [ADR-122](../adr/0122-public-artifact-import.md)
proposes the job interface and trust boundary. [Local evidence](../verification/plan28-public-import-20261129.md).
In-memory SDK fixtures verify upload completion and placement-copy compatibility.
Durable jobs and the opt-in CPU runner passed the selected PostgreSQL/race gate,
including corrected name-reuse and retired-name import paths. Pinned-file/full-commit source descriptions, normal-deploy import waiting and CLI job
operations are built, as is ordinary-upload cross-manifest blob promotion. Focused
race tests and vet passed. A first bounded retention implementation is built: job metadata expiry and verified
redundant-chunk cleanup; artifact tests/vet and the expanded operator SQL/CLI rehearsal passed.
Shared/orphan blobs are retained pending authoritative reference/expiry policy. Metadata
discovery, broader local rehearsal and hosted proof remain open.
[Retention evidence](../verification/plan28-retention-20261129.md). [CLI/cache evidence](../verification/plan28-cli-delivery-20261129.md).

Reuse organization-scoped content-addressed artifacts, manifests, resumable upload and placement
copies in ADR-112.

- Public sources are imported by a preparation process near storage. Resolve a pinned source
  version and expected file hashes before publication. Stream and verify bytes into the existing
  artifact store. Resume or safely retry incomplete preparation without publishing partial data.
- Local/private files continue through resumable uploads. Identical files reuse existing blobs.
  Changed files transfer independently. A private remote-source connector can follow the same
  import contract when its authentication and source identity are specified.
- Validate remote destinations and redirects, refuse access to platform-internal endpoints,
  bound transfer size/time, and keep source credentials out of app specs, evidence and logs.
- Preparation completes image and artifact copies before allocating the GPU where the selected
  provider path supports it. The worker still verifies its exact image and artifact identity.
  Time and count any delivery left on the GPU's startup path.

Write the remote-import API and its trust boundary in an ADR before adding that interface.
Private/local support remains usable through the existing upload path.

Acceptance — a pinned public import and an equivalent local upload produce the same verified
manifest in an organization. Interrupted transfer resumes safely. A changed file transfers,
a corrupt source refuses, and another organization cannot acquire private content.

### D3 — Reuse prepared content near execution

Wire and test existing placement copies and image mirroring on the selected path. Inspect
provider support before claiming persistent-volume reuse. Record cache hits at the artifact,
placement, image-layer and worker levels separately.

The first slice uses supported existing storage and provider paths. A missing persistent-volume
adapter is recorded explicitly and gets its own implementation card if the selected deployment
requires it. Cache leases, organization ownership, retention, deletion and uncertain attachment
must preserve their existing fencing.

Acceptance — an unchanged redeploy transfers no unchanged weight bytes. A fresh worker can
use an existing verified placement copy. Actual persistent-worker-cache results require a
working provider adapter and recorded cache identity.

## 4. Recycle work

### R1 — Export the complete release evidence

Carry per-GPU release residue and baseline-wait counters from the agent through durable startup
reports to benchmark export. Existing phase timings already separate memory release from
compute-process exit. Also export sample/lister time, poll time, passes and acceptance.
Retain every start and its outcome so the doubled waits in Phase 2b can be traced by attempt.

Acceptance — local regression tests cover delayed memory release, lingering processes, sampler
failure and cancellation. Reports preserve values and identify incomplete recycle sequences.

### R2 — Reduce measured common overhead

First local change built: consolidate fresh replacement-container inspection while
preserving image/mount/profile checks. Five-sample before/after CPU fixture and focused
agent race checks passed. No GPU latency result is claimed.
[Inspection comparison](../verification/plan28-recycle-inspection-20261129.md).

Use the phase breakdown to remove avoidable sleeps, repeated device queries and repeated
artifact work. Device verification must still establish the required release before reuse.
Measure polling changes against both cleanup latency and sampler cost.

Reuse an artifact verification receipt only when its immutable storage identity and isolation
make that receipt valid. A customer container's read-only mount alone does not establish that the
host-side content stayed immutable. Unknown or changed identity triggers full verification.

Measure app startup separately for every fixture. No platform branch, command or tuning is
selected by engine name. The app spec's recycle policy remains the authority for whether a
process is reused or restarted. Retaining model state across sessions requires the corresponding
explicit lifecycle contract.

Acceptance — each improvement has a local before/after breakdown and an unchanged cleanup or
artifact-integrity invariant. The paid run supplies the GPU result.

### R3 — Measure warm-capacity trade-offs

Compare the same app and offered workload with no additional warm spare and one additional
warm spare, subject to explicit frozen allocation limits. Keep the app's declared slot count
and recycle policy fixed. Measure request wait, refusals, success, GPU-seconds and cost.

Use short, medium and long session cohorts with steady and burst arrivals. Candidate durations
are 30 seconds, 3 minutes and 15 minutes. These are experimental inputs proposed here, to be
finalized with run duration and costs. Match total offered useful session-minutes when comparing
capacity policies within a cohort. A spare must add capacity without taking the slot currently
recycling or crossing a revision's ownership boundary.

Output — cost versus p95 waiting, warm hit rate and refusal rate for each cohort. Choose defaults
with the user after reviewing those curves. Generic checkpoint/reset research is subsequent work.

**Local progress, 2026-11-29 ET.** Explicit open-loop schedules, paired warm-floor controls,
an offline CLI validation mode and the cost/wait report foundation are built. Every pair retains
the same offered work, declared slots, recycle policy and maximum replica cap. Refusals and missing
evidence remain visible; warm-hit rate is unknown pending a generation/readiness/session join.
The 12-arm CPU fixture is a schema/behavior check, not a costed campaign or measured result.
[Controls, reporting contract and evidence](../verification/plan28-capacity-controls-20261129.md).

**Collector progress, 2026-11-30 ET.** An operator-only read-only snapshot and clock-bounded
session/generation/readiness join are built with native-spec/control binding. Initial floor
checks can use captured pre-load evidence. Go races/vet and 89 selected Python checks passed;
the real SQL and transport/container gate remains pending. Full warm-hit eligibility still
needs slot/lease history; the narrower readiness lead must not replace it.
[ADR-123](../adr/0123-capacity-observation-boundary.md) and
[collector evidence / next gate](../verification/plan28-capacity-collector-20261130.md).

The operator gate `ojvtVk` passed SQL and transport checks. The later operator run
`IArW0z` and the local campaign run `Oi7Qo3` each captured real prepared-worker lifecycle
evidence through a recycle. The bounded readiness join passed and full warm eligibility
remains open. [Campaign rehearsal](../verification/plan28-campaign-rehearsal-20261130.md).

## 5. Economics work

Extend the existing allocation-price ledger and usage attribution. Preserve original prices,
currency, resource identity, active intervals and measurement source.

The numerator includes workers and attached storage, warm idle, recycle, failed creates/starts,
artifact preparation and transfer, retained content, gateways, API/controller, database, load
generation and observability. Report serving-service cost and test-only campaign overhead in
separate subtotals, with their sum reconciled to total campaign cost.

Use allocation intervals for dedicated resources. Allocate shared-service costs once using an
explicit recorded rule and show the unallocated balance. Costs cannot be counted twice when
sessions overlap. Retention beyond the observation window gets its duration and a separately
labeled projection.

Rates and measured intervals produce an estimated report at campaign completion. Later provider
billing produces a reconciliation report with its gap and remaining unattributed line items.
The reservation ledger records authorization envelopes, and cannot supply billed cost.

2026-11-30 local implementation: `infra/localstack/cost_inventory.py` compiles frozen
rate cards and resource meters into the existing accounting format. All 12 categories
must be explicit; nonapplicability needs evidence. A missing rate or incomplete resource
interval leaves a cost gap. Estimates retain quote/meter provenance, exact rational
quantities and component-level rounding; observed and projected windows stay distinct.
Provider inventory collection, actual current quotes and invoice reconciliation remain
open. [Evidence and usage](../verification/plan28-cost-inventory-20261130.md).

Acceptance — local accounting fixtures reconcile totals, overlapping sessions, failed attempts,
zero successful minutes and idle periods. The report shows useful minutes/GPU-hour, recycle
GPU-seconds/session, warm waste, and cost/successful minute for each workload/capacity setting.

## 6. Implementation order

| Slice | Deliverable and prerequisite |
| --- | --- |
| 1 | D1, R1 and economics records. Local foundations built 2026-11-29, including installed-CLI and compiled-worker checks. Exact campaign probes, preparation-phase joins and automatic cost inventory collection remain. |
| 2 | D2 remote-import ADR and implementation, plus D3's supported placement/cache path. |
| 3 | R2 common cleanup improvements, with integrity checks and local comparisons. |
| 4 | R3 controls, explicit schedules and offline cost/wait reporting built locally. Live collection, warm-hit provenance and measured curves remain open. |
| 5 | Finish selected-path Plan 27 local acceptance and campaign plumbing for all accumulated changes. |
| 6 | Rehearse the complete campaign locally, review the exact source/artifact delta, then prepare the paid freeze and estimate. |

Plan 25 D4 and service-role idle-transaction timeouts get explicit rows in the release manifest.
An unimplemented item stays visible. The campaign cannot claim a change absent from its pinned
binaries or applied configuration.

## 7. One combined paid campaign

2026-12-03 ET: The selected hosted windows feed the existing [Semafore pilot record](../verification/semafore-pilot-20261202.md#plan-28-windows-in-this-pilot). The original workload matrix, historical GPU baselines and new measurements share that record. Each window retains its exact workload, placement, release and proof boundaries.

Use one release, one campaign manifest and one staged execution window. Reuse the harness,
freeze, detached-run and kept-stack workflow. The existing benchmark launcher currently permits
only fixed phase1/phase2 workload sets. Hosted dispatch and adapters remain open.

2026-12-01 ET: a separate native combined binding now dispatches seventeen
existing scoped workloads with explicit phase windows, in-region client setup,
separate raw controls, checkpoints and no retries. It is simulated locally;
unsupported hosted cases and broad assertions remain blocked. Independent
kept-stack inventory saves provider pages for its declared categories, with
full retained inventory verification explicitly false. The selected topology
proposes two platform GPUs plus two dedicated raw-control GPUs; no allocation
or paid approval follows. A feasible real schedule and fresh release/bake pins
remain open. [Scope and evidence](../verification/plan28-dispatch-inventory-20261201.md).

### Remaining work for the complete campaign

| Case | Required work beyond the current scoped paths |
| --- | --- |
| Preflight and closeout | Freeze the executable inputs, topology, windows, source and asset hashes, quotas and bake identity. Join each case to raw observations, usage and release. Finish declared inventory coverage, including IAM, backup scope and Nebius registry, object and network resources. Pre-run pricing is waived. Cost qualification and invoice reconciliation remain open until the corresponding records exist. |
| Product and identity | Run the staged developer try-key expiry and revocation checks with two signed-in users. Complete hosted Console Test tab verification, registry ownership and cap, delete/archive, repository cleanup and isolated name reuse. |
| Security | Run the private hosted worker with the approved identity and destination policy. Verify no public address or ingress, allowed and denied destinations, link discovery and stale epoch rejection. Verify KMS encryption context in CloudTrail and denied foreign-context decrypt. |
| Delivery and sessions | Prove the staged public import and private upload probes on a hosted CPU worker, including partial upload resume, unchanged redeploy and changed promotion. Retain server offsets and join each useful reply to its serving revision. Run readiness and paired transport measurements, including WebRTC with the selected CPU/TURN placement. |
| Recycle, capacity, load and soak | Freeze the sample counts, cohorts and real GPU budgets. Preserve release evidence, artifact/secret/profile identity, refusal and waiting outcomes, and useful-output and backlog measurements. Run hosted overload, renewal and rollout assertions in addition to the existing load adapters. |
| Faults | Retain exact usage and owned release after gateway, worker and controller loss. The combined RDS adapter captures the same instance moving to its standby and a bounded provider completion event. Hosted service and DNS recovery still require observation. |
| D4 and idle transactions | Bind the local admission evidence with `--admission-index`. Candidate source drift remains visible per run. Hosted D4 load/readback remains separate. Combined bootstrap reads the five-second role setting on a fresh direct connection after migration and before starting the other services. |

The private GPU profile rejects direct worker ICE, and the GPU-only catalog
cannot supply the CPU WebRTC fixture. The freeze needs explicit CPU/TURN and
private GPU placements. The cadenced LLM soak alone schedules 3,614 seconds of
client load before deploy, reuse and release. The sequential model recycle
cohort schedules 31 sessions with restart time as a separate allowance. A
2-hour single-window schedule has no demonstrated bound for all cohorts.
If measured and bounded phases cannot fit together, bind separate CPU/TURN,
GPU timing/recycle, and GPU soak/fault windows to one release and one campaign
manifest. Each window needs its own resource cap, ownership and receipts.
The native binder accepts `cpu-product-load`, `comparison`, `recycle`,
`capacity`, `soak` and `cpu-fault` as exact window selections. The CPU windows use the EC2
catalog. The product/load window includes the WebRTC browser fixture and TURN.
The comparison window
requires two platform GPUs and both raw controls. The other GPU windows cap
platform workers at two and declare no raw controls. Offline closeout accepts
repeatable `--window-result PLAN RESULT WORK` inputs and checks that they
share a campaign draft, runtime artifacts and source pins. Each placement's
fixture pins stay consistent across its windows. A missing window stays
visible. The split has simulated coverage. The exact release and window
budgets still need to be frozen and checked against observed setup and load times.

Checkpoint engine work, additional model classes and default tuning remain
outside the accepted campaign. The campaign measurements inform default tuning.

### Existing implementation and evidence

The [2026-11-30 combined draft](28-campaign-draft-20261130.json) records 13 coverage
rows, including Plan 25 D4 and idle-transaction timeouts. The local dispatcher validates
their order and keeps a hosted verdict for every case. The product and security fixtures
passed at local scope. The prepared CPU adapter records delivery, first useful Echo
output, recycle, readiness and usage checks. The report retains open assertions
including paired transport timing, capacity arms and cost reconciliation.
Exact cohorts, counts, topology, bake and prices remain unresolved. `launch_ready` is false.
[Product and security](../verification/plan28-product-security-20261130.md) and
[prepared lifecycle](../verification/plan28-lifecycle-rehearsal-20261130.md).

The load and fault cases now bind seven existing staging workloads in order.
The staging command validates that slice offline. The campaign reporter checks
the exact plan and run before using a receipt, and requires verified workload
release before crediting subsequent results.
[Staging workload bindings](../verification/plan28-staging-slice-20261130.md).

The local load adapter exercises typed overload and timeout refusals, breaker
recovery, gateway renewal under pressure and live WebSocket pinning across a
promotion and rollback. The staging reporter accepts independent RDS
primary-transition evidence for the exact database fault window. The live
RDS receipt and hosted load proof remain open.
[Admission, rollout and failover evidence](../verification/plan28-admission-rollout-20261130.md).

2026-12-01 ET: the product/security, prepared CPU and admission/load adapters
passed together in one fixed-source local invocation, with all shared source
identities matching and owned cleanup verified. This closes the earlier
separate-snapshot limitation for these three slices. Broader campaign assertions,
hosted dispatch, retained-provider inventory and capacity integration remain open.
[Combined local receipt](../verification/plan28-combined-local-20261201.md).

The compiled CPU fault fixture now verifies orderly gateway restart and worker
SIGKILL in both dial/link modes, fresh-session recovery, exact usage settlement,
and explicit fixture-owned outer cleanup of the killed worker. It retains
`inner_cleanup=unobserved`. A later gateway subprocess SIGKILL check passed in both
modes: rejoin settles `gateway_lost` at the last confirmed renewal and the same
replica advances its generation before fresh serving. An isolated controller
SIGKILL check also preserves the live session and placement through rejoin,
fences stale owners and verifies release by the replacement controller. A local
compiled-CLI RS-01 cohort now also passes in both modes: each has 38 successes,
two explicit victim losses, no unexplained losses and 32 successful post-stop
requests, with matched usage and confirmed release. A short local database
failover now promotes a physical synchronous standby, preserves the live session
and epochs, refuses admission during the outage and settles exact usage after
fresh serving and confirmed release. The authenticated local stack completed
worker kill and PostgreSQL container restart after fixing suspension for a lost
replica whose provider allocation had already terminated. Both workload releases
and all 80 usage joins verified. Local replacement took 106.3 s. Hosted RDS
primary transition, DNS and provider cleanup remain open.
[Local fault scope and receipts](../verification/plan28-worker-path-faults-20261130.md).
[Abrupt gateway evidence](../verification/plan28-gateway-crash-20261130.md).
[Controller process-loss evidence](../verification/plan28-controller-restart-20261201.md).
[Corrected local RS-01 load](../verification/plan28-rs01-load-20261201.md).
[Local physical database failover](../verification/plan28-database-failover-20261201.md).
[Authenticated local worker and database faults](../verification/plan28-authenticated-faults-20261201.md).

Every changed capability gets a test ID, pinned implementation/configuration, local evidence,
hosted assertion and result. The two successful Phase 2b arms match the recorded build
inputs at `5becb82`; the verified comparison through `c51ef04` covers 278 tracked paths.
Refresh this delta against the exact freeze candidate.
[Phase 2b source comparison](../verification/plan28-phase2b-source-delta-20261130.md).

| Phase | Coverage and retained evidence |
| --- | --- |
| Preflight | Credentials, capacity and quotas, available disk, artifact provenance, runtime image, certificates, routes, workload inputs and cost inventory. |
| Product and identity | CLI deploy/connect/status/logs/usage; developer try-key expiry/revocation; console Test tab; registry push ownership and cap; app delete/archive and repository cleanup; name reuse with history isolation. |
| Security | Real KMS-backed secret delivery with encryption context and negative checks; private worker with no public IP/ingress; allowlisted egress; link discovery and epoch fencing. |
| Delivery | Public import, private/local upload, interruption/resume, cold content, unchanged/changed redeploy, prepared placement content and useful-output timing. |
| Session path | Paired direct/platform measurements, dial/link comparison, warm-up/readiness, WebSocket and HTTP stream, and existing WebRTC coverage. |
| Recycle/economics | Full cleanup evidence, repeated recycle, warm-spare settings, duration cohorts, queue/refusal outcomes and complete resource costs. |
| Load and faults | Admission concurrency, overload/timeouts/breaker, renewal under pressure, rollout pinning, gateway restart, worker loss under corrected RS-01, controller restart and database failover. |
| Sustained serving | A continuous hour producing useful output on a selected real-model fixture, with final release and reuse; platform resource and backlog trends during the campaign's agreed soak duration. |
| Closeout | Per-test verdicts, raw observations saved after each phase, usage reconciliation, retained-resource inventory, estimated costs and later invoice reconciliation. |

Candidate workloads reuse Echo, the pinned existing LLM container and the existing speech
container after its useful-output fixture passes locally. Controlled fixtures add conversational
bursts, continuous large output and frequent short requests with controllable startup delay.
Their metrics are setup, cadence, bytes, deadlines and lifecycle timing. Each real model has
fixture-owned quality checks. Exact model/transport coverage is finalized in the costed manifest.

Keep timing/economics windows free of injected faults. Account fault and setup phases separately
in the full campaign total. Run destructive faults after the comparable steady measurements.
Continue independent phases after a failure only when ownership and release are established.

The secure worker retains its private configuration. Any dial or raw direct control cohort has
its own explicit frozen route/resource settings and cost accounting. A raw fixture endpoint
does not establish the secure platform's network behavior. Terraform/configuration mode changes
must be applied explicitly, since attaching to a kept stack does not apply them.

## 8. Freeze and exit criteria

**User decision, 2026-12-01.** Pre-run pricing and a cost estimate are waived as
launch prerequisites. Freeze the executable workloads, resource topology,
sample counts, runtime bounds and retained-stack behavior. Collect resource
observations during the run. Missing prices keep cost-per-successful-minute
qualification open. This decision supersedes the pricing prerequisites below.

Before requesting paid approval, prepare the executable workload list, sample counts, cohort
schedule, topology, maximum simultaneous GPU count, expected/worst-case duration, current rate
sources, estimated cost, retry policy, evidence paths and retained-resource costs. Include a new
worker bake when worker code changed, with its exact source and image pins. Price and authorize
all paid preparation alongside the campaign. The existing inventory and networking approvals
remain requirements of their respective hosted actions.

Suggested sampling starts with at least 100 pairs for warm session comparisons and 30 recycle
waits for diagnostic fixtures. Deployment/cache cohorts need repeated samples with a frozen
count chosen against cost. Report those counts and avoid overstating tail confidence.

Completion means every manifest row has evidence and a verdict, including blocked or failed
rows. A failed row keeps its feature qualification open. Publish before/after phase timings and
the cost-versus-waiting curves. Defaults are selected after reviewing those results.

The paid runner registers its own resources before creates. It runs detached in the observable
terminal workflow and keeps the stack at every outcome under the user's existing instruction.
Stopping workload submission, retaining infrastructure and deleting resources are distinct
operations. Teardown occurs on the user's instruction, with verified inventory afterward.
Retained resources and their expected cost remain in the active-resource registry.

This planning approval establishes the work sequence. The concrete campaign freeze and estimate
come to the user for the fresh paid authorization required by the project.
