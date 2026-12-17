# ADR-136 — First-party realtime engines as product, run as ordinary apps

Status — direction accepted by the user, 2026-12-08 ET ([Plan 33](../plan/33-realtime-engines.md)).
Narrows [ADR-006](0006-vllm-omni-binding.md) and widens [ADR-027](0027-experimental-engine-extension.md)
from experimental to product. Keeps [ADR-056](0056-black-box-realtime-app-contract.md) as is. Not built.

**Amendment proposed 2026-12-17** by [ADR-152](0152-model-catalog-revisions-licences.md) §9 (Plan 39,
awaiting the user's review): a catalog model may first be served as a **preview** on a pinned stock
open engine or the lab's reference code (`serving_tier: preview`) before any Semafore engine exists.
The gates below then decide the **alias swap**: a tuned revision takes over the model's floating
name only after passing them and the same conformance suite as the preview; dated revisions keep
serving until their published retirement date. Rules 2 and 4 are unchanged.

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
11. **A family earns an engine only on two conditions** (user, 2026-12-08):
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
