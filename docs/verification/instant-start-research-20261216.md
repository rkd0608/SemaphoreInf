# Instant Start research note, 2026-12-16

Desk research for [Plan 37](../plan/37-instant-start.md). Two web research passes ran on
2026-12-16: one on GPU-path techniques, one on vendor architectures. Every number is the
source's own claim; none was reproduced by Semafore. Most vendor figures are self-measured with
different boundaries. No hardware, paid run or qualification claim follows from this note.

## GPU checkpoint/restore

| Item | Claim | Source (date) |
|---|---|---|
| NVIDIA Snapshot, open source | Restores 3.6–42.7 s, 8–36× vs cold; Qwen3-14B vLLM TP1 122.8 → 5.7 s (37.7 GB); gpt-oss-120b 172.8 → 10.1 s; 8-GPU 29–43 s; B200, driver 615.71.09; same GPU model and driver; MIG disabled | https://developer.nvidia.com/blog/start-and-restore-gpu-workloads-in-seconds-with-nvidia-snapshot/ (2026-11-10); https://github.com/ai-dynamo/snapshot |
| Dynamo Snapshot restore I/O | Qwen3-8B 26 GiB image: CRIU 24 s → 4.7 s with AIO + parallel memfd (SOL 1.8 s); KV unmap 190 GiB → 6 GiB; weights split out + 8-NVMe striping restores gpt-oss-120b < 5 s; not upstream yet | https://developer.nvidia.com/blog/nvidia-dynamo-snapshot-fast-startup-for-inference-workloads-on-kubernetes/ (2026-05-27) |
| `cuda-checkpoint` driver ladder | 550 base; 570 CRIU 4 process trees; 580 restore onto another GPU of the same model; 610 CUDA IPC; unsupported: UVM, exported shareable memory; failure leaves the process broken | https://github.com/NVIDIA/cuda-checkpoint (undated README) |
| gVisor GPU C/R | Official `runsc checkpoint --cuda-checkpoint-path`; lazy page loading 5.1 → 0.94 s on a 2 GiB app; not on arm64 | https://gvisor.dev/blog/2026/11/12/checkpoint-restore/ (2026-11-12) |
| gVisor single-GPU reliability | 1,000 restores, 0 failures, p50 0.31 s, p99 0.42 s on driver 580.105.08; TP 2/4/8 vLLM with a shim on 610 | https://github.com/google/gvisor/issues/16724 (2026-10-30/11-02) |
| Multi-GPU hang | Xid 31 with NCCL SHM/P2P on 580 and 615, B200 | https://github.com/ai-dynamo/snapshot/issues/857 |
| CRI-O restore | Container-level restore dropped for security reasons | https://www.cncf.io/blog/2026/12/04/cri-o-ended-support-for-container-level-restore/ (2026-12-04) |
| Kubernetes | Kubelet checkpoint beta since 1.30, no native restore; pod-level KEP-5823 in design | https://github.com/kubernetes/enhancements/tree/master/keps/sig-node/5823-pod-level-checkpoint-restore |

## Vendors

| Vendor | Mechanism and claim | Source (date) |
|---|---|---|
| Modal | Warm GPU buffer (GLOP LP, Xid monitor, weekly dcgmi diag); ImageFS (libfuse, metadata index ≤ 100 ms, page cache → SSD ~4 GiB/s → AZ cache ~10 GiB/s → CDN → blob, no gzip); gVisor checkpoint + cuda-checkpoint; Qwen3-0.6B vLLM 95.7 → 13.8 s mean, SGLang 83.7 → 17.5 s over > 10k starts incl. queueing; ~15M restores Feb–Apr 2026; single GPU only; customer opt-in flags | https://modal.com/blog/truly-serverless-gpus (2026-05-12); https://modal.com/blog/gpu-mem-snapshots (2025-07-30) |
| Modal, independent | Qwen3.6-27B AWQ (19 GB) on L40S: 57 s cold TTFT with snapshot, 106 s on fallback | https://ericmjl.github.io/blog/2026/7/1/ollama-vllm-sglang-on-modal/ (2026-07) |
| Modal, independent | 27B FP8 A100: 460 → ~70 s; engine init 71% of time, weights 12 s | https://logeshumapathi.com/blog/2026/05/17/vllm-serverless.html (2026-05-17) |
| Cerebrium | Modified gVisor shim, checkpoints in S3 + NVMe cache; vLLM ~9 GiB: ~50 → 2.25 s (S3) / 9 s (NVMe); lazy images with 1 MB zstd chunks, FUSE or EROFS | https://cerebrium.ai/blog/reducing-gpu-cold-starts-with-memory-snapshots-restoring-cuda-workloads-in-second (2026-07-01); https://cerebrium.ai/blog/rethinking-container-image-distribution-to-eliminate-cold-starts (2026-03-08) |
| Baseten | BDN: content-hashed weights at push, CSI driver node NVMe → peer cache ring → origin, single-flight, > 2 GB/s on H100; per-phase p50–p99; no public GPU snapshot | https://www.baseten.co/blog/how-the-baseten-delivery-network-bdn-makes-cold-starts-fast/ (2026-04-09, updated 2026-11-02) |
| Beam | 1–3 s container boot, "up to 35×" with GPU snapshot (marketing); gVisor + cuda-checkpoint confirmed in public code; beta9 repo now 404 | https://www.beam.cloud/blog/cold-start-serverless-gpu-inference (2026-09-29) |
| RunPod FlashBoot | Pause with weights in VRAM, ~200 ms resume; evicted under pressure | https://www.runpod.io/blog/serverless-gpu-cold-starts-flashboot (2026-10-10) |
| fal | Image, weight and compile caches; FlashPack ~3.1 GB/s; cold start defined as PENDING→IDLE incl. GPU wait | https://fal.ai/docs/documentation/serverless/optimizations/optimize-cold-starts |
| Cloud Run GPU | L4 ready ~5 s; gemma3:4b ~19 s to first token from zero | https://cloud.google.com/blog/products/serverless/cloud-run-gpus-are-now-generally-available |
| Lambda SnapStart (CPU analogue) | Encrypted Firecracker snapshot in 512 KB chunks, lazy L1/L2 fetch, entropy reseed, before/after hooks | https://aws.amazon.com/blogs/compute/under-the-hood-how-aws-lambda-snapstart-optimizes-function-startup-latency |
| Reactor | No cold-start figures or mechanism published; provisioned instances | https://docs.reactor.inc/deploy/overview.md |

## Weights, filesystems, initialization

| Item | Claim | Source (date) |
|---|---|---|
| Lazy pulling hidden cost | TTFP flat ~17 s vs 24–573 s eager, but full lazy read of 14 GB took 105 s vs 72 s eager; cache exhaustion failed 67–94% of reads while pods stayed Ready | arXiv 2608.19412 (2026-08) |
| SOCI | 9.3× on 2.5 GB; lazy wins only below ~80% access density | arXiv 2607.06868 (2026-07) |
| EROFS fscache | Backend removed in Linux 7.2 | Phoronix report (2026-06), not read at primary source |
| Cairn | Weights 5–11% of a ~1 min cold start | arXiv 2611.16180 |
| Foundry | CUDA graph/context templates: Llama3-8B init 28 → 1.3 s; needs engine hooks | arXiv 2604.06664 (2026-04) |
| Breaking the Ice | vLLM startup mostly CPU-bound; compile cache load 2.9–5.7 s vs 11–21 s without | arXiv 2606.07362 (MLSys'26) |
| vLLM sleep mode | Level 1 wake 0.59 s on H100; graph pools kept | https://docs.vllm.ai/en/latest/features/sleep_mode.html; vLLM #48193 (2026-08-28) |
| Compile cache path | Same path 17.4 → 0.17 s; relocated cache caused a 41.6 s FlashInfer JIT rebuild | vLLM #48193 |
| SGLang weight daemon | 1T FP8 weight load 495 → 0.63 s via CUDA IPC; graph capture 35 s and JIT 23 s then dominate | https://www.lmsys.org/blog/2026-08-21-sglang-fast-recovery (2026-08-21) |
| ModelExpress | Peer RDMA transfer; 806 GiB to a fresh replica < 10 s | https://developer.nvidia.com/blog/modelexpress-distributing-model-artifacts-at-the-speed-of-light/ (2026-07-24) |
| Run:ai Model Streamer | Llama-3.1-8B 15 GiB from blob 3.6 s vs 15.5 s | Microsoft (2026-05-19) |
| Bandwidth | Pinned host RAM → H100 ~50–55 GB/s; NVMe 3–7 GB/s per drive, 13–35 GB/s striped; 400G RDMA ~50 GB/s | nvbandwidth sample, NVIDIA GDS docs; not measured by us |

## Not verified

Beam's checkpoint internals and 35× figure; InferX and an anonymous 70B ~2 s claim; Medusa's own
numbers; BlitzScale/DeepServe figures beyond arXiv or summaries; containerd CRI restore
deprecation (blog sources only); Podman 2026 status; cuda-checkpoint MIG support; a measured
single-H100 GDS or host-to-device figure; CUDA context creation and persistence-mode timings;
Reactor's startup behavior; Nydus's post-7.2 backend plan. Many 2026 arXiv items were read at
abstract level only.
