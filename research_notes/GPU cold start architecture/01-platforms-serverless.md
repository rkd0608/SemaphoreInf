# 01: How serverless and managed GPU inference platforms cut cold starts

Researched 2026-12-18 from the web. Read-only; no accounts or resources created.

How to read this:
- Every number below has a source URL. Vendor numbers are vendor self-reports unless marked otherwise.
- **[snippet]** means the figure came from a search-engine excerpt of that URL and I did not read the page myself. Treat it as unverified.
- **[unverified]** means a third-party or secondary claim that I could not check against a primary source.
- "Layer" is the part of cold start a technique targets: **capacity** (getting a GPU host), **image** (container filesystem), **weights** (moving bytes to the GPU), **init** (imports, engine startup, torch.compile, CUDA graphs), **process/GPU state** (checkpoint and restore of host and device memory).

---

## Summary table

| Platform | Main mechanisms | Layer | Best published number (workload / GPU) | Main limitations | Primary source |
|---|---|---|---|---|---|
| **Modal** | Warm "cloud buffer" pool sized by an LP solver; ImageFS (lazy FUSE over a content-addressed cache: page cache → SSD → AZ cache → CDN → blob); gVisor CPU snapshots; CUDA checkpoint GPU snapshots; Volumes | capacity, image, init, process+GPU | vLLM Qwen2.5-0.5B: 45 s → 5 s; Parakeet: ~20 s → 2 s; Qwen3-0.6B vLLM mean boot 95.7 s → 13.8 s (10k+ cold starts); GPU snapshots typically 4–10x | Single GPU only; driver 570/575; new snapshot per GPU type and code change (2–3 per GPU type); does not speed weight loading from storage; torch.compile and NCCL problems; alpha | [1][2][3] |
| **Baseten** | BDN: weights mirrored at push, then node NVMe → in-cluster peer cache on a consistent hash ring → mirrored origin, with single-flight downloads; Truss image streaming; b10cache for torch.compile artifacts | image, weights, init | 2–3x faster cold starts than unnamed "alternatives"; >2 GB/s weight download onto H100 nodes; SDXL with legacy cache: "just under 10 s" vs "a few minutes" | No published absolute LLM cold-start seconds; no process or GPU snapshot | [5][6][7][8] |
| **Replicate** | Fast boot for fine-tunes (2023, mechanism not stated); torch.compile artifact cache keyed by model version | init | Llama-2/SDXL fine-tunes boot in <1 s (2023); FLUX LoRA 400 s → 150 s with compile cache (2025) | 2023 fast boot covered only 7 base models; no general fast-boot number for custom models | [9][10] |
| **fal** | Warm runners (keep_alive, min_concurrency); shared `/data` volume; FlashPack (flat contiguous tensor file, mmap + pipelined CUDA streams to GPU); synced inductor cache per GPU type | weights, init | Wan2.1 1.3B on H100: setup() 275 s → 96 s; weights 46 s → 7.7 s; FlashPack 2–6x faster loads than load_state_dict | Compile cache tied to GPU type; first boot per account costs more (468 s); allocation contention gave 115–267 s spawn-to-healthy | [11][12] |
| **RunPod** | FlashBoot (freeze the finished worker with weights still in VRAM, then `docker unpause`); cached HF models (place workers on hosts that already have the model); network volumes for weights and vLLM compile cache | process (paused, not serialized), weights, init | Whisper (2023): p50 sub-second, min 563 ms, p95 <2.3 s; current claim ~200 ms resume; Qwen3-32B-FP8 on 2×H200: 324 s → 91 s | FlashBoot is host- and image-scoped, evicted under capacity pressure (Priority FlashBoot needs an account team); one cached model per endpoint; network volume pins one datacenter | [13][14][15][16] |
| **Cerebrium** | gVisor CPU+GPU memory checkpoint and restore (per-host checkpoint service, modified containerd shim); S3 or NVMe restore; persistent storage; Tensorizer / FlashPack | process+GPU, weights | 9 GiB vLLM on g5.12xlarge: ~50 s cold → 2.25 s restore from S3 (9 s from local NVMe); avg 71% reduction, up to 88% on vLLM | Checkpoint keyed to GPU type, CPU arch, machine type, driver and gVisor version; TCP/IP state lost; large KV cache inflates the checkpoint | [17][18] |
| **Beam** | beta9 runtime with lazy image layers from a distributed cache; volumes; `checkpoint_enabled` memory + GPU checkpoint restore; keep_warm | image, weights, process+GPU | Container cold boot 1–3 s (<1 s cached); restore "up to 35x" faster | Self-reported; workloads that support restore are not listed; open-source beta9 may lack restore | [19][20] |
| **Together AI** | Warm clusters; stopped endpoints keep weights platform-side; otherwise advice is to avoid cold starts (min_replicas) | weights (stored) | Qwen3.5-9B on 1×H100: create → READY 86 s; fresh 18 GB fine-tune: 145 s; restart from STOPPED ~1–2 min; +26–40 s to first token | No published acceleration technique; first provisioning "5–10 min" [snippet] | [21][22] |
| **Fireworks** | Scale-to-zero after 1 h idle; 503 while spinning up | n/a | No published cold-start seconds | Client must retry 503 [snippet] | [23] |
| **Anyscale** | Tuned node AMI and startup; images converted to a custom format and cached per region; streaming safetensors loader S3 → CPU buffers → GPU (250+ threads, 8 MB chunks) | capacity, image, weights | Llama-70B on 4×L40S: full replica scale-up 107 s (5.1x vs KubeRay/EKS); Mistral-7B on A10G: 75 s (4.3x); image pull up to 30x faster | Fast loading alpha/beta; single-file safetensors; Ray ≥ 2.36; AWS-focused | [24][25][26] |

**Best numbers by layer**
- **Process + GPU restore:** Cerebrium 2.25 s for a 9 GiB vLLM checkpoint [17]; Modal 5 s for vLLM 0.5B and 2 s for Parakeet [1].
- **Paused process kept in VRAM:** RunPod FlashBoot, ~200–563 ms, but only when the request lands on the same host before eviction [13][14].
- **Weights:** fal FlashPack, 7.7 s for the Wan 1.3B pack [11]; RunPod, 32 GB from a network volume in ~21 s with prefetch [15]; Baseten, >2 GB/s onto H100 [5].
- **Image:** Modal, ~5 MB index loaded in 1–100 ms and FUSE-mounted in ~2 ms [3]; Anyscale, image pull up to 30x faster [24].
- **Whole replica, large LLM:** Anyscale, Llama-70B replica in 107 s [24]; RunPod, Qwen3-32B TP2 in 91 s [15].

---

## Modal

**Mechanisms**
1. **Cloud buffers (capacity).** A shared pool of idle, health-checked GPU machines takes instance allocation out of the startup path. A linear-programming solver (Google GLOP) chooses what to buy using prices and observed supply. Health checks run at boot and continuously, with `dcgmi diag` weekly. [3: truly-serverless-gpus, 2026-05-12]
2. **ImageFS (image).** A custom libfuse userspace filesystem. Before start it loads only the image's metadata index (a few MB, ~100 ms) and fetches file contents lazily from a content-addressed, multi-tier cache. Tuning included raising `read_ahead_kb` and dropping gzip layer compression. [3]
   - The 2024 talk gives: index ~5 MiB, loaded in 1–100 ms, FUSE mount ~2 ms. [4]
   - Tiers (latency / throughput): page cache 1–100 ns / 10–40 GiB/s; SSD 100 µs / 4 GiB/s; AZ cache server 1 ms / 10 GiB/s; regional CDN 100 ms / 3–10 GiB/s; blob 200 ms / 3–10 GiB/s. [4]
   - Why eager pulls are slow: single-threaded decompression runs at ~80 MiB/s, so an 8 GB image takes about a minute to decompress. [4]
   - Lazy-read throughput ~2.5 GiB/s: a 512 MiB safetensors file loads in ~200 ms from disk cache and ~300 ms from the network. Read-ahead was raised from 128 KB to 32 MB; 1 GB caused production problems. [4]
   - Effect: container start cut by about a minute; ~33% lower inference startup latency. [3]
3. **CPU memory snapshots (init).** Built on gVisor `runsc` checkpoint/restore, not CRIU. The developer marks the snapshot point with `enable_memory_snapshot=True` and `@modal.enter(snap=True)`. Snapshots are stored uncompressed (`pages.img`, ≥100 MB and sometimes many GB) and served through ImageFS. [3][2]
   - Effect: host-side replica load ~10x faster. [3]
   - Before GPU snapshots, the documented pattern was to load weights to CPU in `snap=True`, then move them to GPU in `snap=False`; one example went from ~6 s to ~2 s. [2]
4. **GPU memory snapshots (process/GPU state, alpha).** Uses the NVIDIA CUDA checkpoint API (driver branches 570/575):
   - Checkpoint: `cuCheckpointProcessLock` → `cuCheckpointProcessCheckpoint`, which copies device memory, kernels, streams/contexts and mappings to host memory and releases the GPU. The host image is then captured by gVisor.
   - Restore: `cuCheckpointProcessRestore` → `cuCheckpointProcessUnlock`. Restore can happen on a different host with compatible GPU hardware.
   - Snapshots usually restore from the worker's local disk cache, falling back to distributed storage. [1][2]
5. **Volumes (weights).** Distributed write-once/read-many storage, "up to 2.5 GB/s" bandwidth, not guaranteed. Modal says weights perform about the same in a Volume as in the Image. [27][28]

**Published numbers**

| Workload | Before | After | Source |
|---|---|---|---|
| vLLM, Qwen2.5-0.5B-Instruct (GPU not stated) | 45 s | 5 s | [1] 2025-07-30 |
| NVIDIA Parakeet (NeMo) | ~20 s | as low as 2 s | [1] |
| ViT + torch.compile | 8.5 s (CPU snapshot only) | 2.25 s | [1] |
| Qwen3-0.6B bf16 (~1 GiB), vLLM, mean of 10k+ cold starts | 95.7 s | 13.8 s | [3] 2026-05-12 |
| Same model, SGLang | 83.7 s | 17.5 s | [3] |
| GPU snapshots, typical | ~300 s | ~50 s (4–10x) | [3] |
| Inference server boot overall | ~2,000 s | ~50 s (40x) | [3] |
| Reducto (document processing) | ~70 s | ~12 s | [3] |
| Mistral 3 models, median | almost 2 min | ~10 s | [29] [snippet] |
| Docs claim, init-heavy Functions | | 3–10x faster | [2] |

Production scale, Feb–Apr 2026: ~15M replicas restored from CPU+GPU snapshots and ~700K distinct GPU snapshots. [3]

**Limitations**
- GPU snapshots support **a single GPU only**, so they mostly serve models from a few GB to a few tens of GB. Multi-GPU NCCL programs can deadlock. [3][2]
- Requires driver branch 570/575. [1]
- A snapshot is invalidated by any change of GPU type or code. Each GPU type needs 2–3 snapshots; CPU-only Functions need about 6, because snapshots depend on host CPU flags such as `pclmulqdq`. Modal also recaptures snapshots after platform updates. [2][3]
- Snapshots **do not speed up loading weights from storage** and can add overhead. [2]
- torch.compile can break snapshot creation; `TORCHINDUCTOR_COMPILE_THREADS=1` fixes some cases. Inference engines need code changes, for example dropping the empty KV cache before the snapshot and recreating it after restore. [2][3]
- Random state captured before the snapshot is identical in every restored container. [2]

---

## Baseten

**Mechanisms**
1. **Baseten Delivery Network (BDN, weights).** Introduced 2026-03-19. [6]
   - At push time, weights are mirrored from the upstream source (HF, S3, GCS, R2, Baseten Training) into Baseten blob storage, with a content-hash manifest so identical files are stored once.
   - Three cache tiers: (1) node-local NVMe; (2) an in-cluster peer cache on a consistent hash ring, where each node pulls only its assigned chunks from origin and gets the rest from peers; (3) mirrored origin, fetched with parallel byte-range requests.
   - Single-flight downloads: at most one fetch per (node, content hash).
   - Eviction is LRU, with rate-limited background fills.
   - One chunk-transfer library also serves container images. [5][6]
2. **Image streaming (image).** For Truss-built images, the container starts once the startup-critical files arrive; the rest downloads during model load. Logs show "streaming-enabled image". [7]
3. **b10cache / torch.compile cache (init).** Persists files written at runtime, such as torch.compile artifacts, so new replicas reuse them. [7][30]
4. **Legacy `model_cache` (weights).** Pre-fetches weights in a Rust thread during imports; code calls `lazy_data_resolver.block_until_download_complete()` before using them. Now superseded by BDN. [8]
5. **min_replica** for a warm floor; Baseten suggests p99 startup time as the lead time when raising it ahead of spikes. [7]

**Published numbers**
- BDN: **2–3x faster** cold starts than unnamed "alternative solutions", for models from tens to hundreds of billions of parameters. [6]
- Weight download **>2 GB/s** onto H100 nodes; mirroring 1–5 GB/s; a Hugging Face download is typically 90 s and up to 10 min during a popular launch. [5]
- Burst example: 50 replicas of a 140 GB model across 20 nodes pull ~7 GB per node from origin, so origin traffic is 1x the model size instead of 50x. [5]
- Legacy cache: SDXL boots in "just under 10 seconds" with caching vs "a few minutes" without. [8]
- `import tensorrt_llm` alone takes 10–15 s. [8] [snippet]
- **No absolute LLM cold-start seconds are published.** The dashboard shows p50–p99 startup time by phase. [7]

**Limitations:** no process or GPU snapshot was found in Baseten docs. Beam's 2025 benchmark measured Baseten at 16–60 s [20], and Cerebrium claims to be 85% faster than Baseten cached cold starts [17]; both are competitor claims.

---

## Replicate

**Mechanisms and numbers**
- **Fine-tuned model fast boot (2023-09-06).** Fine-tunes of llama-2-7b/13b/70b (chat and base) and SDXL boot in **<1 s**, versus "a few minutes" before. The mechanism is not described; my inference, **[unverified]**, is a shared warm base model with LoRA or weight swapping. Applied only to new fine-tunes of those 7 models. [9]
- **torch.compile artifact cache (2025-09-08).** On start, a container reuses cached compile artifacts; on graceful shutdown it updates them. The cache is keyed by model version and stored "close to GPU nodes". [10]
  - flux-kontext-dev: ~120 s → ~60 s
  - prunaai/flux-schnell: ~150 s → ~70 s
  - flux.1-dev-lora: ~400 s → ~150 s (−62%)
- **Cog/pget:** a third-party skill doc mentions `pget` for parallel weight download. **[unverified]**; I found no Replicate primary page with numbers.
- **"Fast push" / pipelines:** no primary source with cold-start numbers found.

**Limitations:** Replicate publishes no general cold-boot SLA. Beam's 2025 benchmark measured "instant for public models, 60 s+ for custom" (competitor claim). [20]

---

## fal

**Mechanisms**
1. **Warm runners:** `keep_alive` (seconds a runner stays warm after its last request) and `min_concurrency` (a warm floor). Billing runs from `setup()` start to teardown. [11]
2. **Shared `/data` volume:** an account-wide disk. The first runner builds the FlashPack pack once and publishes it with a bulk copy and an atomic rename. [11]
3. **FlashPack (weights), open source:**
   - Flattens the state_dict into one contiguous byte stream plus a weight map.
   - Memory-maps the file and reads through a few ≤64 MB CPU buffers, each with its own CUDA stream, so disk reads and host-to-device copies overlap.
   - Rebuilds tensors as zero-copy views; no GPUDirect Storage needed.
   - Claimed 2–6x (also stated as 3–6x) faster than `load_state_dict` or accelerate. [12] 2025-10-24
4. **Compile cache (init):** `synchronized_inductor_cache` compiles kernels once per GPU type and syncs them to `/data`. A readiness marker is written atomically only after both the pack and the kernel cache exist. [11]

**Published numbers** (Wan2.1-T2V-1.3B, GPU-H100, measured 2026-08-12) [11]

| Boot | Total | Imports | Weights | Compile + warmup |
|---|---|---|---|---|
| Baseline | 275.3 s | 26.3 s | 46.1 s | 202.9 s |
| Optimized, first boot | 468.0 s | 54.6 s | 214.5 s | 198.8 s |
| Optimized, steady state | **96.5 s** | 11.0 s | **7.7 s** | 77.8 s |

- torch.compile is about three-quarters of a from-scratch boot.
- Steady-state spawn-to-healthy still ranged 115–267 s, which fal attributes to GPU allocation contention.

**Limitations**
- Compile caches don't transfer across GPU types, so the example pins H100.
- The first-boot cost repeats for each new account and each pack version.
- fal says a warm floor matters more than a faster cold start. [11]
- No process snapshot found.
- Serverless deploys need per-account approval. [31] [snippet]

---

## RunPod Serverless

**Mechanisms**
1. **FlashBoot (process kept resident, not serialized).** When a job finishes, the worker is frozen at the OS level with weights still in VRAM. A host daemon subscribed to Redis pub/sub runs `docker unpause` when a new job arrives, skipping image pull, container init and model load. [14] 2026-07-14
   - The 2026 vLLM post calls it a snapshot of worker state at scale-to-zero, scoped to a specific host and image; a restore hits only if the next worker lands on the same host. [15]
   - The model must be loaded before `runpod.serverless.start()`. [15]
2. **Cached models (weights).** Selecting a Hugging Face model places workers on hosts that already have it, at `/runpod-volume/huggingface-cache/hub/`. If no cached host is free, the worker waits for the download, and that download time isn't billed. [16]
3. **Network volumes:** persistent storage for weights and for `VLLM_CACHE_ROOT` (the compile cache). [15]
4. **Baking into the image:** puts weights and a pre-warmed compile cache on local NVMe; needs a build host with the target GPU architecture. [15]
5. **Active workers:** a warm floor at ~21% discount. [15]

**Published numbers**
- FlashBoot launch (Whisper, all models resident in VRAM, GPU not stated, 1 h window): min 563 ms, p90 <2 s, p95 <2.3 s, max 42 s. [13] 2023-06-17
- Current claims: "sub-200ms" [13 update note]; ~200 ms resume [14]. **Not benchmarked** in either post.
- Without FlashBoot: typically 30 s to 2+ min. A 7B model takes ~15 s from a network volume, or up to 2 min to download from Hugging Face. [14]
- vLLM, Qwen3-32B-FP8 (~32 GB), TP=2 on 2×H200 [15] 2026-08-20:
  - Baseline median 324 s; optimized median ~91 s (3.5x); first-ever boot ~284 s.
  - Weights: 32 GB from a network volume in ~21 s with prefetch.
  - torch.compile + CUDA graph capture: 2–4 min.
  - Image pull on an uncached host: 30–90 s.
- Cached models: "just a few seconds" even for large models; no specific measurement given. [16]

**Limitations**
- FlashBoot containers are evicted under capacity pressure, and the next request pays a full cold start. Priority FlashBoot (last to evict) requires the account team. [14]
- Hits depend on traffic volume and on landing on the same host. [13][15]
- One cached model per endpoint; all quantization variants in a repo download; private non-HF models are unsupported. [16]
- A network volume pins the endpoint to one datacenter. [15]
- RunPod says lazy container loading is planned, not shipped. [14]
- A third-party test **[unverified]** measured 7 s to 7 min wall-clock on a vLLM endpoint. [32]

---

## Cerebrium

**Mechanisms**
1. **Memory snapshots (process + GPU), opt-in.** A custom system on gVisor. [17] 2026-07-01
   - Checkpoint: pause all processes and GPU work, serialize CPU and GPU memory, upload.
   - Restore: download, rehydrate, repair network addresses and sockets, resume.
   - A per-host checkpoint service handles caching and eviction. A modified gVisor containerd shim defers sandbox start until the image is known, then chooses cold boot or restore.
   - S3 is the default and durable restore path; local NVMe is used when cached.
   - The post does not name the CUDA checkpoint API.
2. **Persistent storage (weights):** `/persistent-storage` with a per-region read cache; `/global-persistent-storage` avoids per-region copies. [18]
3. **Fast loaders:** Tensorizer (~2 GB/s directly to GPU; 30–50% shorter loads for 20B+ models) and FlashPack. [18]
4. **Warm capacity:** `min_replicas`, `scaling_buffer`, `cooldown`. [18]

**Published numbers**
- 9 GiB vLLM checkpoint on g5.12xlarge (A10G): full cold start ~50 s; restore **2.25 s from S3** and 9 s from local NVMe. [17]
  - Odd that NVMe is slower than S3; the post's numbers say so.
- Benchmark of 6 workloads × 100 cold starts on A10 and L40S [17]:
  - vs Cerebrium without snapshots: average −71%, up to −88% on vLLM.
  - vs Modal snapshots: average p0 restore ~21% lower.
  - vs Baseten cached cold starts: average 85% faster.
- Marketing claim: 2–4 s cold starts. [33] [snippet]; likely platform start, not a large-model load.

**Limitations**
- A checkpoint restores only on a matching GPU type, CPU architecture, machine type, driver/runtime and gVisor version.
- TCP connections and external IPs are lost; vLLM needed a loopback bind and spawn instead of fork.
- The checkpoint must be taken at an idle GPU point after warmup.
- A large KV cache inflates the checkpoint; vLLM sleep mode can drop it. A DeepSeek V4 FP8 checkpoint would be ~640 GB.
- The team reported a gVisor TCP race during checkpoints. [17]

---

## Beam (beam.cloud)

**Mechanisms**
- **beta9 runtime (open source, AGPL):** lazy-loads image layers from a distributed cache. [20]
- **Volumes** as the weights cache (`cache_dir`). [19][20]
- **`checkpoint_enabled=True`:** memory snapshot plus GPU checkpoint restore of initialized state with weights resident. Support "depends on the runtime and workload"; no list of supported workloads or GPUs is published. External connections must be re-established after restore. [19]
- **Warm capacity:** `keep_warm_seconds` (default 180 s) and `min_containers`. [19][20]

**Published numbers** (all self-reported) [20] 2026-09-29
- Cold boot 1–3 s; <1 s when the image is cached.
- Snapshot restore "up to 35x faster" than booting from scratch.
- Beam's 2025 benchmark (100 requests per provider):
  - Beam 1–3 s
  - RunPod 6–12 s
  - Cloud Run 20–30 s
  - Baseten 16–60 s
  - Replicate custom models 60 s+

**Limitations:** no GPU or model is named for the 1–3 s figure, and it likely excludes a large weight load. Beam's FAQ says self-hosted beta9 lacks some Beam Cloud features **[snippet]**.

---

## Together AI (dedicated endpoints)

**Mechanisms:** warm clusters; weights of stopped endpoints stay platform-side, so a restart skips the download. The rest of Together's guidance is to avoid cold starts: `min_replicas ≥ 1`, headroom, a wider `scale_down_window`. **No startup-acceleration technique is published.** [21]

**Published numbers** (1×H100, warm clusters) [21] 2026-07-31
- Qwen3.5-9B, create → READY: **86 s** (PullingImage ~30 s, Starting ~30 s).
- Custom fine-tune with fresh 18 GB weights: 145 s.
- READY → first token through routing: +26–40 s.
- Scale from 1 to 2 replicas: ~2.5 min.
- Restart from STOPPED: ~1–2 min.
- First-time provisioning "about 5 to 10 minutes", longer for larger models. [22] [snippet]
- Auto-stop default: 60 min idle. [22] [snippet]

---

## Fireworks AI (on-demand deployments)

All Fireworks items below are **[snippet]**:
- On-demand deployments scale to zero after 1 h without traffic.
- Requests to a scaled-to-zero deployment get an immediate **503** while it spins up; clients must retry.
- Deployments with min replicas = 0 are deleted after 7 days idle.
- Billing is per GPU-second, and startup time is not billed. [23]

**No published cold-start seconds and no published startup technique found.** The blog's "spin up in seconds" and the docs' "a few minutes" for initial creation describe different steps. [23][34] [snippet]

---

## Anyscale (Ray Serve / RayLLM)

**Mechanisms** [24] 2024-10-01
- The control plane is integrated with the Ray autoscaler; tuned machine image and boot sequence.
- Container images are converted on first use into a custom format, cached per region, and pulled by a custom client.
- **Streaming safetensors loader:** S3/cloud storage → chunked CPU buffers → GPU, with no full copy to local disk.
  - Older Anyscale Model Loader [25] 2023-10-11: 250+ threads, 8 MB buffers (~2 GB RAM), optional asynchronous disk cache.
  - Current API: `ray.anyscale.safetensors.torch.load_file`; requires Ray ≥ 2.36 and a single-file safetensors checkpoint; alpha. [26]

**Published numbers**
- KubeRay baseline, Llama-3-70B (~140 GB): 10–12 min total = node 1–1.5 min + image (~12 GB) 4–5 min + model 4–5 min. [24]
- Anyscale end-to-end replica scale-up on AWS, no local cache [24]:
  - **Mistral-7B, 1×A10G (g5.8xlarge): 75 s (4.3x)**
  - **Llama-70B, 4×L40S TP (g6e.12xlarge): 107 s (5.1x)**
- Image pull+start: up to 30x faster (6.2 GB Ray image), up to 14x (12.8 GB vLLM image). [24]
- Model load vs S3 CLI + safetensors: up to 2x (7B), up to 4.8x (70B). [24]
- Llama-2-70B (130 GB) on p4de.24xlarge: >20x faster load than HF transformers (~600 s baseline). ~95% of vLLM startup was model initialization. [25]

**Limitations:** no process or GPU snapshot found. Gains are AWS-measured. Fast loading is alpha/beta.

---

## Cross-platform observations

1. **Three families of technique.**
   - Keep capacity warm: Modal buffers, min replicas everywhere, RunPod active workers.
   - Make bytes arrive faster: lazy image FS, peer/tiered weight caches, streaming loaders.
   - Skip initialization by restoring state: gVisor or CRIU-style host snapshots plus the CUDA checkpoint API (Modal, Cerebrium, Beam), or RunPod's cheaper "pause and keep in VRAM".
2. **torch.compile and CUDA graph capture are often the largest single phase.** It was ~75% of the fal Wan boot and 2–4 min in the RunPod vLLM test. Every platform now caches compile artifacts (Replicate, Baseten b10cache, fal, RunPod `VLLM_CACHE_ROOT`), keyed by model, flags and GPU architecture.
3. **GPU snapshots are pinned** to GPU type, driver branch (Modal: 570/575), CPU features, gVisor version and code version. Modal supports a single GPU only, so large tensor-parallel LLMs are excluded. The best restore numbers are all for ≤9 GiB state.
4. **Large-model whole-replica numbers are ~90–110 s** at best: Anyscale Llama-70B 107 s; RunPod Qwen3-32B TP2 91 s; Together 9B 86 s (+26–40 s to first token). Sub-10 s published figures are all snapshot restores or resident-process resumes of small models.

---

## Sources

1. Modal, "GPU Memory Snapshots", 2025-07-30. https://modal.com/blog/gpu-mem-snapshots
2. Modal docs, Memory Snapshots. https://modal.com/docs/guide/memory-snapshots
3. Modal, "How we achieved truly serverless GPUs", 2026-05-12. https://modal.com/blog/truly-serverless-gpus
4. Modal, containers talk (lazy loading), 2024-09-08. https://modal.com/blog/jono-containers-talk
5. Baseten, "How the BDN makes cold starts fast", 2026-04-09 (updated 2026-11-02). https://www.baseten.co/blog/how-the-baseten-delivery-network-bdn-makes-cold-starts-fast/
6. Baseten, "Introducing the Baseten Delivery Network", 2026-03-19. https://www.baseten.co/blog/baseten-delivery-network-fast-cold-starts-big-models/
7. Baseten docs, Cold starts. https://docs.baseten.co/deployment/autoscaling/cold-starts
8. Baseten docs, Model cache (legacy). https://docs.baseten.co/truss/guides/model-cache
9. Replicate, "Fine-tuned models now boot in less than one second", 2023-09-06. https://replicate.com/blog/fine-tune-cold-boots
10. Replicate, "torch.compile caching", 2025-09-08. https://replicate.com/blog/torch-compile-caching
11. fal docs, Cut cold starts example (measured 2026-08-12). https://fal.ai/docs/examples/serverless/cut-cold-starts
12. fal, "Introducing FlashPack", 2025-10-24. https://blog.fal.ai/introducing-flashpack-lightning-fast-model-loading-for-pytorch
13. RunPod, "Introducing FlashBoot", 2023-06-17 (updated 2026-11-30). https://www.runpod.io/blog/introducing-flashboot-serverless-cold-start
14. RunPod, "Cold starts were never the real problem", 2026-07-14. https://www.runpod.io/blog/serverless-gpu-cold-starts-flashboot
15. RunPod, "Cut your vLLM cold starts from 5 minutes to 90 seconds", 2026-08-20. https://www.runpod.io/blog/cut-vllm-cold-starts-runpod-serverless
16. RunPod docs, Cached models. https://docs.runpod.io/serverless/endpoints/model-caching
17. Cerebrium, "Reducing GPU Cold Starts with Memory Snapshots", 2026-07-01. https://cerebrium.ai/blog/reducing-gpu-cold-starts-with-memory-snapshots-restoring-cuda-workloads-in-second
18. Cerebrium docs, Faster cold starts. https://cerebrium.ai/docs/performance/faster-cold-starts
19. Beam docs, Cold start. https://docs.beam.cloud/v2/topics/cold-start
20. Beam, "Fast Cold Starts for Serverless GPU Inference", 2026-09-29. https://www.beam.cloud/blog/cold-start-serverless-gpu-inference
21. Together AI, "Autoscaling endpoints for LLM inference", 2026-07-31. https://together.ai/blog/autoscaling-endpoints-for-llm-inference
22. Together docs, Dedicated endpoints quickstart/manage [snippet]. https://docs.together.ai/docs/dedicated-endpoints/quickstart ; https://docs.together.ai/docs/dedicated-endpoints/v1/manage
23. Fireworks docs, On-demand deployments [snippet]. https://docs.fireworks.ai/guides/ondemand-deployments
24. Anyscale, "Autoscaling Large AI Models up to 5.1x Faster", 2024-10-01. https://anyscale.com/blog/autoscale-large-ai-models-faster
25. Anyscale, "Loading Llama-2 70B 20x faster", 2023-10-11. https://www.anyscale.com/blog/loading-llama-2-70b-20x-faster-with-anyscale-endpoints
26. Anyscale docs, Fast loading. https://docs.anyscale.com/llms/serving/guides/fast_loading
27. Modal docs, Volumes (2.5 GB/s) [snippet]. https://modal.com/docs/guide/volumes
28. Modal docs, Storing model weights [snippet]. https://modal.com/docs/guide/model-weights
29. Modal, Mistral 3 post, 2025-12-02 [snippet]. https://modal.com/blog/mistral-3
30. Baseten docs, torch compile cache. https://docs.baseten.co/development/model/torch-compile-cache
31. fal docs, FlashPack [snippet]. https://fal.ai/docs/documentation/serverless/optimizations/flashpack
32. Third-party FlashBoot test [unverified]. https://dev.to/sergeyshmakov/how-runpod-flashboot-actually-works-4-request-test-49of
33. Cerebrium, Serverless computing overview [snippet]. https://cerebrium.ai/resources/serverless-computing
34. Fireworks, custom models / on-demand H100 blog [snippet]. https://fireworks.ai/blog/custom-models-h100s-on-demand-deployments
