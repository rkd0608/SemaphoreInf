# 03 · Engine startup phases and compile/kernel caches

Research date: 2026-12-18. Read-only web and source research; no cloud resources were used.
Source code was read from each project's `main` branch on 2026-12-18 (raw.githubusercontent.com), so
details may differ in the release you pin. Re-check against the pinned version before relying on a key layout.

---

## 1. vLLM

### 1.1 Startup phases and published breakdowns

- **Six-step model (MLSys 2026, "Breaking the Ice", vLLM v0.10.1.1, H100 NVL):** framework bootstrap →
  tokenizer init → model loading → torch.compile → KV-cache profiling → CUDA graph capture. Total for
  Llama3.2-3B was **20.32 s**. Every step except KV profiling and graph capture is **CPU-bound**: moving from H100 to
  L40S gave almost no change except graph capture (~1.2×), while changing the CPU mattered more. At least one core
  sat at 100% throughout. https://arxiv.org/html/2606.07362 · slides https://mlsys.org/media/mlsys-2026/Slides/3561_Se0amy6.pdf
  - Dynamo trace: Llama2-7B 4.86 s, Llama2-13B 5.97 s. Loading **cached** compiled graphs: 2.89 s (Qwen-MoE-14.3B) to
    5.66 s (Yi-9B), linear in graph size. With the cache disabled, graph compile+store was 11–21 s, so a **cache hit
    saves roughly 8–15 s** on these models. https://arxiv.org/html/2606.07362
  - CUDA graph capture: 0.33 s (3 sizes) to 1.8 s (60 sizes) for Llama2-7B. It is linear in model size and in the
    number of captured sizes. https://arxiv.org/html/2606.07362
  - Weight loading was only ~7–10% of total startup when the files were in page cache. https://arxiv.org/html/2606.07362
  - "Get model info" fell from ~4.47 s to 0.12 s with the metadata caching added in v0.11. https://arxiv.org/html/2606.07362
- **Python import tax (vLLM issue #59433, 2026-09-30):** `vllm serve` uses `spawn`, so the API server, EngineCore and
  workers each re-import torch/inductor/transformers (**~10 s per tier**, serially). Measured on 2×H100, Qwen3-0.6B,
  TP2, eager: **50.2 s** to ready. A forkserver prototype cut that to **28.9 s**. `import vllm` alone takes ~3–4 s.
  https://github.com/vllm-project/vllm/issues/59433
- **Roadmap "Weight-loading-bound startup" (#48193, open):** the goal is to prepare compile, tuning, profiling and
  execution state once per model/runtime/hardware/topology and reuse it, so a start costs about as much as making the
  weights usable. Same-host TP1 engine snapshot (#51360) on H100/Qwen3-32B BF16: **54.70 s ordinary vs 20.38 s
  restore**. The snapshot was 5.88 GB and took 78.53 s to create. https://github.com/vllm-project/vllm/issues/48193
- **"Fast Start" (#56049, open):** a persistent per-GPU weight daemon shares processed weights with new engines over
  CUDA IPC. It also caches autotune results under hardware- and version-aware keys. The cache key includes model and
  checkpoint identity, quantization, parallelism, GPU arch and vLLM protocol version.
  https://github.com/vllm-project/vllm/issues/56049
- **End-to-end container example (Microsoft, Llama 3.1 8B, A100 80GB):** image pull ~130–166 s plus vLLM startup
  ~176 s, for a TTFT of ~311–344 s. Startup was not broken down further.
  https://techcommunity.microsoft.com/blog/linuxandopensourceblog/dissecting-llm-container-cold-start-where-the-time-actually-goes/4508831
- **Startup timing instrumentation:** `VLLM_STARTUP_TIMING_DIR` makes each worker write phase timings as JSON.
  `VLLM_ENABLE_STARTUP_PLAN=1` persists memory-profiling results under `$VLLM_CACHE_ROOT/startup_plan/` and reuses them
  when the fingerprint matches. https://docs.vllm.ai/en/latest/configuration/env_vars/

### 1.2 torch.compile cache: location, key, portability

- **Location:** `$VLLM_CACHE_ROOT/torch_compile_cache/<hash10>/rank_<r>_<dp>/<prefix>/`. `VLLM_CACHE_ROOT` defaults
  to `~/.cache/vllm` (or `$XDG_CACHE_HOME/vllm`). https://docs.vllm.ai/en/latest/configuration/env_vars/ ·
  https://docs.vllm.ai/en/latest/design/torch_compile/
  - Inside: `computation_graph.py`, `transformed_code.py`, `inductor_cache/…`, plus `triton_cache/` unless
    `TRITON_CACHE_DIR` is set. vLLM sets `TORCHINDUCTOR_CACHE_DIR` and `TRITON_CACHE_DIR` itself
    (`initialize_inductor_cache`). It also writes `cache_key_factors.json` with the four sub-hashes.
    https://github.com/vllm-project/vllm/blob/main/vllm/compilation/compiler_interface.py ·
    https://github.com/vllm-project/vllm/blob/main/vllm/compilation/backends.py
- **Key:** the directory hash is SHA-256 (truncated to 10 characters) over four factor groups:
  https://github.com/vllm-project/vllm/blob/main/vllm/compilation/backends.py
  1. **env:** every known `VLLM_*` env var, except an ignore-list of location-only and runtime-only vars such as
     `VLLM_CACHE_ROOT`, `VLLM_PORT` and `VLLM_STARTUP_TIMING_DIR`. Relocating the cache root does **not** change the key.
     https://github.com/vllm-project/vllm/blob/main/vllm/envs.py
  2. **config:** `VllmConfig.compile_factors`, which covers model, parallelism, compilation config and so on.
  3. **code:** contents of every traced Python source file (the model's forward and its callees). Editing the model
     file causes a miss. https://docs.vllm.ai/en/latest/design/torch_compile/
  4. **compiler:** `get_inductor_factors()`, which is PyTorch Inductor's `CacheBase.get_system()` (Triton key, CUDA
     version, and device `sm_<major><minor>-<SM count>`) + `torch_key()` (torch version + hash of torch/_inductor sources)
     + Inductor and functorch config. https://github.com/vllm-project/vllm/blob/main/vllm/compilation/compiler_interface.py ·
     https://github.com/pytorch/pytorch/blob/main/torch/_inductor/codecache.py
  - The vLLM version is not hashed directly, but vLLM source changes reach the key through traced code, config and env
    factors. Open PRs keep tightening the key: #59231 adds quantization kernel selection, #67566 loaded plugins and
    #73331 device index. https://github.com/vllm-project/vllm/pull/59231 · https://github.com/vllm-project/vllm/pull/67566 ·
    https://github.com/vllm-project/vllm/pull/73331
- **Portability:** the docs say you can copy the whole `torch_compile_cache` directory (and `TRITON_CACHE_DIR` if it
  is set separately) to a deployment, and that the caches are safe to reuse.
  https://docs.vllm.ai/en/latest/design/torch_compile/ · The vLLM blog says they "can be reused across machines with the
  same environment", so generate once and share across autoscaled instances. https://vllm.ai/blog/torch-compile
  - **The hardware key is chip plus SM count, not product name.** H100 SXM (132 SMs) and H100 PCIe (114 SMs) therefore
    produce different keys. The **driver version is not in the key.** https://github.com/pytorch/pytorch/blob/main/torch/_inductor/codecache.py
  - **A GPU must be visible when the cache is built.** Without CUDA, `get_system()` omits device info, so the key will
    not match a GPU host. A cache cannot be prebuilt on a CPU-only machine.
    https://github.com/pytorch/pytorch/blob/main/torch/_inductor/codecache.py
  - Per-rank folders: `VLLM_COMPILE_ON_ONE_RANK` (torch ≥ 2.14) reuses one cache across device indices.
    `VLLM_COMPILE_CACHE_SAVE_FORMAT=binary` (the default) is safe for several processes sharing a cache; `unpacked` is
    not. https://docs.vllm.ai/en/latest/configuration/env_vars/
  - NeMo-RL gives each engine on a node its own cache folder because vLLM writes its index without locking.
    https://docs.nvidia.com/nemo/rl/nightly/_modules/nemo_rl/utils/compile_cache.html
  - Disable with `VLLM_DISABLE_COMPILE_CACHE=1`. https://docs.vllm.ai/en/latest/design/torch_compile/

### 1.3 AOT compile / standalone compile

- `VLLM_USE_AOT_COMPILE` is a feature flag that makes compilation happen in warmup and be reused.
  `VLLM_FORCE_AOT_LOAD=1` turns an AOT load failure into a hard error, which is useful to catch silent cache misses in
  prod. `VLLM_USE_MEGA_AOT_ARTIFACT` loads cached standalone-compile artifacts without re-splitting graph modules.
  `VLLM_USE_STANDALONE_COMPILE` defaults to 1. https://docs.vllm.ai/en/latest/configuration/env_vars/
- Active work on AOT compile (open PRs at time of writing): serial artifact loading (#64066), keeping generated code
  out of the key (#71192). https://github.com/vllm-project/vllm/pull/64066 · https://github.com/vllm-project/vllm/pull/71192

### 1.4 CUDA graphs and optimisation levels

- `-O0`…`-O3`: `-O0` gives the fastest startup (no compile, no autotune, no cudagraphs), `-O1` uses piecewise graphs
  with basic compile, `-O2` is the default, and `-O3` currently equals `-O2`. The troubleshooting docs suggest -O0/-O1
  for faster startup. `--enforce-eager` disables graphs and compile.
  https://docs.vllm.ai/en/v0.32.0/design/optimization_levels/ · https://docs.vllm.ai/en/v0.18.1/design/optimization_levels/ ·
  https://vllm.ai/blog/torch-compile
- Capture sizes: `cudagraph_capture_sizes` is deprecated in model runner V2 in favour of
  `decode_cudagraph_capture_request_sizes`, `prefill_cudagraph_capture_token_sizes` and the matching `max_*` settings.
  An empty decode list skips decode graphs. `compile_sizes` enables per-size autotuning, which takes "seconds to minutes".
  https://docs.vllm.ai/en/latest/design/torch_compile/
- `VLLM_ENABLE_CUDAGRAPH_GC=0` (default) freezes GC during capture to speed it up.
  https://docs.vllm.ai/en/latest/configuration/env_vars/
- Trimming capture sizes to the real concurrency ceiling is a standard serverless lever.
  https://www.runpod.io/blog/cut-vllm-cold-starts-runpod-serverless
- **Graphs are not cached on disk by vLLM.** Foundry (arXiv 2604.06664) persists graph topology and kernel context
  offline and rebuilds graphs from templates. It reports Qwen3-235B-A22B init going from **10 min to 3.9 s**, up to 99%
  lower cold start, and notes that vLLM still spends ~8 s loading a warm torch.compile cache.
  https://arxiv.org/abs/2604.06664 · https://arxiv.org/pdf/2604.06664

### 1.5 Sleep mode

- **Level 1:** weights go to CPU and the KV cache is discarded. **Level 2:** weights and KV are discarded; wake-up is
  `wake_up(tags=["weights"])` → `reload_weights` → `wake_up(tags=["kv_cache"])`. Requires `--enable-sleep-mode`, and
  `VLLM_SERVER_DEV_MODE=1` for the HTTP endpoints. By default captured graphs stay on the GPU.
  `sleep_mode_offload_cudagraph=True` releases graph buffers and maps them back at the same addresses (no recapture),
  at about +3% decode latency at batch size 1. https://docs.vllm.ai/en/latest/features/sleep_mode/
- Published wake times (vLLM blog, A4000): **L1 0.26–0.82 s**, **L2 0.85–2.58 s**, 58–203× faster than a cold start.
  Five model switches took 85 s vs 226 s. https://vllm.ai/blog/sleep-mode

### 1.6 Load formats

- `runai_streamer`: NVIDIA measured Llama 3 8B on g5.12xlarge/GP3 at **47.56 s at concurrency 1 vs 14.34 s at
  concurrency 16**, against 47.99 s for the HF safetensors loader. Total engine readiness from S3 was 23.18 s vs
  Tensorizer 65.18 s. https://developer.nvidia.com/blog/reducing-cold-start-latency-for-llm-inference-with-nvidia-runai-model-streamer
- Azure Blob (8×H100, Llama-3.1-8B): **3.61 s vs 15.48 s** with the default loader.
  https://devblogs.microsoft.com/azure-sdk/eliminate-llm-cold-starts-load-models-up-to-6x-faster-with-azure-blob-storage-and-runai-model-streamer/
- `fastsafetensors`: the paper reports **4.8–7.5×** faster GPU loading than the safetensors deserializer.
  https://arxiv.org/html/2505.23072v1
- `sharded_state`: each worker reads only its pre-saved shard (made with `save_sharded_state.py`). No official numbers.
  https://docs.vllm.ai/en/v0.20.0/api/vllm/model_executor/model_loader/sharded_state_loader/
- The MLSys paper found Tensorizer at 53–60% of safetensors load time, and only ~1.04× end to end because loading was a
  small share of startup. https://arxiv.org/html/2606.07362

### 1.7 Other vLLM kernel caches

- Triton autotune cache: `VLLM_TRITON_AUTOTUNE_CACHE_DIR` (default `$VLLM_CACHE_ROOT/triton_autotune`).
  FlashInfer autotune: `VLLM_FLASHINFER_AUTOTUNE_CACHE_DIR`. Prebuilt FlashInfer cubins: `VLLM_HAS_FLASHINFER_CUBIN`.
  DeepGEMM warmup: `VLLM_DEEP_GEMM_WARMUP=skip|relax|full`. https://docs.vllm.ai/en/latest/configuration/env_vars/
- Fused-MoE Triton configs ship as JSON files named by `E`, `N`, `device_name` and `dtype`, e.g.
  `E=1,N=14336,device_name=NVIDIA_A100-SXM4-80GB.json`. These are tuned offline, so no autotuning happens at startup for
  covered shapes. https://github.com/vllm-project/vllm/tree/main/vllm/model_executor/layers/fused_moe/configs

---

## 2. SGLang

- **Cache root:** `SGLANG_CACHE_DIR` (default `~/.cache/sglang`) is the default root for the Triton, Inductor,
  FlashInfer, CUDA-driver and DeepGEMM caches. `TRITON_CACHE_DIR` overrides the Triton location.
  https://docs.sglang.io/references/environment_variables.html
- **DeepGEMM JIT:** on by default for SM90/SM100 (`SGLANG_ENABLE_JIT_DEEPGEMM`). Compiled kernels go to
  `SGLANG_DG_CACHE_DIR` (default `{SGLANG_CACHE_DIR}/deep_gemm`). `SGLANG_JIT_DEEPGEMM_PRECOMPILE=true` precompiles at
  startup. `SGLANG_JIT_DEEPGEMM_FAST_WARMUP` cuts warmup from **~30 min to under 3 min**, possibly at some runtime cost.
  Raise `SGLANG_WARMUP_TIMEOUT` (e.g. to 1800) for JIT precompile. https://docs.sglang.io/references/environment_variables.html
  - Offline precompile: `python3 -m sglang.compile_deep_gemm --model … --tp 8`, which takes "around 10 minutes" for
    DeepSeek-V3. https://docs.sglang.io/docs/basic_usage/deepseek_v3
  - Dynamo sets `SGLANG_DG_CACHE_DIR` for the precompile step and reuses it at serve time.
    https://docs.dynamo.nvidia.com/dynamo/v-0-7-1/additional-resources/backend-details/sg-lang/deep-seek-r-1-wi-deep-h-100
  - Upstream DeepGEMM compiles every kernel at runtime with nvcc (or NVRTC) into `DG_JIT_CACHE_DIR` (default `$HOME/.dj`,
    a `:`-separated search list). The compiler is found via `CUDA_HOME`. https://github.com/deepseek-ai/DeepGEMM/blob/main/README.md
- **CUDA graphs:** `--cuda-graph-max-bs-{decode,prefill}`, `--cuda-graph-bs-{decode,prefill}`,
  `--disable-{decode,prefill}-cuda-graph`, and `--cuda-graph-backend-* full|breakable|disabled`.
  `--cuda-graph-persistence save|load` (via `sglang[foundry]`) rebuilds graphs from an archive instead of capturing
  them. `--enable-cudagraph-gc` defaults to false (GC frozen during capture). `--pre-warm-nccl` cuts first-request TTFT.
  https://docs.sglang.io/advanced_features/server_arguments.html
- **torch.compile:** `--enable-torch-compile` (experimental), with `--torch-compile-max-bs` default 32. The Inductor
  cache defaults to `/tmp/torchinductor_root`; set `TORCHINDUCTOR_CACHE_DIR` to persist it.
  https://docs.sglang.io/advanced_features/server_arguments.html
- **FlashInfer:** autotune on by default (`--disable-flashinfer-autotune` turns it off). Results are reused across runs
  through `SGLANG_FLASHINFER_AUTOTUNE_CACHE=true`. https://docs.sglang.io/advanced_features/server_arguments.html ·
  https://docs.sglang.io/references/environment_variables.html
- **CuTe DSL AOT objects:** `SGLANG_CUTE_AOT_CACHE_DIR`. https://docs.sglang.io/references/environment_variables.html
- **Triton fused-MoE tuning:** done offline with `benchmark/kernels/fused_moe_triton/tuning_fused_moe_triton.py`,
  producing per-device JSON configs. https://github.com/sgl-project/sglang/tree/main/benchmark/kernels/fused_moe_triton
- **Memory saver (sleep equivalent):** `--enable-memory-saver` exposes `/release_memory_occupation` and
  `/resume_memory_occupation` (tags `kv_cache`, `weights`) and is built on `torch_memory_saver`, which keeps CUDA graphs
  valid. `--enable-weights-cpu-backup` keeps weights in CPU RAM; `SGLANG_MEMORY_SAVER_CUDA_GRAPH` also covers graphs.
  https://docs.sglang.io/docs/advanced_features/sglang_for_rl · https://hebiao064.github.io/rl-memory-management ·
  https://docs.sglang.io/advanced_features/server_arguments.html
- **Load formats:** include `runai_streamer`, `fastsafetensors`, `sharded_state`, `remote` and `remote_instance`.
  https://docs.sglang.io/advanced_features/server_arguments.html
- **sgl-kernel:** I found no official statement about prebuilt wheels vs JIT. sgl-kernel is distributed as a compiled
  wheel, while FlashInfer and DeepGEMM pieces JIT at runtime (see §3 and DeepGEMM above). Unverified detail; check the
  pinned wheel.

---

## 3. FlashInfer

- **Packages:** `flashinfer-python` (JIT/downloads on first use), `flashinfer-cubin` (precompiled kernels for all archs,
  from `https://flashinfer.ai/whl` after 0.6.13), and `flashinfer-jit-cache` (a CUDA-specific index, e.g.
  `https://flashinfer.ai/whl/cu130`, installing per-arch AOT providers). `flashinfer download-kernels
  [--mode minimal] [--sm sm90a]` installs the matching wheels. https://docs.flashinfer.ai/installation.html
- **Version pinning:** prebuilt wheels must match the `flashinfer-python` version exactly. On mismatch FlashInfer logs
  "Ignoring incompatible…" and **silently falls back to JIT and downloads**. Offline machines can fail.
  https://docs.flashinfer.ai/installation.html · https://github.com/flashinfer-ai/flashinfer/blob/main/flashinfer/jit/env.py
- **JIT cache layout/key:** `FLASHINFER_CACHE_DIR` (default `$FLASHINFER_WORKSPACE_BASE/.cache/flashinfer`, with
  `FLASHINFER_WORKSPACE_BASE` defaulting to `$HOME`) contains `/<flashinfer_version>/<sorted target archs e.g. 90a>/cached_ops`
  and `generated`. The key is therefore the FlashInfer version plus target arch. The CUDA toolkit version is not in the
  path, so pin nvcc in the image. Cubins go to `FLASHINFER_CUBIN_DIR` or `<cache>/cubins`.
  https://github.com/flashinfer-ai/flashinfer/blob/main/flashinfer/jit/env.py
- **Prebuild without a GPU:** set `FLASHINFER_CUDA_ARCH_LIST` (e.g. `9.0a`) to override device detection, or build the
  AOT `flashinfer-jit-cache` wheels with `FLASHINFER_JIT_CACHE_PROVIDER_ARCH(S)`. This needs nvcc, not a GPU.
  https://github.com/flashinfer-ai/flashinfer/blob/main/flashinfer/compilation_context.py · https://docs.flashinfer.ai/installation.html

---

## 4. Triton

- **Dir:** `TRITON_CACHE_DIR` (default `$TRITON_HOME/.triton/cache`, `TRITON_HOME` = `~`).
  https://github.com/triton-lang/triton/blob/main/python/triton/knobs.py
- **Key:** `f"{triton_key()}-{src.hash()}-{backend.hash()}-{options.hash()}-{env_vars}"`. For NVIDIA,
  `backend.hash()` = **`ptxas --version` output + target arch** (e.g. 90). `triton_key()` covers the Triton version and
  sources. **The driver version is not in the key**; Triton emits cubin through its bundled ptxas.
  https://github.com/triton-lang/triton/blob/main/python/triton/runtime/cache.py ·
  https://github.com/triton-lang/triton/blob/main/third_party/nvidia/backend/compiler.py
  - The PTX version targeted depends on the ptxas CUDA version, so the driver must support that CUDA version to load the
    cubin. https://github.com/triton-lang/triton/blob/main/third_party/nvidia/backend/compiler.py
- **Copyable cache:** the file cache stores bare file names "so a copied or moved cache dir still works".
  https://github.com/triton-lang/triton/blob/main/python/triton/runtime/cache.py
- **Remote:** `TRITON_CACHE_MANAGER` selects a custom manager. `TRITON_REMOTE_CACHE_BACKEND` with the built-in
  `RedisRemoteCacheBackend` uses `TRITON_REDIS_HOST`, `TRITON_REDIS_PORT` and `TRITON_REDIS_KEY_FORMAT`
  (`triton:{key}:{filename}`). https://github.com/triton-lang/triton/blob/main/python/triton/knobs.py ·
  https://github.com/triton-lang/triton/blob/main/python/triton/runtime/cache.py
- **Autotuning:** results are cached only if `TRITON_CACHE_AUTOTUNING=1`; `TRITON_PRINT_AUTOTUNING` logs them.
  Autotuning benchmarks every config on the GPU at first call, which is why engines ship pre-tuned JSON configs (§1.7, §2).
  https://github.com/triton-lang/triton/blob/main/python/triton/knobs.py
- **Prebuild offline:** possible in principle by passing an explicit `GPUTarget` to `triton.compile`
  (https://github.com/triton-lang/triton/blob/main/python/triton/compiler/compiler.py). In practice, engines trigger
  compiles through Inductor or JIT on a real GPU.

---

## 5. torch.compile / Inductor

- **Mega-cache:** `torch.compiler.save_cache_artifacts()` and `load_cache_artifacts(bytes)` bundle the PGO, AOTAutograd,
  Inductor, Triton and autotuning caches into one blob meant for storing in a DB or moving to another machine. Valid
  only when **PyTorch and Triton versions match, and the GPU matches**. Requires PyTorch ≥ 2.4.
  https://docs.pytorch.org/tutorials/recipes/torch_compile_caching_tutorial.html
- **Modular caches:** FXGraphCache, AOTAutogradCache, TritonCache (cubins), PGO and AutotuningCache, all under
  `TORCHINDUCTOR_CACHE_DIR` (default `/tmp/torchinductor_<user>`, which is lost on container exit).
  https://docs.pytorch.org/tutorials/recipes/torch_compile_caching_tutorial.html
- **Remote (Redis):** `TORCHINDUCTOR_FX_GRAPH_REMOTE_CACHE=1` and `TORCHINDUCTOR_AUTOGRAD_REMOTE_CACHE=1` (the latter
  needs the former), with `TORCHINDUCTOR_REDIS_HOST/PORT`. Remote hits are written into the local cache.
  https://docs.pytorch.org/tutorials/recipes/torch_compile_caching_configuration_tutorial.html
- **System key:** Triton key, CUDA version (`torch.version.cuda`), and device `sm_XY-<SMcount>`, plus `torch_key()`
  (torch version + Inductor source hash). It deliberately uses compute capability and SM count rather than the product
  name, so different SKUs of one chip share entries only if their SM counts match. Without CUDA, device info is omitted.
  https://github.com/pytorch/pytorch/blob/main/torch/_inductor/codecache.py
- **AOTInductor** (`torch._inductor.aoti_compile_and_package`) produces a `.pt2` package with compiled kernels. It is
  arch-specific in the same way. Not used by vLLM or SGLang serving paths as far as found.

---

## 6. TensorRT-LLM

- **The TensorRT engine backend has been removed; PyTorch is the only backend.** `trtllm-build` and
  `convert_checkpoint.py` are gone, and `LLM(backend="tensorrt")` raises. There is no engine-build step any more.
  https://nvidia.github.io/TensorRT-LLM/latest/legacy/tensorrt-backend-removal.html · https://nvidia.github.io/TensorRT-LLM/latest/release-notes.html
- Historical engine portability (TensorRT): by default a plan only works on the GPU model it was built on and with the
  TensorRT version that built it. The "hardware compatibility" levels (`kAMPERE_PLUS`, `kSAME_COMPUTE_CAPABILITY`) relax
  this at some performance cost. Version compatibility has existed since 8.6.
  https://docs.nvidia.com/deeplearning/tensorrt/latest/inference-library/engine-compatibility.html ·
  https://docs.nvidia.com/deeplearning/tensorrt/latest/inference-library/version-compatibility.html
- TRT-LLM has a prototype runtime memory checkpoint (sleep/wakeup) feature.
  https://nvidia.github.io/TensorRT-LLM/1.4.0rc3/features/sleep-wakeup.html

---

## 7. CUDA driver level

- **PTX JIT compute cache:** `CUDA_CACHE_PATH` (Linux default `~/.nv/ComputeCache`), `CUDA_CACHE_MAXSIZE` (1 GiB default
  on desktop and server in current docs; older docs say 256 MiB) and `CUDA_CACHE_DISABLE`. It is **automatically
  invalidated when the driver is upgraded**, so it is driver-sensitive. Only PTX that the driver JITs lands here. Code
  shipped as SASS/cubin for the exact arch needs no JIT.
  https://docs.nvidia.com/cuda/cuda-programming-guide/05-appendices/environment-variables.html ·
  https://developer.nvidia.com/blog/cuda-pro-tip-understand-fat-binaries-jit-caching/
- **Lazy loading:** `CUDA_MODULE_LOADING=LAZY` has been the default since CUDA 12.3 (12.2 on Linux) and needs driver
  ≥ 515 and runtime ≥ 11.7. It defers module loads until first use. No official numbers are published. Caveats: apps
  that pre-grab all VRAM can fail later module loads, and first-call latency shifts into warmup.
  https://docs.nvidia.com/cuda/cuda-programming-guide/04-special-topics/lazy-loading.html

---

## 8. Portability matrix (synthesis)

| Cache | Dir / env | Key (as read in source/docs) | Portable across machines if… | Prebuild CPU-only? |
|---|---|---|---|---|
| vLLM torch.compile | `$VLLM_CACHE_ROOT/torch_compile_cache` | env VLLM_* + VllmConfig + traced source + Inductor system (Triton key, CUDA ver, `sm_XY-SMcount`) + torch key | same vLLM/torch/Triton build, same model/config/flags, same chip **and SM count**; driver not keyed | **No** (needs GPU visible; key includes device) |
| Inductor FX/AOTAutograd / mega-cache | `TORCHINDUCTOR_CACHE_DIR`, Redis remote | torch key + Triton key + CUDA ver + device + graph | same torch+Triton+GPU | **No** |
| Triton kernel | `TRITON_CACHE_DIR` (~/.triton/cache), Redis remote | Triton ver/src + ptxas version + arch + options | same Triton (and its ptxas) + arch; driver must support that PTX/CUDA level | Possible with explicit `GPUTarget`; in practice no |
| Triton/FlashInfer autotune results | `VLLM_TRITON_AUTOTUNE_CACHE_DIR`, FlashInfer autotune cache | shape/config + device | same GPU model (timing-based) | **No** (needs benchmarking on GPU) |
| Fused-MoE JSON configs | shipped in package | E, N, device_name, dtype | same device_name | ships prebuilt; tuning itself needs GPU |
| FlashInfer JIT | `~/.cache/flashinfer/<ver>/<arch>/cached_ops` | FlashInfer version + target arch | same FlashInfer version + arch (+ same nvcc, not keyed) | **Yes** (`FLASHINFER_CUDA_ARCH_LIST`, or jit-cache/cubin wheels) |
| DeepGEMM JIT | `SGLANG_DG_CACHE_DIR` / `DG_JIT_CACHE_DIR` (~/.dj) | kernel source/params + compile config (nvcc) | same DeepGEMM + CUDA toolkit + arch | Likely (nvcc-based), but SGLang's precompile runs the model shapes on GPU; unverified |
| CUDA graphs | not persisted (vLLM); SGLang `--cuda-graph-persistence`/Foundry | memory layout, addresses, rank state | Foundry: deterministic layout, same stack | **No** |
| CUDA PTX JIT cache | `CUDA_CACHE_PATH` (~/.nv/ComputeCache) | invalidated on driver upgrade | same driver version + GPU | **No** |
| TensorRT engine (legacy) | plan file | TRT version + GPU model | same TRT + same GPU (or HW-compat mode) | No (built on target GPU) |
| vLLM engine snapshot (#51360) | snapshot | host + env + TP1 | same host/env only | No |

Driver-sensitive: the CUDA ComputeCache, and checkpoint/snapshot restores. Triton cubins and Inductor artifacts are not
keyed on the driver, but the driver must support the CUDA/PTX version they were built with.
