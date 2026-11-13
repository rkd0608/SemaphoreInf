# 17 — SemaphoreInf-managed workers on rented GPU infrastructure

Proposed 2026-11-11. This is an implementation plan for the hosted portion of [plan 16](16-production-backend.md).
The provider and runtime recommendations need a decision before the first hosted run.

## Recommendation and first release

**Customers deploy through `sema-app` with their existing app spec and a digest-pinned OCI image. SemaphoreInf
launches and operates the worker.** Start with one private, disposable GPU VM per replica, one organization
per VM for its entire lifetime, one whole GPU and one session slot per replica. The VM is the cross-tenant
boundary. Inside it, a SemaphoreInf host agent uses a stock OCI runtime and NVIDIA device tooling to run and
recycle the customer's container. Rent the VM from an infrastructure provider. Own the guest image, placement,
worker enrollment, app startup, private ingress, recycling, drain and deletion. This requires no custom
hypervisor or container runtime.

Choose one provider, region, placement zone and exact GPU profile for the first hardware proof. Start with an
operator-owned app and fixed limits. Use an opt-in, one-replica rollout surge once a single worker is qualified.
The initial hosted transport is opaque WebSocket. The base contract stays engine- and model-neutral.
HTTP streaming and WebRTC signaling/media need separate gateway proofs. Report unsupported transports at
deploy and in preflight. Model-specific probes belong to verification fixtures. Resident reconnect, shared
sessions, native release, playback accounting and checkpoints belong to the opt-in tier under
[ADR-056](../adr/0056-black-box-realtime-app-contract.md).

### Isolation and provider decision

| Option | Boundary and GPU path | Decision |
| --- | --- | --- |
| Dedicated GPU VM per replica plus hardened OCI | Provider VM separates tenants. The host agent and app share the guest kernel and NVIDIA driver, with the agent outside the app container. Straightforward whole-GPU exposure. VM boot and idle time cost money. | **First deployment.** Treat a guest as potentially compromised once customer code runs. Give it authority over just that allocation and its own app data. Retire the VM instead of reassigning it. |
| OCI containers on a shared GPU host | Linux namespaces, cgroups and seccomp contain routine app behavior. All containers share the host kernel and GPU driver. GPU device allocation controls visibility. | Use for local CPU proof and defense in depth inside the dedicated VM. Cross-tenant colocation needs a separately qualified boundary. |
| gVisor with NVIDIA `nvproxy` | A sandbox kernel mediates application syscalls and proxies supported GPU operations to the host NVIDIA driver. Compatibility depends on the pinned driver, CUDA workload and supported interfaces. | Evaluate if VM boot or idle costs justify it. Require representative framework and streaming compatibility, tenant isolation review, and measured latency and failure behavior. [gVisor GPU support](https://gvisor.dev/docs/user_guide/gpu/) |
| Kata with QEMU and GPU passthrough | Separate guest kernel per sandbox and direct device assignment where the host supports it. Requires usable IOMMU groups, supported passthrough, clean device reset and host control. Adds guest images and host orchestration. | Consider if operating multi-GPU hosts becomes economical and provider hardware supports the exact configuration. Kubernetes can schedule it but does not provide the isolation boundary itself. [Kata GPU support](https://katacontainers.io/blog/kata-containers-4-0-0-release-overview/) |

Use **EC2 as the reference adapter candidate**. Its published catalog includes `p5.4xlarge` with one 80 GiB
H100, and `RunInstances` supports client-token idempotency scoped to region or placement zone, depending on
the request. Freeze the subnet and zone with the request. Test capacity, cost and cleanup semantics in the
selected account and region before choosing it. **Nebius is the alternate** with GPU VM presets and
idempotency keys. Compare the exact H100 variant and region, quota and supply, private networking, worker
identity, visibility of pending creates and terminal deletes, volume ownership and the all-in pilot cost.
Use one implementation after selection. Provider documentation establishes the advertised interfaces, while
account capacity and observed termination behavior are still open.
[EC2 GPU specifications](https://docs.aws.amazon.com/ec2/latest/instancetypes/ac.html) ·
[EC2 idempotency](https://docs.aws.amazon.com/ec2/latest/devguide/ec2-api-idempotency.html) ·
[Nebius VM catalog](https://docs.nebius.com/compute/virtual-machines/types) ·
[Nebius API](https://github.com/nebius/api)

Use on-demand capacity for the first proof. Size any sustained warm floor from measured launch and recycle
time and a pilot latency target. Start with one warm replica for a live pilot and an explicit maximum.
Compare warm idle cost against cold wait before enabling autoscaling for customers. A one-VM canary can
qualify single-worker lifecycle. A live rollout requires two VMs concurrently and a separate surge allowance.

## Starting point in the checkout

| Surface | Implemented and evidenced | Hosted change |
| --- | --- | --- |
| CLI and organization API | Loopback-only organization identities, scoped service keys, reference-only secret bindings, revision staging, rollback, traffic controls, status and settled UTC JSON/CSV reports. PostgreSQL verification covers isolation and reports. | Separate hosted identity configuration from local test identities. Use the organization APIs over authenticated TLS. Preserve the legacy/local paths explicitly. |
| Admission and rollout | The durable gateway resolves a legacy tenant key. PostgreSQL locks serving state and atomically holds a slot and inserts the session. The local organization rollout uses two fixed CPU slots and exact revision IDs. Its WebSocket proof used real CPU echo subprocesses and a test-only authenticator. | Add app-scoped session credentials to the existing gateway and admission transaction. Connect organization revisions to the allocator. Generic scaler demand currently excludes `org_` apps, so changing the filter alone would skip ownership, revision and rollout checks. |
| Allocation and execution | The allocator writes intent, calls a provider, and reconciles tagged resources. The remote agent API scopes tokens to agent ID. Local Docker proofs cover app execution and recycle. The Modal CPU fleet rehearsal covered tagged allocation, tunnels, scaling and usage. | Bind the allocation to organization, revision, profile and private endpoint. Separate the agent from the app image. Validate provider-observed identity and terminal states. Reuse the agent state loop and supervisor semantics with a host-owned OCI runner. |
| Hardware | A single Modal H100 served two native duplex Moshi sessions on fresh generations, with GPU-baseline guards and cleanup. S4.5 attempt 1 acquired a GPU and stopped while downloading dependencies. Attempt 2 failed in CPU prewarm before a GPU was allocated. The prewarm cause remains unknown. A subsequent local correction verified bounded failure reporting with fakes. | No owned GPU VM, live hosted rollout, hostile-app isolation or GPU fleet scaling has been qualified. Require CPU artifact verification and diagnosis before allocation, then a separate hardware proof. |

[Organization onboarding](../verification/local-organization-onboarding.md) ·
[Local rollout](../verification/local-deployment-staging.md) ·
[Local operations](../verification/local-organization-operations.md) ·
[Allocator ADR](../adr/0059-replica-allocator-ownership.md) ·
[Agent API ADR](../adr/0060-shared-control-plane-agent-api.md) ·
[S3 H100 proof](../verification/s3-moshi-result-20261108b.md) ·
[S4.5 attempt 1](../verification/s45-fleet-result-20261108.md) ·
[S4.5 attempt 2 and local correction](../verification/s45-fleet-result-20261108b.md)

## Customer and operator workflow

1. CI builds and pushes an image using the customer's existing tooling. `sema-app validate` stays offline.
   Add a hosted preflight that identifies the authenticated organization, validates registry/artifact
   access and platform architecture, checks supported transport and GPU profile, and shows quota and
   overlap requirements. Availability shown at preflight is advisory. Reservation is authoritative.
2. Use the existing organization deployment entry point. A deploy stages one immutable revision and returns
   an operation ID. The CLI can wait or query that ID in JSON. Its exit status distinguishes accepted,
   ready/serving, failed and timed out while still running. Replaying the same body and request key returns
   the same operation. A different body conflicts. A small end-to-end quickstart uses the same spec on
   local CPU and hosted staging with a real client and teardown verification.
3. A customer backend exchanges an app-authorized service credential for a short-lived, single-use session
   grant. Clients connect to the stable app endpoint using that grant. New sessions route to the current
   active revision. Each established WebSocket stays pinned to its admitted replica and generation.
4. Reuse app status, deployment status, traffic controls and usage reports. Expose both desired and active
   revision, effective policy, phase timing, failure reason, ready slots and pending cleanup. Keep any raw
   provider identities or credential material out of tenant output. Expose an operator correlation ID.

### Authority and session grants

- Keep the management API, public gateway, controller and Postgres outside worker VMs. Use hosted user
  identity for members and scoped organization service keys for CI or the customer backend. Introduce an
  app-bound `sessions:mint` permission with no deployment, secret, reporting or operator authority. Never
  expose the local identity issuer on hosted endpoints.
- Start with opaque high-entropy grants and store only hashes, organization/app IDs, issuer, expiry, maximum
  duration and the resulting session ID when used. Set a bounded TTL for admission including queue wait.
  Authenticated minting should return the raw grant once with no caching. Validate origin, handshake and
  route before allocating. Use Authorization for server clients and a reserved WebSocket subprotocol
  element for browsers, with an app origin allowlist. Strip platform token elements before forwarding and
  preserve application subprotocol negotiation. Reject mixed credential carriers and prevent grant material
  from reaching URL queries, logs, response headers or the app. Verify this through actual ingress.
- Extend `Gateway.Acquire` and the existing PostgreSQL `admit` transaction. Under a documented lock order
  covering gateway epoch, organization/app authority, issuer/grant and replica, check scope, expiry and
  revocation using database time, app mode and active revision, quotas and current worker readiness.
  Commit grant consumption, slot increment and session insertion together. Store immutable revision,
  allocation and generation on the session for audit and settlement. Expiry gates the admission transaction.
  The effective live duration is the minimum of grant, app and operator limits.
- A refused claim does not consume the grant. Bound waiters by app, tenant and grant, coalesce duplicate
  attempts and recheck authorization and mode at every claim. Revoking an issuer blocks unspent grants
  under the same authority. A committed admission consumes the grant even if a subsequent handshake fails.
  Settle that session and release the hold, with recycle when the upstream may have been touched. The
  client obtains a new grant for a new session. A lost commit response is resolved by the persisted grant
  claim and gateway epoch. Never dial a second worker for that grant. The sweeper reclaims an abandoned
  pre-handshake hold and settles established sessions once on gateway or worker loss.

### Immutable release and preparation

- Keep the app spec and canonical digest. Record an immutable launch manifest with organization/app/revision,
  resolved OS/architecture and platform-specific OCI manifest digest, optional artifact digests, command and
  spec digest, versioned secret references, GPU and worker policy IDs. For a multi-platform image resolve
  and pin the child manifest at staging. Verify registry bytes and inspect the running container from the
  trusted agent. Rollback references the same resolved objects even if a registry tag changes. Keep the
  current digest-only contract for the first hosted path.
- Support images that package all dependencies and assets. For larger assets, accept an optional
  revision-bound bundle manifest and a read-only mount at a declared path via the same deployment flow.
  Use tenant-private storage with explicit file hashes, sizes, mount paths and a bundle completion marker
  published only after verification. Check the full manifest and refuse traversal, unsafe archive entries,
  symlink escapes and size-limit violations. Resolve upstream model revisions on the preparation side.
  Scope reusable caches to authorized immutable content. Record bundle reuse explicitly in the revision.
- Run dependency preparation and artifact validation in an isolated CPU environment, then test the exact
  image and mount layout with downloads disabled. A CPU probe can verify imports, paths, bytes and
  manifest integrity while the GPU gate verifies loading and behavior. Avoid running an untrusted build or
  warmup command in the controller, and do not introduce a hosted build service for the first slice.
  Publish bounded output, the failing phase and a reason even if the job or controller dies. Measure
  artifact transfer to the GPU VM separately from preparation and load. This is the direct response to the
  S4.5 startup failures.

### Bootstrap, GPU and networking

- Build a versioned guest image with a patched OS, exact driver/toolkit and trusted agent. The controller
  writes launch intent first and associates it with provider identity. The host agent generates its key and
  redeems a short-lived, allocation-bound enrollment challenge. Bind the nonce and agent public key to an
  authenticated provider workload identity for the specific VM. For EC2, evaluate a nonce-bound signed
  request with an instance-scoped principal and independently look up the instance and launch profile.
  Prove that possession of the static identity document or knowledge of another allocation ID cannot enroll
  a worker. Keep bearer credentials out of user data and serial logs. Rotate
  short-lived agent and ingress credentials, scoped to the allocation and current epoch. Require enrollment
  and device checks before enabling a route. A new epoch fences stale commands, readiness and logs.
  [EC2 instance identity documents](https://docs.aws.amazon.com/AWSEC2/latest/UserGuide/instance-identity-documents.html)
- Use a narrow broker for registry/object retrieval and app secret version delivery. Materialize only the
  exact allowed versions into a per-container, read-only tmpfs mount by default. Enable explicit env
  injection only where the app requires it. Keep bootstrap, provider and DB credentials outside the app.
  Bind artifact and registry credentials to a repository or object with short expiry. A guest compromise
  must have no route to another worker, control authority or secret versions outside its own allocation.
  Revalidate secret availability on startup, recycle, promotion and rollback. Revoking an already delivered
  secret prevents fresh delivery. Removing it from a running app requires replacing or stopping the worker
  and rotating the source credential, using the app's drain policy or incident runbook.
- Run a nonprivileged OCI workload with an explicit UID, capability policy, seccomp and cgroups, bounded
  CPU/RAM/PIDs/shm/disk and writable scratch. Keep the root filesystem read-only where supported.
  Prohibit host mounts, namespaces, engine socket, privileged mode and arbitrary device or network flags.
  Verify the assigned GPU UUID, model/count/memory, pinned driver and runtime before start. Use CDI or
  equivalent narrowly scoped device mapping. Verify device visibility from inside the container. Capture a
  trusted idle baseline on the same device before the app process. Do not schedule MIG, time slicing or
  multi-GPU in this slice. [NVIDIA CDI](https://docs.nvidia.com/datacenter/cloud-native/container-toolkit/latest/cdi-support.html)
- Put the VM in a private subnet without a public app listener. The gateway dials a trusted worker ingress
  over mutual TLS. Bind its route and certificate to the allocation and epoch and authorize a specific
  admitted session/generation or an internal health probe. Forward from that ingress to only the declared
  container port on a private network namespace. Never dial an address chosen by the app. Default-deny app
  egress, including cloud metadata, management, DB, other tenants and internal DNS targets. Where a pilot
  needs outbound destinations, use scoped policy with DNS and redirect protection. Enforce isolation both
  outside the guest and inside the workload network namespace. Give the worker no broadly privileged
  instance role, including if an app breaks the guest boundary.

### Readiness, scale, promotion and drain

Record time, deadline, safe reason and allocation/revision/epoch at each phase. Track separately the desired
revision, the serving revision, whether the worker is healthy, and how many slots are ready.

| Phase | Evidence required to advance |
| --- | --- |
| Validated and prepared | Canonical spec, exact OCI child manifest, complete artifact bundle, authorized secret references and supported profile. CPU preflight succeeds before any GPU launch. |
| Waiting for capacity and booting | Fenced intent, quota and budget reservation, authoritative provider resource identity and expected VM profile. |
| Enrolled and starting | Valid allocation-bound enrollment, device and idle baseline observations, verified image/mounts and current secret delivery, trusted runtime confirms the container and process identity. |
| Healthy and ready | Declared app health succeeds, gateway reaches the authenticated path and an applicable safe synthetic probe passes. The receipt binds revision, manifest, provider ref, agent epoch, device and generation. Distinguish an HTTP health response from actual streaming. For pilot acceptance run a workload-native probe through the customer ingress. |
| Serving and recycling | Admission accepts only the active revision, live lease and verified generation. At end, drain the replica until held slots reach zero. Stop and reap the full app container, discard writable session state, confirm GPU idle baseline and no app-owned contexts, restart the same revision in a fresh container, probe it and advance generation. Keep failed or uncertain workers unavailable and retire them. |
| Draining, stopping and retired | Disallow new claims, let existing sessions end by their bounded lifetime, stop the container and disable the route, then verify provider and child-resource cleanup. Report `cleanup_pending` until independently confirmed. |

Keep one Postgres writer and one fenced controller for the first region. Adapt the allocator and scaler around
revision-bound demand. A staged revision warms only to its promotion floor. Active demand counts held
sessions and live, authorized waiters. Track pending starts against supply, ready slots separately, and
unknown/stopping resources against capacity and budget. Bound per-app and per-organization demand, VM count
and provisioning rate. Use a cooldown and retire only empty surplus replicas. Stale leases withdraw routes
and admission quickly. The agent stops local execution when fenced. Gateway or worker loss ends the
affected base-tier stream with an explicit reason and runs normal settlement.

Start with explicit promotion using the existing CLI operation. Use one permitted extra VM to warm the
candidate while the old revision serves. Reuse the app lock to check mode, desired operation, current
readiness and quota in the promotion transaction, then swap the active pointer. Old sessions keep their
revision and generation. A late ready report for a cancelled, superseded, unhealthy or fenced candidate
cannot promote. A failed warm keeps the old revision serving and retains candidate cleanup. Rollback stages
a fresh candidate from the exact previous pins. Pause blocks admission and retains the warm floor. Suspend
and delete block new starts and promotion and drain before retirement. Use an explicitly selected maintenance
window if no overlap is available. Rolling replacement across larger fleets and an audited emergency stop
are later choices with different capacity and session guarantees.

### Durable ownership and teardown

- Keep one owner for each launch intent using [ADR-059](../adr/0059-replica-allocator-ownership.md).
  Store the immutable request hash, provider idempotency token, account/region/zone, controller epoch and
  known children before side effects. Use provider-side identity and create-time tags. Apply a strict deadline
  and ensure transport/SDK retry configuration cannot bypass the one-create rule. A new owner reconciles
  after a crash. It never issues a second create for an ambiguous intent.
- The current allocator uses a tagged list, a running boolean and a grace period. For hosted workers, require
  complete pagination and explicit pending, live, stopping, terminal and uncertain observations. A missing
  list item, unavailable API, elapsed grace or acknowledged terminate request is insufficient to declare
  absence. Use direct inspection, provider request lookup and documented consistency semantics to resolve
  uncertainty. If no authoritative negative exists, keep the intent quarantined and charged to quota, alert
  with the expected scope and reconcile with the provider. Adopt a uniquely verified matching resource,
  quarantine duplicates or wrong profiles, and record known cluster-owned orphans before terminating them.
  If a guest is unreachable, revoke its route/identity and terminate the outer VM. Direct terminal evidence
  can settle outer cleanup while inner cleanup remains explicitly unobserved.
- Track every chargeable attachment, including boot/data volumes and any separately allocated addresses.
  Delete only resources with verified ownership. Distinguish route revocation, confirmed inner reap,
  provider terminal status, deletion of owned attachments and independent post-cleanup inventory. Persist
  terminal evidence before releasing the allocation reservation. Treat disk data by retention policy.
  A memory baseline establishes device idle for same-tenant reuse only. Reuse across organizations would
  require separate qualification for device and storage sanitization.

### Diagnostics, usage and cost

- Ship bounded phase events, timings, stable failure codes and a scrubbed failure tail for every attempt
  before offering general live logs. Route app output to an opt-in, quota-limited and short-lived operator
  or organization view. Tag it by verified allocation/revision/generation; never trust labels from app
  output. Keep media and user payloads out of platform telemetry. Redact known credentials and treat raw app
  output as sensitive. Slow or unavailable diagnostics must leave leases and proxying responsive.
- Reuse the current settled usage ledger. Start the clock after both handshakes and connected-state commit.
  Close once on explicit end, timeout or fencing. Failed pre-connection attempts retain diagnostics and have
  no connected usage. Record revision and reason and reconcile totals against the existing half-open UTC
  window reports. Track provider cost separately by allocation, including boot, warm idle, surge, recycle,
  uncertainty, storage, egress and charges after termination. Reconcile estimates with actual bills before
  defining pilot pricing. Publish warm-floor cost visibility and explicit scale/suspend effects in the CLI.
- The console and general replayable SSE logs stay deferred. [Log streaming design](15-web-console-and-live-logs.md)

## Proof sequence and stop conditions

Each milestone is a reviewable result. Use real Postgres and real Linux containers where they can prove the
property, and inject provider failures through the same allocator boundary. Record exact identities and
outputs in a bounded report. Freeze limits and deadlines before each hosted run.

| Milestone | Build and exit criteria |
| --- | --- |
| 1. Scoped session admission on local CPU | CLI/API mint and a real WebSocket echo through the durable gateway with two organizations, two apps and two gateway processes. Concurrent redemption yields one session and one held slot at most. Cross-app/org, revoked, expired, malformed and wrong-origin attempts create no hold or demand. Capacity refusal keeps the grant usable. Queue races with expiry, revocation, promotion and pause preserve scope. Inject lost commit reply and failed upstream/client handshake. Show no second dial, no orphan hold, and exactly one usage row per connected session. Verify app subprotocols and token stripping through ingress. |
| 2. Exact release and trusted worker on local Linux CPU | Stage a pinned echo image plus a small immutable artifact and dummy scoped secret. Use a separate host agent and real container with the intended cgroups and network policy. Wrong platform manifest, corrupt/incomplete bundle, cross-app secret, stale enrollment, forged readiness and direct ingress all fail. From an adversarial fixture, attempt metadata, agent socket/API, other tenants and egress to a disallowed host. Verify two real sessions reach fresh app generations with scratch wiped, and prove output capture on startup failure. CPU exercises the policy and device-state fakes. It cannot qualify driver behavior or VM isolation. |
| 3. Revision-bound reconciliation and rollout on local CPU | Exercise the hosted controller path with a fake VM provider and real PostgreSQL, plus two real isolated CPU app containers for data-plane behavior. Cover accepted-but-lost create, delayed/paginated listing, controller death after create, late registration, duplicate or orphan, terminate accepted while still running, partial attachment deletion and a stuck GPU-baseline fake. Require one create per intent, no premature capacity release, no stale readiness and terminal evidence for cleanup. Prove bounded demand scaling, surge refusal, live pinning through promotion and rollback, failed candidate isolation, cancel, pause, suspend and delete. End with no resources or holds left and exact usage reconciliation. |
| 4. Selected provider CPU rehearsal, separately authorized | Same guest image family, bootstrap and private ingress on rented CPU VMs. Verify provider identity exchange, isolation policies and artifact transfer using the exact intended APIs. Interrupt the controller and recover the same recorded instance. Verify delete, disk and network inventory and cost settlement. Run the small two-org ingress/load fixture with bounded database connections and no interference from diagnostics. This qualifies the selected cloud plumbing for the CPU path. |
| 5. One approved GPU VM | Use the frozen profile and an exact pinned CUDA canary first. Verify device visibility, probe path, driver health, same-device idle measurement, two complete fresh sessions and container recreation. Then use an independently pinned real workload when the review scope includes it. Measure cold boot, image/artifact transfer, model load, first output, steady cadence, recycle and teardown against pre-agreed limits. Require real input/output with the app-native probe and exact session settlement. Verify resource termination and child inventory. Stop and settle on a failed stage or unresolved ownership. |
| 6. Approved two-VM rollout and pilot | After single-worker success, use two independently identified GPU replicas with an explicit overlap allowance. Maintain an active session across promotion, refuse saturation, send new traffic only to the correct revision, drain and confirm the old VM and all attachments are gone. Check that the agreed workload latency and duration, throughput and warm cost fit the named team's pilot. Expand only after the team accepts the workload, data handling, SLOs, budget, operator and stop plan. |

The first engineering slice is milestone 1 after plan review. Provider selection, guest image and isolation
policy need separate design decisions before hosted testing. A pilot requiring browser WebRTC needs a
signaling, ICE/TURN and media routing decision plus a real end-to-end transport test before acceptance. A
good HTTP health result or successful WebSocket run does not exercise those paths.

| Decision before hosted work | Proposed default | Evidence that would change it |
| --- | --- | --- |
| Provider, region and profile | One on-demand whole-GPU VM profile and one zone, using EC2 as the reference for the adapter design. | Choose Nebius if it meets the same identity, private ingress and cleanup contract and has better exact-profile capacity or all-in cost. Bind the approved hardware and any permitted region to the run. |
| Compute isolation | One tenant and one replica per disposable VM with hardened OCI inside. | Consider gVisor or Kata only when capacity or cost data justifies the extra qualification and the chosen workload passes compatibility and isolation checks. |
| Release strategy | One authorized surge worker and an explicit promotion after readiness. | Use a maintenance window if overlap is unavailable. Measure cold starts and drain times before offering automated fleet rollouts. |
| Pilot workload and operations | Use a small WebSocket fixture for platform checks and a separate native-client probe for the chosen model. | The named team's transport, data retention, permitted egress, latency, concurrency and spend determine whether the current slice meets acceptance. |

No hardware profile substitution or new S4.5/S5 attempt follows from this plan. S4.5 remains stopped and
the stale S5 Moshi plan remains backlogged. The MiniCPM-o qualification profile and pause stay in force.
Any paid proof needs its own immutable plan, reviewed allowance, single-use approval, registered resources
and confirmed settlement. Historical reservations total $254.309999. Provider billing is unverified.

## What the Reactor review added

Reviewed the 290 public pages in Reactor's sitemap, including all 112 Serve pages across Get Started,
CLI & Platform, CLI reference, model development, runtime reference, transport and releases. The rest of
the site covers client SDKs, concepts, model APIs, teams, resources, robotics and release notes. The findings
below use the platform guides for product behavior and the job listing for hiring scope.
[Documentation sitemap](https://docs.reactor.inc/sitemap.xml) ·
[Serve overview](https://docs.reactor.inc/deploy/overview) ·
[CLI command index](https://docs.reactor.inc/deploy/cli-reference/commands)

| Documented Reactor behavior | Implication for SemaphoreInf |
| --- | --- |
| A single deploy command composes registration, publishing and activation. Separate commands inspect release components and actual instances. Local validation, `doctor`, account identity, version pinning, structured output and GPU/region catalogs support CI and triage. | Keep one CLI path. Make phases and exact release identity visible and machine-readable. Add deploy preflight and a runnable local-to-hosted client probe. Include CLI version and organization context in diagnostics. [Deploying](https://docs.reactor.inc/deploy/platform/deploying) · [Status](https://docs.reactor.inc/deploy/platform/status) · [CLI setup](https://docs.reactor.inc/deploy/platform/installation) · [Local testing](https://docs.reactor.inc/deploy/development/local-testing) |
| Reactor publishes image and weights separately. The weights upload verifies a file manifest, has a bundle completion marker and can resume, deduplicate and carry weights across releases. Its docs also describe replacing a release's weights. | Require a completed digest-bound bundle. Capture the exact bundle at staging and make a new SemaphoreInf revision for any changed bytes. Separate CPU preparation from GPU load. Keep weight-specific runtime hooks optional. [Publishing](https://docs.reactor.inc/deploy/platform/publish) · [Weights](https://docs.reactor.inc/deploy/development/weights) |
| Reactor documents rolling and replace-all rollout strategies, an explicit immediate cutover that disconnects active sessions, and release rollback. It exposes regional desired and healthy instances and capacity conflicts. | Start with candidate warm, an atomic active-pointer switch and bounded drain. Expose overlap quota and serving state. Defer rolling replacement and emergency cutover until the fixed two-replica path is proven. [Deploy and rollback](https://docs.reactor.inc/deploy/platform/deploy) · [Instance operations](https://docs.reactor.inc/deploy/platform/manage) |
| Server-issued client tokens can scope models, bound sessions, creation count and lifetime. Private model access can be shared with an account without granting deployment access. CLI credentials and asset credentials have separate roles. | Implement app-scoped one-use grants with atomic admission. Keep serving, management and worker credentials distinct. Private sharing across organizations can follow if a pilot needs it. [Client authentication](https://docs.reactor.inc/authentication) · [CLI authentication](https://docs.reactor.inc/deploy/platform/authentication) · [Model access](https://docs.reactor.inc/deploy/platform/manage) |
| The security docs describe tenant-scoped registries/storage, short-lived upload credentials and deny-by-default model access. The log API has authenticated model/session/instance tails, rate limits, bounded lookback and explicit end reasons. | Apply the storage and access patterns and qualify the actual compute boundary independently. Ship lifecycle events and diagnostic tails early. Build tenant-scoped streaming later. [Data security](https://docs.reactor.inc/deploy/platform/security) · [Stream logs](https://docs.reactor.inc/deploy/platform/logs) |
| A logical session can survive a brief network disconnect on the same GPU and admit multiple clients with session-bound auth. The documented recoverable window is 30 seconds and is metered while the GPU is held. Some models expose their own saved state. | Preserve the distinction between connection, logical session and app-owned saved state. Base WebSocket transport closes and settles on connection loss. Any resident reconnect uses separate opt-in attachment semantics and proof. Worker-loss recovery needs its own evidence. [Sessions](https://docs.reactor.inc/concepts/sessions) · [Usage and billing](https://docs.reactor.inc/resources/billing) · [Saved-world example](https://docs.reactor.inc/model-api-reference/happy-oyster/overview) |
| Reactor Serve exposes a Python model runtime, typed controls, named media tracks and a WebRTC delivery stack. Its distributed worker guide describes coordinated ranks within one machine. The GPU/distributed-systems posting describes work on Kubernetes scheduling, multi-node inference, weight distribution and snapshot/restore. | Build reusable container and session operations first. Design transport and optional continuity on their own evidence. The role describes hiring scope. It establishes neither a particular sandbox implementation nor a shipping GPU checkpoint product. [Runtime](https://docs.reactor.inc/deploy/development/overview) · [Media and transport](https://docs.reactor.inc/deploy/streaming/overview) · [Multi-GPU guide](https://docs.reactor.inc/deploy/development/distributed-workers) · [Reactor role](https://www.reactor.ink/careers/605321) |
