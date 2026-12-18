# 05 · Engine startup and packaging (semafore-engines → SemaphoreInf)

Scope: how each serving engine in `/Users/rakshitdwivedi/semafore-engines` (HEAD `0601759`, 2026-12-18)
starts, what it compiles or captures, how it signals ready, how it is packaged for SemaphoreInf, and
what the 2026-12-18 RunPod combined run (quote rev 4) measured. Read-only mapping; nothing was run.

Paths below are relative to `semafore-engines/` unless absolute. "Measured" means a log or
`ready_s.txt` on disk; anything else is marked as inferred.

---

## 0. Headline numbers (2026-12-18 combined run), corrected against the logs

| Engine | GPU | Start → ready | Source | Note |
|---|---|---:|---|---|
| Ours, Qwen3-Omni (SGLang thinker in process + our speech half) | 1 of 2× H200 | **480 s** | `runs/combined-rev4/sync/p1/pod1/b/ours.try1/ready_s.txt` | Cold FlashInfer cache, venv on network volume |
| vLLM-Omni 0.34.0 stock, Qwen3-Omni | 2× H200 | **370 s** | `docs/CONTINUATION.md:186` ("vllm-stock ready in 370 s") | Synced log is truncated; full log only on volume `qs68jui7er` |
| SGLang-Omni 85a4a057, Qwen3-Omni | 2× H200 | **failed (801 s)** | `…/b/sglang-omni.try1/ready_s.txt`, `server.log:311` | `talker_ar` made no progress for 600 s while JIT-building FlashInfer `fused_moe_90` |
| Ours, Qwen3-TTS 1.7B | 1× H100 | **603.6 / 553.5 / 549.6 s cold → 251 s → 37–41 s warm** | `runs/combined-rev4/sync/p2/pod2/c/ours/*/seed-*/result.json` (`attempts[0].ready_s`) | |
| Nari upstream, Qwen3-TTS (baseline) | 1× H100 | **622.6** / 563.6 / 523.5 s cold → 35–45 s warm | `…/p2/pod2/c/nari-ttfa/*/result.json` | **The "TTS 622 s" figure is the Nari baseline, not ours** (ours' worst was 603.6 s) |
| MiniCPM-o 4.5 on vLLM-Omni 0.34.0 | 1× H100 | **430 s** (final), 401 s (stock deploy), 571 s (try3) | `runs/combined-rev4/pod3-final/pod3/de/minicpmo/ready_s.txt`, `…/published/ready_s.txt`, `…/minicpmo.try3/ready_s.txt` | |
| Haru-4B on vLLM-Omni 3c25397f / vLLM 0.35.0 | 1× H100 | **60 s** | `…/pod3-final/pod3/de/haru/ready_s.txt` | **The "~60 s warm" figure is Haru-4B, not MiniCPM-o** |

All `ready_s` come from a 10 s `curl` poll (`scripts/pod/o2/run_o2.sh:115-120`,
`scripts/pod/duplex_probe/serve.sh:50-56`), so each is quantised to +0/−10 s.

Earlier reference points: Omni start-to-ready about 5.5 min on O4 slice 7
(`docs/results/2026-12-15-o4-s7-h200.md:47`); the speech half's graph capture took 165 s cold
(FlashInfer JIT) vs 25 s with a warm cache (`docs/results/2026-12-14-o4-s5-h200.md:27`); the SGLang
thinker load alone took 119 s with CUDA graphs off (`…o4-s5-h200.md:40`); TTS cold start 9 min after a
pod restart (`docs/results/2026-12-13-r3-step-clock.md:5`).

---

## 1. Ours: Qwen3-Omni (`nari-qwen3-omni-server`)

**Entrypoint.** `engines/qwen3_tts/pyproject.toml:64` → `nari_qwen3_tts.omni.serve:main`
(`engines/qwen3_tts/src/nari_qwen3_tts/omni/serve.py:111`). One process: SGLang 1.0 as a library for
the thinker, plus our talker / code predictor / Code2Wav ("speech half").

**Startup sequence (code).**

| # | Step | Code | What it does |
|---|---|---|---|
| 1 | Lazy imports | `omni/serve.py:116-120` | torch 2.14.1, transformers 5.19, FlashInfer, then sglang |
| 2 | Speech-half weights | `omni/serve.py:122` → `omni/assets.py:52-54` → `model/loader.py:90-126` | `safetensors.safe_open(..., device="cuda")`, per tensor, only the `talker.*`, `code2wav.*` and thinker-embedding prefixes, using the index to open only the shards that hold them. No mmap prefetch, no parallel read |
| 3 | Speech-half CUDA graphs | `omni/serve.py:123` → `omni/factory.py:48-51` (`executor.capture_all()`) | Captures every declared key. FlashInfer kernels are JIT-built here on first use |
| 4 | SGLang thinker | `omni/serve.py:124-131` → `omni/sglang_thinker.py:281-317` | Sets the row-plugin env (`SEMAFORE_OMNI_ROWS_DIR` → `/dev/shm/semafore-omni-rows-<pid>-*`, `sglang_thinker.py:264-267`), then `sglang.Engine(model_path, disable_radix_cache, disable_prefill_cuda_graph, enable_multimodal, mem_fraction_static=0.70)` (`sglang_thinker.py:48,308`). SGLang reads **all 15 shards again** (the thinker's own loader), then captures decode CUDA graphs |
| 5 | Warm-up turn + Engine start | `omni/serve.py:133-136` (inside the FastAPI lifespan, `omni/app.py:39-48`) | One full thinker turn ("Say hello in one short sentence."), then `engine.start(turn, timeout_s=600)` |
| 6 | Ready | `omni/app.py:50-60` | `/health` (alive unless FAILED/STOPPED) and `/ready` (200 once the Engine is READY). uvicorn binds the port only **after** the lifespan startup finishes, so during the whole start the port is closed (connection refused), not 503 |

No `torch.compile` anywhere in our engines (`model/kernels.py:466` explicitly disables it for one
function). Our Triton kernels (`@triton.jit`) JIT on first call: `model/kernels.py:15,163,408`,
`executor/sampling.py:18-30` (`@triton.autotune`, 7 configs), `executor/sampling.py:242`,
`omni/fused_moe.py:190`. FlashInfer ops used: `model/layers.py:36` (silu_and_mul), `:68`
(fused_add_rmsnorm), `:91` (rmsnorm), `:253` (fp8_blockscale_gemm_sm90), sampling
(`executor/sampling.py:179,222`), paged-KV prefill/decode (`executor/talker_kv.py:143,232`).

**Measured phases, 2026-12-18, pod1 try 1** (launch 17:38:40 UTC, `sync/p1/pod1/run.try1.log:4`;
log `sync/p1/pod1/b/ours.try1/server.log`, which has timestamps only on FlashInfer lines):

| Phase | Time | Evidence |
|---|---:|---|
| Launch → first FlashInfer JIT line (imports from the network-volume venv + speech-half weights) | ~63 s | 17:38:40 → 17:39:43 (`server.log:1`) |
| FlashInfer JIT: `batch_prefill…bf16…head_dim_128` | ~22 s | 17:39:43 → 17:40:05 |
| FlashInfer JIT: `silu_and_mul` | ~10 s | 17:40:05 → 17:40:14 |
| FlashInfer JIT: `sampling` | ~83 s | 17:40:14 → 17:41:37 |
| FlashInfer JIT: `batch_prefill…_sm90` | start 17:41:37, end not logged | |
| SGLang thinker weights, 15 shards ("Multi-thread loading shards") | 80 s (first shard 16.45 s, then ~5.4 s/shard) | `server.log` progress bar |
| SGLang decode CUDA-graph capture, 36 batch sizes (bs 256→1) | 43 s (first bs=256 took 31.7 s: kernel JIT/autotune inside capture) | `server.log` "Capturing batches" |
| Unattributed (sm90 JIT tail, SGLang scheduler subprocess spawn and its own kernel loads, KV/memory profiling, warm-up turn) | ~180 s | remainder of 480 s |
| **Total** | **480 s** | `ready_s.txt` |

Later rerun (20:25 UTC, after the container restart at 19:38 wiped `/root`): still JIT-building
when the pod vanished at 20:28 (`docs/CONTINUATION.md:186`). Rev5 pod `0kkmlb3hlqnsjf` started an
ours-only run at 22:45 UTC; its results are not on the Mac yet.

**JIT cache in this run.** `run_o2.sh` does **not** set `FLASHINFER_WORKSPACE_BASE`
(`scripts/pod/o2/run_o2.sh:49-50`), so ours used FlashInfer's default `~/.cache/flashinfer` on the
container disk, which is lost on every container restart. DeepGEMM JIT is turned off
(`SGLANG_ENABLE_JIT_DEEPGEMM=0 SGLANG_DEEPGEMM_PDL=0`, `run_o2.sh:50`) because the image's nvcc
is 12.8 and DeepGEMM asserts 12.9+ (`docs/results/2026-12-15-o4-s7-h200.md:41-44`).

---

## 2. Ours: Qwen3-TTS (`nari-qwen3-tts-server`)

**Entrypoint.** `pyproject.toml:63` → `nari_qwen3_tts/serve.py:152`.

| # | Step | Code |
|---|---|---|
| 1 | Validate args before any heavy import | `serve.py:118-135` |
| 2 | Load execution profile YAML (capture surfaces) | `serve.py:138-149`; `profiles/ttfa.yaml` |
| 3 | Lazy imports (torch 2.13, qwen-tts, FlashInfer 0.6.16) | `serve.py:160-164` |
| 4 | Resolve snapshot (`huggingface_hub.snapshot_download(local_files_only=…)`) | `model/checkpoint.py:171-180` |
| 5 | Weights: meta-device init + `to_empty`, then streamed `safe_open(device="cuda")` per tensor | `model/checkpoint.py:222-290`, `model/loader.py:90-126` |
| 6 | Build engine with `capture=True` → `executor.capture_all()` | `serve.py:191-201`, `factory.py:33-36`, `executor/executor.py:201` |
| 7 | `engine.start(readiness request, max_new_tokens=4)` → engine thread `_warmup` then `READY` | `serve.py:202-217`, `engine/engine.py:786,925-930` |
| 8 | "Startup complete." → `create_app` → `gc.freeze()` → uvicorn binds | `serve.py:218-229` |
| 9 | `/health` (alive) and `/ready` (200 when READY, else 503) | `api/app.py:55-80` |

Port 8000 is only bound after step 7, so again readiness is effectively "port open".

CUDA graph surface (`profiles/ttfa.yaml`): talker decode 15 batch sizes, talker prefill 4 batch
sizes × 6 token buckets + 8 exact, code predictor 15, codec cold/warm/partial/full sets × several
frame counts, `kv_pages: 256`, `workspace_bytes: 512 MiB`. All recaptured on every start.

**Measured, pod2 (1× H100, US-NE-1).** Per-cell `attempts[0].ready_s`, chronological:

| Cells | ready_s | Conditions | Evidence |
|---|---:|---|---|
| ours rps-10 s0/s1/s2 (16:47–17:37) | 603.6, 553.5, 549.6 | venv on network volume; ours and Nari shared `~/.cache/flashinfer` | `c/ours/rps-10/*/result.json` |
| nari rps-10 s0/s1/s2 | 622.6, 563.6, 523.5 | same | `c/nari-ttfa/rps-10/*/result.json` |
| ours rps-20 s0 (18:19) | 251.3 | first start after both fixes: per-venv JIT cache (1bb8bc6) + venv moved to container disk (18:07) | `launch.json` gains `FLASHINFER_WORKSPACE_BASE=/root/.cache/sema-jit/ours` |
| all later cells (15 ours, 9 nari) | 35–45 (ours 37–41) | warm per-venv JIT cache, local venv | |

Root cause recorded in commit `1bb8bc6` (`bench/src/sema_bench/registry.py:200-213`): FlashInfer
keys its cache by version and arch only, but each `build.ninja` embeds the venv's include paths, so
two venvs sharing one cache rebuilt each other's kernels on every start, "about 5 of the 10 min to
ready". Commit `e180967` (`docs/CONTINUATION.md`) records the venv move off the network volume.
Warm floor of ~37 s (imports + 1.7B weights + full graph capture + 4-token warm-up) has no finer
breakdown: the TTS `server.log` prints no timestamps (`c/ours/rps-10/seed-0/attempt-1/server.log`).

The first Nari start after the venv move died right after start (0/2368 requests), "most likely a
FlashInfer JIT race on the first warm-cache start after the venv move"
(`runs/combined-rev4/sync/p2/pod2/invalid/README.txt`).

---

## 3. vLLM-Omni 0.34.0 stock / tuned, Qwen3-Omni (baseline)

**Command.** `vllm serve Qwen/Qwen3-Omni-30B-A3B-Instruct --revision 26291f79… --omni --no-async-chunk`
(tuned adds `--stage-overrides '{"0":{"compilation_config":{"cudagraph_mm_encoder":true}}}'`),
`run_o2.sh:61-65`. Upstream 3-stage, 2-GPU deploy. Readiness `/health` (`run_o2.sh:79`).
Installed by `uv pip install vllm==0.34.0 vllm-omni==0.34.0` into a network-volume venv
(`scripts/pod/setup_s2s.sh:16-17,33-39`).

| Phase | Time | Evidence |
|---|---:|---|
| Launch → vLLM banner (Python import of torch/vllm/vllm_omni from the FUSE venv) | 54 s (rerun, 19:40:29 → 19:41:23); 66 s (try1, 18:58:43 → 18:59:56) | `sync/p1/pod1/b/vllm-stock/server.log`, `…/vllm-stock.try1/server.log`, `launch_rerun.out`, `run.try1.log` |
| Remaining stages, weights, compile, graphs | ~316 s | not on the Mac: the synced log stops after 20 lines |
| **Total** | **370 s** | `docs/CONTINUATION.md:186` |

Try 1 for both arms failed in 80 s / 50 s with `LocalEntryNotFoundError`: vLLM-Omni re-resolves the
model without `--revision` and looks for `refs/main` offline (`vllm-stock.try1/server.log`; fixed in
`33ea556`).

---

## 4. SGLang-Omni 85a4a057, Qwen3-Omni (baseline)

`sgl-omni serve --model-path <snapshot> --enable-realtime` (`run_o2.sh:66-67`); 7 stage processes
(preprocessing, image/audio encoder, thinker, decode, talker_ar on cuda:1, code2wav).

| Phase | Time | Evidence (`sync/p1/pod1/b/sglang-omni.try1/server.log`) |
|---|---:|---|
| Launch 19:00:53 → first log | ~29 s | 19:01:22 |
| Coordinator up, 7 stage processes spawned | 29 s | 19:01:51 |
| Stage schedulers built (spawn + import per process) | 37 s | 19:02:28 |
| Code2Wav: 60 exact device graphs | 26 s | 19:02:38 → 19:03:04 |
| talker_ar (`moe_runner_backend=flashinfer_cutlass`): `Building JIT module fused_moe_90` | from 19:03:59 | line 140 |
| `Building JIT module sampling` | 19:04:44 | |
| Missing Triton fused-MoE config for H200 / triton 3.8.0 (falls back to 3.6.0 config) | 19:06:04 | warning |
| `TimeoutError: Process talker_ar made no startup progress for 600s` | — | `server.log:311`; `b/status.try1.txt` "19:14:14 sglang-omni FAILED" |

O4 slice 5 already found that FlashInfer's `cutlass_fused_moe` JIT has 247 objects and built ~4
objects/min at 12 jobs on a pod CPU share (`docs/results/2026-12-14-o4-s5-h200.md:60-62`).
The 19:20 attempt to prewarm that build without a job cap ran ~120 `cicc` processes on 48 vCPUs and
wedged the container (restart at 19:38 wiped apt packages, uv and every cache on `/root`). Recorded
rule: **cap builds at `MAX_JOBS` / `-j 16`** (`docs/CONTINUATION.md:186`). No script in the repo sets
`MAX_JOBS` yet (grep over `scripts/ bench/src engines/` finds none).

---

## 5. MiniCPM-o 4.5 and Haru-4B on vLLM-Omni (duplex baselines)

Launcher `scripts/pod/duplex_probe/serve.sh:11-57`: resolves the pinned snapshot by path (vLLM-Omni
ignores `--revision` offline, `:21-26`), writes a deploy YAML (stock copy or
`deploy_override.py` with more sessions and a 48 GiB KV cap), runs
`vllm serve <snap> --omni --deploy-config … --stage-init-timeout 600 --init-timeout 900` (`:32,45-46`),
polls `/health` up to 30 min. Venvs `omni-034` and `omni-035rc1` were rebuilt on container disk
`/root/venvs/<name>` at 17:59 because importing from the network volume blew vLLM-Omni's 900 s
startup deadline (commit `e180967`). `import vllm_omni` alone took ~3.5 min from the volume (commit
`471a99c`, now avoided with `importlib.util.find_spec`).

**MiniCPM-o final start** (`pod3-final/pod3/de/minicpmo/server.log`, first line 19:38:57, API at 19:46:03):

| Phase | Time | Evidence |
|---|---:|---|
| Import → banner (container-disk venv) | 11 s | 19:38:57 → 19:39:08 |
| Stage 0 (LLM) process spawn | 14 s | → 19:39:22 |
| **Stage 0 weights, 17.46 GiB from FUSE, auto-prefetch disabled** (includes the audio-encoder graph capture) | **238.24 s** (~73 MB/s) | `default_loader.py:543 Loading weights took 238.24 seconds`; `weight_utils.py:1177 Auto-prefetch is disabled because the filesystem (FUSE)…` |
| Stage 0 init: torch.compile AOT cache hit (0.13 s, `/root/.cache/vllm/torch_compile_cache/torch_aot_compile/<hash>`), JIT kernel warmup 0.36 s, FlashInfer autotune, graphs 4 s | 20.83 s | `core.py:451` |
| Stage 1 (TTS): spawn 11 s, load 3.1 s, init 6.42 s | ~21 s | |
| Stage 2 (token2wav) replica 0: spawn 22 s, load 15.2 s, compile 9.96 s | ~47 s | |
| Stage 2 replica 1: spawn 11 s, load 9.2 s, compile 8.75 s | ~30 s | |
| Orchestrator ready → multi-modal warm-up | 21.0 s | `base.py:283 Multi-modal warmup completed in 21.035s` |
| **Total** | **~426 s (ready_s 430)** | |

**Haru-4B** (`pod3-final/pod3/de/haru/server.log`, banner 19:46:48, API 19:47:29): weights 9.82 GiB
in 10.54 s (FUSE), torch.compile AOT hit 0.79 s, Triton JIT kernel warmup (24 keys) ~7 s, graphs 2 s,
engine init 15.95 s; **60 s** total. It warns that FlashInfer GDN prefill is JIT-compiled.

---

## 6. Every JIT / compile cache in use

| Cache | Location in the pods | Location in the image | Who uses it | Persisted? |
|---|---|---|---|---|
| FlashInfer JIT (build.ninja + .so per module) | Bench registry: `~/.cache/sema-jit/<venv dir>` via `FLASHINFER_WORKSPACE_BASE` (`bench/src/sema_bench/registry.py:200-213`, `scripts/pod/tts/survival.sh:35`). `run_o2.sh` and `serve.sh`: default `~/.cache/flashinfer` | not set; defaults under `$HOME=/home/nari/.cache` (`engines/qwen3_tts/Dockerfile:19-21`) | ours TTS/Omni, SGLang, vLLM | Container disk only; lost on restart; **not path-relocatable** (venv include paths baked in) |
| FlashInfer autotune cache | `/root/.cache/flashinfer/autotune/v2/<hash>` | — | vLLM 0.34/0.35 kernel warmup | container disk |
| Triton kernel cache | default `~/.triton/cache` | `TRITON_CACHE_DIR=/home/nari/.cache/triton` (`Dockerfile:23`) | our `@triton.jit`/autotune kernels, SGLang fused MoE, vLLM JIT warmup | container disk / empty in image |
| TorchInductor / vLLM torch.compile AOT | `/root/.cache/vllm/torch_compile_cache/torch_aot_compile/<hash>` (hit in MiniCPM-o and Haru logs) | `TORCHINDUCTOR_CACHE_DIR=/home/nari/.cache/torchinductor` (`Dockerfile:22`), unused by our engine | vLLM baselines only | container disk |
| DeepGEMM JIT | disabled (`run_o2.sh:50`, `omni_s7/run.sh:19`, `omni_s8/run_tail.sh:29`); SGLang-Omni sets `SGLANG_JIT_DEEPGEMM_PRECOMPILE` itself | — | SGLang | n/a |
| SGLang Triton fused-MoE configs | package dir `…/sglang/srt/layers/moe/moe_runner/triton_utils/configs/triton_3_8_0/` (no H200 file → fallback) | — | SGLang-Omni, likely ours' thinker | shipped in the wheel |
| CUDA graphs | in GPU memory | — | all engines | never; recaptured each start |
| HF weights | `/workspace/hf/hub` on the network volume, `HF_HUB_OFFLINE=1` | app mounts `/semaphore/artifacts/model`, TTS command symlinks it into `/tmp/hf/hub/...` (`apps/qwen3-tts/app.json`) | all | volume / platform artifact |
| Python bytecode | `.pyc` written beside the venv (volume or container disk) | **none**: `PYTHONDONTWRITEBYTECODE=1` (`Dockerfile:27`) and no `UV_COMPILE_BYTECODE` on `uv sync` (`Dockerfile:46,51`) | all | — |
| uv cache | `/workspace/uv-cache` on the volume (`omni_s7/setup.sh:12`); doubled venv footprint and filled pod2's volume | `UV_NO_CACHE=1` | setup only | |
| Omni row IPC | `/dev/shm/semafore-omni-rows-<pid>-*` (`omni/sglang_thinker.py:264-267`) | — | ours Omni (not a cache) | per process |

---

## 7. Version pins

| Stack | Pins | Source |
|---|---|---|
| Ours TTS (`tts`+`codec`+`cuda` extras) | torch 2.13.0, transformers 4.57.3, flashinfer-python 0.6.16.post2, triton 3.7.1, ninja 1.13.0, qwen-tts 0.1.1, torchaudio 2.11.0, safetensors 0.8.0, huggingface-hub 0.36.2; Python 3.12.13; uv 0.12.2 | `engines/qwen3_tts/pyproject.toml:16-36,99-100`; `uv.lock` |
| Ours TTS image | `nvidia/cuda:13.0.2-devel-ubuntu22.04` (`CUDA_BASE` digest `sha256:1c517d4f…`) | `Dockerfile:1-4`; `bench/src/sema_bench/apps.py` `CUDA_BASE` |
| Ours Omni (`omni-cuda`) | torch 2.14.1, transformers 5.19.0, sglang 1.0.0 (sglang-kernel 0.4.11 resolved), flashinfer-python 0.7.4, triton 3.8.0, ninja 1.13.0, nvidia-cuda-runtime 13.0.96 | `pyproject.toml:38-49`; `sync/p1/pod1/stage.try3.log` lines 443-727 |
| vLLM-Omni Qwen3-Omni baseline | vllm 0.34.0 + vllm-omni 0.34.0 (pip) | `scripts/pod/setup_s2s.sh:16-17`; its freeze is not on the Mac |
| vLLM-Omni MiniCPM-o (`omni-034`) | vllm 0.34.0, vllm-omni 0.34.0, torch 2.14.0, flashinfer-python 0.7.3, triton 3.8.0, transformers 5.22.2, cuda-runtime 13.0.96; weights `openbmb/MiniCPM-o-4_5@fb09628e` | `pod3/de/minicpmo/freeze.txt` |
| vLLM-Omni Haru (`omni-035rc1`) | vllm 0.35.0, vllm-omni git `3c25397f`, torch 2.14.0+cu132, flashinfer-python 0.7.6.post1, triton 3.8.0, transformers 5.25.1, cuda-runtime 13.2.75 (driver must support CUDA 13.2); weights `higurashi-ai/Haru-4B@8d6e83bc` | `pod3/de/haru.try2/freeze.txt`; `serve.sh:8-9` |
| SGLang-Omni | commit 85a4a057; sglang 0.5.22, sglang-kernel 0.4.9, torch 2.14.1, flashinfer-python 0.7.1, triton 3.8.0, transformers 5.19.0 | `scripts/pod/o2/setup_o2.sh:13`; `stage.try3.log` lines 31-434 |
| Nari upstream TTS | tree `871e648b`, base commit `e8c5b2bf` | `apps/qwen3-tts-nari-ttfa/source.json`; `launch.json` |
| Models | Qwen3-Omni-30B-A3B-Instruct@`26291f79` (15 safetensors shards); Qwen3-TTS-12Hz-1.7B-CustomVoice@`0c0e3051` | `run_o2.sh:43-44`; TTS `launch.json` |
| Realtime adapter (CPU) | `python:3.12-slim`, digest `PIN_AT_BUILD` | `engines/realtime/app/Dockerfile` |

No `flashinfer-cubin` or `flashinfer-jit-cache` (prebuilt AOT) package appears in any lock, setup log
or freeze on disk: every FlashInfer kernel is JIT-built with nvcc at first start.

---

## 8. Packaging and deployment onto SemaphoreInf

- **Contract.** Each arm is an ordinary Semafore app: `apps/<name>/app.json` (ADR-056 shape: image,
  command, port 8000, path, protocol, `health.path` + `startup_timeout_s: 1800`, `gpu {H100, 1}`,
  `sessions_per_replica: 128`, `recycle: reuse`, `scaling {min_warm: 1, max_replicas: 1}`,
  offline HF env, `artifacts.mount_path: /semaphore/artifacts/model`). Generated by
  `sema-bench apps` (`bench/src/sema_bench/apps.py:1-60`); `engines/core/src/semafore_core/appspec.py`
  renders the same shape for registry classes (world, interactive video).
- **Build.** `scripts/apps/stage.sh` turns an app into a build context from `source.json`
  (`tree` = git archive of a pinned tree, `head` = `engines/qwen3_tts` at HEAD, `dir` = a Dockerfile on a
  pinned public image), then `sema-app deploy --weights <dir>` builds and replaces `image` with the
  built digest (`apps.py` docstring). Weights come from the platform artifact mount; the TTS command
  `cp -rs` symlinks them into an HF-cache layout under `/tmp/hf` and runs `--local-files-only`.
- **Apps that exist** (all Qwen3-TTS arms): `qwen3-tts` (ours, `engines/qwen3_tts/Dockerfile`, health
  `/ready`), `qwen3-tts-nari-ttfa` / `-nari-balanced` (tree), `qwen3-tts-vllm-omni-stock` / `-tuned`
  (`vllm/vllm-omni:v0.30.0@sha256:fc77…`, health `/health`), `qwen3-tts-sglang-omni` (Dockerfile at
  85a4a057).
- **Not yet deployed.** No engine has gone through `sema-app deploy` ("no deploys yet",
  `docs/CONTINUATION.md` R2 entry; `stage.sh:8` says deploy is a paid step needing approval).
- On RunPod the engines did not use images at all: venvs were built by `uv sync --frozen` /
  `uv pip install` onto a network volume (later copied to container disk), weights pre-staged onto the
  volume from a CPU/4090 staging pod, and code shipped as a git bundle.

---

## 9. Packaging gaps that drive cold start

1. **FlashInfer JIT on every cold start, no AOT.** No prebuilt FlashInfer kernels; the TTS image is a
   `-devel` image so nvcc can JIT at runtime. Cost seen: ~2–5 min (ours Omni JIT ≥115 s of logged
   time; TTS "about 5 of the 10 min"; SGLang-Omni never finished `fused_moe_90` in 600 s).
2. **JIT caches are path-bound and never shipped.** `build.ninja` embeds the venv path, so a cache
   must be produced at the exact install path of the serving image (`/opt/nari-qwen3-tts/.venv` in
   the Dockerfile) and the same FlashInfer version and arch. Nothing bakes or restores it; image
   builds have no GPU, and cache dirs are created empty (`Dockerfile:53`).
3. **Unbounded parallel builds wedge hosts.** ~120 `cicc` on 48 vCPU killed pod1's container;
   `MAX_JOBS` is a recorded rule but not encoded in any script.
4. **Readiness is binary and late.** Both our servers bind the port only after weights, capture and
   the warm-up turn, so the platform sees connection-refused for minutes with no phase. TTS logs carry
   no timestamps; Omni only on FlashInfer lines. The platform cannot tell "JIT-building" from "hung".
   `startup_timeout_s: 1800` and the Docker `start-period=600s` (`Dockerfile:73`) are the only guards.
5. **Weights read without prefetch from network storage.** Per-tensor `safe_open(device="cuda")`
   (`model/loader.py:90-104`); vLLM disables auto-prefetch on FUSE (MiniCPM-o: 238 s for 17.46 GiB).
   Ours Omni reads the talker/code2wav shards itself and then SGLang reads all 15 shards again.
6. **Python imports from a network filesystem.** 54–66 s vLLM import, 3.5 min `import vllm_omni`, a
   900 s vLLM-Omni deadline missed. The image avoids this, but it also ships no `.pyc`
   (`PYTHONDONTWRITEBYTECODE=1`, no `UV_COMPILE_BYTECODE`), so every container start re-compiles
   bytecode in memory.
7. **CUDA graphs recaptured every start** (TTS: dozens of keys; SGLang thinker: 36 sizes, 43 s;
   Code2Wav 60 graphs). Not cacheable on disk; only a process/GPU snapshot would skip it.
8. **No Omni or duplex images.** "The Dockerfile still builds only the tts image; an omni image is
   open" (`docs/CONTINUATION.md`, Open items). No `app.json` exists for ours Qwen3-Omni, vLLM-Omni
   Qwen3-Omni, MiniCPM-o or Haru. An omni image must disable DeepGEMM or ship CUDA 13 nvcc.
9. **Pin drift between app and benchmark.** The vLLM-Omni TTS app pins image v0.30.0; the pods ran
   0.34.0 / 0.35.0.
10. **Measurement quantisation.** `ready_s` is polled every 10 s; the vLLM-stock 370 s log and all of
    pod1's later logs are only on volume `qs68jui7er`.
