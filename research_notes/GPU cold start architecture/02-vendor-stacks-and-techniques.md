# 02 - Vendor stacks and general techniques for GPU cold start

Research date: 2026-12-18. Read-only web research; no cloud resources created.
Every number below is quoted from the linked source. "Derived" means I computed it
from the source's own numbers. "UNVERIFIED" means I could not read the primary source
text (search snippet or secondary summary only). All vendor numbers are vendor-reported
and not independently reproduced.

---

## Summary table: most decision-relevant numbers

| Technique | Best published number | Setup | Source date |
|---|---|---|---|
| NVIDIA Snapshot (CRIU + cuda-checkpoint) restore | 3.59 s to 42.69 s restore vs 87 s to 1,110 s cold start (8.1x to 35.9x) | B200, driver 615.71.09, VAST NFS, 1.5 GB to 913 GB weights, TP1 to TEP8 | 2026-11-10 |
| Dynamo Snapshot + optimized CRIU | gpt-oss-120b CRIU restore 119 s (upstream) -> 15 s (AIO + parallel memfd); <5 s with weights striped over 8 local NVMe (PoC) | single GPU, experimental | 2026-05-27 |
| CRIUgpu (academic, CRIU 4.0) | Llama 3.1 8B restore 38.8 s (H100), 98.9 s (A100); snapshot 55.9 GB | single GPU, driver 565.57.01 | 2025-02-23 |
| Modal GPU memory snapshot | Qwen2.5-0.5B vLLM 45 s -> 5 s; Ministral 3B ~118 s -> ~12 s | vLLM sleep mode + snapshot | 2025-07-30 / 2025-12-02 |
| Foundry (CUDA graph materialization) | Qwen3-235B-A22B init 10 min -> 3.9 s | paper, hardware not in abstract | 2026-04-08 |
| ModelExpress P2P (GPU->GPU RDMA via NIXL) | 806 GiB DeepSeek-V4-Pro: weights + kernel cache <10 s; total startup 8 min -> 1 min 44 s | 8x B200, CX-7, vLLM, TP=8 | 2026-07-24 |
| Run:ai Model Streamer from S3 (tuned) | 203 GiB in ~25 s (derived ~8 GiB/s); 67 GiB in 12 s (derived ~5.6 GiB/s) | p5.48xlarge, 4 GiB chunks, timeout+retry | 2026-09-01 |
| Run:ai Model Streamer from S3 (2024 era) | 15 GB in 4.88 s (derived ~3 GB/s) | g5.12xlarge, concurrency 32 | 2025-09-16 |
| GDS + fastsafetensors on FSx Lustre | Llama 3.1 405B FP8 408 GB in 6.4 s (derived ~64 GB/s per node); BF16 812 GB in 10.4 s | P5en 8x H200, 94 GiB/s FS, pre-sharded | 2026-06-01 |
| fastsafetensors (IBM) | 4.8x to 7.5x vs safetensors; up to 26.4 GB/s (Llama-70B, 4 GPU, GDS) | paper + package docs | 2025-05 |
| SageMaker Fast Model Loader | Llama 3.1 70B load in ~1 min on p4d (15x vs HF download + load; 5x vs vLLM S3 download) | pre-sharded 8 MB chunks | 2024-12 |
| SOCI parallel pull | 10.78 GB vLLM DLC image: 1m52.9s -> 45.1s | m6i.8xlarge, EKS | 2025-08-27 |
| GKE secondary boot disk | up to 29x faster load for a 16 GB image vs registry pull | GKE | (blog, date not read) |
| GKE image streaming | Triton 5.4 GB image end-to-end startup 191 s -> 30 s | GKE | (blog, date not read) |
| Cloud Run GPU | ~5 s infra provisioning; 1-2 s image streaming; 5-15 s engine init; Ollama end-to-end 11-35 s | L4 | 2024 launch / 2026-05-28 guide |
| BlitzScale (RDMA/NVLink multicast) | Llama3-8B to 8 GPUs over NVLink ~120 ms vs 12.8 s from 10 Gbps SSD; 24B scale-out ~1.2 s | A800/A100, 100 Gbps RDMA | OSDI'25 |
| lambdaScale | Llama-13B scaled to 8 nodes in <1 s | RDMA, paper v1 | 2025-02 |
| ServerlessLLM | loading 3.6x to 8.2x faster than safetensors/PyTorch; end-to-end latency 10x to 200x | A5000, 12 GB/s RAID0 NVMe | OSDI'24 |

---

## (a) Vendor stacks

### NVIDIA Dynamo: ModelExpress (MX)

- URL: https://developer.nvidia.com/blog/modelexpress-distributing-model-artifacts-at-the-speed-of-light/ (2026-07-24); docs https://docs.nvidia.com/dynamo/dev/kubernetes-deployment/model-loading/model-express
- Mechanism: weight-source priority chain: (1) P2P RDMA GPU->GPU from a serving peer via NIXL; (2) Run:ai ModelStreamer from object store (CPU staging buffer, no local disk); (3) GPUDirect Storage from local files; (4) default host-staged POSIX loader. A Model Cache Service downloads a checkpoint once per cluster. An Artifact Transfer API moves compiled kernel caches (Triton, DeepGEMM, TileLang, CuTe DSL, FlashInfer) between replicas over NIXL CPU-to-CPU RDMA. Registration by `cudaMalloc` pool instead of per tensor cuts registrations by 80-99%. Peer discovery: Redis, Kubernetes CRDs, or k8s-service. Operator injects `MODEL_EXPRESS_URL`.
- Numbers: DeepSeek-V4-Pro, 806 GiB, 8x B200 with ConnectX-7, vLLM 0.23.0, TP=8: P2P weight + kernel cache transfer under 10 s; total startup 1 min 44 s with MX vs 8 min before. Per-path times are only in charts (not extracted).
- Constraints: peers must match `mx_source_id` (model + runtime settings that determine tensor layout, i.e. same TP/quantization layout). Kernel artifacts need matching model, software stack and GPU architecture. P2P needs an RDMA fabric (InfiniBand, RoCE, NVLink, EFA cited). Partial-failure after weights start landing forces re-init.

### NVIDIA Dynamo / NVIDIA Snapshot (GPU checkpoint/restore)

- URLs: https://developer.nvidia.com/blog/nvidia-dynamo-snapshot-fast-startup-for-inference-workloads-on-kubernetes/ (2026-05-27, experimental); https://developer.nvidia.com/blog/start-and-restore-gpu-workloads-in-seconds-with-nvidia-snapshot (2026-11-10, open source at github.com/ai-dynamo/snapshot)
- Mechanism: privileged `snapshot-agent` DaemonSet; `cuda-checkpoint` moves GPU state to host memory, CRIU dumps the process tree to shared storage; restore into a placeholder pod, overlay FS restore, CRIU restore, CUDA restore, wake/remap. KV cache is allocated through CUDA VMM and unmapped before checkpoint (vLLM `sleep()/wake_up()`, SGLang `torch_memory_saver`). Kubernetes CRs: `PodSnapshot`, `SnapshotJob`, `nvidia.com/restore-from` annotation. GPU Memory Service (GMS) moves weights out of the CRIU image so they can be restored concurrently via GDS or NVLink/RDMA.
- Numbers (Nov 2026, B200, driver 615.71.09, VAST NFS, vLLM 0.31.0 / SGLang 0.5.21 / TRT-LLM 1.3.0, models Qwen3-0.6B ... DeepSeek-V4-Pro-NVFP4, 1.50-913.09 GB weights):
  - restore 3.59 s to 42.69 s; cold start 87.08 s to 1,110.65 s; speedup 8.10x to 35.87x
  - checkpoint creation 15.30 s to 327.20 s; checkpoint size 8.04 GB to 1,039.09 GB
  - 8-GPU MoE: GPU-state restore 18-29 s, CRIU restore 4.2-10.8 s
  - checkpoint + restore < one cold start in every config
- Numbers (May 2026, CRIU restore times):
  - Qwen3-0.6B 6.2 GiB: upstream 6.8 s -> AIO 2.9 s -> AIO + parallel memfd 2.4 s (SOL 0.95 s)
  - Qwen3-8B 26 GiB: 24 s -> 11 s -> 4.7 s (SOL 1.8 s)
  - gpt-oss-120b 129 GiB: 119 s -> 54 s -> 15 s (SOL 11 s)
  - Qwen3-0.6B checkpoint ~190 GiB -> ~6 GiB after KV cache release
  - GMS: gpt-oss-120b CRIU image 129 -> 6.7 GiB plus 74 GiB weight artifact; PoC striping over 8 local NVMe restores gpt-oss-120b in <5 s (claimed 21x)
  - Upstream CRIU restore was slower than cold start for larger models; the AIO/memfd patches were pending upstream merge in May 2026.
- Constraints (stated): restore target must have the **same GPU model and same driver version**; multi-GPU checkpoints span ranks on a **single node** only (Nov 2026; May 2026 release was single-GPU only); established TCP connections, RDMA registrations and NIC state cannot be checkpointed (why multi-node is deferred); requires privileged DaemonSet and `runc`; image pull and node provisioning are outside the measured restore path; GMS path gated on a pending CUDA driver patch (May 2026). `O_DIRECT` missing on some NFS reduces AIO gains.

### NVIDIA NIM

- URLs: https://docs.nvidia.com/nim/large-language-models/latest/profiles.html.md ; https://docs.nvidia.com/nim/large-language-models/2.1.4/deployment/model-profiles-and-selection.html ; https://docs.nvidia.com/nim-operator/1.0.0/cache.html
- Mechanism: "optimized" profiles download **prebuilt TensorRT-LLM engines** tuned per GPU (keyed by GPU device, VRAM, TP/PP, precision, latency vs throughput). "Generic" profiles (`local_build` or `vllm` in name) run on any GPU with enough memory. Automatic selection filters by hardware and estimated memory; latency profiles preferred. `NIM_MODEL_PROFILE` pins a profile (ID can change across image versions). NIM Operator runs a job that pre-caches chosen profiles into a PVC (disables auto selection).
- Numbers: no published startup-time numbers found. Benefit (no engine build at start) is inferred, UNVERIFIED as a measured number.
- Constraint: prebuilt engines are GPU-SKU specific; unsupported GPU falls back to generic/non-optimized profile.

### NVIDIA Run:ai Model Streamer

- URLs: https://developer.nvidia.com/blog/reducing-cold-start-latency-for-llm-inference-with-nvidia-runai-model-streamer (2025-09-16); https://aws.amazon.com/blogs/containers/fast-model-loading-for-ai-inference-on-amazon-eks (2026-09-01); https://devblogs.microsoft.com/azure-sdk/eliminate-llm-cold-starts-load-models-up-to-6x-faster-with-azure-blob-storage-and-runai-model-streamer/ (2026-05-19, from search snippet)
- Mechanism: C++ backend, many threads read tensors (large tensors split) into a CPU buffer, overlapping storage reads with PCIe H2D copies. Reads safetensors directly (no conversion). Supports S3, GCS, Azure Blob, local FS. Integrated in vLLM and SGLang.
- Numbers, NVIDIA (Llama 3 8B, ~15 GB, g5.12xlarge 1x A10G, vLLM 0.5.5, streamer 0.6.0):
  - GP3 (1,000 MiB/s): safetensors 47.99 s; streamer c=16 14.34 s; tensorizer best ~16.1 s; vLLM ready 66.13 s -> 35.08 s
  - IO2 (4,000 MiB/s): safetensors 47 s; streamer c=8 7.53 s; tensorizer 10.36 s; vLLM ready 62.69 s -> 28.28 s
  - S3: streamer c=32 4.88 s (derived ~3 GB/s); tensorizer best 37.36 s; vLLM ready 23.18 s
  - plateau ~1 GiB/s on GP3, ~2 GiB/s on IO2
- Numbers, AWS EKS (p5.48xlarge, Sep 2026):
  - default streamer: 60-200 GiB takes 80-460 s
  - Qwen3.6-35B-A3B 67 GiB TP=2: weights 29 s -> 12 s after tuning (derived ~5.6 GiB/s); torch.compile 53 s -> 4 s with compile cache; total 82 s -> 16 s
  - Llama-4-Scout 203 GiB TP=4: weights 423 s -> 25 s after tuning (derived ~8.1 GiB/s); total 457 s -> 32 s with compile cache
  - Tuning: 4 GiB chunk (= shard size) with concurrency 17 best; 8 GiB chunk regressed 56%; aggressive timeout + retry for slow S3 requests
  - Finding: stock streamer had only 1-2 of 64 connections active; submitting all ranges at once gave 33-39 Gbps vs 5.96 Gbps serial on a 40 Gbps NIC
  - TP>1 on PCIe (no NVLink): distributed mode NCCL broadcast took 35 s for 61 GiB (1.73 GiB/s), 73% of load time at TP=4
  - Bottleneck flips: <~100 GiB torch.compile dominates; >~100 GiB weight loading dominates
  - S3 prefix warmup: repeat pulls from same prefix get faster
- Numbers, Azure Blob (Llama 3.1 8B 14.99 GiB, ND96isr H100 v5): 3.61 s vs 15.48 s default vLLM loader (~4.3x). From search snippet, UNVERIFIED against page text.

### AWS SageMaker: Fast Model Loader and container caching

- URLs: https://aws.amazon.com/blogs/machine-learning/introducing-fast-model-loader-in-sagemaker-inference-accelerate-autoscaling-for-your-large-language-models-llms-part-1 (re:Invent 2024, 2024-12); https://aws.amazon.com/blogs/machine-learning/supercharge-your-auto-scaling-for-generative-ai-inference-introducing-container-caching-in-sagemaker-inference ; https://aws.amazon.com/about-aws/whats-new/2026/06/sagemakerai-inf-scale-out-time
- Mechanism: streams weights S3 -> GPU with no disk/host accumulation; pre-sharding done once offline for a given TP strategy; weights stored in uniform **8 MB chunks** for out-of-order parallel range reads; LMI container v13+.
- Numbers (Llama 3.1 70B, ml.p4d.24xlarge): load in ~1 min; baselines HF download 602 s + vLLM load 138 s (15x, 93.24%), vLLM S3 download 127 s + load 138 s (5x, 81.13%). End-to-end scaling (with container caching): 407 s -> 334.6 s with CUDA graphs (21.64%), 379 s -> 306 s without (19.26%). So weight load is only ~1/5 of scale-out once other steps remain.
- Container caching: Qwen3-8B example ECR image pull step 333 s before caching (snippet); 2026-06 announcement "up to half" scale-out time / up to 2x faster on new instances (snippet). Exact Llama 70B container-caching numbers not extracted, UNVERIFIED.
- Constraints: pre-sharded artifact is tied to the TP layout; FP16 vLLM-compatible models.

### Google Cloud Run GPU

- URLs: https://cloud.google.com/blog/products/application-development/run-your-ai-inference-applications-on-cloud-run-with-nvidia-gpus (2024 launch); https://cloud.google.com/blog/ja/topics/developers-practitioners/a-guide-to-ai-cold-starts-on-cloud-run/ (English original 2026-05-28)
- Numbers: L4 instance with drivers preinstalled starts in ~5 s. Ollama end-to-end (scale-from-zero to first token): 11-35 s across gemma:2b (11-17 s), gemma2:9b (25-30 s), Llama models (launch post, snippet). 2026 guide phases: infra ~5 s; block-level image streaming 1-2 s ("a 15 GB CUDA image starts about as fast as a small Node.js app"); engine init 5-15 s; model load not quantified.
- Techniques: model in image recommended under ~10 GB; above that use GCS parallel download (`gcloud storage cp`); GCS FUSE is easiest but does not parallelize; startup CPU boost; Direct VPC egress; idle instances stay warm 15 min; vLLM `enforce_eager=True` gave Elastic sub-1-minute cold starts.

### GKE image streaming and secondary boot disks

- URLs: https://cloud.google.com/blog/products/containers-kubernetes/introducing-container-image-streaming-in-gke ; https://cloud.google.com/blog/products/containers-kubernetes/tips-and-tricks-to-reduce-cold-start-latency-on-gke ; https://cloud.google.com/blog/products/containers-kubernetes/improve-data-loading-times-for-ml-inference-apps-on-gke ; https://docs.cloud.google.com/kubernetes-engine/docs/how-to/data-container-image-preloading
- Image streaming: claim pull from "several minutes" to "a couple of seconds" regardless of size; Triton 5.4 GB image end-to-end startup 191 s -> 30 s. Requires Artifact Registry; zstd layers incompatible; prefetch improvements automatic on 1.32.1-gke.1729000+ (2025-08 post). Numbers from search snippets, page dates not read.
- Secondary boot disks: PD built from disk image (via `gke-disk-image-builder`) preloaded with unpacked image snapshots and/or data; containerd plugin reads from it. Up to 29x faster for a 16 GB image vs registry pull. Constraint: disk image tied to node pool, model/image update = new disk + new node pool; COS + containerd required.

---

## (b) General techniques

### Lazy and parallel container image pulls

**AWS SOCI (Seekable OCI)**
- URLs: https://aws.amazon.com/blogs/containers/introducing-seekable-oci-parallel-pull-mode-for-amazon-eks (2025-08-27); https://aws.amazon.com/blogs/containers/improving-amazon-ecs-deployment-consistency-with-soci-index-manifest-v2 ; https://aws.amazon.com/about-aws/whats-new/2025/07/aws-fargate-soci-index-manifest-v2-deployment-consistency ; https://engineering.grab.com/docker-lazy-loading
- Lazy mode: zTOC index enables range-request lazy loading. Index Manifest v2 (2025-07) binds the index to the image manifest so a deployment does not mix lazy and full-pull tasks; v2 is default on ECS/Fargate; v1 users must rebuild and repush.
- Parallel pull mode (not lazy): concurrent HTTP range requests per layer + parallel unpacking across layers. Built into recent EKS AL2023 (FastImagePull feature gate) and Bottlerocket AMIs.
- Numbers: vLLM DLC image 10,778,400,361 bytes on m6i.8xlarge: default containerd 1m52.876s -> parallel pull 45.121s (~60% less). Image pull/prep is >75% of startup for new workloads (AWS). Recommended ECR config: `max_concurrent_downloads_per_image` 10-20, chunk 16 MB, `max_concurrent_unpacks_per_image` ~10. Costs more CPU, network and disk.
- Grab Airflow test: overlayFS and SOCI both 5.0 s startup, eStargz 25.0 s (lazy pull can move cost into app start).
- arXiv:2607.06868 (snippet only, UNVERIFIED): 9.3x for a 2.5 GB image; lazy wins below ~80% access density, full parallel pull above.

**eStargz / stargz-snapshotter**
- URLs: https://github.com/containerd/stargz-snapshotter/blob/main/docs/overview.md ; https://docs.oracle.com/en/learn/oke-lazy-container-image-loading/index.html
- Numbers: pulls are 76% of container start time but only 6.4% of data is read (FAST'16 Slacker, cited by project). Oracle OKE: pod init ~4 min -> 33 s (87%) (snippet). Grab: eStargz slower app start than SOCI/overlayfs in their test.

**Nydus / Dragonfly**
- URLs: https://www.cncf.io/blog/2026/04/06/peer-to-peer-acceleration-for-ai-model-distribution-with-dragonfly/ ; https://www.cncf.io/blog/2026/06/30/dragonfly-v2-5-0-is-released/ ; https://d7y.io/blog/2026/03/11/p2p-accelerated-ai-model-downloads-native-hugging-face-and-modelscope-protocols-in-dragonfly
- Mechanism: Dragonfly P2P (seed peer fetches once, pieces shared over mesh); v2.5.0 adds native `hf://` and ModelScope in `dfget`; Nydus is a lazy image format with prefetch, integrated with Dragonfly.
- Numbers: only a modeled 200-node scenario (26 TB origin traffic -> ~130 GB, 99.5% less), not a measurement. No measured Nydus pull speedup found. Kraken (Uber P2P registry) not researched for numbers.

### GPU checkpoint/restore

**cuda-checkpoint (NVIDIA)**
- URL: https://github.com/NVIDIA/cuda-checkpoint (utility help shows 570.86.10; read 2026-12-18)
- Mechanism: `--toggle` locks CUDA driver APIs, waits for submitted work, copies device memory to host, releases GPU; CRIU then dumps the process. Restore: CRIU restores, toggle reacquires GPUs and copies memory back **to original virtual addresses**, restores streams/contexts.
- Driver feature matrix: 550+ basic; 570 NVML support and CRIU 4.0 plugin integration; 575 (some) partial container passthrough; **580 GPU migration**; 595 ARM; 610 `cuIpcGetMemHandle` IPC via job files.
- Not supported: UVM (managed memory), IPC via `cuMemExportToShareableHandle()`; errors during checkpoint leave process in bad state.
- llmux community notes (UNVERIFIED, hobbyist): on driver 580+ the CRIU CUDA plugin should drive cuda-checkpoint (manual toggle before dump can break restore); observed restores ~12 s and 35-38 s. https://docs.rs/crate/llmux/0.7.3/source/LOG.md

**CRIUgpu (CRIU 4.0 CUDA/AMD plugins)**
- URL: https://arxiv.org/html/2502.16631v1 (2025-02-23)
- Numbers (single GPU, driver 565.57.01): Llama 3.1 8B (54 GB GPU mem) checkpoint 77.4 s / restore 38.8 s on H100, 146.4 s / 98.9 s on A100; GPT2-XL 88.8 / 43.4 s (H100), 130.8 / 145.1 s (A100). Snapshot ~97% GPU memory (55.89 GB). No steady-state overhead (no API interception).
- Constraints: NVIDIA restore must be on **same GPU type and same GPU order**; NCCL not supported by cuda-checkpoint at time of writing; lock timeout 10 s default. Restore time scales with GPU memory used and CPU-GPU bandwidth, so free KV cache before dump.

**Modal GPU memory snapshots**
- URLs: https://modal.com/blog/gpu-mem-snapshots (2025-07-30); https://modal.com/blog/mistral-3 (2025-12-02); https://modal.com/docs/examples/vllm_snapshot
- Numbers: Qwen2.5-0.5B vLLM 45 s -> 5 s; Parakeet ~20 s -> 2 s; Ministral 3B ~118 s -> ~12 s median. Requires vLLM sleep mode before snapshot. Alpha/experimental.

**Research on engine-init cold start (CUDA graphs, KV init)**
- Medusa, ASPLOS 2025, DOI 10.1145/3669940.3707285: offline materialization of CUDA graphs and KV-cache init profiling; patch-based graph restore. Numbers not read (full text not retrieved), UNVERIFIED.
- Foundry, arXiv:2604.06664 (2026-04-08): template-based CUDA graph context materialization with deterministic memory layout; capture on one GPU, patch rank-specific comm state; Qwen3-235B-A22B init 10 min -> 3.9 s, up to 99% cold-start reduction (authors' claim).
- Also noted (not read): Tangram arXiv:2512.01357 (GPU memory reuse), PhOSv1 arXiv:2610.39999 (model sleeping with GPU-context dedup).

### Weight streaming formats and loaders

- **safetensors** (baseline): mmap + copy. ServerlessLLM measured ~112K page faults loading LLaMA-2-7B cold; PyTorch pickle ~2x slower than safetensors.
- **fastsafetensors (IBM)**: https://arxiv.org/html/2505.23072v1 (2025-05). Batched reads straight to GPU (GDS via cuFile, or POSIX fallback), tensor reconstruction on GPU. 4.8x-7.5x vs safetensors on Llama 7B/13B/70B, Falcon 40B, Bloom 176B. Up to 26.4 GB/s (Llama-70B, 4 GPUs, GDS, package docs); vLLM Llama-2-13B on 4x L40S startup 12.39 s -> 4.74 s (package docs). GDS degraded cross-NUMA.
- **GDS on FSx Lustre**: https://aws.amazon.com/blogs/machine-learning/accelerate-llm-model-loading-and-increase-context-windows-with-gpudirect-on-amazon-fsx-for-lustre-and-turboquant/ (2026-06-01). P5en 8x H200, Persistent_2 EFA FS 96 TiB / 20 OSTs ~94 GiB/s. Pre-sharded per-rank files, one large GDS read per GPU via fastsafetensors. Llama 3.1 405B: standard vLLM ~18 min; pre-sharded CPU path ~2 min; GDS BF16 812 GB 10.4 s; GDS FP8 408 GB 6.4 s. 70B-class: 141 GB BF16 2.17 s, 72 GB FP8 1.28 s. GDS times are storage->GPU only (exclude engine init). Benefit is mainly for TP>1 models.
- **CoreWeave tensorizer**: https://github.com/coreweave/tensorizer . GPT-J 20 GB at ~5 GB/s on 40GbE (README, TCP stack bound). Requires conversion to its format. In NVIDIA's 2025 test it lost to Run:ai streamer on S3 (37.4 s vs 4.9 s for 15 GB).
- **GPUDirect Storage generally**: requires NVMe/parallel FS with GDS support and correct NUMA/PCIe locality; MX and fastsafetensors detect and fall back.

### Peer-to-peer and multicast weight distribution

- **ModelExpress P2P** (above): GPU->GPU RDMA via NIXL, 806 GiB in <10 s incl. kernel cache.
- **Runway NCCLBack**: https://runway.com/news/60x-faster-cold-starts-treating-peer-gpus-as-weight-servers (2026-05-04). One worker downloads; later workers get tensors by NCCL broadcast from an already-loaded peer over IB/RoCE (200-400 Gbps) vs 2-10 Gbps storage download. Redis discovery, consensus vote, sampled hashes (100 elements/param) for integrity, timeouts on NCCL. "Minutes" -> "seconds"; 347 TB/day transfer and 6,500 inference-minutes/day saved. No per-model before/after numbers. Constraints: hash must include device mesh layout and post-quantization state; one-to-one only.
- **BlitzScale (OSDI'25)**: https://arxiv.org/html/2412.17246v2 . Multicast over GPU compute network (RDMA + NVLink), O(1) host cache, layer-level live scaling (serve before load finishes). Llama3-8B load from 10 Gbps SSD 12.8 s vs NVLink broadcast to 8 GPUs ~120 ms; 24B scale-out to 6 prefill instances ~1.2 s vs ~2.0 s from host cache; 72B in 500 ms needs ~576 Gbps per GPU. Up to 94% lower tail latency vs ServerlessLLM; host-cache miss rate 20-46% in their ServerlessLLM measurements. Needs at least one GPU or host copy in-cluster, RDMA.
- **lambdaScale / FaaScale**: https://arxiv.org/html/2502.09922 (v1 2025-02, v3 2026-03; presented MLSys 2026 as FaaScale). Binomial-pipeline RDMA multicast + execute-while-load pipelined inference. Llama-13B to 8 nodes in <1 s (1.5x faster than NCCL); up to 5x tail latency, 31.3% cost reduction.
- **ServerlessLLM (OSDI'24)**: https://arxiv.org/html/2401.14351v2 . Loading-optimized checkpoint format (sequential chunks, direct tensor addressing), pinned-memory chunk pool, direct I/O, per-tier I/O threads, multi-tier DRAM/SSD/remote, locality-aware scheduling with token-based live migration. 8x A5000, RAID0 NVMe 12 GB/s: 3.6x (OPT-2.7B vs safetensors) to 8.2x (LLaMA-2-70B vs PyTorch); saturates RAID0 NVMe with 4 CPU cores, 16 MB chunks. End-to-end: OPT-6.7B 0.8 s vs Ray Serve 12.1 s; OPT-30B 7.5 s vs 213 s.
- **Baseten Delivery Network (BDN)**: https://www.baseten.co/blog/how-the-baseten-delivery-network-bdn-makes-cold-starts-fast/ . Tiered weight cache mirrored at first deploy; claims 2-3x faster cold starts (snippet, UNVERIFIED). No P2P design found.
- **Dragonfly** (above): P2P for images and HF models, no measured GPU numbers.

---

## Constraints checklist (cross-cutting)

1. Checkpoint/restore artifacts are pinned to: same GPU model, same driver version (NVIDIA Snapshot), same GPU type and order (CRIUgpu), single node, same engine build/CUDA stack. Virtual addresses are restored to the original values. NCCL / RDMA / TCP state is not checkpointable (multi-node deferred). UVM unsupported. Driver 580+ needed for migration features, 610+ for legacy CUDA IPC.
2. Free the KV cache before checkpoint (VMM unmap / vLLM sleep) or snapshot size explodes (190 GiB -> 6 GiB example).
3. Snapshot restore speed is storage-bound: upstream CRIU can be slower than cold start for >100 GiB; needs AIO/O_DIRECT, parallel restore, or splitting weights out to GDS/NVMe/peer.
4. Pre-sharded weight artifacts (SageMaker, FSx GDS, MX source id) are pinned to the TP/quantization layout.
5. Kernel/compile caches (torch.compile, Triton, FlashInfer autotune, CUDA graphs) are pinned to model + software stack + GPU architecture; they were ~53 s of an 82 s start in AWS's 67 GiB test and 4-6 s when cached.
6. Lazy image pulls help only when startup reads a small fraction of the image; parallel full pull wins when most of the image is read (CUDA/PyTorch-heavy images).
7. P2P needs RDMA fabric and layout-matched peers plus integrity checks (NCCL does not verify data).

## Open / unverified items

- Medusa numeric results (paper text not read).
- SageMaker container caching Llama 3.1 70B exact numbers.
- GKE blog post dates; Cloud Run 11-35 s numbers came from search snippet of the 2024 launch post.
- arXiv:2607.06868 SOCI study (9.3x) not read.
- Azure Blob streamer numbers from search snippet only.
- Nydus/Dragonfly measured GPU-image speedups: none found.
