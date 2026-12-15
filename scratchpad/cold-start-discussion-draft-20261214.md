> Draft written prematurely before brainstorming. User asked December14 to research and discuss first. No roadmap or architecture decision adopted from this draft.

# Unadopted cold-start discussion draft

December 14, 2026 ET. User-requested architecture and execution plan after Plan31 M0.
This specifies the next cold-start work; it does not claim implementation, approve paid runs,
or replace the outstanding admission/recovery qualification.

## 1. Direction

Build an owned cold-start system spanning placement, host preparation, image/weight delivery,
process launch, initialization and readiness. Optimize request-to-first-useful-output and the
cost of keeping that latency low. A fast container launch alone is insufficient.

Own the runtime integration and storage delivery policy. Start with existing isolation,
container and filesystem primitives. Keep a concrete research path to a custom image filesystem
or runtime component when measurements justify it. We should be able to replace a component
without changing customer containers, app specs, session authority or provider adapters.

This extends Plan31 M3/M4 and Plans28/35, rather than starting a second scheduler. ADR127's
current decision remains containerd/runc integration plus an existing lazy snapshotter;
ADR131/138 retain the host/allocation and isolation boundaries. A proprietary filesystem or
replacement sandbox/runtime needs a follow-up ADR after the comparison gate in section6.
The user has authorized planning this direction, not an unbounded runtime rewrite.

## 2. What Modal actually built

Modal describes an owned runtime built around **gVisor**, including substantial upstream
contributions. It is not an entirely new proprietary replacement for the Linux/container
stack. Its runtime work combines isolation, GPU access and checkpoint/restore.
[Modal, November11,2026](https://modal.com/blog/modal-gvisor-maintainer).

Its **ImageFS** is a custom lazy, content-addressed image filesystem. A small metadata index
allows mounting before all image bytes arrive; reads use layered caches and prefetching.
It combines that with standard OverlayFS. Their VM filesystem work also shows why fast boot
must be evaluated alongside real application filesystem performance.
[Modal, October16,2026](https://modal.com/blog/vm-sandbox-filesystem),
[original lazy-loading design, September8,2024](https://modal.com/blog/jono-containers-talk).

Their GPU snapshots skip initialization and compilation. Modal explicitly warns that snapshots
do not remove weight-storage bandwidth costs, may require application changes, and have
multi-GPU/non-CUDA limitations. These are competitor-reported properties, not Semafore proof.
[Modal snapshot documentation, checked December14](https://modal.com/docs/guide/memory-snapshots).

The lesson is to integrate the whole startup path and own its bottlenecks. It does not establish
that writing every component from scratch is necessary or that arbitrary GPU apps snapshot.

## 3. Our measured starting point

The authoritative M0 raw artifact is
[`cold-start-breakdown.json`](../../dist/m0-run-20261213-c/m0-gpu-cold-start/cold-start-breakdown.json),
with the [campaign record](../verification/m0-campaign-20261214.md).

| M0 GPU echo stage | Median | Evidence boundary |
|---|---:|---|
| Allocation intent to admittable |106.626s|Three new-worker H100 starts; max172.874s|
| Boot-to-agent-challenge interval |93.876s|Launch milestone; not a separately instrumented provider boot subtrace|
| Application startup |10.137s|GPU echo initialization and health path; not a voice-model load|
| Image pull |0.096s|This image/cache/baked-host cohort, not a cold large-image benchmark|
| Container creation |0.054s|Same small cohort|
| Gateway path probe |0.131s|Same small cohort|

Stage medians must not be added or subtracted as though they form one observed request.
Three starts are diagnostic evidence, not a reliable p95 distribution. The client waited
175.2/107.6/106.9s; retain request, allocation and replica clocks separately.

The largest measured opportunity is avoiding a fresh VM on each allocation. Replacing a
54ms container-create step cannot alone remove the roughly94s boot-to-challenge interval.
The image result also cannot rule out large-image delivery as a different workload's bottleneck.

Haru's10.56GB deployment failed in API-host tmpfs preparation before model startup. The new
disk-backed preparation fix has local proof; hosted delivery and useful voice output remain
open. Older vLLM recycle measurements (~65.4s p50) are a different dated experiment, not this
M0 cold-start distribution. Shared-host execution has
[local authority/runtime evidence](../verification/shared-host-runtime-20261212.md), but has
not qualified a live warm GPU host pool. No filesystem, snapshot or custom runtime is qualified.

## 4. Measure five distinct starting states

| State | What is already available | What the experiment must include |
|---|---|---|
| H0: physical capacity absent |No enrolled host|Provider queue/create, boot, enrollment, all later stages|
| H1: warm host, cold storage |Enrolled compatible host/GPU|Image and weight cache misses, launch, initialization|
| H2: warm host, cached bytes |Verified image/weights on local disk|Process/CUDA start, model load, app warm-up, gateway probe|
| H3: pristine initialization snapshot |Compatible host plus verified pre-session snapshot|Read/restore, rebinding, warm-up checks, probe, first output|
| H4: hot replica |Loaded, warmed, already admittable app|Queue/claim, transport setup and useful output|

Add a separate **first deployment** measurement: build/upload/prepare/first regional copy is
not hidden inside steady cold starts. A warm host need not hold a loaded model; a disk cache
does not mean VRAM is hot. A provider capacity miss remains visible when the pool is exhausted.

For each attempt capture a critical-path timeline: request arrival, capacity wait, placement,
provider request/ready, enrollment, image metadata/mount/fetch, weight fetch/verification,
container create, process/CUDA initialization, app-declared warm-up, restore when used, health,
gateway probe, admission, first useful output. Separate CPU work, I/O, wait and overlapping work.
The benchmark client judges output without adding model/payload branches to the platform.

Receipts pin source/image/model/driver/runtime/GPU/host/snapshot identities, cache state and
eviction procedure, bytes fetched per tier, failures, retries, pool hits/misses, idle cost and
sample counts. Missing spans remain missing. Never improve startup by shifting reads or JIT
work into the first session or by redefining health as useful output.

## 5. System to build

```mermaid
flowchart LR
    R[Request and revision authority] --> P[Placement]
    P --> W[Enrolled warm host]
    P --> C[Provider capacity on pool miss]
    C --> W
    W --> I[Verified image and weight cache]
    I --> L[Launch or compatible pristine restore]
    L --> U[App warm-up and gateway probe]
    U --> A[Admittable replica]
    A --> O[First useful output]
```

**Host lifecycle.** Extend the existing Plan35 host/assignment path. A host retains its agent,
runtime, driver/CDI inventory and local caches across allocations. Whole-GPU assignment,
port/identity fencing and confirmed release remain authoritative. Initially use dedicated or
same-organization hosts; cross-organization packing waits for ADR131 isolation qualification.
Pool misses use the existing bounded/coalesced acquisition path. Pool size and retirement
follow measured cost-versus-wait curves; an empty model fleet can still incur warm-host cost.

**Immutable delivery.** Keep OCI image identity separate from model artifacts so changing
weights does not require rebuilding a giant image. Prepare once in a region; remove the laptop
and API scratch directory from repeated worker delivery. Cache verified immutable bytes on
host NVMe, with content identity, authorization, active-use pins, bounded disk reservation,
eviction and revalidation. A digest is not authorization. No cross-org private-weight reuse
or shared-cache timing channel is silently introduced. Plan28 retains ownership of copy/lease
and storage accounting semantics; object storage remains the durable source of truth.

**Launch and filesystem.** Preserve the current path as baseline. Prototype a lazy OCI image
snapshotter behind the host launch boundary, with a fresh writable upper layer per allocation.
Evaluate metadata-heavy Python imports separately from large sequential weight reads/mmap.
Prefetch can use observed file/block access keyed to the exact image/revision, without reading
inference payloads. A lazy filesystem must not become the critical path for every generation.
Do not implement a general mutable distributed filesystem in this milestone.

**Initialization and pristine restore.** Implement ADR130's application-owned warm-up boundary.
Explore ADR127's pre-session CPU/GPU initialization snapshots only after a working baseline.
The platform does not add torch/vLLM/voice-specific initialization logic. Apps that cannot
restore use normal start, or provide an explicit opt-in app hook; record that distinction.
Snapshots do not authorize live-session migration or restart an old session's ownership.

The restore key must include org/revision, exact image and weights, secret/config versions,
GPU architecture/model, driver/CUDA/runtime/host image and snapshot format. Verify before
restore. Capture before any customer session, protect the snapshot as secret-bearing data,
and rebind credentials, clocks and unique IDs after restoration. Do not clone enrollment
tokens, lease ownership, active network connections or stale RNG-derived identities.
Failed/partial restore stays non-admittable until cleanup and a fresh start are confirmed.

**Owned runtime integration.** The trusted host manager owns launch preparation, cache policy,
compatibility, readiness, cleanup and evidence. Low-level backend capabilities are explicit
(ordinary launch, lazy rootfs, pristine checkpoint/restore, isolation). A containerd/runc or
sandbox integration does not bypass existing epochs, admission, probes, metering or GPU checks.
Changing a backend must remain invisible to ordinary OCI customer apps.

## 6. Execution and decision gates

The work units below are sequential gates, not calendar promises. Local qualification and
hosted admission/recovery preparation continue; cold-start planning does not enable paid work.

| Unit | Deliverable and proof | Decision |
|---|---|---|
| CS0 — truthful baseline |Measurement contract and runnable H0–H4/first-deploy matrix; expose gaps in existing launch ledger; useful-output check and cache-state receipts|No optimization result without this contract|
| CS1 — warm host path |One same-org, whole-GPU host serves two successive ordinary allocations through existing authenticated host commands; prove first is removed before reuse, no provider create on hit, and correct host-loss cleanup|Prioritize removing VM boot from allocation critical path; pool admission remains disabled until qualified|
| CS2 — regional and local bytes |Full Haru-sized delivery through disk-backed preparation, then verified second-allocation local reuse; cold/warm cache throughput, bytes and storage cost; inject low disk, corrupt cache and interrupted transfer|No repeated full upload/unpack when identical verified bytes are reusable|
| CS3 — ready means useful |App-declared warm-up followed by gateway probe; compare first and steady output; warm-up failure refuses admission|Ship useful readiness independently of snapshots|
| CS4 — lazy rootfs comparison |Current eager backend versus one existing lazy snapshotter, initially Nydus as an evaluation candidate; include cold metadata, metadata cache, cold/warm file bytes and Python/mmap workloads|Keep it only if request-to-useful-output and tails improve without violating output/cadence or isolation requirements|
| CS5 — pristine restore spike |ADR127 desk study, then separately approved GPU spike on fixed vLLM and one voice fixture; retain fresh-start fallback and compatibility/fault results|Require30/30 successful restores per selected fixture/configuration and app-specific useful-output equivalence; no arbitrary-model claim|
| CS6 — custom component decision |Explain the remaining measured bottleneck; compare existing component limits with a narrow owned filesystem/runtime prototype|Follow-up ADR before proprietary production backend; reject work without material end-to-end benefit|

CS1 builds on the locally implemented host path rather than rebuilding it. CS4 does not presume
that Nydus is selected for production or currently compatible with our GPU/sandbox profile;
verify upstream support and the exact version before implementation. SOCI/eStargz are alternatives
if the desk study finds the selected workload unsupported, not three simultaneous projects.
CS5's GPU spike remains bounded by ADR127 and an exact proposal; stop at its go/no-go rather
than reviving model-specific session-state closure work.

Proposed CS6 adoption thresholds, to freeze before the experiment: at least2× improvement in
the targeted image/launch stage **and** at least20% improvement in end-to-end first-useful-output
p95 on the affected cold cohort. Existing workload quality/cadence SLOs must still hold; flag
any steady-state regression above5%. Report bandwidth, memory, disk and operational cost,
including cold misses and pool idle cost. A faster mount with equal/slower useful output loses.
These are research go/no-go proposals, not customer promises or permission to weaken isolation.

## 7. Targets and qualification

Carry forward Plan31's proposed targets: warm-host cold start p95≤30s for a selected7–8B voice
model; vLLM-class clean recycle p50≤10s if the snapshot spike succeeds. Haru4B and the small M0
LLM cannot qualify the7–8B target. Record a larger model separately when one is selected.
Keep H0 provider startup separate: no sub-second request-to-model claim when a VM must boot.
P8's warm admission targets remain separate and currently unpassed on hosted M0.

Use at least30 independent starts per exploratory cache/configuration cell and100 for a
candidate p95 release claim; retain all failures and the percentile method. Alternate paired
backends on the same declared hardware and image/model revision; prove eviction for cold cells
and record locality for warm cells. Do not count repeatedly cached starts as cold samples.
Compare user-visible quality, first useful output, subsequent cadence, success rate and
successful-session-minute cost, including idle GPU time and prefetch/snapshot storage.

Required faults include pool exhaustion, host/agent restart and stale epoch; interrupted or
corrupt fetch, disk full and eviction during use; revoked credentials, wrong org/digest/version;
snapshot incompatibility, partial restore and process crash; and residual file/GPU/session data
between allocations. Restore fallback is bounded and observable. A fast but contaminated or
unmetered allocation fails. Shared-host faults must retain reservations until cleanup is proved.

## 8. First implementation slice and boundaries

Start with **CS0 plus the existing warm-host execution path**: a startup profile/receipt tied
to first useful output, explicit H0/H1/H2 cohorts, and a local two-allocation rehearsal on one
authenticated same-org host. Make missing measurements explicit; prepare the exact hosted
comparison rather than claiming CPU/fake execution proves GPU cold start.

Then complete the hosted artifact-delivery fix and useful voice output, and freeze the minimal
same-org H100 warm-host comparison. This can reuse the next approved qualification window if
its scope, source and cost are explicitly reviewed; it does not silently expand that window.

The local work is authorized. Any paid bake, GPU spike, host pool or campaign requires fresh
exact approval, and teardown remains user-directed. No new provider/engine/class coverage,
cross-tenant shared execution, multi-GPU snapshot, custom kernel, live session restore or
general-purpose storage product is implied. Those capabilities need their own evidence and ADRs.
