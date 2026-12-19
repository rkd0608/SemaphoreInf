# ADR-136 — First-party realtime engines as product, run as ordinary apps

Status — direction accepted by the user, 2026-12-08 ET ([Plan 33](../plan/33-realtime-engines.md)).
Narrows [ADR-006](0006-vllm-omni-binding.md) and widens [ADR-027](0027-experimental-engine-extension.md)
from experimental to product. Keeps [ADR-056](0056-black-box-realtime-app-contract.md) as is. Not built.

**Amendment accepted (user, 2026-12-17)** by [ADR-152](0152-model-catalog-revisions-licences.md) §9 (Plan 39): a catalog model may first be served as a **preview** on a pinned stock
open engine or the lab's reference code (`serving_tier: preview`) before any Semafore engine exists.
The gates below then decide the **alias swap**: a tuned revision takes over the model's floating
name only after passing them and the same conformance suite as the preview; dated revisions keep
serving until their published retirement date. Rules 2 and 4 are unchanged.

**Amendments 1–5 (user, 2026-12-12 to 2026-12-19)**, recorded under [Amendments](#amendments): speech
to speech is the second family; **decision 11's demand condition is removed for every family**
(2026-12-14; the open-engine condition stays); world models are the third family; engines are
organized as runtime, class and model; **no GPL code in an engine or in any image Semafore ships**;
video encoding is owned by the Runtime SDK under [ADR-154](0154-video-encoding-ownership.md).

## Context

For realtime voice, the engine sets the latency. The platform can't make an engine faster.

Pipeshift's published Qwen3-TTS benchmark (2026-10-26) ran on one H100 SXM with the 1.7B CustomVoice model. It uses the open tts-bench client and the Seed-TTS English set, and measures onset time to first audio. p95 at 1 and 20 req/s:

| Engine | 1 req/s | 20 req/s |
|---|---|---|
| Pipeshift (proprietary) | 24.6 ms | 28.4 ms |
| Nari Labs (Apache-2.0) | 28.4 ms | 54.3 ms |
| SGLang-Omni | 45.7 ms | 121.4 ms |
| vLLM-Omni, tuned | 154.1 ms | 282.8 ms |

- **At 40 req/s, only Pipeshift held.** It reached 33.7 ms with 0 of 41,337 requests failed; every open engine failed more than 5% of requests.
- **What makes Pipeshift faster:** scheduling for the first audio chunk, and not sending leading silence (vLLM-Omni sends about 90 ms at p95).
- **On open engines we are 2–10× behind,** however good the session path is.

The fastest open engine, Nari Labs', is a standalone engine with CUDA graphs and TTFA profiles. It is not a vLLM or SGLang plugin. Plugin work on vLLM-Omni would start from the slowest column.

## Decision

1. **First-party engines are a product.** They are the fast default for popular realtime models and ship like starters: digest-pinned images with app specs that customers pick.
2. **They run as ordinary apps.** The platform treats them exactly like any customer container. No model, engine or protocol names go into base-tier platform code (ADR-056 rule 4). Engine work only makes GPU steps faster (user, 2026-12-08). Serving concerns stay in the platform and are not rebuilt in an engine: admission and queueing, scaling, warm pools, recycle, cancel routing and metering.
3. **Separate repository.** Engine source lives in the private `semafore-engines` repo, with its own writer. This repo holds only the decision, the plan, the model-neutral benchmark lane and the app specs.
4. **Extend the best open upstream; don't rewrite.** Forking an Apache-2.0 (or similarly permissive) engine is allowed, under these conditions:
   - the upstream commit is pinned;
   - LICENSE and NOTICE are kept;
   - our changes are listed in a patch ledger.

   vLLM, SGLang and FlashInfer kernels are used as libraries. Whether to merge changes upstream is decided per change. The first base is `nari-labs/nari-qwen3-tts`.
5. **Baseline first, per model family.** Each family starts by reproducing the best published method on open engines. A reproduction gate must pass before any engine result is credited. Every engine result is judged through Semafore's core platform (user, 2026-12-08): each compared engine, ours and the open ones, runs as a Semafore app with identical platform settings and is measured through the gateway, so the number is the one a customer gets. A bare-engine run is only a reference.
6. **Correctness gates every release.** Word error rate is measured on the same test set and must be non-inferior (bootstrap CI), so quantization or scheduling can't quietly make the audio worse. Failures and playback gaps are reported along with latency.
7. **Platform integration stays generic and opt-in.** Engines may use the following; none of it names the engine:
   - ADR-130 `warmup`, covering graph capture and a warm-up request;
   - ADR-127 snapshot-safe startup;
   - cancel on disconnect or interrupt, so barge-in stops audio that is still being generated;
   - the per-session state contracts (ADR-055).
8. **Customer weights, not custom engines** (user, 2026-12-08). An engine serves one model architecture and takes customer weights as input: fine-tunes, LoRA adapters, and voice prompts or cloned voices of that architecture.
   - Qualification is per architecture and image, not per customer.
   - Other architectures run as the customer's own container.
   - We don't build engines per customer. Paid custom engine work is an exception that needs the user's decision.
9. **No first-party language-model engine** (user, 2026-12-08). Language models run on tuned vLLM or SGLang images, delivered as starters. This also holds inside a fused realtime pipeline (speech-to-text, LLM and text-to-speech on one GPU): its LLM part runs vLLM or SGLang, as a library or a co-located container, never an engine of ours.
10. **One engine per family, with a shared core extracted before the second family** (user, 2026-12-08). When work on a second family starts, the parts both engines really use move into one shared core: the request scheduler, the CUDA-graph runner, streaming and cancel handling, and the readiness and capacity contract the platform relies on. Nothing is extracted ahead of a second engine that needs it.
11. **A family earns an engine only on two conditions** (user, 2026-12-08; *the demand condition was
    removed for every family by amendment 2, 2026-12-14; only the open-engine condition remains*):
   - the open engines miss our targets, measured by that family's own baseline run through Semafore (decision 5);
   - customers are asking for it: at least one named design partner or paying customer wants that family.
   - Exception, for now: the first family, streaming text-to-speech on the Nari Labs base, goes ahead without the demand condition. It is the wedge. The open-engine condition still holds, and Pipeshift's published numbers already show the open engines missing.

## Gates

- An engine image ships only after its family's baseline report and its own report show:
  - a win under the Plan 33 statistics rule (95% CI and all seeds agree);
  - WER non-inferior;
  - failures at or below the open engines at every load.
- Every shipped image records its upstream commit, patch ledger hash, image digest, and the driver and CUDA it was qualified on.

## Consequences

- ADR-006's documented-surfaces-only rule still covers adapters for third-party engines. It no longer limits first-party engines.
- ADR-027's experimental vLLM-Omni patch series stays where it is. It is not the base for first-party engines.
- GPU performance engineering becomes a standing cost and a hiring question. Plan 33 E1 (beating the fastest open engine) is the go/no-go point for investing further.
- Engine work scales with the number of architectures we support, not the number of customers. The supported list stays short, a few of the most-used realtime models.
- Platform order is unchanged: Plan 31 M0, M1, M2 and M3 come first. The engine track runs alongside them.

## Amendments

Amendments 1–4 were staged in `semafore-engines/docs/pending-semaphoreinf/adr-0136-amendment.md`
while this checkout had a single writer, and are applied here as written, with the corrections
noted in italics. Amendment 5 is new (Plan 40 A8).

### Amendment 1 — speech to speech as the second family (user, 2026-12-12 ET)

1. **Speech to speech is the second engine family**, with `Qwen/Qwen3-Omni-30B-A3B-Instruct`
   (Apache-2.0, revision `26291f79…`) as its first model. A full-duplex model may follow on the
   same core.
2. **Demand condition (decision 11) overridden for this family for now**, as for the first one.
   No named design partner yet. The open-engine condition still applies: the family stops if its
   baseline through Semafore shows the open engines already meet the targets. *(Superseded for
   every family by amendment 2.)*
3. **Decision 9 is kept by a hybrid split.** The thinker (the language-model half) runs on vLLM or
   SGLang used as a library, through public APIs only. The engine owns the speech half (talker,
   code predictor, codec) and the realtime work around it: scheduling, streaming, interruptions,
   session handling and the platform contract. Running the thinker ourselves would need a further
   amendment.
4. **The shared core (decision 10) is built during the TTS work**, since Qwen3-TTS and
   Qwen3-Omni's speech half share the talker, code predictor and codec stack. It is still extracted
   into its own module only when the second engine uses it. *(Narrowed by amendment 4.)*
5. **No session-state capture.** Unlike the MiniCPM-o work, this family does not capture, move or
   restore session state; context between turns comes from the library's prefix caching.
6. **Positioning: a realtime inference optimizer.** Like Baseten and Modal we build on vLLM and
   SGLang rather than compete with them. Open engines are the self-hosted baseline; engine results
   are also compared, end to end, with other platforms serving the same model and with closed
   realtime APIs (paid measurements need fresh approval).
7. **Decision 8 is widened for the future.** Optimizing a customer's own realtime model becomes
   part of the business later; until then it stays the paid exception decision 8 describes. Every
   engine is built so that step is small: the core never names a model; each model is a module
   behind a model-definition interface; tuning is configuration; customer modules and weights
   stay in that customer's org and never enter the shared core; the benchmark lane takes any app
   with a customer-supplied quality set; qualification is per image. Time to optimize a new model
   is measured from the first model on.

Plan: the speech-to-speech engine plan staged as
`semafore-engines/docs/pending-semaphoreinf/plan-36-speech-to-speech-engine.md` *(its number 36 is
taken here by the customer-GPU plan, so it takes the next free number when applied)*. Targets and
guardrails live in the `semafore-engines` repo (`docs/engine/`).

### Amendment 2 — no demand condition for new families (user, 2026-12-14 ET)

1. **Decision 11's demand condition is removed for every family.** A family no longer needs a
   named design partner or paying customer. In the user's words: "definitely open to releasing
   full duplex realtime speech models, world models, and video models."
2. **The open-engine condition stays.** A family earns an engine of ours only if the open engines
   miss our targets, measured by that family's own baseline through Semafore (decision 5). Where
   they don't, the family ships as a tuned open-engine starter instead.
3. **Candidate families:** full-duplex realtime speech, world models and video models (and, by
   Plan 40, realtime avatars), alongside speech to speech (amendment 1).

### Amendment 3 — world models as the next family (user, 2026-12-14 ET)

1. **World models are the third engine family**, with `Overworld/Waypoint-1.5-1B` (revision
   `391f9282…`) as its first model and Skywork Matrix-Game as the second module on the same core.
   No named customer needed (amendment 2). *(Plan 40, 2026-12-19: the second module is
   Matrix-Game 3.5, with Matrix-Game 2.0 (MIT) as its baseline. The staged text called Waypoint's
   weights Apache-2.0; Plan 40 found no LICENSE file on Hugging Face and GPL headers in upstream
   code, so its class is set by an ADR-152 licence record, not by this amendment.)*
2. **The open-engine condition applies.** Baseline: NVIDIA FlashDreams (Apache-2.0) and the
   diffusers pipeline as Semafore apps on one H100. The family stops if the baseline already meets
   the targets, or if our engine cannot reach 1.5× its sessions per GPU.
3. **No GPL code in an engine.** Overworld's `world_engine` (GPL-3.0) may run only as a separate
   baseline app. *(Widened by amendment 5 to every image Semafore ships.)*
4. **Units for metering are session-seconds at a resolution tier**, counted by the gateway from
   session start and end; the engine keeps no ledger (decision 2). Each tier is its own catalog
   model and revision ([ADR-155](0155-realtime-video-sessions.md) §6).
5. **Video encoding is owned by the Runtime SDK** ([ADR-154](0154-video-encoding-ownership.md)).
   *(The staged text left this open and pointed to a proposal; amendment 5 settles it.)*

Plan, survey and targets: `semafore-engines` `docs/engine/world-waypoint-plan.md`; hosting and the
paid-run gates: [Plan 40](../plan/40-world-and-avatar-hosting.md).

### Amendment 4 — classes, runtimes and models in one engine core (user, 2026-12-16 ET)

1. **Engines are organized as runtime, class and model.** A runtime is how GPU work is scheduled
   (`clocked`, `stream`, `job`). A class is a product shape: protocol, inputs, outputs, unit and
   quality metric (world, voice-tts, voice-s2s, interactive video, avatar, video). A model is one
   checkpoint with a runner for its class's runtime. Many models per class; classes share runtimes.
2. **Decision 10 is narrowed, not dropped.** Model-agnostic mechanism proven by two runners
   (the clocked runtime, CUDA-graph buckets, the registry, app rendering, the conformance kit)
   lives in `semafore-core` now. The stream runtime is still pulled out in O4, from Qwen3-TTS and
   the Qwen3-Omni talker.
3. **Every model's `app.json` is rendered from the engine registry.** It carries the class's
   protocol and path, the model id, and a measured `sessions_per_replica`; rendering refuses an
   unmeasured capacity. No new fields are added to the ADR-056 contract by this amendment
   *(ADR-154 later adds one generic field, `session.video_out`, for any app that emits video)*.
4. **Platform follow-ups (SemaphoreInf):**
   - the Model APIs catalog keys each offering by class and model id;
   - the gateway meters by the class's unit (session-seconds for clocked classes);
   - routing and warm pools stay per app (one app per model).

Design: `semafore-engines` `docs/engine/architecture.md`.

### Amendment 5 — no GPL in any shipped image; video encoding owner (user, 2026-12-19 ET, Plan 40)

1. **No GPL code in an engine, the Runtime SDK, or any image Semafore ships.** GPL tools (for
   example Overworld's `world_engine`, x264) may run only as separate baseline apps used for
   measurement, never linked into or bundled with a Semafore image. Each image's dependency licence
   check enforces it. (Default from the encoding report, adopted with Plan 40 decision 4.)
2. **Engines hand frames over; they never encode for delivery.** The Runtime SDK (`semafore-media`)
   encodes, VP8 with libvpx on the GPU host's CPU by default and NVENC where the GPU has it, as
   [ADR-154](0154-video-encoding-ownership.md) specifies. An engine's last step is converting frames
   to I420 on the GPU and handing host-memory frames with generation timestamps to the SDK.
3. **Video classes are judged by the frame-rate SLO** of [ADR-152 §6.5](0152-model-catalog-revisions-licences.md)
   instead of a first-audio bar. The gates above apply with that SLO in place of latency, and with
   the class's quality guardrails in place of WER.
