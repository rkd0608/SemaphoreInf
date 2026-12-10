# Plan 29 — Managed deployment and agent runtime design

2026-12-10 ET bake/GPU preparation: offline immutable input packs and a pinned Packer recipe
are available; a separate `pre-m0-remote-build-gpu` paid row requires real-device/model output
and usage. Both rows bind the image ingredient manifest and private AMI/root readback. Actual
input freeze, bake/boot, hosted setup and CPU/GPU qualification remain held and unproven.
[Preparation contract](../verification/plan29-bake-gpu-preparation-20261210.md).

Date — 2026-12-03 ET.

Status — local M1 supplied-digest deployment and M2 verified publication are implemented.
The guest runner has fed real BuildKit output through the local publication workflow.
The M3 unchanged-preparation fix is implemented locally. The hosted deployment workflow and the
D1–D5 design review remain open.

2026-12-10 ET update: `deploy --remote-build` now connects immutable source, configuration-bound
automatic supervision, replayable logs, verified publication, hosted image/weight adoption and
server-owned weight preparation through the managed rollout. The compiled CLI with Docker
unavailable passed a local PostgreSQL/MinIO/real-BuildKit rehearsal, with fixture-agent readiness.
Private SSH guest bootstrap and an independent network recipe are implemented but have not
produced a qualified AMI. The opt-in `pre-m0-remote-builds` paid row covers weighted useful output,
disconnect recovery, build failure, cancellation, exact-worker loss and positive cleanup. No paid
run was started. [Current implementation and proof boundary](../verification/plan29-remote-build-20261210.md).

- [ ] Deployment implementation complete
- [ ] Deployment environment qualification complete
- [ ] SDK and agent runtime design reviewed

2026-12-04 ET update: the user accepted [Plan 30](30-semafore-runtime-sdk.md) and
[ADR-125](../adr/0125-rust-core-for-semafore-runtime-sdk.md). SDK implementation is no longer deferred.
Plan 30 S1 implements the D1–D5 kernel, protocol and Python surface; this plan keeps the deployment track.

Design drafts for review

- [M1 managed deployment operation contract](29-deployment-operation-contract.md)
- [CLI developer experience proposal](29-cli-developer-experience.md)
- [D1–D5 Sema Agent Runtime and SDK contract](29-agent-runtime-contract.md)
- [ADR-124 remote build execution](../adr/0124-remote-build-execution.md)

Current milestone coverage, 2026-12-10 ET

| Track | Implemented in this continuation | Remaining |
| --- | --- | --- |
| M1 operation ownership | Local supplied-image parent, replay, cancellation, exact readiness/promotion and existing-session pinning | Full remote-stage and hosted fault qualification |
| M2 remote builds | Docker-free CLI, snapshots/uploads, configuration-bound automatic leases, private guest channel, immutable attempt publication, replayable logs; real local BuildKit and simulated EC2 protocol evidence | Bake/boot the pinned rootless AMI and qualify actual private policy, fault recovery and cleanup |
| M3 image and weight delivery | Remote build binds existing uploads/imports and exact manifests; server-owned byte-verified preparation passed with local versioned MinIO | Hosted CPU delivery and one real model/GPU bundle cohort |
| M4 ordinary deployment | Remote-build CLI uses the managed initial/candidate release and existing promotion authority; disconnect/key recovery built | Full supplied-image operation parity, hosted active-session/promotion/rollback and independent workflow |
| M5 environments/connectivity | Existing transport clients remain the integration foundation | Named environments and independent full developer workflow |
| D1–D5 SDK/runtime | Design contracts, workload sequences, wire/API sketches and conformance plan | Design review and separate implementation decision |

## 1. Objective and scope

Make remote builds, image and weight management, rollout, and client connectivity a coherent
managed deployment workflow for realtime AI applications. A developer supplies source or an image,
model artifacts and deployment settings, then receives an observable deployment operation and a
usable session endpoint. A command can stop waiting while the server continues the operation.

The user explicitly deferred SDK implementation. The SDK must first be designed as the public
interface to the proposed Sema Agent Runtime, including continuous perception, coordination of
responsive interaction and slower reasoning, and authorized actions. This plan defines that design
work and its acceptance criteria. It authorizes no SDK scaffolding or runtime implementation.

Appointment applications and a `sema dev` workflow are outside this plan. The container contract
in ADR-056 remains the base execution path. Model payloads and agent semantics belong in the
optional runtime and customer code. The gateway and placement policy remain model agnostic.

This plan refines BUILD-01 and the SDK design work in Plan 18, the deployment journey in Plan 26,
and delivery work in Plan 28. Existing admission, private networking, qualification and paid-run
requirements remain owned by Plans 25, 27 and 28. Implementation choices that alter accepted
contracts require an ADR before code.

## 2. Starting point and evidence

| Area | Implemented foundation | Evidence boundary and remaining work |
| --- | --- | --- |
| Builds | CLI invokes local BuildKit with build secrets and publishes an OCI image | Customer remote source builds remain BUILD-01. Platform CI packaging is a separate workflow. |
| Images | Platform registry, app repositories, scoped push issuance, immutable digests, image proofs, ownership checks and storage accounting | Reuse these services. Complete hosted authorization, cleanup and cache qualification for the build path. |
| Weights | Checksummed manifests, resumable uploads, immutable artifact IDs, completed-file reuse, public import jobs and placement copies | Local changed-file reuse passes. Hosted partial upload reached useful output, but unchanged preparation hit HTTP 409. Real large-model delivery and cache economics remain open. |
| Rollout | Revision and operation records, stage, prepare, readiness-gated promote, cancel, rollback, pinned existing sessions | Hosted CPU rollout served 40/40 sessions. Ordinary `deploy` does not orchestrate a changed revision through stage and promote. GPU rollout qualification remains open. |
| Connectivity | One-use grants, hosted WebSocket, HTTP streaming and WebRTC, Go helpers and browser reference code | Public SDK packages and a unified agent runtime contract remain design work. |

Read the current executable flow in [deploy.go](../../cmd/sema-app/deploy.go),
[image publication](../../cmd/sema-app/image.go), and [reference clients](../../apps/clients/README.md).
Relevant proof includes [platform registry](../verification/plan26-j3b-platform-registry-20261128.md),
[local delivery cohorts](../verification/plan28-delivery-cohorts-20261130.md),
[public delivery implementation](../verification/plan28-cli-delivery-20261129.md),
[rollout pinning](../verification/plan28-admission-rollout-20261130.md), and
[completed pilot analysis](../verification/semafore-pilot-20261202.md).

## 3. Target deployment workflow

Keep the existing CLI entry point. Extend `sema-app deploy` to submit one durable operation that
links the following stages, exposing each stage's status and immutable outputs.

1. Validate organization, source, declared platform, artifact sources and deployment settings.
2. Upload a bounded source snapshot and build remotely, or resolve the supplied image by digest.
3. Publish the verified image into the existing platform registry.
4. Resolve or upload weights and complete their verification.
5. Prepare the exact image and artifact for the selected placement.
6. Create a first revision or stage a changed revision, then wait for readiness and promote.
7. Return the endpoint, active revision and connection/authentication instructions.

The server owns continued execution after submission. Retries with the same operation key and
same request return the existing operation. Changed input under that key is a conflict. CLI
timeout and Ctrl-C stop the wait and print a resumable operation reference. Cancellation is an
explicit server operation with its own terminal result.

Existing local builds and supplied immutable images remain supported inputs. The default for
remote versus local builds is decided after hosted qualification and documented explicitly.

## 4. Delivery implementation milestones

### M1. Specify and reconcile operation ownership

The [M1 contract](29-deployment-operation-contract.md) records the source inventory, proposed
parent/child boundaries, transaction and cancellation semantics, and fault acceptance matrix.
Its [supplied-digest slice](29-deployment-operation-contract.md#local-supplied-digest-slice) uses
the loopback organization API, PostgreSQL, and the existing readiness and rollout authorities.

Deliver a reviewed contract for build, artifact and deployment operation relationships. Inventory
existing durable jobs, revision state and retry rules before proposing new tables or queues.
Use a parent operation that references existing child jobs where possible. Do not duplicate
artifact import or rollout authority.

Define queued, running, succeeded, failed, cancelling and cancelled outcomes where applicable.
Distinguish failure of a desired rollout from the active revision's continued health. Record
source identity, initiating actor, image digest, artifact ID, app incarnation and operation key.
Persist stage intent before external side effects and reconcile ambiguous provider responses.

Acceptance requires a contract and fault matrix for interrupted requests, duplicate submissions,
worker crashes, cancellation racing completion, concurrent deployments, stale promotion and app
deletion during preparation. Each unresolved outcome must have an observable status and owner.

### M2. Remote source builds

The [executor decision](../adr/0124-remote-build-execution.md) selects a disposable Linux VM,
pinned rootless BuildKit, a separate verified-output publisher, and explicit source, access,
log and retirement contracts. Local source capture, `image snapshot` preview/archive,
verified extraction, pre-revision source registration, target reservations and registry access
accounting are implemented. The local API also accepts verified source uploads through recorded,
expiring grants. Executor jobs, operator claim/renew/stop routes and source retention through
lease loss are implemented locally. Optional adapters now use durable launch admission and
inspect/stop reconciliation. The worker command now produces a real BuildKit export that the local
publisher attaches to the original operation. The EC2 adapter has a locally tested dispatch and
cleanup path. The compiled guest now performs the private transfer and build in one command in
the local rehearsal. The pinned guest AMI, delivery of its grant and network policy still need a
live proof.

Implement BUILD-01 as bounded CPU jobs, using the registry and artifact facilities already present.

- Snapshot source with an explicit ignore policy, path and symlink validation, size/file limits,
  and a content digest. Exclude credentials and local model weights from source by default.
- Execute customer builds in isolated disposable workers. Scope registry and build-secret access
  to the organization, app and job. Keep secrets out of image layers, logs and cache exports.
- Declare CPU, memory, disk, execution timeout and network behavior. GPU allocation is zero.
- Stream sequenced build logs and retain a replayable terminal result after disconnect.
- Publish image digest, target architecture, source digest and resolved build inputs. Record
  provenance without claiming deterministic rebuilds from mutable dependencies.
- Scope cache reuse and retention. Track build-worker cleanup separately from publication.
  A successfully published image can remain available when local cleanup needs reconciliation.

Acceptance requires a customer machine without Docker submitting a real remote build, deploying
the resulting digest and receiving useful output. Exercise a failed build, a cancelled build,
lost client connection, worker failure and cross-tenant cache/credential refusal. A reconnecting
CLI must recover the job's result without launching a duplicate build.

Before implementation, select the isolation boundary, worker execution substrate, source storage,
log retention and cache namespace in a small architecture decision. Compare them against the
existing infrastructure and the threat model for untrusted build instructions.

### M3. Complete image and weight delivery

Connect remote build outputs to the current per-app registry and exact image proofs. Preserve
cross-organization ownership checks on initial deploy, stage, rollback and reused build results.
Coordinate image retention with active revisions, rollbacks and in-progress jobs. Audit existing
repository deletion and storage cap behavior before changing it.

For weights, reuse the current upload and import jobs and immutable manifests. Provide clear
progress for transfer, verification and placement readiness. Support local/private files and
server-side public import with explicit immutable revisions. Prepare exact verified bundles
before allocating expensive model workers where the selected path permits it.

The operator path now reuses a matching completed preparation receipt for an unchanged revision.
Enrollment and receipt readback share the existing revision lock. A live job retains its
authority, and placement remains subject to the allocator's copy and readiness checks.
[Local implementation and pilot gap](29-deployment-operation-contract.md#exact-preparation-reuse).

Freeze acceptance cohorts for first upload, partial upload/resume, identical redeploy, one changed
file, and a fresh worker reading an existing placement copy. Save transferred/reused bytes,
verification results, source and destination identities, timings and serving revision joins.
Test corrupt input, expired grants, cancellation and foreign-tenant access. Qualify a real model
bundle after the local fixture path passes. Report actual transfer reuse and unobserved bytes.

Public source convenience must preserve the immutable manifest and credential rules. Design the
supported model-source resolver before adding automatic repository discovery or gated downloads.
Keep source resolution separate from model execution policy.

### M4. One deployment operation through rollout

Join the existing first-deploy, stage, prepare and promote operations behind ordinary `deploy`.
An identical request reuses its revision and artifacts. Changed image, artifact, spec or secret
references create the appropriate candidate. Return the operation identity early and allow status
and log follow without keeping the submitting process alive.

Preflight candidate capacity and rollout overlap. While a candidate warms, retain the serving
revision. Promote only the exact eligible candidate. Existing connected sessions remain pinned
until their declared end. Return an explicit wait or capacity outcome when overlap cannot fit.
Select any drain/replacement fallback explicitly in the deployment policy.

Rollback reuses the historical image, artifact and secret references only when still eligible.
Define concurrent-update ordering, cancellation before and after promotion, failed startup,
deletion and retained old-revision cleanup. Expose desired revision, active revision, preparation,
readiness, traffic state and cleanup separately.

Acceptance requires repeated hosted deploy/update/rollback cycles while a long session exchanges
useful output. New sessions must reach the expected revision and every usage row must join to its
actual serving revision. Include inadequate capacity, failed startup and interrupted CLI waits.
Use CPU transport proof first and a separately scoped real GPU rollout afterward.

### M5. Deployment environments and existing connectivity

Specify staging and production as named references to deployment settings and immutable release
inputs. Promotion between environments reuses the built image and weight identity. Explicitly
define environment-specific secrets, placement, scale and capacity. Reuse organization/app
authorization and decide endpoint naming and app identity before implementing the abstraction.

Return a usable session endpoint and backend grant-minting instructions from a successful deploy.
Verify current reference clients against WebSocket, HTTP streaming and WebRTC. Require fresh
one-use credentials and distinguish queueing, ready, disconnected and state-lost outcomes.
SDK packaging and runtime semantics stay in the design track below.

Acceptance requires an independent developer to build remotely, deploy, connect through an
existing client, update, roll back and inspect the operation history from the documented workflow.
Record every operator intervention. The first useful model output is the final deployment
measurement boundary, alongside the separate readiness timestamp.

## 5. SDK and agent runtime design track

The [D1–D5 contract](29-agent-runtime-contract.md) contains the workload sequences, capability
and recovery semantics, proposed APIs, and conformance cases.

This track produces design artifacts and proposed interfaces. No production SDK packages,
authoring decorators, media runtime or agent execution framework are implemented in this plan.
The client SDK and server runtime need distinct responsibility contracts even if distributed
together. Protocol versions and capabilities connect them.

### D1. Workloads and developer contracts

Write sequence diagrams and developer walkthroughs for three representative workloads.

1. A live duplex agent accepts interruptions while performing a delayed lookup and an authorized
   action. The user can change or revoke the request before execution.
2. A visual assistant receives ongoing camera observations, schedules slower reasoning and keeps
   its conversational response current as the scene changes.
3. A customer with an existing model server uses the container and transport path, with optional
   runtime features introduced incrementally.

Document model input/output capabilities, client/server code boundaries, deployment inputs,
failure behavior and useful-output criteria. Do not assume all realtime models expose the same
inference loop, native state, cancellation or tool-call format.

### D2. Session, media and event semantics

Specify session/client identity, ownership, attachment epochs, explicit end, disconnect and
reconnect. Distinguish resident reattach, application replay and recovery after worker loss.
Declare state loss and durable external state. Do not infer recoverability from a successful
WebSocket reconnection.

Define media tracks, capture/playback, codecs, timestamps, ordering, buffer bounds, backpressure,
slow-consumer behavior and observation dropping/coalescing. Continuous perception needs an
explicit sampling policy and resource budget. Separate received observations, processed context,
generated output and user-heard output.

Specify event schemas, errors, version negotiation and cancellation. Compare the contract with
the current grants, resident reconnect, playback accounting and transport implementations. Record
which capabilities reuse existing components and which require new runtime work.

### D3. Responsive interaction and slower reasoning

Define an orchestration state machine for background tasks alongside ongoing interaction.
Give tasks input/context versions, deadlines, cancellation ownership and resource limits. Specify
how results are accepted, superseded, discarded or revalidated after an interruption, new visual
observation, model failure or session ownership change.

Determine what can run concurrently on the selected engine and hardware. Document which delays
can be hidden behind conversation and which block a response. Proposed response-time targets
must be tied to a workload and later measured. Avoid architecture-dependent GPU preemption or
checkpoint promises.

### D4. Authorized actions and durable effects

Specify proposed, awaiting-confirmation, authorized, executing, succeeded, failed, cancelled and
unknown outcomes. Bind authorization to actor, action arguments, scope and expiry. Define tool
schemas and server-side validation independently of a model's tool-call format.

Use idempotency keys and durable execution records. Define behavior when authorization expires,
a user revokes or changes a request, execution overlaps cancellation, or a result is lost after
an external side effect. For tools that lack idempotency or readback, expose uncertainty and a
reconciliation path. Do not promise exactly-once effects at an arbitrary external API.

### D5. Public interfaces, operations and design acceptance

Draft minimal TypeScript/browser and Python client APIs, server/runtime interfaces, and the
wire protocol. Include complete example flows in the design document without publishing packages.
Choose initial language coverage deliberately and document extension/versioning rules.

Specify connection and action traces that correlate sessions, revisions, task versions and
tool operations. Define privacy/retention, tenant boundaries, grants, resource budgets and
successful session-minute measurement. Capture observability requirements for debugging without
recording raw user media by default.

The design is ready for an implementation decision when it includes all three workload
walkthroughs, state/sequence diagrams, protocol and API drafts, capability matrix, failure matrix,
comparison with existing code, conformance plan, unresolved decisions and a bounded first build
milestone. Review the proposed semantics before freezing public symbols. The user then chooses
the implementation scope and whether to proceed.

## 6. Order, measurements and completion

Seven deliverables remain, six for deployment and one for design review. Each row has one exit
condition for the selected workflow. Local steps can proceed when their inputs are ready.

| # | Deliverable | Exit condition |
| --- | --- | --- |
| 1 | Bind one isolated remote builder | One disposable CPU Linux VM per attempt runs pinned rootless BuildKit, returns scoped source/output receipts and bounded logs, publishes the exact image, and confirms worker cleanup. |
| 2 | Close image and weight delivery | The release uses the verified image and exact bundle. First upload, resume, unchanged reuse, one changed file and a fresh worker using an existing copy have joined receipts and useful output. Qualify one real model bundle. |
| 3 | Wire ordinary `sema-app deploy` through rollout | One durable operation covers build or supplied image, weights, prepare, readiness, promote and rollback. An interrupted client reconnects without duplicate work, and an existing session keeps its revision. |
| 4 | Add named environments and connection instructions | Staging and production reuse immutable release inputs with their own settings. Fresh grants work with the existing WebSocket, HTTP streaming and WebRTC clients. |
| 5 | Run the bounded hosted qualification | A Docker-free client reaches useful output, the required failure and cancellation cases have observable outcomes, and the hosted CPU and separately scoped GPU rollout prove exact revision and usage attribution. |
| 6 | Observe an independent developer run | A developer who did not build the platform follows the guide, reaches useful output, updates, rolls back and inspects operation history. Record operator interventions. |
| 7 | Review the drafted SDK and runtime contract | Review D1–D5 against the workloads, wire/API draft, conformance plan and bounded first build milestone. Record open design decisions. |

Use one provider, one CPU build profile, one real model bundle and the existing transports for
these exit conditions. The initial builder uses public dependencies and cold execution. Cache
optimization, build secrets, extra providers, appointment applications, `sema dev` and SDK
implementation stay outside this closeout. Admit additional fixes when they address an observed
failure on the selected path or an acceptance requirement above. Pilot RDS accounting, private
worker hardening and GPU recovery retain their existing proof gates.

For every milestone, report implemented behavior, local evidence and hosted evidence separately.
Measure source upload, build queue, build execution, image publication, weight transfer and reuse,
verification, placement preparation, readiness and first useful output. Include cold and cached
cohorts, failures and cancellations. Record operator effort, active-session disruption, total
infrastructure cost when available, and incomplete resource cleanup.

Before hosted execution, prepare exact source/image/artifact identities, a bounded topology and
workload, reviewer findings and cleanup/retention ownership for the existing review and fresh
approval process. This planning document creates no cloud allocation or spend authorization.

Completion requires the M5 independent workflow and the separate reviewed SDK/runtime design.
A local test count, an image build, or a connected socket alone does not complete either track.

## 7. External references

Reactor's documentation describes remote model deployment and session connectivity, while
Modal's setup illustrates a short CLI entry path. These are workflow references, read on
2026-12-03, and provide no evidence of Semafore implementation or performance.

- [Reactor Serve](https://docs.reactor.inc/deploy/overview.md)
- [Reactor overview](https://docs.reactor.inc/overview)
- [Modal getting started](https://modal.com/docs/guide/getting-started)
