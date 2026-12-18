# GPU cold start: architecture and roadmap

*Research report, 2026-12-18. Research only: no product code was written and no cloud resource was created or paid for. Detailed, cited notes are in [`research_notes/GPU cold start architecture/`](../research_notes/GPU%20cold%20start%20architecture/):*

1. [01 Serverless platforms](../research_notes/GPU%20cold%20start%20architecture/01-platforms-serverless.md): Modal, Baseten, Replicate, fal, RunPod, Cerebrium, Beam, Together, Fireworks, Anyscale.
2. [02 Vendor stacks and techniques](../research_notes/GPU%20cold%20start%20architecture/02-vendor-stacks-and-techniques.md): NVIDIA Dynamo, Snapshot, NIM and the Run:ai streamer; SageMaker; Cloud Run and GKE; SOCI, eStargz and Nydus; CRIU; weight streaming; P2P; papers.
3. [03 Engine startup and caches](../research_notes/GPU%20cold%20start%20architecture/03-engine-startup-and-caches.md): vLLM, SGLang, FlashInfer, Triton, Inductor, TensorRT-LLM and CUDA, with a cache-key table.
4. [04 Platform cold-start path](../research_notes/GPU%20cold%20start%20architecture/04-platform-cold-start-path.md): SemaphoreInf end to end, with file:line references.
5. [05 Engine startup](../research_notes/GPU%20cold%20start%20architecture/05-engines-startup.md): semafore-engines per-engine phases, caches, pins and packaging.
6. [06 Budget arithmetic](../research_notes/GPU%20cold%20start%20architecture/06-budget-arithmetic.md): the projections and cost figures used below, with their inputs.
7. [07 Hyperscaler GPU facts](../research_notes/GPU%20cold%20start%20architecture/07-hyperscaler-gpu-facts.md): AWS, GCP, Azure and OCI. Smallest H100 unit, local NVMe, disk caps, stop billing, capacity, billing unit, egress.
8. [08 GPU cloud facts](../research_notes/GPU%20cold%20start%20architecture/08-neocloud-gpu-facts.md): Nebius, Crusoe, CoreWeave, Lambda, Scaleway, DigitalOcean, Vultr, Hyperstack, RunPod and Voltage Park, on the same items plus H100 prices.
9. [09 Serverless business models](../research_notes/GPU%20cold%20start%20architecture/09-serverless-models-multicloud.md): how serverless GPU companies source capacity across clouds, and what they bill for.
10. [10 Our provider adapters](../research_notes/GPU%20cold%20start%20architecture/10-our-provider-adapters.md): what each SemaphoreInf adapter controls today.

## Plan of record (user, 2026-12-18)

The user set the requirement: **cold start at Modal and Baseten level**. The serverless-hosting idea (§11) is parked, and §11.1–11.2 and §11.5–11.6 are kept only as research. §11.3–11.4 still apply: they check the cold-start design against each cloud.

The plan is recorded in [ADR-153](../docs/adr/0153-modal-level-cold-start.md), which amends ADR-127 and ADR-131. It changes §1 and §8 in three ways:
- **Snapshots are a core track started now.** Snapshot restore (CRIU plus `cuda-checkpoint`, driven through containerd/runc) runs as a spike in parallel with the cache work. Until now it was the last, gated phase.
- **The warm host pool is required.** No competitor reaches seconds without idle machines.
- **Engines must be snapshot-ready:** sleep/wake hooks and a pause/resume handshake.

**Targets (H100, p95):**

| Start | Target |
|---|---|
| Warm host, snapshot restore | TTS ≤ 3 s, 8B vision ≤ 5–8 s, Qwen3-Omni on 2 GPUs ≤ 20 s |
| Warm host, fresh process with caches | TTS ≤ 30 s, vision ≤ 45 s, Omni ≤ 90 s |
| Fresh VM (Nebius) | ≤ 3–4 min, on ≤ 5% of starts |

**Tracks:**

| Track | What | Repository | Paid check |
|---|---|---|---|
| A | Prepared engines and snapshot hooks | semafore-engines | ~$15–25 |
| B | Startup cache, image and disk, start timeline | SemaphoreInf | ~$35 |
| C1 | Snapshot spike, ADR-127's go/no-go criteria | SemaphoreInf | ~$25–75 |
| C2 | Warm host pool, then restore on it | SemaphoreInf | ~$20 of checks, plus ~$2,200–3,300 a month per pool H100 |

A, B and C1 start together; C2 follows B and C1's verdict. None of it is approved.

*Update, same day.* §11 answers two follow-up questions. Is Semafore's hosting serverless? Does the recommendation hold when we run on several clouds instead of RunPod? Short answers:
- **Serverless:** yes, in the product sense, on capacity we rent from several clouds.
- **Across clouds:** the architecture holds, and the shared-host part matters *more* there. Making it hold needs six pieces of per-provider work, listed in §11.4.
- **Costs:** they now show Nebius's $4.50 per GPU-hour on-demand list price beside the ~$3.0 planning figure.

## 1. Recommendation in one page

*Superseded in order and scope by the plan of record above and ADR-153. The layers below still stand; snapshots and the pool are now core work.*

**Adopt "prepared starts".** Cold start is solved in three layers. Each layer is owned by one side and joined to the others by a small contract that any container may ignore (ADR-056's black-box rule):

1. **Engines start hermetically (semafore-engines).** Every engine image carries its Python environment on local disk with bytecode compiled. It carries ahead-of-time kernels wherever the kernel library allows (FlashInfer AOT/cubin wheels matched to the exact version). It keeps every JIT and compile cache under one directory, `/semaphore/cache`, reads each weight byte once with a parallel loader, captures only the CUDA-graph sizes that realtime traffic uses, opens its port immediately and reports readiness and phases. No compile ever happens at serving time unless the cache really missed. When one does, it is capped (`MAX_JOBS`) and reported.
2. **The platform turns a finished start into a reusable artifact (SemaphoreInf).** We call it the *startup cache*: a content-addressed, tenant-scoped archive of `/semaphore/cache`.
   - **Capture.** The archive is taken after the first replica on a given **(image digest, revision config, GPU SKU = sm + SM count, GPU count, driver)** passes readiness and the gateway probe.
   - **Delivery and trust.** It is stored and delivered exactly like weights: same grant, placement copy, parallel download and SHA-256 verification.
   - **Restore.** It is restored as a writable local copy on every later start with the same key.
   - **Catalog engines.** These get their cache produced by a one-off *prepare* start when the revision is published, so no customer ever pays the first compile.

   Alongside the cache, the platform:
   - finishes ADR-150's image item 3 (catalog engine base layers in the worker boot image);
   - sizes the worker disk for the revision's weight bytes;
   - splits the single startup deadline into an image budget and an app budget that progress can extend;
   - records engine phases on the existing start timeline.
3. **Previews share a pool of warm machines, not warm processes (SemaphoreInf).** One or a few retained, enrolled GPU hosts per GPU class are shared by all scale-to-zero catalog previews. Each keeps an LRU of images, weights and startup caches on its disk.
   - **On a pool hit**, a preview starts a fresh process on a machine that already has every byte. That takes about a minute, not about ten.
   - **Paid pilots** keep their dedicated `min_warm` replicas.
   - **Later, gated work.** Sub-15-second starts (engine sleep mode on pool hosts, then CUDA checkpoint/restore) come only after an isolated spike shows they are correct and safe.

**Targets** (H100, catalog engines; p95 unless marked; each needs a paid measurement to confirm):

| Starting state | Today (measured) | Target after the roadmap's phases 1–3 | Phase 4 | Phase 5 (gated) |
|---|---|---|---|---|
| Warm machine, fresh engine process: TTS | 550–604 s cold, 37–41 s with warm caches | **≤ 30 s** | same | ≤ 5 s (sleep/restore) |
| Warm machine, fresh engine process: Qwen3-Omni (ours) | 480 s (2×H200, network volume) | **≤ 90 s** (≤ 60 s with weights in page cache) | same | ≤ 15 s |
| Warm machine, fresh process: vLLM vision app (stage) | 97 s app startup | **≤ 45 s** | same | ≤ 10 s |
| Full scale from zero, 1 GPU, ~17.5 GB weights (stage case) | 557 s (one sample); 1162 s on prod 17 Dec | **≤ 4 min p50, ≤ 5 min p95** | **≤ 75 s** on a pool hit | ≤ 20 s on a pool hit |
| Full scale from zero, 2 GPUs, Qwen3-Omni (~65–70 GB) | not measured on the platform | **≤ 6 min p95** (disk sized for weights) | ≤ 2 min on a pool hit | ≤ 30 s on a pool hit |

Fresh-VM figures are for Nebius, the only cloud measured so far. Other clouds differ by their own boot time and disk, which must be measured per provider SKU (§11.3). Warm-machine and pool-hit figures depend only on the engine and the host's scratch disk.

*Scale from zero* means a fresh provider VM. It still pays roughly 100–150 s of provisioning and boot that no software layer removes. Only a pool or warm capacity removes it.

**Why this and not snapshots first:**
- **Our time is going into compiling, not into anything a snapshot uniquely fixes.** The 2026-12-18 evidence says most of our engine start is JIT compilation and cold imports, which caches remove: our TTS went from about 550–600 s to 37–41 s on the same container once its caches were warm. Every serverless competitor that publishes its method caches compile artifacts per GPU type before (or instead of) snapshotting: Baseten b10cache, Replicate, fal, RunPod.
- **Snapshots are pinned and need machinery we don't have.** They are pinned to the GPU model and the driver, and the strongest implementation (NVIDIA Snapshot) is Kubernetes-native, while our workers run Docker on VMs.
- **A snapshot doesn't fix the machine.** It doesn't remove provisioning, the image or weight delivery.
- **So snapshots are the last 10×, not the first.**

## 2. Corrections to the brief

These were checked against the raw result files in `semafore-engines/runs/combined-rev4/` (details and paths in note 05):

- **"TTS 622 s" was the Nari upstream baseline**, not our TTS. Ours measured 603.6 s, 553.5 s and 549.6 s on cold caches (first cell of each seed), then one start of 251 s, then a steady 37–41 s once caches were warm. Nari was 523–623 s cold and 37–41 s warm. Source: `attempts[0].ready_s` in `runs/combined-rev4/sync/p2/pod2/c/*/rps-*/seed-*/result.json`. All `ready_s` values are polled every 10 s, so each can read up to 10 s high.
- **"MiniCPM-o about 60 s warm" was Haru-4B.** MiniCPM-o took 401 s (stock deploy), 430 s (final) and 571 s (try 3). Haru took 60 s. Source: `runs/combined-rev4/pod3-final/pod3/de/*/ready_s.txt`.
- **`MAX_JOBS=16` is recorded in `docs/CONTINUATION.md` but no script sets it**, so the ninja wedge can happen again.
- **The stage H100 used for the 557 s baseline may be gone.** `CONTINUATION_STATE.json` `next_steps[0]` records a later teardown request after a Nebius suspension.

## 3. Cold-start budget today

### 3.1 Platform: fresh Nebius H100 to admittable

Source: [`docs/verification/coldstart-baseline-20261218.md`](../docs/verification/coldstart-baseline-20261218.md) and [ADR-150](../docs/adr/0150-cold-start-minutes.md). Code paths are in note 04. The app is `reality-quest-vision` (vLLM, 17.5 GB weights, 11.19 GB compressed image).

| Phase | Owning code | 17 Dec prod | 18 Dec stage | What bounds it |
|---|---|---:|---:|---|
| Intent → VM → agent enrolled | `appdir/allocator.go`, `nebiusprov/launcher.go`, `cmd/sema-app/prepared_worker.go` | 102 s | 147.1 s | provider provisioning plus boot; untouched by software |
| Weights, grants → verified (16 streams) | `appartifact/parallel_download.go`, `resume_download.go` | 287 s | 52.5 s (334 MB/s) | worker disk write bandwidth (465 GiB non-replicated ≈ 410 MiB/s) |
| Image pull, beside the weights since ADR-150 | `agent/image_prefetch.go`, `agent/pull.go` | 584 s | 292.4 s, of which **239.9 s spent waiting after the weights** | Docker download → temp file → extract; 11.19 GB compressed, ~25 GB unpacked |
| Artifact re-verify before create | `agent/app_replica.go:312–321` | 14 s | 13.9 s | re-hash of 17.5 GB |
| Container creation | `app_replica.go:380–415` | 71 s | 3.5 s | — |
| Application startup (vLLM load, compile, graphs, warm-up) | `app_replica.go:204`, `engine_restart.go` | 103 s | 97.4 s | **engine; the platform can't see inside it** |
| Gateway path probe | `appdir/gateway_probe.go` | — | 0.3 s | — |
| **Intent → admittable** | | **1162 s** | **557.4 s** | |

**Not in the 557 s:**
- The public import of the 17.55 GB artifact took 476.9 s before intent. Deploy users also pay it.
- First useful output from the initial process wasn't measured, because of a probe-script error.

**What remains, critical path:**
- provisioning about 147 s;
- image tail about 240 s;
- verify 14 s;
- app 97 s.

ADR-150's 6–8 min projection missed because the image phase stayed decompression- and extraction-bound. ADR-150's item 3 (engine base layers in the boot image) was planned for this and has not been built. The stage layer comparison found all 40 base descriptors already matching the catalog engine, leaving **11.19 MB** of app-only layers ([`coldstart-layer-match-20261218.json`](../docs/verification/coldstart-layer-match-20261218.json)).

### 3.2 Engine: process start to ready on an already-running machine

Source: note 05 (logs on the Mac and on RunPod volumes). All runs used RunPod, with venvs and results on a MooseFS network volume (FUSE) at first. Later, the venvs moved to container disk.

**Our Qwen3-Omni (SGLang thinker plus our talker and code2wav), 480 s, 2×H200, cold caches:**

| Phase | Measured | Fix layer |
|---|---:|---|
| Imports from the FUSE venv, plus reading the speech-half weights (per tensor, `safe_open(device="cuda")`, no prefetch) | ~63 s | engine: venv on local disk, `.pyc`; parallel loader |
| FlashInfer JIT: batch_prefill 22 s, silu_and_mul 10 s, sampling 83 s, sm90 prefill (end not logged) | ≥ 115 s | engine: AOT wheels; platform: startup cache |
| SGLang thinker weights: 15 shards, a **second read** of the same files | 80 s | engine: one read, shared |
| CUDA graph capture: 36 batch sizes (the first took 31.7 s, mostly JIT) | 43 s | engine: fewer sizes; cache |
| Not covered by any timestamp (SGLang subprocess, its kernel loads, warm-up turn) | ~180 s | engine: phase logging first |

**Other engines:**
- **vLLM-Omni stock, 370 s:** 54–66 s import to banner from FUSE; the rest of the log is only on volume `qs68jui7er`.
- **MiniCPM-o (vLLM-Omni), about 426 s:**
  - 17.46 GiB of weights from FUSE took **238 s (~73 MB/s)**, because vLLM turns prefetch off on FUSE.
  - The torch.compile AOT cache hit (0.13 s).
  - The other stages took about 100 s, and the multimodal warm-up 21 s.
  - Separately, `import vllm_omni` from the volume once took 3.5 min.
- **SGLang-Omni failed.** FlashInfer `fused_moe_90` (the `flashinfer_cutlass` MoE backend) was still JIT-compiling at the 600 s no-progress timeout. An uncapped prewarm then ran about 120 `cicc` processes on 48 vCPUs, which wedged the pod.
- **Our TTS:** 550–604 s cold, 37–41 s warm.
  - **Cause of the cold time:** our TTS and Nari shared `~/.cache/flashinfer`. FlashInfer's `build.ninja` embeds the venv path, so each engine rebuilt the other's kernels on every start. Fix `1bb8bc6` gives each venv its own cache.
  - **Takeaway:** caches must be keyed and isolated, not just present.

**Where the engine time goes, grouped by fix:**

| Cause | Share of a cold engine start (approx.) | Removed by |
|---|---|---|
| JIT kernel compiles (FlashInfer, Triton, DeepGEMM, Inductor) | 25–90% (TTS: ~93%) | AOT wheels plus the startup cache |
| Imports and venvs on network FUSE | 10–15% | venv in the image on local disk, `.pyc` |
| Weight loading (mmap over FUSE, no prefetch, double reads) | 15–55% | local disk sized for throughput, parallel loader, single read |
| CUDA graph capture and warm-up | 10–20% | fewer capture sizes, cached kernels; later sleep or restore |

Today the platform contributes none of this. It mounts weights and polls a health path. No platform code sets or preserves any of `TRITON_CACHE_DIR`, `TORCHINDUCTOR_CACHE_DIR`, `VLLM_CACHE_ROOT`, `FLASHINFER_WORKSPACE_BASE` or `CUDA_CACHE_PATH` (checked: no match in `pkg/`, `cmd/` or `infra/worker-ami/`).

## 4. What competitors achieve and how

Full table, mechanisms and 34 dated sources in note 01; vendor stacks and techniques in note 02. These are vendor numbers, with different boundaries, none reproduced.

| Who | Layer | Mechanism | Best published number |
|---|---|---|---|
| Modal | machine, image, init, GPU state | pool of idle health-checked GPUs; lazy content-addressed FUSE image; CPU and CUDA memory snapshots (driver 570/575, single GPU) | vLLM Qwen2.5-0.5B 45 → 5 s; Qwen3-0.6B mean boot 95.7 → 13.8 s ([blog](https://modal.com/blog/gpu-mem-snapshots), [serverless GPUs](https://modal.com/blog/truly-serverless-gpus)) |
| Baseten | weights, image, init | BDN: node NVMe → in-cluster peer cache → mirrored origin, single-flight; image streaming; **b10cache persists runtime-written files (torch.compile) for new replicas** | > 2 GB/s onto H100; "2–3×" ([BDN](https://www.baseten.co/blog/how-the-baseten-delivery-network-bdn-makes-cold-starts-fast/), [compile cache](https://docs.baseten.co/development/model/torch-compile-cache)) |
| Replicate | init | torch.compile cache per model version | FLUX LoRA 400 → 150 s ([blog](https://replicate.com/blog/torch-compile-caching)) |
| fal | weights, init | FlashPack loader; Inductor cache synced per GPU type, with a readiness marker written only after the cache exists | Wan 1.3B H100 setup 275 → 96 s, weights 46 → 7.7 s ([docs](https://fal.ai/docs/examples/serverless/cut-cold-starts)) |
| RunPod | process, weights, init | FlashBoot (`docker unpause` of a paused worker, same host only); hosts pre-holding the model; `VLLM_CACHE_ROOT` on a volume | Qwen3-32B 2×H200: 324 → 91 s ([blog](https://www.runpod.io/blog/cut-vllm-cold-starts-runpod-serverless)) |
| Cerebrium | GPU state | gVisor CPU+GPU checkpoint from S3/NVMe | 9 GiB vLLM on A10G: 50 → 2.25 s ([blog](https://cerebrium.ai/blog/reducing-gpu-cold-starts-with-memory-snapshots-restoring-cuda-workloads-in-second)) |
| Beam | image, GPU state | lazy layers; checkpoint restore | "1–3 s", self-reported ([blog](https://www.beam.cloud/blog/cold-start-serverless-gpu-inference)) |
| Together / Fireworks | capacity | warm clusters; scale to zero after idle with a 503 while starting | Together 9B H100: 86 s to READY plus 26–40 s to first token ([blog](https://together.ai/blog/autoscaling-endpoints-for-llm-inference)); Fireworks: none published |
| Anyscale | machine, image, weights | tuned node start; regional image cache; S3 → GPU streaming | Llama-70B on 4×L40S: replica in 107 s ([blog](https://anyscale.com/blog/autoscale-large-ai-models-faster)) |
| NVIDIA Snapshot (open source, Kubernetes) | GPU state | CRIU plus cuda-checkpoint; restore "on any node with the same GPU model and driver"; vLLM, SGLang and TRT-LLM handshakes | restore **3.6–42.7 s vs 87–1,111 s** cold, B200, up to 8 GPUs and 1 TB; checkpoint 15–327 s ([blog, verified](https://developer.nvidia.com/blog/start-and-restore-gpu-workloads-in-seconds-with-nvidia-snapshot)) |
| NVIDIA ModelExpress | weights, kernel cache | GPU-to-GPU RDMA from peers | 806 GiB plus kernel cache in < 10 s on 8×B200; startup 8 min → 1 min 44 s ([blog](https://developer.nvidia.com/blog/modelexpress-distributing-model-artifacts-at-the-speed-of-light/)) |
| Run:ai Model Streamer | weights | concurrent ranged reads → GPU | 203 GiB in 25 s from S3 when tuned (~8 GiB/s) ([AWS](https://aws.amazon.com/blogs/containers/fast-model-loading-for-ai-inference-on-amazon-eks)) |
| SageMaker | weights, image | Fast Model Loader; container caching | Llama 3.1 70B loads in ~1 min; end-to-end scale-out only ~20% better ([blog](https://aws.amazon.com/blogs/machine-learning/introducing-fast-model-loader-in-sagemaker-inference-accelerate-autoscaling-for-your-large-language-models-llms-part-1)) |
| Cloud Run GPU | machine, image | pre-provisioned capacity; image streaming | ~5 s instance, 1–2 s image, 5–15 s engine init; Ollama 11–35 s ([blog](https://cloud.google.com/blog/products/application-development/run-your-ai-inference-applications-on-cloud-run-with-nvidia-gpus)) |

**Patterns that matter for us:**

1. **Everyone who is fast on a fresh process keeps machines warm.** That means either a shared pool (Modal, Cloud Run) or a per-customer floor. No one claims seconds on a fresh VM; Together's 86 s and Anyscale's 107 s are their honest fresh-replica numbers.
2. **Compile caches, keyed by GPU type, are universal and cheap.** b10cache's design (persist files the replica wrote, give them to the next replica) is the generic, black-box-compatible version, and is what we recommend.
3. **Snapshots give 8–36×, but are pinned.** They need the same GPU model and driver, are mostly single-GPU outside NVIDIA's new tool, and need the KV cache freed first. Restore speed is limited by storage: stock CRIU was *slower* than cold start for a 129 GiB gpt-oss-120b checkpoint until patched (119 s → 15 s).
4. **Lazy images help only when startup reads little of the image.** In Grab's test SOCI matched plain overlayfs and eStargz was 5× slower. SOCI parallel pull cut a 10.8 GB vLLM image from 113 s to 45 s on EKS. For us, preloaded base layers do better: 11.19 MB left to fetch.
5. **Fast weight loaders reach several GB/s, but only from fast storage.** Our bound is the worker disk (≈ 410–550 MiB/s), not the loader.

## 5. Engine caches: what can be shared, and with whom

From note 03, with the PyTorch key verified in source ([`torch/_inductor/codecache.py`](https://github.com/pytorch/pytorch/blob/main/torch/_inductor/codecache.py): `device_info["name"] = f"sm_{major}{minor}-{multi_processor_count}"`).

| Cache | Key | Built where | Delivery in this design |
|---|---|---|---|
| Python bytecode, venv | package versions | anywhere | in the image (engine) |
| FlashInfer AOT/cubin wheels | FlashInfer version + arch | CPU builder (`FLASHINFER_CUDA_ARCH_LIST`) | in the image (engine); the version must match exactly or it silently falls back to JIT |
| FlashInfer JIT, Triton kernels, autotune results | library version + ptxas + arch (+ venv path, for FlashInfer) | target GPU in practice | startup cache (platform) |
| vLLM torch.compile, Inductor FX/AOT | vLLM/torch/Triton build + config + model source + **sm + SM count** | target GPU only (no device in the key without CUDA) | startup cache (platform) |
| DeepGEMM JIT | kernel params + nvcc + arch | target GPU (unconfirmed whether offline is possible) | startup cache (platform) |
| CUDA PTX JIT cache | **driver** + GPU | target GPU | startup cache; the key includes the driver |
| CUDA graphs | memory layout | not persistable in vLLM; SGLang Foundry persistence is new | re-captured each start; removed only by sleep or restore |

**Consequences:**
- The startup cache key must include the **GPU SKU as sm + SM count** (H100 SXM 132 SMs ≠ H100 PCIe 114 SMs). It must also include the **driver version**, conservatively for the PTX cache, along with the image digest and the revision config.
- A mismatch must always be a miss, never a wrong load. A cache can't be built on a CPU-only machine, so catalog caches come from a *prepare* start on the target GPU.
- TensorRT-LLM no longer builds engines (PyTorch backend only), so NIM-style "prebuilt engine per GPU" profiles don't apply to our stack.

## 6. Who owns what, and the contract

### 6.1 Ownership

| Fix | Owner | Why there |
|---|---|---|
| Venv in the image, `.pyc` (`UV_COMPILE_BYTECODE=1`, drop `PYTHONDONTWRITEBYTECODE`) | engine | packaging |
| FlashInfer AOT/cubin wheels pinned to the exact `flashinfer-python` version; DeepGEMM off or built for the image's nvcc | engine | library pins |
| All caches under `$SEMAPHORE_CACHE_DIR` (default `/semaphore/cache`), one subfolder per venv or engine | engine | only the engine knows its libraries |
| `MAX_JOBS` / ninja `-j` cap in every image and script | engine | a wedge kills the host |
| One weight read, parallel or streamed (fastsafetensors or Run:ai streamer, concurrency ~16); no FUSE | engine | loader choice |
| CUDA graph sizes limited to realtime concurrency; MoE backend that is prebuilt or cached (avoid the `fused_moe_90` JIT path) | engine | model knowledge |
| Bind the port at once; `/ready` returns 503 until ready; print phase lines | engine | only the engine knows its phases |
| Startup cache capture, key, store, verify, restore | platform | generic, any container |
| Default cache env vars pointing into the mount (overridable) | platform | generic convention |
| Catalog *prepare* start at revision publish | platform | owns revisions and GPUs |
| Engine base layers in the worker boot image (ADR-150 item 3), pigz, concurrent downloads | platform | owns the worker image |
| Disk sized for the revision's weight bytes | platform | owns the provider profile |
| Split startup budget; progress-extended deadline | platform | owns readiness |
| Engine phases on the start timeline; useful-output probe | platform | owns telemetry |
| Pooled retained hosts and LRU file cache; placement prefers a host with the files | platform | owns scheduling |
| Sleep/wake and checkpoint handshakes | engine implements, platform drives | optional capability |

### 6.2 The startup contract (v1)

Everything below is **optional**. A container that ignores it behaves exactly as today. Proposed app spec addition (names illustrative; the ADR settles them):

```json
"startup": {
  "cache":   { "path": "/semaphore/cache", "capture": "after_ready", "max_bytes": 10737418240 },
  "phases":  "stdout",
  "progress_timeout_s": 180,
  "image_timeout_s": 900
}
```

**Platform side:**

1. **Key.** `sha256(format_version, image_digest, revision_config_hash, weights_artifact_id, gpu_name, sm_major.minor, sm_count, gpus_per_replica, driver_version)`.
   - The revision config hash covers command, env and args.
   - It is computed by the agent from NVML readback, which the worker already reports (ADR-143/148).
2. **Restore.** On start, if a cache with that key exists for the org (or for the Semafore org, for catalog revisions), the agent fetches it beside the weights with the same grant, parallel download and SHA-256 check. It extracts it to local disk and bind-mounts it **writable** at `path`: FlashInfer and Triton write lock files and add entries. Otherwise it mounts an empty directory.
3. **Environment defaults.** The agent sets defaults only when the app spec doesn't set them: `XDG_CACHE_HOME`, `TRITON_CACHE_DIR`, `TORCHINDUCTOR_CACHE_DIR`, `VLLM_CACHE_ROOT`, `FLASHINFER_WORKSPACE_BASE`, `CUDA_CACHE_PATH` and `SEMAPHORE_CACHE_DIR`, all inside `path`. These are well-known library variables, not app-specific logic. An app can opt out.
4. **Capture.** On the first replica for a key that had no cache, the agent waits until readiness, the gateway probe and an optional useful-output check pass, plus a quiet period. It then archives `path` (zstd plus a manifest of hashes), uploads it through the existing upload and placement-copy path and registers it under the key.
   - **Size cap.** Over `max_bytes`, nothing is captured.
   - **Later growth.** A cache that grows by a lot on a hit may be re-captured, at most once a day.
5. **Trust.**
   - A cache is code. It is scoped to the org that produced it and never shared across orgs.
   - The only cross-org caches are Semafore's catalog caches. These are produced by our own prepare starts, for exact catalog image digests, and published like catalog weights.
   - Verification happens on download, as for weights.
6. **Readiness.**
   - **Two budgets.** `image_timeout_s` covers waiting for the image and the weights; `startup_timeout_s` starts when the container starts. Today one budget covers both, so a slow pull can fail an app that would have started.
   - **Progress.** A phase line or `/ready` 503 within `progress_timeout_s` extends the app budget. Silence fails the start, which catches a wedged JIT instead of waiting 30 minutes.
7. **Phases.** Lines of the form `SEMAPHORE_PHASE <name> start|end [k=v…]` on stdout, or an optional `GET /startup`, are recorded as replica steps on the existing timeline (`appcontrol/startup.go`, `app status`, console p50/p95).
   - **Standard names:** `import`, `weights`, `compile`, `graphs`, `warmup`, `cache_miss`.
   - **Cache outcome:** the timeline also records `startup_cache=hit|miss|captured`.
8. **Cost estimate.** `CatalogColdStartSeconds` (hard-coded at 20 min in `catalog_start.go:21`) becomes the measured p95 per revision and GPU class from these timelines.

**Engine side (semafore-engines):**
- honour `SEMAPHORE_CACHE_DIR`;
- never JIT outside it;
- emit the phase lines;
- serve `/ready` 503 → 200;
- keep every build capped;
- publish the image digest and the expected cache size with each engine release.

**Later capability (phase 5), declared by the engine and ignored by the platform if absent:** `"startup": {"sleep": {"sleep": "POST /sleep", "wake": "POST /wake", "level": 1}}` (vLLM sleep mode; SGLang `--enable-memory-saver` release and resume) and a checkpoint handshake compatible with NVIDIA Snapshot's workload contract.

## 7. The recommended architecture

```
publish revision ──► prepare start on target GPU SKU ──► startup cache (key) ─┐
                                                                             │ same grant/verify path
scale from zero:                                                             ▼
  scaler ─► [pool host with files?] ─yes─► fresh process: cache + weights + image local ─► ~45–90 s
                    │no
                    ▼
            new VM (boot ~100–150 s) ─► weights ∥ image (base layers preloaded, ≤30 s)
                                         ∥ startup cache ─► container ─► engine (no JIT) ─► ready
                                                                          ≤4–5 min total
warm pilots: dedicated min_warm replicas (unchanged)
phase 5 (gated): pool hosts hold sleeping engines (wake ≤5 s) or restore CUDA checkpoints (≤15 s)
```

**Why each piece, and what we reject:**
- **Startup cache, not baked-in caches.** Baking needs a GPU builder per SKU and ties the image digest to one GPU. Capturing after the first ready start is generic for customer containers, matches b10cache and fal, and the prepare start removes the first-start penalty for catalog models. Engines still bake whatever *can* be built on a CPU (bytecode, FlashInfer AOT).
- **Preloaded base layers, not lazy pulls.** Lazy pulling needs a containerd snapshotter across the fleet, and vLLM reads most of its image at start (ADR-150, Grab). Preloading leaves 11.19 MB to fetch for catalog engines. Customer images keep the existing pull.
- **Disk sized for weights, not P2P.**
  - Our fleet is quota-limited to about 8 Nebius workers per region, and the placement copy sits in region. P2P (ModelExpress, BDN peer cache, Dragonfly) pays off with dozens of hosts; revisit then.
  - Non-replicated Nebius SSD scales per 93 GiB unit: 82 MiB/s write and 110 MiB/s read (ADR-150). A 930 GiB disk is about 820/1,100 MiB/s for about $0.07 an hour. Linear scaling past 5 units is **unverified**; measure it.
- **A pool of warm machines, not per-model warm processes, for previews.**
  - A warm H100 replica per preview model costs about $2,200 a month at Plan 39's ~$3.0 per GPU-hour, and about $3,285 at Nebius's $4.50 list price.
  - One shared pool host gives every single-GPU preview on that class a sub-minute start. It also removes provisioning, the image and weights for a hit.
  - This is Modal's model at our scale. The retained-host path already exists in code with a defined qualification packet (`cmd/sema-app/host_qualification.go`: identity, GPU reuse, isolation, cleanup fault, controller restart), all still `pending`.
- **Snapshots last, behind a spike.**
  - **Relation to ADR-127.** This keeps ADR-127's go/no-go spike and its safety rules (per-org encryption; same GPU model, driver and CUDA; snapshot taken before any session). It moves the spike behind the cache, image and pool work instead of making snapshots the first cold-start lever.
  - **Why the order changed.** ADR-127 assumed a warm pool was beyond our means. Two facts change that. Many clouds rent H100s only as 8-GPU hosts (§11), so a shared host is the unit anyway. And the measured engine time is mostly compiling, which caches remove.
  - **What snapshots offer.** They are the only way to single-digit seconds without a warm process. But they:
  - are pinned to GPU model and driver;
  - capture tenant memory (secrets included), so they must be tenant-scoped like caches;
  - require the KV cache freed first;
  - are mature on Kubernetes (NVIDIA Snapshot), not on Docker.

  Docker's own CRIU checkpoint is experimental. The spike must prove restore correctness, isolation and ≤ 15 s on one H100 under our Docker runtime before any build.
- **Rejected:** TensorRT engines (backend removed); a move to Kubernetes for Snapshot (far larger than the gain now); snapshots before caches (they leave the 2–4 minute machine path untouched and multiply pinned artifacts).

### 7.1 Projected budgets after phases 1–3 (fresh VM, single H100, stage case)

| Phase | Today | Projected | Basis |
|---|---:|---:|---|
| Provisioning, boot, enrol | 147 s | 100–150 s | unchanged (Nebius) |
| Weights 17.5 GB ∥ image ∥ startup cache | 292 s (image-bound) | ~55 s (weight-bound) | image ≤ 30 s with 11 MB left to fetch; weights 52.5 s measured |
| Re-verify | 14 s | 14 s (0 if verification during download is accepted, ADR needed) | measured |
| Container create | 3.5 s | 3.5 s | measured |
| App startup | 97 s | ≤ 45 s | compile-cache hit saves 8–15 s on small models (MLSys 2026); no JIT; early bind |
| **Total** | **557 s** | **~220–270 s (≤ 4.5 min)** | note 06 |

For Qwen3-Omni (about 65–70 GB of bf16 weights in 15 shards, size to confirm from the index), weights dominate:
- about 130 s at the current disk's 550 MiB/s read and about 165 s at its write;
- about 65–85 s on a 930 GiB disk.

That makes a 2-GPU Omni fresh start about 5–6 min. On a pool hit with weights in page cache, the Omni engine start is about 45–60 s; from local disk, about 90 s.

## 8. Roadmap

Effort is engineer-weeks for one person. GPU prices:
- **Nebius planning figure:** about $3.0 per GPU-hour, from Plan 39's pilot estimate. No reviewed H100 price exists yet (B8 §9.3).
- **Nebius on-demand list price:** [$4.50 per GPU-hour](https://docs.nebius.com/compute/resources/pricing), checked 2026-12-18. That is 1.5× the planning figure, which only a commitment discount reaches.
- **RunPod H100 SXM:** observed at $4.39/h.

Short checks are quoted at list price below. Standing costs are given at both rates in §9 and §11.5. **Nothing below is approved or run; each paid check needs the user's fresh approval** (repository rule).

| Phase | What | Owner | Effort | Risk | Paid GPU check (rough) | Exit criterion |
|---|---|---|---|---|---|---|
| **0. Measure** | Phase lines in our engines; useful-output timing in the stage probe; one engine log per run with timestamps; `MAX_JOBS` set everywhere; correct the brief's numbers in `CONTINUATION.md` | both | 2–3 days | low | none (folds into the next engine run) | every second of a start is named |
| **1. Hermetic engines** | Venv in the image, `.pyc`, FlashInfer AOT wheels pinned, one cache root, single parallel weight read, graph sizes bounded, early bind with `/ready` 503, SGLang-Omni MoE backend that needs no JIT | engines | 1–1.5 wk | low | RunPod 1×H100, about 3 h ≈ **$13** (3 engines, cold vs cache) | TTS ≤ 30 s; Omni ≤ 90 s (on 2×H100/H200 add about $9) |
| **2. Startup cache and contract** | App spec `startup` block, key, capture after ready, store and fetch through the weights path, env defaults, split budgets, progress extension, phases on the timeline, prepare start for catalog revisions, measured `CatalogColdStartSeconds`; ADR | platform | 2 wk | medium (archive size, capture timing, trust) | stage plus 1 Nebius H100, about 3 h ≈ **$10** GPU (stage hosts extra) | 2nd fresh start shows `startup_cache=hit` and no JIT; app startup ≤ 45 s for the vision app |
| **3. Image and disk** | ADR-150 item 3 bake (catalog base layers, pigz, 6 concurrent downloads); disk sized per revision weight bytes; verification during download (ADR) | platform | 1 wk | low–medium (bigger boot image may slow provisioning) | bake ≈ **$10** (ADR-150's quote); disk throughput test about 1 h ≈ **$5** | fresh 1-GPU start ≤ 4 min p50, ≤ 5 min p95 over ≥ 5 samples (≈ **$10** more) |
| **4. Pooled hosts for previews** | Run the retained-host qualification; a shared pool per GPU class; LRU of images, weights and caches on the host; placement prefers a host with files; also test *parked* (stopped) Nebius VMs that keep their disk as a cheaper middle tier (stopped-VM billing and restart capacity **unverified**) | platform | 2–3 wk | medium–high (isolation and cleanup between tenants) | qualification about 6 h ≈ **$20**; parked-VM test ≈ **$5**; then the pool itself ≈ **$2,200–3,285/mo per H100** (committed vs list price; a budget decision) | pool-hit start ≤ 75 s p95; qualification cases pass |
| **5. Seconds (gated)** | Spike: (a) sleep-mode engines held asleep on pool hosts, woken on demand; (b) cuda-checkpoint + CRIU restore under Docker on one H100 (R595 driver ≥ 570) | both | spike 1–2 wk; build 3–4 wk after | high (pinning, Docker plus CRIU, memory-image secrets) | spike about 1 day on 1×H100 ≈ **$25–75** | restore or wake ≤ 15 s with correct output and clean isolation; else stop |

**Sequencing:**
- Phases 1 and 3 can run in parallel: engines and platform image work touch different repositories.
- Phase 2 needs phase 1's cache root and phase lines to prove itself, but its platform code can start at once.
- Phase 4 needs phases 2 and 3, so that a pool host's cache is worth having.
- **Total to the phase 3 targets:** about 4–5 engineer-weeks and roughly $50–75 of GPU checks. Phase 4 adds a standing pool cost that is a pricing decision, not an engineering one.

**Risks and mitigations:**
- **Cache poisoning or cross-tenant leakage:** org scope, catalog caches only from our own prepare starts, verification on download.
- **Silent misses:** record hit or miss on the timeline, and optionally a fail-closed mode for catalog engines (`VLLM_FORCE_AOT_LOAD=1` style) in the prepare check.
- **Driver upgrades** invalidate the PTX part: the driver is in the key, so it's a miss, never a wrong load.
- **Larger boot image** slows provisioning: measure it in the phase 3 bake.
- **Pool host contamination:** the qualification packet's cleanup-fault and isolation cases are mandatory before any tenant shares a host.

## 9. Pricing, scale-to-zero previews and warm floors (ADR-152)

The ADR-152 rule is `cost_per_session_minute = gpu_hourly × gpus ÷ (60 × sessions_per_replica × planned_utilisation)`, with planned utilisation of **50% for scale-to-zero previews and 40% for warm pilots**.
- Cold starts are never billed to customers: sessions bill from `session.created`, and dedicated apps bill from replica ready (`compute_billing.go`).
- Every cold-start second is therefore Semafore's loss, counted against the $300 per model and $2,000 total monthly preview loss caps.

**What faster starts change:**

1. **Loss per start (1 GPU, at the $3.0/h planning figure; multiply by 1.5 for Nebius's $4.50 list price):**

   | Start | Duration | Loss |
   |---|---|---:|
   | Today's estimate | 20 min | $1.00 |
   | Stage measured | 9.3 min | $0.46 |
   | After phase 3 | ~4.5 min | $0.22 |
   | Pool hit | ~1.25 min | ~$0.06 marginal (the host is already paid) |

   2-GPU Omni is roughly double. Against a $300 cap, the number of cold starts a preview model can absorb in a month goes from about 300 to about 1,300 after phase 3.
2. **The utilisation assumption becomes reachable.** An illustrative isolated playground session of 3 minutes on a scale-to-zero preview pays for cold start + 3 min + 1 min idle-after (`--idle-after` default) of GPU:

   | Start | GPU time paid | Utilisation |
   |---|---|---:|
   | Today | 9.3 + 3 + 1 min | ≈ 23% |
   | After phase 3 | 4.5 + 3 + 1 min | ≈ 35% |
   | Pool hit | 1.25 + 3 + 1 min | ≈ 57% |

   So 50% for previews is only credible with pool hits or with traffic dense enough that starts are rare. The monthly review in ADR-152 should take its input from the new start timelines, and the illustration should be replaced with measured cost attribution. Note 06 has the arithmetic.
3. **Warm floors get cheaper per model.**
   - A dedicated warm floor is about $2,200 a month per H100 at $3.0/h, or about $3,285 at Nebius's list price. Plan 39 puts one idle 2×H100 pilot at about $4,400.
   - One shared pool host per GPU class spreads that over every preview on the class. With 5 single-GPU previews that is about $440 per model per month, for a ≤ 75 s start rather than an instant one.
   - Paid pilots keep dedicated `min_warm` replicas: they need instant, and their warm cost is approved per pilot outside the cap. The planned 40% stays right for them.
   - **Decision needed:** whether the pool host's cost is platform overhead or charged pro rata to each preview's loss cap.
4. **Start-on-request becomes usable.**
   - ADR-152's past-the-cap state queues a start.
   - At about 9 minutes that is effectively "unavailable"; at ≤ 75 s (pool hit) or about 4.5 min (fresh VM) the playground can honestly show a short wait.
   - The Plan 39 B6 risk ("scale-to-zero previews are unusable while cold start is about 20 min") is retired by phase 3 for patient API users, and by phase 4 for the playground.
5. **Accounting fix in phase 2:** `CatalogColdStartSeconds = 20 × 60` over-reserves the loss cap about 2.2× against today's measurement, and about 4× after phase 3. Replace it with the measured per-revision p95.

## 10. Decisions for the user

1. **Adopt "prepared starts"** (hermetic engines, platform startup cache with the v1 contract, image and disk work, then pooled hosts), with snapshots deferred behind a spike.
2. **Approve the phase 1 and phase 3 paid checks** when they are ready: about $13 on RunPod, and about $25 on Nebius stage, plus the phase 2 check of about $10.
3. **Allow catalog startup caches** produced by Semafore prepare starts to be used across orgs for exact catalog image digests. Customer caches stay org-scoped.
4. **Decide on the preview pool budget** (about $2,200 a month per H100 host) and whether it counts against the preview loss caps.

## 11. Serverless hosting across many clouds

*Parked by the user on 2026-12-18. §11.3 and §11.4 (the per-cloud check of the cold-start design) remain in force through ADR-153.*

### 11.1 Will Semafore's hosting be serverless?

**Yes, in the product sense, and on rented capacity from several clouds.** That is what the companies Semafore is compared with do:
- **Modal** has no data centres, runs on "17 cloud providers" and mixes one- and three-year reservations ([Latent Space, 2026-07](https://www.latent.space/p/modal2026)).
- **Baseten** schedules over "20+ clouds".
- **Fireworks** runs across "dozens of cloud providers" (note 09).

Serverless means:
- the customer never chooses or holds a machine;
- usage is billed per second;
- capacity scales to zero by default;
- warm capacity is an option the customer pays for.

It does not mean we own GPUs. The platform turns rented VMs into that experience.

**One API, three offerings.** Together, Fireworks, Baseten and Replicate all offer serverless and dedicated side by side, and so does Plan 39:

| Offering | Who runs the container | Billed | Scale to zero | Who pays for cold start and idle |
|---|---|---|---|---|
| **Model APIs** (catalog, ADR-151/152) | Semafore engines | per connected minute, per second | yes (previews); warm for pilots and tuned models | **Semafore**: pooled across all tenants and priced in through `planned_utilisation` |
| **Serverless deployments** (customer container) | customer | per replica-second | yes, by default | idle up to the scale-down window and any `min_warm`: customer. Cold start: today from replica ready (B8 Q2), so ours |
| **Dedicated** | either | per GPU-hour, reserved | no | customer |

**What competitors charge for cold start, and what we should do:**

| What is billed | Who does it |
|---|---|
| The whole start, from container or replica start | Modal and Baseten bill application load time; RunPod serverless bills from worker start |
| Model load only, not machine boot or image pull | fal, Cerebrium, Beam |
| Nothing at start-up | Fireworks: "No charge for On Demand start-up time" ([pricing](https://fireworks.ai/pricing), verified) |

- **Model APIs and catalog engines: keep billing from ready.** We control those starts, and the rule forces us to make them fast.
- **Customer containers: consider billing from container start** (the app's own load), as fal, Cerebrium and Beam do. Machine boot and image pull stay ours. Otherwise a customer image that compiles for 20 minutes is a loss we can't control. **Decision for the user;** it changes B8 Q2 for customer containers only.

**Scale-down window.** Ours is 1 minute (`--idle-after`). Realtime work needs longer: Beam gives realtime endpoints 180 s against 10 s for queues, Modal defaults to 60 s and Baseten to 900 s. The window should follow start time:
- **While a fresh start is 4–5 minutes:** keep idle preview replicas 3–5 minutes.
- **On pool hits of about a minute:** 60 s is enough.

Either way, the window is an explicit price input to ADR-152's utilisation figure.

### 11.2 Where the capacity comes from

The capacity broker (ADR-007) and adapter contract (ADR-104/137) already treat providers as interchangeable supply. The serverless companies add three habits:

1. **A reserved baseline, on-demand for peaks, spot only for work that can be interrupted.**
   - The pool hosts and pilots sit on committed capacity. That is where the ~$3.0/h planning figure has to come from: the Nebius list price is $4.50.
   - On-demand covers scale-out.
   - Preemptible or spot is right for prepare starts, cache capture, benchmarks and bakes (Nebius preemptible H100 from $0.79/h), never for live sessions. Modal charges 3× for non-preemptible and Cerebrium 2×.
2. **Placement by observed supply and price.** Modal's solver records a failed launch as that provider's capacity limit. Our scaler should keep the same per-placement record of launch success, measured start time and price, and route new starts by expected start time within the customer's geography.
3. **Standardise the host, not the cloud.**
   - Modal runs one NVIDIA driver (620.70.10) on every GPU machine ([docs](https://modal.com/docs/guide/cuda), verified).
   - Every SemaphoreInf GPU adapter already boots our own baked image, so we can do the same. We should adopt **one driver branch fleet-wide** (R595, ADR-148) and refuse placement on a mismatched host.
   - This is also what makes startup caches reusable across clouds (§11.3).

### 11.3 Does the cold-start recommendation hold across clouds?

**RunPod and production clouds measure different things:**
- **RunPod tests stand in for the engine-internal phases:** imports, JIT, weight-load method, graph capture. Those conclusions transfer to any cloud.
- **They do not stand in for the platform phases.** RunPod pods are containers on RunPod's host driver over a MooseFS volume: no VM boot, no image of ours, no Docker pull of ours. Platform phases (provisioning, image, disk, weights, pool behaviour) must be measured on each target cloud. Only Nebius has been (102–147 s to enrolled, 557 s to admittable).

Element by element, from notes 07, 08 and 10:

| Element | Holds across clouds? | What changes per provider | Gap today |
|---|---|---|---|
| Hermetic engine images | **Yes**, cloud-independent | nothing; the container carries its CUDA runtime | none |
| One driver fleet-wide | **Yes**, every adapter boots our baked image | one bake per provider × GPU type (~$10 each) | only Nebius H100 R575 exists; AWS GPU AMIs, Scaleway, DigitalOcean and Crusoe images are unbuilt; R595 is pending |
| Startup cache key | **Yes**, and shareable across clouds for the same SKU and driver | H100 **SXM** (132 SMs: Nebius, AWS p5, Crusoe, GCP A3, Lambda SXM) shares one cache. H100 **PCIe** (114 SMs: Scaleway 1-GPU, Hyperstack, Lambda PCIe) and **NVL** (Azure NC, 94 GB) get their own | the agent doesn't report compute capability or SM count (`pkg/agent/gpu.go:44`); add both |
| Cache, weights and image delivery | **Yes**, through placement copies (ADR-112) | each placement needs an in-region store and registry; egress is paid once per revision per placement (AWS ~$0.09/GB, GCP $0.12/GiB; free at Crusoe, CoreWeave, Lambda and on Nebius networking) | only Nebius has a placement store and mirror; AWS reads platform S3/ECR; Scaleway and DigitalOcean have none |
| Base layers in the boot image | **Yes** | part of each provider's bake | only planned for Nebius |
| Disk sized for bytes | **Changes**: becomes "use the fastest scratch the machine has" | **local NVMe** where it exists (AWS p5 3.84 TB per GPU, GCP A3 6 TB, Azure ND/NC, Lambda 2.75 TiB, Crusoe 8×960 GB, Scaleway local SSD, DigitalOcean scratch). **Network disk sized by bytes** where it doesn't (Nebius H100: ~110/82 MiB/s per 93 GiB unit, capped at ~2 GiB/s around 2,325 GiB). Watch provider caps (Azure ND: 612 MBps uncached) | **AWS adapter sets no block-device mapping**, so a GPU worker would get the AMI's default root volume. A gp3 volume without a throughput setting runs at a 125 MiB/s baseline, which would repeat the 19-minute problem. It must use instance store or set gp3 throughput (up to 2,000 MiB/s) |
| Pooled warm hosts | **Holds, and becomes necessary** | H100s come **only as 8-GPU machines** on Crusoe, CoreWeave, Vultr and OCI, on GCP on demand, and for H200 everywhere. The smallest warm machine there costs $35–65 an hour, so one host must carry several replicas (ADR-131/138): an 8-GPU host *is* a pool. 1-GPU units exist on Nebius, DigitalOcean, Lambda, Hyperstack (PCIe), Scaleway (PCIe), Azure NC (NVL) and AWS p5.4xlarge (outside US on-demand regions) | host sharing is built only as code (Crusoe host adapter not wired, Nebius retained hosts operator-registered); cross-org sharing needs the ADR-131 isolation gates |
| Parked (stopped) hosts | **Per provider only; never relied on** | GPU released and disk-only billing on Nebius, Crusoe, Scaleway, AWS, GCP, Azure and Hyperstack (hibernate). **Billed in full** on DigitalOcean, Vultr and OCI; no stop at all on Lambda. Local NVMe is wiped on stop everywhere, and no provider guarantees capacity on restart | not built (EC2 even sets terminate-on-shutdown). Add a provider-profile capability flag and treat a parked host as a speed-up when it resumes, not a promise |
| Snapshots | **Holds worse** | pinned to GPU model, driver and host CPU features (Modal needs several snapshots per deployment); multi-GPU is unsolved even at Modal | strengthens "last and gated": artifacts multiply per provider instance type |
| Provisioning time | **Varies; must be measured** | general VMs: ~34 s AWS, 72–86 s Azure, ~100 s GCP (third-party, non-GPU); Modal reports 2–3 min GPU boots on one cloud; our Nebius 102–147 s. No provider publishes GPU boot times | one timed create per provider SKU with our image (~$2–5 each) feeds the scaler's expected start time and the loss-cap estimate |

**Verdict.**
- **Holds as is:** hermetic engines and the startup cache. They improve in a multi-cloud fleet, because one cache serves the same SKU on every cloud with our driver.
- **Changes:**
  - The disk rule becomes a per-provider "scratch tier" capability.
  - The warm pool moves from "nice to have for previews" to "the way we use 8-GPU clouds at all".
  - Parked hosts become an opportunistic per-provider flag.
  - Snapshots become even more clearly last.

### 11.4 Work needed for multi-cloud parity

These are additions to the §8 roadmap. Each is per provider when that provider is enabled, and none is approved:

1. **One driver branch, baked per provider and GPU:** Docker, toolkit and Fabric Manager for 8-GPU HGX, plus catalog engine base layers. About $10 per bake. The agent refuses work on a host whose driver differs from the placement's.
2. **Agent reports compute capability and SM count** alongside name and driver, for the cache key and for routing. Small, no paid check.
3. **Scratch-tier capability in provider profiles.**
   - Use local NVMe if present; otherwise a network disk sized by bytes.
   - Fix AWS first: an instance-store or gp3-throughput block-device mapping.
   - Offline tests plus one timed start per provider.
4. **Placement store and registry per enabled provider** (ADR-112), with copies at catalog publish for active placements and on first use otherwise.
5. **Timed create per provider SKU** with our image, recorded on the timeline. About $2–5 each. This feeds placement by expected start.
6. **Capability flags:** `park` (stop/start with disk-only billing) and `gpu_unit` (1 vs 8). The pool and scaler read them; nothing assumes a provider can park.

**Order of providers.**
- **Previews:** keep Nebius 1×H100 SXM first, since it is qualified.
- **8-GPU pools:** add Crusoe or a hyperscaler reservation once host sharing passes the ADR-131 gates.
- **AWS GPU** needs the disk fix before any paid test.

### 11.5 Costs at list and committed prices

| Item | At $3.0/GPU-h (planning, needs commitment) | At $4.50/GPU-h (Nebius list) |
|---|---:|---:|
| Loss per fresh 1-GPU start, today (557 s) | $0.46 | $0.70 |
| Loss per fresh 1-GPU start, after phase 3 (~270 s) | $0.22 | $0.34 |
| Dedicated warm H100, a month | $2,190 | $3,285 |
| Shared 1-GPU pool host, per preview, 5 previews | $440 | $660 |
| 8-GPU host as a pool (Crusoe list $36/h), a month | — | ~$26,300; pays only with several GPUs busy most of the time |

**The pricing consequence.** ADR-152's cost-plus prices are 1.5× higher at list price than at the planning figure. A reviewed H100 price (B8 §9.3) must say which one we actually pay, and the warm pool should be bought as committed capacity if it is bought at all.

### 11.6 Decisions added by this section

5. **Billing line for customer containers:** from container start (their own load) or, as today, from ready.
6. **Supply mix:** commit a reserved baseline for the pool and pilots, on-demand for peaks, spot only for prepare, capture, benchmarks and bakes.
7. **One fleet-wide driver branch (R595)** on every provider image.
8. **Provider order:** Nebius 1-GPU for previews now, then one 8-GPU provider for pools after the isolation gates. AWS GPU only after the disk fix.

## Sources

- **Primary external sources** are listed with dates in notes 01 (34 sources), 02 and 03.
- **Verified directly for this report:**
  - [NVIDIA Snapshot blog](https://developer.nvidia.com/blog/start-and-restore-gpu-workloads-in-seconds-with-nvidia-snapshot): restore range and the same-GPU-model-and-driver rule;
  - [PyTorch `codecache.py`](https://github.com/pytorch/pytorch/blob/main/torch/_inductor/codecache.py): the SM-count key.
- **Internal sources:**
  - [ADR-150](../docs/adr/0150-cold-start-minutes.md)
  - [ADR-152 §6](../docs/adr/0152-model-catalog-revisions-licences.md)
  - [stage baseline](../docs/verification/coldstart-baseline-20261218.md)
  - [startup goals](../docs/verification/coldstart-goals-20261218.md)
  - [warm floors](../docs/operations/realtime-billing-gaps.md)
  - [Plan 39 B8](../docs/plan/39-b8-dedicated-billing.md)
  - `semafore-engines/docs/CONTINUATION.md`
  - `semafore-engines/runs/combined-rev4/`
