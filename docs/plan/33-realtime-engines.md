# Plan 33 — First-party realtime engines, starting with Qwen3-TTS

## Completion status

- [ ] Implementation Done
- [ ] Environment Testing Done

Status — direction agreed with the user on 2026-12-08 ET. Every paid or hosted step keeps the fresh, exact approval rule.

Progress, 2026-12-08 ET (all in `semafore-engines`, CPU-tested only, no paid run):
- **E0a offline is done.** It holds pinned upstreams, the `sema-bench` runner, statistics, the WER wrapper, the frozen report, a CPU smoke test and the prepared RunPod scripts. The scoped reference run ran on 2026-12-11 (see E0a results below).
- **E0b offline is done** in `sema-bench --mode external` (see E0b below). It waits on a Plan 31 M0 stack.
- **Patch P1, an engine admission queue, was built and then reverted** at the user's request (2026-12-08). The platform already queues sessions at admission: `pkg/appcontrol` `QueueTimeout` and `QueueLimit`, plus org `max_queued`. It also scales on queued demand. The engine folder is back to pristine Nari.
- **The E0 Nari arm installs from the pristine upstream tree,** so our patches never leak into the comparison.
- **All benchmarking and judging runs through Semafore's core platform** (user decision, 2026-12-08). Every engine is deployed as an ordinary Semafore app and measured through the gateway. `semafore-engines/apps/` holds one generated spec per engine with identical platform settings (HTTP stream, one H100, same session limit, scaling and weights); all five pass the platform's `appspec` validator. `sema-bench` reaches each app the way a customer does: a one-use session grant per request, minted ahead from the app session key. The HTTP-stream path is proven through the real gateway locally (see E0b); session grants still need a hosted run.

ADR written with this plan: [ADR-136](../adr/0136-first-party-realtime-engines.md) (first-party realtime engines as product, run as ordinary apps).

This plan runs alongside [Plan 31](./31-scale-and-robustness.md) M0–M3, which keep platform priority: a faster engine doesn't help if sessions die. Plans 29–31 are built by another session. This track doesn't touch them.

## 1. Why

For realtime voice, the engine sets the latency, and the platform can't make an engine faster. Pipeshift's published Qwen3-TTS benchmark (pipeshift.com, 2026-10-26) shows the gap. It ran on one H100 SXM with the 1.7B CustomVoice model. The numbers are p95 time to first audio, with the median in brackets:

| req/s | Pipeshift | Nari Labs (OSS) | SGLang-Omni | vLLM-Omni tuned | vLLM-Omni stock |
| --- | --- | --- | --- | --- | --- |
| 1 | 24.6 (12.7) | 28.4 (18.7) | 45.7 (32.9) | 154.1 (139.5) | 234.2 (202.5) |
| 20 | 28.4 (15.8) | 54.3 (33.5) | 121.4 (54.4) | 282.8 (215.6) | 646.6 (430.5) |
| 40 | 33.7 (20.2), 0 failures | failed | failed | failed | failed |

On open engines we are 2–10× slower than Pipeshift, however good the platform is. Our own engines become the fast default for popular realtime models. They are shipped as pinned images that run as ordinary apps (ADR-056 holds).

User decisions (2026-12-08):
- **Engine base.** Fork Nari Labs' engine (`nari-labs/nari-qwen3-tts`, Apache-2.0) and own it. It is the fastest open engine, standalone, with CUDA graphs and TTFA profiles.
  - vLLM, SGLang and FlashInfer kernels are used as libraries.
  - "Extend upstream" means extending the best open upstream, not only plugging into vLLM or SGLang.
- **Code home.** A separate private repository, `semafore-engines` (github.com/semafore-inc/semafore-engines).
  - This repository keeps the ADR, this plan, the model-neutral benchmark lane and the app specs.
  - **No writer role there (user, 2026-12-08).** The single-writer rule and the agent harness apply only to this repository, not to `semafore-engines`.
    - Agents edit and commit there directly, coordinating through git, with no claim, release or handover packet.
    - Its `AGENTS.md` and `CLAUDE.md` record this. It supersedes "with its own writer" in ADR-136.
    - Paid-run approval and the no-credentials rule still apply there.
- **Benchmark GPU.**
  - Direct arm: a RunPod H100 SXM.
  - Through-Semafore arm: our Nebius stack, once M0 has one.
- **Engine scope: GPU speed only (user, 2026-12-08).** Engine changes only make each GPU step faster or let one GPU carry more streams.
  - Serving concerns stay in Semafore and are not rebuilt in the engine: admission and queueing, scaling, warm pools, recycle, cancel routing and metering.
  - The engine exposes what the platform needs (readiness, warm-up, cancel on disconnect, a capacity limit per replica), and Nari already has those.
- **Win bar, in stages:** E1 beats Nari, E2 holds under 100 ms p95 at 40 req/s, E3 reaches Pipeshift parity.
- **Engine rules (user, 2026-12-08; ADR-136 decisions 9–11):**
  - Language models use tuned vLLM or SGLang images. We build no language-model engine, including for the LLM part of a fused pipeline.
  - One engine per family. A shared core (scheduler, CUDA-graph runner, streaming and cancel, the platform contract) is extracted when the second family starts, not before.
  - A family gets its own engine only when the open engines miss our targets on that family's baseline through Semafore, and at least one named design partner or paying customer is asking for it.
  - Exception for now: text-to-speech on the Nari Labs base goes ahead without the demand condition, as the wedge.
- **Family order** is a candidate order, not a commitment. Each family after text-to-speech starts only when it meets the rules above: streaming speech-to-text, then full-duplex speech (Moshi or Haru class), then world models.
- **Customer weights, not custom engines.** Each first-party engine serves one model architecture and takes the customer's weights as input. Those weights can be a fine-tune, LoRA adapter or cloned voice of that architecture.
  - Customers on a supported architecture get the engine's speed with no engineering per customer.
  - Every other architecture runs as the customer's own container, like any app.
  - We don't build engines per customer. Paid custom engine work is an exception that needs the user's decision. It is taken only when the architecture looks likely to become a family we support anyway.

## 2. What exists

| Piece | Where | Reused for |
| --- | --- | --- |
| Paired direct-vs-platform load harness | `pkg/loadtest` (`sema-app load`, `direct_stream_url`), `infra/localstack/benchmark.py` | Through-Semafore arm (E0b) |
| GPU benchmark lanes | `infra/localstack/gpu_workers.py` (`bench_llm` is the template) | TTS lane, model-neutral workload |
| Raw no-platform baseline | `infra/validation/raw_container.py` (echo and vLLM modes only) | Engine modes for E0b |
| Benchmark fairness rules | [Plan 23](./23-performance-benchmark.md) §6, [Plan 24](./24-session-path-and-recycle.md) §7 | Model metrics stay in the lane, never in platform code |
| OpenAI-shaped speech provider | `sdk/crates/semafore-models/src/speech.rs` (`OpenAiSpeech`) | Talks to the engine's `/v1/audio/speech` unchanged |
| Interrupt and playback conformance | `sdk/protocol/conformance/` | Cancel-on-interrupt transcript (E4) |
| Experimental vLLM-Omni patches | `engine/` (ADR-027) | Not the base. Stays for the existing adapters |

Gaps (2026-12-08: the first is now covered in `semafore-engines`, see E0b):
- no TTS probe, TTFA onset detector or WER scoring;
- no SGLang or vLLM-Omni modes in the raw container;
- the pinned `/tmp` engine checkouts no longer exist.

## 3. Metrics and gates

The method is the one Pipeshift published, so our numbers compare with theirs cell by cell:

| Item | Rule |
| --- | --- |
| Client | Nari Labs' `tts-bench` (`nari-labs/benchmarks`, Apache-2.0), unmodified, pinned commit |
| Prompts | Seed-TTS English test set, 1,088 sentences, one preset voice; HTTP, full text up front, audio streamed back |
| Load | 1, 4, 8, 12, 20, 30 and 40 req/s, Poisson arrivals; seeds 0, 1 and 2; 30 s warm-up, at least 120 s measured; 120 s timeout |
| Time to first audio | Request sent → onset: 20 ms frames, 10 ms hop, DC-removed RMS ≥ -45 dBFS for 2 frames. First byte and leading silence also reported |
| Statistics | Nearest-rank p50 and p95; the reported value is the median of the 3 seeds; hierarchical bootstrap, 10,000 resamples |
| Failures | Timeout, error, stall or no audible speech counts as infinitely slow. Over 5% failures marks a load failed, with no p95. Capacity requires under 1% failures |
| Win | 95% interval and all 3 seeds agree on the direction |
| Fairness | Fresh server per run, one GPU per run, own CPU-core block, engine order rotated per load. Rerun if client p99 dispatch lag is over 50 ms |
| Correctness | WER via ByteDance Seed-TTS-eval, unmodified: Whisper large-v3, greedy, English, official normalization, mean of per-sentence WER. Calibration must reproduce 2.143% on Seed-TTS ground truth. Ours must be non-inferior |

A **reproduction gate** comes before any engine result counts: our runs of the open engines must land within about ±15% of Pipeshift's published cells at 1 and 20 req/s. If they don't, find the cause (driver, CUDA, CPU pinning) first.

## 4. Order of development

| Milestone | Theme | Depends on |
| --- | --- | --- |
| E0 | Baseline: reproduce the method on open engines, then through Semafore | — (E0b needs a Plan 31 M0 stack) |
| E1 | Our engine beats Nari at every load, WER no worse | E0 |
| E2 | Under 100 ms p95 at 40 req/s, under 1% failures | E1 |
| E3 | At or under 33.7 ms p95 at 40 req/s (Pipeshift parity) | E2 |
| E4 | Platform integration: pinned image, warm-up, snapshot, cancel on interrupt | E1, Plan 31 M3 |
| E5+ | Next families, each starting with its own E0 | E1 |

### E0 — Baseline

**E0a, direct arm.** Set up `semafore-engines`:
- Pin Nari's engine (the base), `tts-bench` and Seed-TTS-eval by commit, keeping LICENSE and NOTICE and keeping a ledger.
- Write a `bench/` runner that drives `tts-bench` across these engines:
  - vLLM-Omni 0.30.0, stock and tuned (`codec_chunk_frames=32`, `codec_chunk_ramp=[3,3,16,32]`);
  - SGLang-Omni, pinned;
  - Nari, best of its `ttfa` and `balanced` profiles.
- Add a statistics module with unit tests and a WER wrapper.
- Produce a frozen `report.json` with pins (commits, image digests, driver, CUDA) and a Markdown table shaped like Pipeshift's.
- Optional reference run on one RunPod H100 SXM pod: about 105 runs, about 14 hours with a fresh engine per run (about $63). It is not needed for judging, which runs through Semafore.
- The run passes when the reproduction gate passes and WER calibration is exact.

**E0a is a reference run, not the judge.** It only checks that our setup reproduces Pipeshift's published cells. Every milestone from here is judged through Semafore.

**E0a results, 2026-12-11 (RunPod H100 SXM, user-approved, scoped run).** The user chose a roughly 4-hour scope instead of the full 105-run matrix: Nari `ttfa` and SGLang-Omni at 1 and 20 req/s with 3 seeds, WER on every run, and an Nsight profile of Nari. Full write-up: `semafore-engines/docs/results/2026-12-11-e0a-h100-gate.md` (commit `a01295a`). All 12 runs were accepted with no failed requests. Audible TTFA p95 (p50) in ms, median of 3 seeds:

| Load | Nari ttfa | Pipeshift's Nari | SGLang-Omni | Pipeshift's SGLang-Omni |
|---|---|---|---|---|
| 1 req/s | 28.8 (20.7) | 28.4 (18.7) | 49.3 (37.4) | 45.7 (32.9) |
| 20 req/s | 43.8 (28.5) | 54.3 (33.5) | 126.5 (55.2) | 121.4 (54.4) |

- **The harness reproduces Pipeshift.** SGLang-Omni passes the ±15% gate at both loads, and Nari at 1 req/s. At 20 req/s Nari is 19% *faster* than published, so the bar our engine must beat there is about 44 ms p95, not 54. The gate stays `incomplete` because vLLM-Omni and Nari `balanced` were not run.
- **WER** ranged 1.3–3.3% across the 12 runs, against 2.143% on ground truth.
- **Profile (Nari, under Nsight).** GPU busy 25% at 1 req/s and 68% at 20 req/s, about 170k kernels/s with a mean kernel of 4 µs. At 20 req/s no kernel takes more than 5% of GPU time. fp32 cuDNN convolutions show the codec decoder runs in fp32. The E1 levers this points to, in order: the 32% idle time (scheduling and launch gaps), kernel fusion and larger CUDA graphs, and a bf16 channels-last codec decoder. No single hand-written kernel would help yet.
- **Open.** Under the profiler, Nari's engine crashed at 30 req/s (0% success) and returned 503 at 40. Whether it crashes without the profiler is not checked. Pipeshift reports Nari failing 45.6% of requests at 30 req/s.

**Newer reference evidence, reviewed December14:** the engine repository's
`docs/results/2026-12-13-r2-h100.md` supersedes E0a as the latest TTS comparison read here.
At20req/s ours46.0ms p95 vs Nari44.9ms is a statistical tie. At30/40req/s ours fails14.4%/35.2%
vs Nari100% in those scoped single-seed runs; both retain a qualified capacity of20 under the
1%-failure rule. That is improved overload survival, not an E1/capacity or through-platform win.
Later length/streaming and Omni/H200 work has its own engine records and proof limits.
The next credited baseline follows the [customer-win slice](customer-win-20261214.md), including
Reality Quest as application acceptance. No new paid run or architecture is authorized here.

**E0b, through Semafore.** Deploy every engine as a Semafore app (specs in `semafore-engines/apps/`) and point `tts-bench` at the gateway. This is the baseline E1–E3 are judged against.
- Reuse the E0 harness instead of adding a TTS lane to `infra/localstack/gpu_workers.py`. A Go lane would have to rebuild `tts_bench`'s method (onset detection, Poisson ladder, Seed-TTS prompts) inside `pkg/loadtest`.
  - `sema-bench run --mode external` measures two already-running arms with the same unmodified `tts_bench` and statistics: the raw engine container, and the app's route on the gateway.
  - `tts_bench` cannot send headers, so each arm goes through `sema_bench.forward_proxy`, a local streaming proxy. For a Semafore app it mints a one-use session grant per request from the app session key in the environment, ahead into a pool, so minting is not counted in TTFA. It answers `tts_bench`'s readiness probe locally, because every gateway request opens a metered session. All arms use the proxy, so its cost cancels in paired differences.
- Report the onset-TTFA overhead the platform adds (`report --compare-against semafore`).
- The platform's generic HTTP-stream overhead stays covered by the existing `pkg/loadtest` lanes.
- Engine knowledge stays in the benchmark repo, never in platform code.
- Proven locally on 2026-12-08: the local `sema-app gateway` now serves HTTP-stream apps (573d416). A CPU stub app measured with the unmodified `tts_bench` through the real gateway passed all 12 runs. The gateway added about 2.3–2.8 ms p95 over the direct arm at 2 and 8 req/s (CPU, bearer auth; the session-grant path still needs the hosted API).
- Settled from the code: the route is `{gateway}/v1/apps/{app}/stream/v1/audio/speech`, admitted by a session grant (`POST /v1/orgs/{org}/apps/{app}/session-grants`, valid 60 s). Open until a hosted stack exists: a real run through the gateway.
- SGLang-Omni's app builds the pinned commit from a Dockerfile, because it publishes no image at our pin (`semafore-engines` f0a8379).
- Run time through Semafore: apps stay running, so a run is about 2.7 min. The E0 matrix (105 runs) is about 6 hours on one H100 with apps deployed one after another. The earlier direct plan was about 14 hours because it restarted the engine for every run.

### E1 — Beat the fastest open engine

Profile the fork on the E0 harness, then work through these levers in order:
1. **TTFA-priority scheduling.** The first codec chunk of a new request goes ahead of later chunks of requests already streaming, under a deadline-aware step budget.
2. **No leading silence at any concurrency.** SGLang-Omni's trim stops past 24 streams.
3. **Throughput levers.** CUDA graphs across the batch-size ladder, and a tuned codec chunk ramp: a small first chunk, then larger ones.
4. **Quantization. FP8 weights and KV, each gated on WER non-inferiority.

Admission is not a lever. Nari's failure at 40 req/s is a throughput limit of one GPU. Behind Semafore, bursts past a replica's capacity are queued and scaled by the platform. The engine's own job is to raise that capacity.

The speed bars (E1–E3) are judged through Semafore: each engine is a Semafore app with the same platform settings, measured through the gateway, so the engine is the only difference between arms. That is the number a customer gets. Pipeshift's published cells and the E0a direct run stay as a reference, not as the bar.

Each lever lands as its own change with a targeted rerun. E1 is claimed only after a full ladder rerun.

**E1 is the go/no-go point** for investing further in GPU performance engineering, which is a hiring or time question.

### E2 — Hold under 100 ms p95 at 40 req/s

- Batch the codec decoder across streams.
- Overlap the talker and decoder steps on separate CUDA streams.
- Use speculative or multi-token prediction where the model allows it.

### E3 — Pipeshift parity

- Kernel fusion and custom kernels where profiles show the gap.
- Extend the load range past 40 req/s to find our break point.

### E4 — Platform integration, generic and opt-in

- **App spec.** A digest-pinned image plus an app spec, a starter-like entry under `apps/engines/qwen3-tts/`.
- **Readiness.** `/ready` covers graph capture and a warm-up request, which maps to the ADR-130 `warmup`.
- **Snapshots.** A snapshot-safe startup for ADR-127, tested on the M3 spike.
- **Customer weights.** The app spec points the engine at the customer's weights for the supported architecture: full fine-tunes, LoRA adapters and voice prompts or cloned voices.
  - The engine checks that the weights match the architecture at startup and fails readiness with a clear error if they don't.
  - Engine qualification is per architecture and image, not per customer. Customer weights get a smoke check and a WER check on their own prompts, but not a new full qualification.
  - Engine and model names stay in the image and app spec, never in platform code (ADR-056 rule 4).
- **Capacity per replica.** The app spec sets Semafore's per-replica limit from the measured capacity, and the engine's `--max-active-requests` is at or above it. The platform does all queueing and scaling, and the engine has no queue of its own.
- **Cancel on interrupt.** On WebSocket close or a cancel call, generation stops within one step, so barge-in actually cancels audio still being generated. Add a conformance transcript for this.
- **Later.** Per-session KV kept across turns (ADR-055), and the soak and cold-start lanes of Plan 31 M1 and M3 using this image as a voice workload.

### E5+ — Next families

Each family starts only when it meets the engine rules (open engines miss on its baseline, and customers are asking). Its first step is its own E0 against the best published method. Before the second family's engine work, extract the shared core. Candidates:
1. streaming speech-to-text;
2. full-duplex speech (Moshi or Haru class);
3. speech-to-text, LLM and text-to-speech on one GPU with no network hop (the LLM part runs tuned vLLM or SGLang, not an engine of ours);
4. world models.

## 5. Approvals and boundaries

- **Paid runs.** No paid run without the user's fresh, explicit approval. Each pod gets a quoted shape and hourly price first.
  - Register it in `active_resources` before it starts.
  - Run it detached, in a Terminal tab the user can watch.
  - Tear it down only on the user's word.
- **Outward-facing steps.** Creating or pushing the private GitHub repository needs the user's word.
- **Credentials.** None in files. Hugging Face tokens stay in the process environment.
- **Platform code.** No model or engine names in platform code (ADR-056 rule 4).
- **Writer roles.** The engine repository has its own writer. This repository's writer rules are unchanged.

## 6. Decisions needed from the user

- ~~Before E0a: approve the RunPod pod~~ (approved and run, 2026-12-11).
- At E1: whether to fund sustained GPU performance work (hiring or time) for E2 and E3.
- At E4: whether first-party engine images are listed as starters in `sema-app init`, and under what name.
- Whether to send changes upstream to Nari Labs, decided per change.
- Any paid custom engine work for one customer's architecture, decided case by case (customer weights on supported architectures need no decision).
