# ADR-153 — Cold start in seconds: prepared starts, snapshot restore and a warm host pool

Status — **direction accepted (user, 2026-12-18)**. The user asked for cold start at Modal and Baseten level and told us to record this plan. The serverless-hosting idea is parked. Nothing here is built, and every paid check needs fresh approval.

- **Amends** [ADR-127](0127-gpu-snapshot-restore.md): snapshot restore becomes a core track started now, not the only lever, and its go/no-go spike runs in parallel with the cache work.
- **Amends** [ADR-131](0131-shared-worker-hosts-and-isolation.md): the warm host pool is required for the targets below, not a fallback.
- **Extends** [ADR-150](0150-cold-start-minutes.md) (disk, image beside the weights, start timeline) and [ADR-148](0148-r595-worker-image-and-cuda-routing.md) (worker image and driver).

**Amended (user, 2026-12-18: "I like the gVisor option. So lets build it"). Snapshot runtime and isolation.**
- **Customer snapshots run in gVisor.** Snapshots are offered to customer containers too, through gVisor `runsc` with `--nvproxy`: the engine pause hook and the CUDA checkpoint API, then `runsc checkpoint`, and `runsc restore` on the target host. This is the same runtime ADR-131 already requires for customer containers on shared hosts, so one runtime serves both.
- **Catalog engines may use runc + CRIU until gVisor is proven.** Semafore's own catalog engines may snapshot and restore with runc, CRIU and `cuda-checkpoint` in a hardened container without a user namespace (option E: non-root UID, no capabilities, seccomp blocking io_uring and the other listed calls, AppArmor, read-only root, only the CDI-granted GPU devices). This is allowed only because the code inside is ours.
- **Restore into a user-namespace-remapped container (option A) is dropped.** It has no upstream support, and NVIDIA Snapshot refuses it.
- The ADR-127 safety rules and go/no-go criteria apply to both runtimes unchanged. The gVisor path has its own paid evaluation (track C1, runsc mode) before customers can use it.
- **Driver for gVisor (user, 2026-12-18: "Keep .13").** The fleet stays on 595.112.13 (ADR-148). 595.112.07, the only R595 build nvproxy registers, is affected by CVE-2026-65152 (NVIDIA bulletin 5950). runsc runs with `--nvproxy-driver-version=595.112.07`, backed by header-level evidence that the ABI is unchanged. Other drivers are refused without an operator override, and the paid evaluation must pass with it. The upstream registration of 595.112.13 is drafted for the user to submit.
- Options, trade-offs and the driver pin: [`coldstart-c1-userns-restore-options.md`](../verification/coldstart-c1-userns-restore-options.md); customer opt-in: [`coldstart-c1-customer-snapshot-contract.md`](../verification/coldstart-c1-customer-snapshot-contract.md).

Research, measurements and sources: [`reports/GPU cold start architecture.md`](../../reports/GPU%20cold%20start%20architecture.md) and its notes 01–10.

## Context

- **Platform.** A fresh Nebius H100 reached admittable in 557 s on stage (2026-12-18). Most of that was provisioning (147 s), an image tail (240 s after the weights) and app startup (97 s). ADR-150's 6–8 min projection was not met.
- **Engines.** On already-running machines, engine start-to-ready was 370–600 s (2026-12-18, RunPod):
  - most of it was FlashInfer, Triton and SGLang JIT compiles, imports from network storage, and slow or duplicated weight reads;
  - our TTS fell from 550–604 s to 37–41 s once its caches were warm;
  - no platform code handles any compile cache.
- **Competitors.** Modal reaches seconds by combining:
  - a pool of idle GPU machines;
  - lazy images;
  - local weight caches;
  - CPU and GPU memory snapshots (e.g. 45 → 5 s for a 0.5B model on vLLM).

  NVIDIA Snapshot restores vLLM, SGLang and TRT-LLM replicas in 3.6–42.7 s against 87–1,111 s cold starts, but only on the same GPU model and driver. Baseten, fal, Replicate and RunPod all cache compile artifacts per GPU type. No one publishes seconds from a fresh VM.
- **Clouds.** Many rent H100s only as 8-GPU machines: Crusoe, CoreWeave, Vultr and OCI, GCP on demand, and every H200. A shared host is therefore the unit of supply there anyway.

## Decision

Cold start is built in three layers. All platform mechanisms stay optional for customer containers (black box, ADR-056).

1. **Prepared engines (semafore-engines).** Engines start without compiling and are ready to snapshot.
2. **Prepared artifacts (SemaphoreInf).** The platform keeps three things per key and delivers them like weights: a startup cache, a GPU snapshot, and the image's base layers. The key is image digest, revision configuration, GPU model with compute capability and SM count, GPU count, and driver.
3. **Warm hosts (SemaphoreInf).** A small pool of enrolled hosts per GPU class holds those artifacts on local disk. A start restores a snapshot there, or failing that starts a fresh process with the caches. A new VM is the last resort.

### Targets (H100; p95 unless marked; each confirmed by a paid measurement)

| Start | Target |
|---|---|
| Warm host, snapshot restore | TTS ≤ 3 s; 8B vision ≤ 5–8 s; Qwen3-Omni on 2 GPUs (~70 GB) ≤ 20 s |
| Warm host, no usable snapshot (fresh process, caches) | TTS ≤ 30 s; vision ≤ 45 s; Omni ≤ 90 s |
| No warm host (fresh VM, Nebius) | ≤ 3–4 min; pool sized so that ≤ 5% of starts land here |

### semafore-engines

1. **Hermetic images.**
   - Venv in the image on local disk, with bytecode compiled.
   - FlashInfer AOT/cubin wheels pinned to the exact `flashinfer-python` version.
   - Every JIT and compile cache under `$SEMAPHORE_CACHE_DIR` (default `/semaphore/cache`), one subfolder per engine or venv.
   - `MAX_JOBS` and ninja `-j` capped in every image and script.
   - No serving-time compile except on a reported cache miss.
2. **Fast weights.** One read with a parallel or streaming loader (fastsafetensors or the Run:ai streamer). The Qwen3-Omni double read of all 15 shards is removed, and nothing loads from FUSE.
3. **Startup behaviour.**
   - Bind the port at once; `/ready` returns 503 until ready.
   - Emit `SEMAPHORE_PHASE <name> start|end` lines for `import`, `weights`, `compile`, `graphs` and `warmup`.
   - Capture CUDA graphs only for the batch sizes realtime traffic uses.
   - Use an SGLang-Omni MoE backend that needs no startup JIT.
4. **Snapshot readiness.**
   - Sleep/wake hooks: vLLM sleep mode, SGLang memory saver release/resume. The KV cache is released before a checkpoint.
   - A pause-before-checkpoint / resume-after-restore handshake compatible with NVIDIA Snapshot's vLLM and SGLang workload contract.
   - No state a checkpoint cannot carry, such as external connections held across the checkpoint.
5. **Release facts.** Each engine release publishes its image digest, expected cache size and snapshot support.

### SemaphoreInf: worker agent (`pkg/agent`, `cmd/sema-app`)

1. **Startup cache.**
   - Optional app spec `startup.cache`: path, capture after ready, maximum size.
   - The key is computed from NVML readback. The cache is captured as a zstd archive after readiness, the gateway probe and a quiet period, then stored and delivered through the weights grant and verify path.
   - It is restored as a writable local copy. Default library cache variables point into it unless the app sets them.
   - Scope: the producing org only. The sole cross-org caches are Semafore's own catalog caches, for exact catalog image digests.
2. **Snapshot restore (ADR-127).**
   - The agent drives containerd and runc with CRIU and `cuda-checkpoint` directly, not Docker's experimental checkpoint.
   - Checkpoint after ready and before any session.
   - Snapshots are encrypted per org and revision.
   - Restore only on the same GPU model, driver and CUDA runtime, and record the reason on any fallback to a normal start.
   - A restored replica still passes the gateway probe.
3. **Host file cache.** An LRU of images, weights, startup caches and snapshots on the host's fastest local disk.
4. **GPU facts.** The worker reports compute capability and SM count beside name, UUID and driver (`pkg/agent/gpu.go` today reports neither).
5. **Readiness.**
   - Separate image and app budgets.
   - Progress (phase lines or `/ready` 503) extends the app budget.
   - Phases and `startup_cache=hit|miss|captured` plus `start_mode=restore|fresh|new_vm` go on the existing start timeline.

### SemaphoreInf: controller and scheduler (`pkg/directory/appdir`)

1. **Warm host pool.** One or a few hosts per GPU class, with several allocations per host (ADR-131/138). Sizing comes from arrival rate and the measured start time per mode. Cross-org sharing needs ADR-131's isolation gates.
2. **Placement order.** First a host holding the snapshot, then a host holding the files, then a new VM. Within those, use the measured expected start time per placement.
3. **Prepare at publish.** A catalog revision gets one prepare start per target GPU class, which captures its startup cache and snapshot before any customer start.
4. **Measured start estimates.** `CatalogColdStartSeconds` (fixed at 20 minutes) becomes the measured p95 per revision and GPU class.

### SemaphoreInf: worker image, providers and artifacts (`infra/`, `pkg/provider`, `pkg/appartifact`)

1. **Worker image.**
   - One driver branch fleet-wide (R595).
   - The catalog engines' base layers pre-pulled (ADR-150 item 3).
   - pigz and parallel downloads.
   - CRIU and `cuda-checkpoint` installed.
   - Fabric Manager on 8-GPU HGX hosts.
   - One bake per provider and GPU type.
2. **Scratch tier.**
   - Local NVMe where the machine has it.
   - Otherwise a network disk sized for the revision's bytes; Nebius scales per 93 GiB unit up to about 2 GiB/s.
   - The EC2 adapter must set a block-device mapping (instance store or gp3 throughput), because it sets none today.
3. **Artifacts.** Startup caches and snapshots are artifacts like weights:
   - placement copies (ADR-112) in each enabled provider's region;
   - verification during download, so a start does not wait on a separate re-hash once the reviewed design allows it.

## Tracks and gates

| Track | Repository | Effort | Paid check (rough, not approved) | Exit |
|---|---|---|---|---|
| A. Prepared engines and snapshot hooks | semafore-engines | 1.5–2 weeks | ~$15–25 (RunPod) | TTS ≤ 30 s, Omni ≤ 90 s fresh process; hooks pass a sleep/wake test |
| B. Startup cache, image and disk, timeline | SemaphoreInf | ~3 weeks | ~$35 (Nebius) | second fresh start shows a cache hit and no JIT; fresh VM ≤ 4 min p50 over ≥ 5 samples |
| C1. Snapshot spike (ADR-127 criteria) | SemaphoreInf, with A's hooks | 1–2 weeks | ~$25–75 (1×H100) | 30/30 correct restores, ≤ 15 s on one GPU, clean isolation; else record why and stop C2's snapshot part |
| C2. Warm host pool, then snapshot restore on it | SemaphoreInf | 3–4 weeks | qualification ~$20; pool ~$2,200–3,300 a month per H100 (committed vs list) | pool-hit restore meets the targets; misses ≤ 5% |

- Tracks A, B and C1 start together.
- C2 needs B's artifacts and C1's verdict.
- Qwen3-Omni's 2-GPU snapshot is checked after the single-GPU case passes.

## Consequences

- The pool is a standing cost and a budget decision. Without it the best start is a fresh VM in minutes, as at every competitor.
- Snapshots and caches are pinned to GPU model and driver. One fleet-wide driver keeps them valid across clouds. A driver change invalidates them, so it is treated as a miss, never a wrong load.
- Snapshots hold tenant memory. They follow ADR-127's safety rules unchanged.
- Customer containers gain these speed-ups only if they opt in; otherwise they start as today.
- Measurements on RunPod qualify only engine-internal phases. Platform phases are qualified per provider on our own image.
