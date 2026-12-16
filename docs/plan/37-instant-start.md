# Plan 37 — Instant Start: an owned cold-start system

Status — **proposed 2026-12-16 ET, not adopted.** Written at the user's request ("plan to build our
own proprietary software that promises blazing fast cold starts"). It consolidates the cold-start
work spread across ADR-065, ADR-089, ADR-109, ADR-127, ADR-130, ADR-131, Plan 28 D2/D3 and
Plan 31 M3, and replaces the unadopted 2026-12-14 discussion draft
(`scratchpad/cold-start-discussion-draft-20261214.md`). Nothing here authorizes a paid run, a
public latency promise or a change to an accepted ADR. Each gate below needs its own approval.

## 1. Where we are

### Measured on real hardware

| What | Number | Source |
|---|---:|---|
| H100 GPU-echo, allocation intent → admittable (3 starts) | 106.6 s median, 172.9 s max | [M0 breakdown](../../dist/m0-run-20261213-c/m0-gpu-cold-start/cold-start-breakdown.json) |
| of which provider VM running → agent challenge (boot, bootstrap, preflight) | 93.9 s median | same |
| of which application startup (echo, CUDA init, health) | 10.1 s median | same |
| of which image pull, container create, artifact verify, gateway probe | each ≤ 0.3 s | same (small baked image, not a large-image cohort) |
| vLLM startup inside a recycle (`--enforce-eager`) | 56.9 s of 65.4 s | Plan 24, Phase 2b |
| Deploy → ready, single samples | 164 s (echo), 282 s (vLLM) | [bench phase 2](../verification/bench-phase2-20261127.md) |
| Haru 4B voice (10.56 GB weights) | never started: API-host tmpfs prepare ran out of space | [M0 campaign](../verification/m0-campaign-20261214.md) |

Reading: on a fresh VM, ~88% of time to admittable is the VM, not our container path. Once the
VM is gone, model load and initialization dominate (vLLM: ~57 s). No real-model cold start has
been measured on the platform yet.

### Built (local proof unless stated)

- **Cold-start ledger and console card** (ADR-109): every launch and replica step is timed from
  two append-only timelines; per-step p50/p95 in the console. Used for the M0 numbers above.
- **Warm reuse by default** (ADR-089): the model process stays loaded between normal sessions.
- **Ready means streamable** (ADR-130, commit d832bf1, 2026-12-15): optional app `warmup` POST
  must succeed before a replica is admittable; recorded as its own phase.
- **Per-org artifact file store**: unchanged weights are linked, not re-downloaded, within a host.
- **Org cache volume ledger** (ADR-065): leasing logic only; no cloud volume ever created.
- **Warm host path** (Plan 35, ADR-138): host/assignment authority, enrollment, warm placement,
  coalesced cold acquisition. A local Linux CPU rehearsal ran two allocations on one enrolled host
  with no re-enrollment ([2026-12-14](../verification/warm-host-linux-20261214.md)). No GPU or
  provider qualification.
- **Disk-backed artifact preparation** fix for the Haru failure: local proof only.

### Designed, not built

- **GPU snapshot restore** (ADR-127, accepted direction 2026-12-05): CRIU + NVIDIA
  `cuda-checkpoint` after warm-up, restore instead of start, per-org encrypted snapshots. Go/no-go
  spike never run. The agent still drives the Docker CLI (`pkg/agent/app_replica.go`,
  `pkg/agent/pull.go`); checkpoint needs containerd/runc directly.
- **Warm host pool and multi-tenant isolation** (ADR-131): gVisor or Kata for shared hosts.
- **Lazy image loading** through an existing snapshotter (SOCI, eStargz or Nydus).
- **Regional content-addressed weight cache with parallel ranged reads** (Plan 28 D2/D3).

### Multi-GPU readiness (read from source, 2026-12-16)

The user set the rule on 2026-12-16: **assume multi-GPU replicas are the default for real customer
workloads.** Today:

| Capability | State |
|---|---|
| App spec | `gpu.count` 0–8 per replica, one node (`pkg/appspec/appspec.go`). No multi-node field |
| Dedicated worker path (the one M0 ran on 1×H100) | **Single GPU only.** Slot layout hard-codes one device (`cmd/sema-app/prepared_worker.go` `gpuSlotLayout`); preflight refuses a multi-device profile (`worker_preflight.go`) |
| Shared-host path (Plan 35) | Passes the replica's GPU count and an exact GPU UUID set to the container; host accounting sums assigned UUIDs; `/dev/shm` scales to 16 GiB for NCCL. Local tests and a CPU-only Linux rehearsal; **never run on a real multi-GPU host** |
| Multi-GPU engine run through the platform (vLLM TP, NCCL, NVLink) | Never done |
| Topology-aware placement (NVLink/NVSwitch, PCIe islands) | Not built |
| Multi-node replicas (> 8 GPUs, tensor/pipeline across hosts) | Not started; Plan 31 M8, needs its own ADR |
| Multi-GPU health/recycle (per-GPU idle baseline, partial GPU failure) | Not qualified |

So a 2-, 4- or 8-GPU replica is specified and partly coded, but not proven, and the cold-start
work below must treat a **GPU set**, not one GPU, as its unit.

### Not started

Anything we own below the container boundary: filesystem, image format, weight streamer,
process/GPU memory snapshot format, parked-process tier, predictive pre-warm.

## 2. What "blazing fast" has to mean

For realtime apps the number that matters is **request → first useful output** (first audio
frame, first world-model frame), on the client's clock, including every miss. A fast container
boot with a 60 s model load is not a fast cold start. No vendor publishes this boundary for
voice or world models today; owning it publicly is part of the product.

The promise is per **start tier**, never one number:

| Tier | State when the request arrives | Proposed target (engineering, not an SLA) | Nearest published comparison |
|---|---|---|---|
| T4 Hot | Model loaded on GPU, warmed, admittable | assignment < 15 ms p99 (P8 target, exists) | — |
| T3 Parked | Process frozen; GPU memory held in pinned host RAM on a warm host | first useful output ≤ 2 s p95 per ≤ 20 GB per GPU (GPUs thaw in parallel) | RunPod FlashBoot ~200 ms, but it keeps the GPU occupied; vLLM sleep level 1 wake 0.59 s on H100 (engine cooperation) |
| T2 Snapshot | Pre-session CPU+GPU snapshot on local NVMe / page cache | ≤ 5 s p95 single GPU (8B voice); multi-GPU target set from G4 (NVIDIA reports 29–43 s for 8 GPUs) | NVIDIA Snapshot Qwen3-14B 122.8 → 5.7 s (B200); Cerebrium vLLM 9 GiB 9 s from NVMe; Modal Qwen3-0.6B vLLM 95.7 → 13.8 s mean incl. queueing |
| T1 Warm host, cold process | Host enrolled; image, weights and compile caches local | ≤ 15 s p95 single GPU; multi-GPU bounded by per-GPU parallel load, set from G2 | Cloud Run L4 gemma3:4b ~19 s to first token from zero |
| T0 No host | Provider must create a VM | reported separately, never hidden; driven down by pool sizing | our M0: 106.6 s median |

All comparison numbers are the vendors' own measurements with differing boundaries (section 3).
Every Semafore result records its tier, miss/refusal rate and the idle cost of keeping it warm.

## 3. What the leaders do (research pass, 2026-12-16)

Sources were read by two research passes on 2026-12-16; figures are the sources' own claims, not
reproduced by us. Full URLs are kept in the verification note listed in section 8.

**Everyone converged on the same five moves:**

1. **A warm machine buffer** with health checks and cross-cloud capacity solving (Modal's GLOP
   linear program, Xid monitor, weekly `dcgmi diag`). Usually the single largest win: it removes
   minutes of provisioning. This is our 94 s.
2. **A lazy, content-addressed image filesystem**: a few-MB metadata index mounted in ≤ 100 ms,
   chunk dedup, tiers page cache → local SSD → zone cache → CDN → blob, no gzip (Modal ImageFS on
   libfuse; Cerebrium 1 MB zstd chunks over FUSE or EROFS; Baseten streaming images).
3. **A separate weight plane**: weights mirrored at push into content-hashed storage, node NVMe
   plus a peer cache with single-flight fetches, "a few GB/s" today (Baseten BDN > 2 GB/s on
   H100). Modal names AZ-local and RDMA weight servers as not yet built.
4. **CPU+GPU process snapshot at a quiesce point** after compile and CUDA-graph capture, with the
   KV cache dropped. Modal, Cerebrium and Beam all use **gVisor checkpoint + NVIDIA
   `cuda-checkpoint`**, not CRIU. Modal reports ~15M restores Feb–Apr 2026.
5. **Per-phase cold-start observability.** We already have this (ADR-109).

**What changed in the last six weeks:**

- **NVIDIA open-sourced Snapshot** (2026-11-10, `github.com/ai-dynamo/snapshot`): a privileged
  node agent doing CRIU + `cuda-checkpoint` for vLLM, SGLang and TRT-LLM, up to 8-GPU restores
  (29–43 s), single-GPU Qwen3-14B 5.7 s. Same GPU model and driver required; MIG disabled; "not
  yet production-critical". **Plain GPU checkpoint/restore is becoming a commodity**; it is not
  a moat by itself.
- **gVisor shipped official GPU checkpoint/restore** (2026-11-12) with lazy background page
  loading and O_DIRECT reads; a single-GPU test on driver 580 reported 1,000 restores, 0
  failures, restore p50 0.31 s. Multi-threaded CUDA restore under nvproxy is still flagged
  unreliable.
- **`cuda-checkpoint` driver ladder**: 570 process trees with CRIU 4; 580 restore onto a
  different physical GPU of the same model; 610 CUDA IPC. Still unsupported: UVM, exported
  shareable memory, a failed checkpoint leaves the process broken. Multi-GPU/NCCL remains fragile.
- **Container runtimes are moving restore out of CRI** (CRI-O dropped container restore
  2026-12-04; containerd CRI restore reported deprecated, blog sources only). Everyone does
  restore from a privileged node agent. Our agent already is one.
- **Linux 7.2 removed the EROFS fscache backend** that Nydus used. Lazy image filesystems now go
  through FUSE or EROFS file-backed mounts with fanotify pre-content hooks.

**Findings that shape the design:**

- **Initialization, not weights, dominates once bytes are local.** Cairn (2026) measured weights
  at 5–11% of a ~1 min cold start; a 27B vLLM case spent 71% in compile/profiling/graphs; vLLM
  torch.compile without cache costs 11–21 s; graph capture 0.3–54 s depending on batch lists.
  Snapshots and compile caches come before faster weight loading.
- **Weights must not go through a lazy image filesystem.** A 2026 study: lazy pulling made
  time-to-first-prediction flat (~17 s) but a full lazy read of a 14 GB model took 105 s vs 72 s
  eager, and cache exhaustion silently failed 67–94% of reads while pods looked Ready. SOCI's
  2026 paper: lazy wins only below ~80% access density.
- **Snapshot size is the black-box problem.** Engines that preallocate ~90% of GPU memory for KV
  produce huge images (Dynamo: 190 GiB vs 6 GiB with KV unmapped). Every vendor needs app
  cooperation (sleep mode, `@enter(snap=True)`, engine flags) to drop KV first. An independent
  Modal test still took 57 s for a 19 GB snapshot; bulk GPU-state copy is the bottleneck.
- **Restore I/O engineering matters as much as the mechanism**: Linux AIO + parallel memfd cut
  CRIU restore for a 26 GiB image from 24 s to 4.7 s (speed of light 1.8 s); weights split out of
  the image and striped over 8 NVMe restored gpt-oss-120b in < 5 s.
- **Realistic bandwidth**: pinned host RAM → H100 ~50 GB/s (PCIe Gen5); one NVMe 3–7 GB/s, a
  striped node 13–35 GB/s; peer GPU NVLink hundreds of GB/s; 400G RDMA ~50 GB/s.

**White space a new entrant can own (realtime-specific):**

1. **Truly black-box snapshots**: find the quiesce point automatically (warm-up returned, GPU
   streams idle) and handle sockets, IPs, entropy, clocks and identities without SDK hooks.
2. **Black-box snapshot shrinking**: skip untouched/zero GPU pages and KV-shaped regions without
   engine cooperation, so a preallocating engine's snapshot is weights + live state, not 90% of
   HBM.
3. **Lazy, access-ordered GPU restore** (SnapStart-style for device memory): restore first what
   the first audio/frame touches, stream the rest behind it.
4. **A parked tier that frees the GPU**: RunPod pauses with VRAM held; we page GPU memory to host
   RAM, so one GPU serves many parked apps and wakes each in about a second.
5. **Session-aware warm/restore**: start restoring on WebRTC/session signaling, before media
   arrives, and publish **time-to-first-audio/frame** per tier, including misses.

## 4. The system

**Design rule: the unit is a GPU set.** Every component works on a replica's 1–8 GPUs on one
host as one thing: snapshot, park, restore and weight loading run per GPU in parallel and commit
or fail together; the compatibility key includes GPU count, model, driver and interconnect
topology; placement keeps a replica's GPUs on one NVLink/NVSwitch domain. Single GPU is the
special case, not the design point. Multi-node replicas stay out of scope until Plan 31 M8.

We build on open primitives (`cuda-checkpoint`, CRIU or gVisor, FUSE/EROFS, NVIDIA Snapshot where
it fits) exactly as Modal built on gVisor, and **own the parts that make it fast for black-box
realtime apps**: tiers, quiesce detection, snapshot shrinking, access-ordered restore, Park, the
weight plane, the scheduler and the measurement. Customer contract stays an ordinary OCI
container plus an app spec.

```mermaid
flowchart LR
    Req[Session request or signaling] --> Sched[Tier-aware placement]
    Sched -->|T4| Hot[Hot replica]
    Sched -->|T3| Park[Parked: thaw GPU memory from pinned host RAM]
    Sched -->|T2| Snap[Restore snapshot, access-ordered]
    Sched -->|T1| Fresh[Fresh process: lazy rootfs, weight plane, compile cache]
    Sched -->|T0| Prov[Provider VM from warm buffer policy]
    Prov --> Fresh
    Fresh --> Warm[App warm-up, then snapshot once]
    Snap --> Probe[Gateway probe]
    Park --> Probe
    Warm --> Probe
    Hot --> Out[First useful output]
    Probe --> Out
```

### Components

| # | Component | Owned part (the proprietary work) | Built on |
|---|---|---|---|
| C1 | **Host runtime** | Agent drives the runtime directly (no Docker CLI); launch / checkpoint / restore / park / thaw as explicit backend capabilities behind the existing launch boundary | runc or gVisor `runsc`, decided at G4 |
| C2 | **Freeze** (snapshot engine) | Automatic quiesce detection; identity, socket, clock and entropy rebinding; compatibility key; per-org encryption; snapshot shrinking (zero/untouched-page and region exclusion); access-ordered GPU restore; fallback to fresh start | `cuda-checkpoint`, CRIU or gVisor C/R; evaluate forking NVIDIA Snapshot's restore I/O path |
| C3 | **Park** | Freeze an idle warm replica, move its GPU memory to pinned host RAM, free the GPU, thaw on demand; per-host RAM budget and eviction | `cuda-checkpoint` lock / checkpoint / restore / unlock |
| C4 | **SemaStore** | Content-addressed, chunked (uncompressed or zstd, never gzip), per-org-encrypted store for image chunks, weights, compile caches and snapshots; tiers host RAM → NVMe → zone peer cache → object storage; single-flight; dedup across revisions | object storage, NVMe; Plan 28 D2/D3 ledger |
| C5 | **Lazy rootfs** (code and libraries only) | Index format, prefetch from a recorded per-revision access profile, cache-exhaustion safety (a failed read fails the replica, never a silent Ready) | FUSE first; EROFS file-backed + fanotify evaluated |
| C6 | **Weight plane** | Weights kept out of the lazy rootfs; eager, parallel, pipelined NVMe/RAM → page cache before the app opens them (black box); direct pinned → GPU streaming for first-party engines; peer-host transfer later | O_DIRECT, Linux AIO, GPUDirect Storage where present |
| C7 | **Compile cache** | Per-revision, per-GPU/driver cache volume mounted at stable paths (Inductor, Triton, vLLM, FlashInfer/DeepGEMM) and captured after warm-up | SemaStore |
| C8 | **Tier scheduler** | Chooses T4→T0 per request; sizes hot / parked / snapshot / warm-host pools from cost-vs-wait curves; restores on session signaling and SDK `prewarm()` | Plan 28 R3 curves, Plan 35 placement |
| C9 | **Start ledger** | ADR-109 extended with tier, bytes per tier, cache hits per layer, quiesce/restore/thaw spans and first useful output | existing timelines |

### Customer contract additions

- `snapshot: auto | false` and `park: auto | false` (default `auto` only once qualified; apps that
  break opt out and still work).
- Optional hooks, Lambda-style, for apps that want smaller snapshots: `pre_snapshot` (e.g. vLLM
  sleep level 1 / drop KV) and `post_restore` (reseed, reconnect). Never required.
- `warmup` (exists). SDK `prewarm()`: a likely-session hint, never a capacity reservation.

### Safety rules (ADR-127, extended to Park)

- Snapshots, parked memory and compile caches can hold weights and secrets: encrypted per org,
  kept in that org's scope, never restored into another org, revision, image digest, secret
  version, GPU model, driver or CUDA runtime. Mismatch means fresh start with the reason recorded.
- Snapshot only before any session; park only after a clean session end and only for apps that
  allow it. Never capture a live session.
- Never clone enrollment tokens, leases, epochs or live connections; rebind identities after
  restore. A failed restore stays non-admittable until cleanup is confirmed (a failed
  `cuda-checkpoint` leaves the process broken, so the replica is discarded, not retried).
- Cross-org hosts wait for ADR-131 isolation qualification.

## 5. Phases and gates

Ordered by measured payoff: the warm host removes our largest number, then initialization, then
bytes. Local gates are free and start once this plan is adopted. Every GPU gate needs a fresh,
exact cost approval and measures a Semafore-built component against the plain baseline on the
same host.

| Gate | Deliverable | Proof | Unlocks |
|---|---|---|---|
| G0 Baseline (local) | Measurement contract and T0–T4 matrix; ledger fields for tier, bytes and first useful output; benchmark client judging first audio/frame | local tests; reuse in every GPU gate | any optimization claim |
| G1 Multi-GPU warm host (local, then paid) | Depends on [Plan 38](38-multi-gpu-first-class.md) M1–M3. Plan 35 H2 finished: one same-org 8-GPU host serving 1-, 2-, 4- and 8-GPU replicas in succession; topology-aware GPU-set placement; a TP=2/4/8 engine (vLLM) running through the platform; per-GPU health and release; no provider create or re-enrollment on a warm hit | exact device exposure, NCCL works inside the container, T1 measured on 30 starts per GPU count; Plan 31 M3 warm-host comparison | multi-GPU becomes a supported, qualified shape; removes the 94 s from warm hits |
| G2 Compile cache + weight plane (local, then paid) | C7 and C6 for black-box apps; C4 store skeleton | T1 for vLLM and our Qwen3-TTS engine vs G1 | T1 target |
| G3 Host runtime + CPU Freeze (local) | C1 backend (runc and runsc) behind the launch interface; CPU snapshot/restore of echo and a Python model server with rebinding | 30/30 restores, output equal to fresh start; suites pass on both backends | first GPU snapshot spike |
| G4 GPU Freeze + Park spike (paid) | On one 8-GPU host: GPU echo, our Qwen3-TTS engine, vLLM at TP=1, 2, 4 and 8; CRIU path vs gVisor path vs NVIDIA Snapshot as reference; NCCL quiesce before checkpoint | ADR-127 criteria per GPU count: 30/30 restores, equal seeded output, restore/thaw p50/p95, snapshot size; record exactly which multi-GPU configurations fail and why | go/no-go per GPU count for Freeze and Park; runtime choice |
| G5 Owned innovations (local + paid) | Snapshot shrinking, access-ordered GPU restore, session-signal restore | each must cut T2/T3 p95 ≥ 20% end to end vs G4, else dropped | T2/T3 targets |
| G6 Lazy rootfs (local + paid) | C5 for code/libraries vs eager pull on large images | ≥ 2× on image stage and ≥ 20% on end-to-end p95 for the large-image cohort, else dropped | keep or drop |
| G7 Product | Tier in console and CLI; spec fields; docs with measured boundaries; pool sizing live | 100 starts per cell for any published number | public per-tier numbers |

## 5a. Cost and who pays (estimate, 2026-12-16)

Reference cost: H100 on-demand ~$4.50/GPU-hour (Plan 18 Nebius figure), so one idle GPU is
~$108/day, ~$3,240/month. Modal (pricing page and 2026-05-12 post, read 2026-12-16) runs a
**shared** buffer of idle healthy GPUs across all customers and does not charge for it; it bills
customers for load time, the idle `scaledown_window` and any `min_containers` / `buffer_containers`
they ask for, at its normal rate (H100 $0.001192/s ≈ $4.29/h). No snapshot charge is listed.

| Tier | What it costs us | Who should pay |
|---|---|---|
| T4 Hot | every GPU of an idle warm replica: ~$3,240/month per GPU, so ~$26,000/month for an 8-GPU replica | the customer, as reserved warm capacity (`min_warm`), like Modal |
| T3 Parked | host RAM only; an H100 VM already has ~200 GB, room for several parked apps | us, inside the per-minute price |
| T2 Snapshot | storage: ~$1/month per 40 GB revision in object storage; local NVMe comes with the host | us |
| T1 Warm host buffer | idle GPU machines shared by all customers | us, sized as a share of the fleet |
| T0 | nothing extra; the customer waits | — |

Multi-GPU multiplies every idle number by GPUs per replica: an idle 8×H100 host is ~$36/h,
~$864/day. That makes Park and snapshots worth more (they free whole GPU sets) and makes an
always-on buffer of 8-GPU hosts expensive at our size.

The buffer is the only material cost, and it shrinks as a share of the fleet: one buffer GPU is
50% overhead on 2 busy GPUs, 10% on 10, and about 5–10% at 50+ (needed headroom grows slower than
load). Until there is steady paying traffic, use **linger** (keep a just-released host for a
cooldown window) instead of an always-on buffer, cap buffer spend with the existing spend budgets,
and size it from Plan 28 R3 cost-vs-wait curves.

Fast starts also save money: each cold start today burns GPU time that serves nothing (106.6 s ≈
$0.13 on M0; a vLLM restart ≈ $0.08), and slow starts force customers to keep hot replicas. Park
and snapshots let one GPU stand in for several idle hot replicas, which raises utilization, the
main margin driver. Engineering spend: GPU gates G1 and G4 are each about one H100-day or less
(tens to low hundreds of dollars), priced exactly before approval.

## 6. Risks

- **Commoditization**: NVIDIA Snapshot and gVisor C/R are open. Our edge is black-box handling,
  Park, shrinking, access-ordered restore, scheduling and honest realtime numbers; if those do not
  beat the open baseline at G5, we adopt the open stack and say so.
- **Multi-GPU snapshots are the industry's weakest point**: NCCL state, custom all-reduce, NVLS
  multicast and CUDA IPC break or hang checkpoint today (section 3). If G4 fails for a GPU count,
  that shape relies on warm hosts, the weight plane and compile caches, and Freeze stays a
  research track for it. Owning this reliably would be real white space; we do not assume it.
- **Multi-GPU platform debt comes first**: no multi-GPU replica has run through the platform.
  G1 must pass before any multi-GPU cold-start number means anything.
- **`cuda-checkpoint` limits** (UVM, exported memory, NCCL, MIG) exclude some apps: fallback to
  fresh start must be clean and visible.
- **Runtime coupling**: gVisor gives multi-tenant isolation and C/R together (what the leaders
  use) but has nvproxy driver/feature gaps; runc + CRIU is simpler for same-org hosts but needs
  Kata or similar for cross-org. G4 decides with measurements.
- **Snapshot storage**: size × revisions × regions; keep only hot revisions local, evict by
  measured hit rate; driver upgrades invalidate snapshots fleet-wide.
- **Park memory**: competes for host RAM; bounded per host and counted in cost.
- **Silent lazy-read failures**: a cache miss storm must fail loudly, never look Ready.

## 7. Open decisions for the user

1. Adopt this plan (working name "Instant Start").
2. Runtime direction: measure runc + CRIU and gVisor side by side at G4 (recommended), or commit
   to gVisor now because the leaders converged on it and it doubles as ADR-131's sandbox.
3. Start G0, G2-local and G3 now; G1 and G4 wait for priced proposals.

## 8. Sources

The research passes' cited URLs, dates and unverified items are recorded in
[the 2026-12-16 research note](../verification/instant-start-research-20261216.md).
