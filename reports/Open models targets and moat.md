# Win open duplex voice, then own the tuning loop

Semafore should serve the open full-duplex speech-to-speech models that nobody else hosts. Those are MiniCPM-o 4.5, Haru-4B and Qwen3-Omni now, Sophon-Realtime v2 next, and Apache-licensed world models after that. Alongside them it should run Qwen3-TTS as the engine showcase, and keep PersonaPlex and Nemotron VoiceChat as playground and benchmark baselines. The market gap is real but temporary. Hugging Face's provider map shows **no hosted any-to-any model at all and only one hosted audio-to-audio model** (PersonaPlex on fal). Meanwhile vLLM-Omni added Qwen3-Omni, MiniCPM-o 4.5, Haru and PersonaPlex in November 2026, so self-hosting is getting easier for everyone. Two findings should change current plans.

The first is that the licence rule, as written, blocks almost the whole catalog. A Hub API check in this report found **no LICENSE file in the Hugging Face repo of Qwen3-Omni, Haru-4B, MiniCPM-o 4.5, Sophon v2, PersonaPlex, Qwen3-TTS, Kokoro, Voxtral Realtime, Qwen3-ASR, Cohere Transcribe 2.0, Chatterbox or Waypoint-1.5**. Qwen3-Omni's tag also reads `license: other`, not Apache-2.0, so neither current pilot can reach the API without a rule change or a recorded review.

The second is that the metric that matters is sessions per GPU at a stated latency, measured against a pinned baseline. Price follows from it. Hosted session-billed full-duplex sells at **$0.05 to $0.09 per minute** (OpenAI gpt-live, Google gemini-live-duplex). Under a stated GPU-cost assumption, a $0.02 per minute catalog price clears Semafore's 70% catalog margin with about 7 fully used sessions per H100.

For a moat, the evidence points to an Applied Compute-style loop built for realtime models: simulate callers, score turn-taking and latency, tune adapters, and hot-swap them on the same engine. **No vendor sells speech-to-speech post-training today**, while post-training is already a proven revenue line: Applied Compute passed $100M ARR in under 18 months and is being bought for $4.5B. The rest of this report sets out what to serve, the numbers to hit, three ranked moat options, and the decisions left for the user.

*Conventions used throughout.* A claim with an inline link comes from that source, as read by the research notes on 2026-12-17. A claim marked **(project)** comes from Semafore's own brief, Plan 39 or the repository. A claim marked **(checked)** was verified in this report against the Hugging Face Hub API on 2026-12-17. Anything labelled **Inference** is this report's own reasoning, not a sourced fact. Download counts are Hugging Face's rolling 30-day figures.

## No major host serves an open full-duplex model under a permissive licence

The open speech-to-speech field changed in October to December 2026. A wave of Apache-2.0, natively full-duplex models arrived and joined the older MiniCPM-o 4.5 and Qwen3-Omni:

- Haru-4B and Haru-122B
- Sophon-Realtime v2 and Sophon-Realtime-4B-Flash
- AmphionLive
- Sage-Interaction
- Realtime-Venus

Demand is concentrated, and the most-downloaded models are mostly unhosted:

- **Qwen3-Omni-30B-A3B** has **308,587 downloads**. It is turn-based and served on two 80 GB GPUs under vLLM-Omni ([HF](https://huggingface.co/Qwen/Qwen3-Omni-30B-A3B-Instruct); [vLLM blog](https://vllm.ai/blog/2026-11-26-vllm-omni-unified-duplex)).
- **NVIDIA PersonaPlex-7B** has **313,323 downloads and 3,079 likes**. That makes it the most-used open duplex model, but it ships under the NVIDIA Open Model License ([HF](https://huggingface.co/nvidia/personaplex-7b-v1)).
- **MiniCPM-o 4.5** has **144,125 downloads**. It is a 9B full-duplex model that takes video and audio in. On vLLM-Omni it reached a median commit-to-first-audio of **121.2 ms with eight duplex sessions on one H100** ([HF](https://huggingface.co/openbmb/MiniCPM-o-4_5); [vLLM blog](https://vllm.ai/blog/2026-11-26-vllm-omni-unified-duplex)).
- **Haru-4B** drew **1,475 likes in five weeks**. It is a 5.27B full-duplex model in nine languages, needs about 12 GB of GPU memory, and comes with a vLLM-Omni plugin ([HF card](https://huggingface.co/higurashi-ai/Haru-4B)).
- **Sophon-Realtime v2 29B** runs on one 80 GB GPU and adds a parallel "thinking stream" and tool calls. Its scores are self-reported: 97.1 on Big Bench Audio and 49% Pass@1 on tool calls ([HF card](https://huggingface.co/adventists-ai/Sophon-Realtime-v2-29B)).

Alibaba's newer Qwen3.5-Omni and Qwen Audio 3.0 realtime models are hosted products only. There are no Qwen-organisation weights on Hugging Face ([HF search](https://huggingface.co/models?search=Qwen3.5-Omni); [The Decoder](https://the-decoder.com/?p=33841)). That leaves Qwen3-Omni, now 15 months old, as the newest open Qwen omni model.

Supply has not followed demand. Hugging Face's inference-provider map lists **only PersonaPlex on fal** under audio-to-audio and **nothing** under any-to-any ([HF providers API](https://huggingface.co/api/models?inference_provider=all&pipeline_tag=audio-to-audio)). Together's voice page lists TTS and ASR but no speech-to-speech model ([Together voice](https://together.ai/solutions/voice)), and Baseten's speech-to-speech library category is empty ([Baseten library](https://www.baseten.co/library/)). The only open speech-to-speech model on a large host is fal's PersonaPlex at **$0.001 per compute-second, about $0.06 per minute** ([fal PersonaPlex](https://fal.ai/models/fal-ai/personaplex/llms.txt)).

The Artificial Analysis speech-to-speech board is led by proprietary systems: Gemini Live Duplex scores 91 and Phonic 90. Haru, Sophon, MiniCPM-o and LFM are not listed at all ([AA S2S](https://artificialanalysis.ai/speech-to-speech)).

**Inference:** three facts together make the opening clear: permissive licences, models that fit one or two H100s, and no competing host. Neutral, independently run numbers are also missing for most of these models, and Semafore's benchmarks could be the first.

The gap will close quickly. vLLM-Omni now supports MiniCPM-o 4.5, Qwen3-Omni, Haru-4B and -122B, Nemotron VoiceChat and PersonaPlex ([vLLM blog](https://vllm.ai/blog/2026-11-26-vllm-omni-unified-duplex)). Any GPU host can therefore stand up a preview within days. **Inference:** being first with a preview buys weeks, not a moat. What lasts is a measured lead in sessions per GPU at the latency bar, plus whatever sits around the model, which is the subject of the moat section.

Beyond speech-to-speech, the commodity layers are already crowded:

- **TTS.** Kokoro sells at $0.99 per million characters and Chatterbox at $1.00 on DeepInfra. Qwen3-TTS sells at $20 per million characters on both DeepInfra and Together ([DeepInfra TTS](https://deepinfra.com/models/text-to-speech); [Together voice](https://together.ai/solutions/voice)). **Inference:** the Qwen3-TTS price leaves room to undercut on a realtime streaming endpoint. Breadth of TTS catalog is not a differentiator.
- **World models.** Several are open under Apache or MIT: Waypoint-1.5, Matrix-Game-4.0, LingBot-World-fast, DreamX-World-5B and ABot-World-0 ([Waypoint-1.5](https://huggingface.co/Overworld/Waypoint-1.5-1B); [Matrix-Game-4.0](https://huggingface.co/Skywork/Matrix-Game-4.0)). Download counts are in the hundreds to low thousands, against hundreds of thousands for speech models, so demand is early. fal and Reactor are already building realtime world-model hosting.

### Which models to serve, in order

| Tier | Model | Why | Licence status under Semafore's rule |
|---|---|---|---|
| Now: API after review | **MiniCPM-o 4.5** (9B, duplex, vision) | Proven vLLM-Omni path (121 ms at 8 sessions on one H100); 144k downloads; unhosted | Card and GitHub say Apache-2.0; no HF LICENSE file (checked) |
| Now: API after review | **Qwen3-Omni-30B-A3B** (turn-based, 2 GPUs) | Highest demand; pilot work already under way (project) | HF tag `other` with `license_name: apache-2.0`; no HF file (checked); GitHub Apache-2.0 |
| Now: API after review | **Haru-4B** (5.27B, duplex, 9 languages) | About 12 GB, so many sessions per GPU; weights already packed locally (project) | Apache-2.0 tag; no HF file (checked); card also says "released for research", which needs review |
| Now: API, engine showcase | **Qwen3-TTS-12Hz 1.7B** | Semafore's TTS engine family (project); 4.4M downloads; $20 per million characters elsewhere | Apache-2.0 tag; no HF file (checked) |
| Now: playground and benchmark only | **PersonaPlex-7B**, **NemotronLabs VoiceChat 11B** | Reference baselines for duplex dynamics (AA Full Duplex Bench: PersonaPlex 91.0, VoiceChat 52.9) | NVIDIA Open Model License; OpenMDW-1.1 |
| Next | **Sophon-Realtime v2 29B** | Reasoning and tools on one GPU; 14 languages; OpenAI-Realtime-compatible | No HF file; base "Qwen3.8-27B" licence unverified |
| Next | **AmphionLive-1.0-9B** or **Realtime-Venus** | Duplex with tool use (Amphion) or vision (Venus) | **Pass the rule as written**: LICENSE and NOTICE files present (checked) |
| Next, as bundle parts only | Voxtral-Mini-4B-Realtime, Cohere Transcribe 2.0, Kokoro | Complete a cascaded stack inside realtime sessions | Apache-2.0 tags; no HF files (checked for Voxtral, Cohere, Kokoro) |
| Later | **Waypoint-1.5**, **Matrix-Game-4.0**; LongCat-Video-Avatar 1.6, Live-Avatar | World and avatar families; Waypoint plan and slot_attention kernel exist (project) | Apache or MIT tags; Waypoint has no HF file (checked) |
| Do not host | Fish Realtime1-Mini-Thinker, Sophon-Realtime-4B-Flash, LingBot-World v2, Haru-122B (for now) | Fish's licence forbids any hosted service without a written agreement; the Sophon 4B "brain" DuplexJev-4B-Para is cc-by-nc-4.0; LingBot v2 is cc-by-nc-sa; Haru-122B needs about 250 GB in BF16 | ([Fish LICENSE](https://huggingface.co/fishaudio/realtime1-mini-thinker/raw/main/LICENSE); [DuplexJev](https://huggingface.co/adventists-ai/DuplexJev-4B-Para); [LingBot v2](https://huggingface.co/robbyant/lingbot-world-v2-14b-causal-fast); [Haru-122B](https://huggingface.co/higurashi-ai/Haru-122B-A10B-Preview)) |

Sources for the table: the per-model links in this section; [AA S2S](https://artificialanalysis.ai/speech-to-speech); licence-file status checked against the Hugging Face Hub API on 2026-12-17.

## The licence-file rule fails 13 of the 15 repos checked

Semafore's rule lists a model on the API only if its licence is Apache-2.0, MIT or BSD-2/3 *and* the repository's licence file agrees with the declared licence (project). The rule is sound in intent, but it was written assuming that a licence file exists. On Hugging Face, it usually does not.

Fifteen candidate repos were checked against the Hub API ([HF API](https://huggingface.co/api/models/Qwen/Qwen3-Omni-30B-A3B-Instruct)). Only Realtime-Venus and AmphionLive carry LICENSE and NOTICE files. Every other repo has a licence tag in the card's YAML and nothing to compare it against. That includes both Plan 39 pilots and Semafore's own TTS engine family. Qwen3-Omni is worse off than the rest: its machine-readable tag is `license: other`, and "apache-2.0" appears only as a free-text `license_name` (checked).

Under a literal reading, therefore:

- **Qwen3-Omni, Haru-4B, MiniCPM-o 4.5, Sophon v2, Qwen3-TTS, Kokoro, Voxtral, Qwen3-ASR and Cohere Transcribe are all playground-only.**
- The Model APIs catalog would launch with two low-demand models: Realtime-Venus at 3,021 downloads and AmphionLive at 1,032.

The publisher's GitHub repository usually closes the gap:

- Haru, MiniCPM-o, Sophon and Qwen3-Omni each publish an Apache-2.0 licence on GitHub ([Haru GitHub](https://github.com/higurashi-ai/Haru); [MiniCPM-o GitHub](https://github.com/OpenBMB/MiniCPM-o); [Sophon GitHub](https://github.com/adventists-ai/sophon-realtime); [Qwen3-Omni GitHub](https://github.com/QwenLM/Qwen3-Omni)).
- The model landscape notes flag MiniCPM-o's card text, which reads "weights and code are open-sourced under Apache-2.0" ([HF card](https://huggingface.co/openbmb/MiniCPM-o-4_5)).

A licence file in the GitHub repo does not settle everything, and the review has to catch the rest:

- **Card wording can contradict the tag.** Haru-4B is tagged Apache-2.0, yet its card calls it a "pretrained base model, released for research" ([HF card](https://huggingface.co/higurashi-ai/Haru-4B)).
- **Derivatives inherit their base model's licence.** Sophon's 4B model carries an Apache LICENSE file, but its brain model is tagged cc-by-nc-4.0 ([DuplexJev-4B-Para](https://huggingface.co/adventists-ai/DuplexJev-4B-Para)). Orpheus is tagged Apache-2.0 but is built on Llama-3.2-3B ([HF](https://huggingface.co/canopylabs/orpheus-3b-0.1-ft)).

**Inference:** the right fix is to make the rule's evidence explicit, not to weaken it. A model passes when all four of these hold:

1. The declared licence is on the allowlist.
2. A licence text that agrees with it exists in the HF repo *or* in the publisher's official source repository, linked from the card or under the same organisation.
3. Nothing in the card's prose restricts use, such as "research only" or "non-commercial".
4. Every base model in its lineage also passes.

Each passing model should get a dated licence record that stores the URLs and commit hashes it was judged on. This keeps the rule's purpose, which is catching repos whose tag and actual terms disagree, without blocking nearly the whole catalog.

## Keep Qwen3-Omni first for plumbing, but make the first duplex pilot API-listable

The current order is Qwen3-Omni first, then PersonaPlex (project). Two arguments favour changing it.

The first is licence status. **Neither pilot can be sold today**: PersonaPlex is blocked by its licence, and Qwen3-Omni by its tag and the missing file.

The second is engine economics. Qwen3-Omni needs two 80 GB GPUs per replica and 70.5 GB of BF16 weights (project; [vLLM blog](https://vllm.ai/blog/2026-11-26-vllm-omni-unified-duplex)). Its only published latency is a "theoretical" 234 ms first packet from cold start, taken from the September 2025 paper ([arXiv 2509.17765](https://arxiv.org/abs/2509.17765)). So it is the most expensive per session of the candidates, and its behaviour is the least measured. PersonaPlex, by contrast, already has community numbers to beat:

- On one A800, vLLM-Omni community work went from fewer than 16 to **80 concurrent sessions** ([vllm-omni PR #8329](https://github.com/vllm-project/vllm-omni/pull/8329)).
- NVIDIA reports 96 realtime requests on one RTX Pro 6000 ([NVIDIA/personaplex](https://github.com/NVIDIA/personaplex)).
- The reference implementation makes 17 synchronised host round trips per generated frame ([TensorRT-Model-Connect #504](https://github.com/NVIDIA/TensorRT-Model-Connect/issues/504)). That is an obvious target for CUDA graphs and slot caches.

**Recommendation (Inference):** Qwen3-Omni stays the first pilot for the gateway, playground and billing path, since the R3 front door has merged (project) and stopping now would waste that work. API listing waits for a licence record under the clarified rule. The second slot changes:

- **MiniCPM-o 4.5 becomes the first full-duplex API pilot.** It has a working vLLM-Omni duplex path, a published latency and concurrency point to beat, fits on one GPU, and takes vision input as well.
- **PersonaPlex runs in parallel as the playground and benchmark baseline**, not as a pilot that has to become a product. It is still the community's reference duplex model and fal's only open speech-to-speech offering, so beating it on the same hardware is the most legible public claim.
- **Haru-4B should be the first engine campaign target.** At about 12 GB it is the model where slot caches and CUDA graphs can show the largest sessions-per-GPU multiple. Semafore has already packed its weights (project), although that run never reached a GPU (project).

There is a practical blocker ahead of all of this. The H100 worker-readiness refusal is still unresolved (project), and no Semafore engine has yet produced a GPU measurement for any of these models.

## Sessions per GPU decides price; the published ceiling is $0.05 to $0.09 per minute

Hosted speech-to-speech prices fall into three bands:

| Band | Products | Price | Source |
|---|---|---|---|
| Token-priced "flash" | Gemini Live; Nova Sonic | $0.005/min audio in plus $0.018/min audio out; Nova Sonic estimated at about $0.011/min | [Google pricing](https://aistudio.google.com/docs/pricing); [techplained, secondary](https://www.techplained.com/amazon-nova-2) |
| Session-priced full-duplex | OpenAI gpt-live; Google gemini-live-duplex-1 | **$0.05/min active and $0.02/min standby**, per second; **$0.09/min**, with a 15 s WebRTC minimum and a 60 s idle timeout | [OpenAI pricing](https://developers.openai.com/api/docs/pricing); [Google pricing](https://aistudio.google.com/docs/pricing) |
| Cascaded agent platforms | Deepgram Voice Agent and others | $0.05 to $0.075/min at Deepgram; about $0.07 to $0.15/min all-in across the market | [Deepgram pricing](https://deepgram.com/pricing); [techsy, secondary](https://techsy.io/en/blog/ai-voice-agent-pricing) |

Semafore's provisional target of "a price below every hosted platform" (project) needs a comparison class:

- Against session-billed full-duplex products, the bar is **under $0.05 per minute**.
- Against the same open model elsewhere, it is **under fal's $0.06**.
- Against the cheapest token-priced flash tier, it is about **$0.01 to $0.02**.

**Inference:** the margin rule makes the trade-off concrete. Assume an H100 costs $2.50 per hour, about $0.042 per minute. The notes assume $2 to $3. Fireworks lists H100 at $4.00 per hour ([Fireworks estimator](https://docs.fireworks.ai/fine-tuning/rft-cost-estimator)), and Modal at about $3.95 ([secondary](https://dupple.com/learn/modal-pricing)). With a catalog price p and margin m, the GPU needs at least 0.042 ÷ (p × (1 − m)) concurrent sessions:

| Catalog price per session-minute | Sessions per H100 for 70% margin | For 50% margin | For 70% at a $4/hr GPU |
|---|---|---|---|
| $0.05 (gpt-live parity) | 3 | 2 | 5 |
| $0.03 | 5 | 3 | 8 |
| **$0.02** (Gemini flash-token level) | **7** | 5 | 12 |
| $0.01 (Nova Sonic level) | 14 | 9 | 23 |

Three conclusions follow from the table:

- **Concurrency is not the binding constraint.** MiniCPM-o already runs 8 sessions per H100 on stock vLLM-Omni, and PersonaPlex shows 80 on an A800.
- **Utilisation is the binding constraint.** These figures assume a fully used replica. At 33% average use of a shared catalog replica, every number triples.
- **Qwen3-Omni needs double the figures** because it uses two GPUs per replica. At $0.02 and 70% margin, that means about 14 sessions per replica.

This is why ADR-150's cold-start work and warm-pool policy matter as much to margin as the kernels do. Cold start is about 20 minutes today (project).

### Metric targets

| Metric | Target | Reference it beats or matches | Basis |
|---|---|---|---|
| **Sessions per GPU at SLO** (headline) | ≥ 2× the best self-hosted baseline on the same GPU and latency bar, with the baseline's engine version pinned; floor of ≥ 32 per 80 GB GPU for duplex models ≤ 10B | MiniCPM-o 8 per H100 at 121 ms median ([vLLM blog](https://vllm.ai/blog/2026-11-26-vllm-omni-unified-duplex)); PersonaPlex 80 per A800, community ([PR #8329](https://github.com/vllm-project/vllm-omni/pull/8329)) | Project target; the floor is from the notes' synthesis; pinning is Inference |
| First audio, turn-based | p95 ≤ 300 ms on the first turn and ≤ 200 ms on later turns, server-side; publish an edge-measured p95 ≤ 500 ms alongside | Qwen3-Omni theoretical 234 ms ([arXiv](https://arxiv.org/abs/2509.17765)); industry p95 ceiling about 800 ms ([eightpine, secondary](https://eightpine.xyz/blog/voice-ai-agents-2026-latency-cost/)) | Project target; the edge figure is from the notes |
| Response onset and barge-in, duplex | Response onset p95 ≤ 250 ms after end of user speech; barge-in stop p95 ≤ 250 ms; report the false-interruption rate | PersonaPlex 170 ms turn-taking and 240 ms interruption ([rywalker, secondary](https://rywalker.com/research/nvidia-personaplex)) | Notes; the false-interruption metric follows [AAIF](https://aaif.io/blog/where-voice-agents-fail-in-production-part-1-latency-turns-and-interruptions) |
| Quality gate | No regression against the reference implementation on Full-Duplex-Bench and Big Bench Audio | AA index components ([AA](https://artificialanalysis.ai/de/articles/announcing-the-artificial-analysis-speech-to-speech-index)) | Inference: stops speed being bought with quality |
| Duplex catalog price | ≤ $0.02 to $0.03 per session-minute, per second, no minimum | gpt-live $0.05; fal PersonaPlex $0.06; gemini duplex $0.09 | Inference from the table above |
| TTS first audio, Qwen3-TTS 1.7B | Server-side TTFA p95 ≤ 25 ms at 1 req/s and ≤ 34 ms at 40 req/s; network-inclusive average ≤ 70 ms on Coval's method | Pipeshift 24.6 and 33.7 ms (project); Baseten-served Qwen3 TTS 105 ms; top of board 55 to 60 ms ([Coval](https://www.coval.ai/blog/time-to-first-audio-ttfa-benchmark/)) | Project; the Coval figure is Inference |
| TTS price | ≤ $10 per million characters for realtime streaming | Qwen3-TTS $20 on DeepInfra and Together; Inworld $15; Deepgram Aura-2 $30 | Inference |
| ASR, if bundled | Partials p50 ≤ 300 ms; final p95 ≤ 500 ms; ≤ $0.005/min | Deepgram Nova-3 $0.0048/min; vendor claims of 300 to 650 ms ([Deepgram](https://deepgram.com/pricing)) | Notes |
| World models | ≥ 20 FPS at 720p, ≤ 150 ms input-to-frame, ≤ $0.50/min | Odyssey's 16 FPS SLA; Decart 22 FPS at $0.02/s; World Labs $0.50/min (all secondary) | Notes |
| Cold start | Warm catalog previews start instantly; a cold dedicated start takes minutes (ADR-150) | Modal sub-second container starts ([Sacra](https://sacra.com/c/modal-labs/)); PersonaPlex cold first audio 7.9 to 16.7 s after "ready" ([issue](https://github.com/yaourt137/sglang-omni/issues/1)) | Project; reference cited |
| **Time to optimize a new model** | Preview on a stock engine ≤ 72 h after release; tuned engine ≤ 4 weeks | vLLM-Omni plugins shipping at launch (Haru) | Inference |
| Session lifecycle | Per-second billing; no minimum; idle timeout ≤ 60 s; ≥ 150 concurrent streams per account | Gemini's 15 s minimum and 60 s idle timeout; Deepgram's 150 streams on pay-as-you-go | Notes |

Publishing these numbers is part of the product. Almost no hosted vendor publishes a primary-source p95 for first audio or barge-in. Independent tests put cascaded platforms at **2 to 3 s median per turn** ([futureagi summary of Cekura](https://futureagi.com/blog/smart-voice-ai-integration-2025/)), and Telnyx notes that four third-party latency benchmarks measured different things ([Telnyx](https://telnyx.com/resources/voice-ai-agents-compared-latency)). **Inference:** an open, Coval-style methodology with raw data for duplex p95 would make sema-bench a reference point in its own right.

## Every scaled serving platform now sells customization, and nobody does it for realtime models

The moat evidence is consistent across the market:

- **Fireworks** says **over 95% of its tokens** come from models specialised on customers' data ([Fireworks](https://fireworks.ai/blog/series-d-announcement)).
- **Baseten** says leading AI app companies send **30 to 50% of model spend** to customised models, and sells a post-training product called Loops ([Baseten](https://x.com/baseten/status/2069097489794527537); [The Generalist](https://www.generalist.com/p/why-inference-is-harder-than-you)).
- **Morningstar** notes that switching a model endpoint costs almost nothing, while switching a deployment tuned through prompts, evals and fine-tunes does not ([Morningstar](https://www.morningstar.com/business/insights/research/moats-and-monetization-ai)).
- **Generic serving is a price war.** Open-model token prices fell about 3.3× ([readsignal, secondary](https://www.readsignal.io/article/ai-inference-price-war-token-economics-2026)). Together's estimated gross margin is about 45% ([Sacra](https://sacra.com/c/together-ai/)). Catalog-only Replicate sold to Cloudflare ([Cloudflare](https://www.cloudflare.com/en-gb/press/press-releases/2025/cloudflare-to-acquire-replicate-to-build-the-most-seamless-ai-cloud-for-developers/)).
- **Engine speed wins first deals but depreciates.** Baseten's breakout came from its engine, and Sacra lists commoditisation of cold-start and developer-experience advantages as a risk for Modal ([The Generalist](https://www.generalist.com/p/why-inference-is-harder-than-you); [Sacra](https://sacra.com/c/modal-labs/)).

Applied Compute shows the business model working, as the reference case:

- It trains on the customer's own harness and graders, mines production traces for reward signals, and runs online RL that updates deployments. It serves "in the harness you trained in", either serverless or in the customer's VPC ([Applied Compute](https://www.appliedcompute.com/)).
- It passed **$100M annualised revenue in under 18 months** ([aVenture/SiliconANGLE](https://aventure.vc/news/2026-11-04-ai-cloud-startup-applied-compute-raises-350m-after-reaching-key-revenue-milestone)), and Palo Alto Networks is buying it for **$4.5B** ([PANW 8-K](https://www.sec.gov/Archives/edgar/data/0001327567/000132756726000030/ex992pressrelease_november.htm)).
- Other post-training businesses were also acquired: OpenPipe by CoreWeave and Predibase by Rubrik ([TechCrunch](https://techcrunch.com/2025/09/03/coreweave-acquires-agent-training-startup-openpipe/); [TechCrunch](https://techcrunch.com/2025/06/25/rubrik-acquires-predibase-to-accelerate-adoption-of-ai-agents/?rand=23331)).
- OpenAI is winding down self-serve fine-tuning ([OpenAI community](https://community.openai.com/t/openai-is-winding-down-the-fine-tuning-api-and-platform-discussion-thread/1380522)), which leaves the market open.

The interface has standardised around Tinker's low-level loop API: forward-backward, optimiser step and sample, LoRA first, with RL losses built in ([Tinker docs](https://tinker-docs.thinkingmachines.ai/)). Together advertises "Tinker compatibility" and Fireworks publishes a "price vs Tinker" comparison ([Together](https://www.together.ai/post-training); [Fireworks](https://docs.fireworks.ai/fine-tuning/rft-cost-estimator)).

None of these vendors offers a post-training surface for speech-to-speech or world models. All of them are centred on text and vision LLMs. The pieces needed for realtime models exist only scattered across the market:

- **Research.** RL for pause handling, turn-taking, backchannels and interruption carries over to Full-Duplex-Bench v2 ([arXiv 2606.11167](https://arxiv.org/html/2606.11167)).
- **Closed, locked voice cloning.** ElevenLabs, Cartesia and Rime all sell it, and each asks for 30 to 60 minutes of clean audio ([Rime docs](https://docs.rime.ai/platform/voice-cloning); [Cartesia](https://www.cartesia.ai/blog/pro-voice-cloning)).
- **Open tools.** Unsloth fine-tunes TTS models, and NeMo RL runs audio GRPO for Qwen3-Omni ([Unsloth](https://unsloth.ai/docs/basics/text-to-speech-tts-fine-tuning); [NeMo RL](https://docs.nvidia.com/nemo/rl/latest/guides/grpo-audio.html)).
- **Simulated-caller testing**, now funded. Coval raised a $28M Series A ([TheNextWeb](https://thenextweb.com/news/coval-28m-series-a-voice-ai-testing)), and LiveKit says it is "exploring" bringing simulation in-house ([LiveKit](https://livekit.com/blog/livekit-series-c)).

The pain behind all of this is documented. In AssemblyAI's 2026 survey, **55% of users' top frustration is having to repeat themselves** and **75% of builders struggle with reliability** ([AssemblyAI](https://assemblyai.com/blog/new-2026-insights-report-what-actually-makes-a-good-voice-agent)). Turn-taking is the most-cited quality failure ([AAIF](https://aaif.io/blog/where-voice-agents-fail-in-production-part-1-latency-turns-and-interruptions)).

### Three moat options, ranked

**1. Realtime tuning loop: simulate, score, tune and hot-swap on the serving engine.** This is the Applied Compute analog for open speech and, later, world models. It would expose a Tinker-compatible LoRA API for the hosted models and a caller simulator seeded from the customer's own call recordings. Rewards would cover turn timing, false barge-ins, felt latency and task outcome. Adapters would be hot-loaded onto the realtime fleet, with latency measured on the same engine, and export would be allowed.

- **Demand evidence:** Applied Compute's $100M ARR; the 95% and 30 to 50% customization figures from Fireworks and Baseten; the AssemblyAI frustration data; closed vendors already charging for voice clones (cited above).
- **Competitor gap:** no packaged speech-to-speech tuning product was found. The test vendors own neither the GPUs nor the model, so they cannot replay calls against a new checkpoint or run thousands of simulated sessions at cost ([LiveKit](https://livekit.com/blog/livekit-series-c); [Perit](https://perit.ai/blogs/rl-environments-voice-agents/)).
- **Fit to Semafore's strengths:** good. The hard part is hot-swapping adapters inside slot-cached, CUDA-graphed realtime sessions without breaking the latency SLO. That is engine work, and engine work is the team's strength (Inference).
- **First milestone:** "Voice adapters v0" on Qwen3-TTS 1.7B. A customer uploads 30 to 60 minutes of consented single-speaker audio, gets a LoRA voice adapter back, and serves it with per-session adapter selection. Success means a TTFA p95 penalty of at most 10% against the base model, plus an eval report covering speaker similarity, WER and TTFA, delivered to one design partner. Phase two adds a turn-taking eval and a DPO or RL run on MiniCPM-o or Haru-4B.
- **Risks:** demand for open speech-to-speech fine-tuning is unproven, and no public data counts the teams attempting it. Duplex RL is research-grade. Voice cloning needs consent controls, such as ElevenLabs' voice captcha ([ElevenLabs](https://elevenlabs.io/docs/product/voices/voice-lab/professional-voice-cloning)). Applied Compute's model is high-touch and staffed by researchers. And because weights are exportable, the lock-in has to come from the evals, datasets and serving co-optimisation, not from custody of the weights.

**2. Realtime acceleration as a service: bring your model, get a tuned build with an SLA.** A customer brings a realtime model, typically a world, avatar or custom voice model. Semafore returns a build on its engine with a guaranteed FPS or sessions-per-GPU figure, and hosts it as a dedicated app.

- **Demand evidence:**
  - Odyssey-2 Max reaches only **6.3 FPS on an H100 against a 16 FPS SLA**, and moving to B200 roughly doubles that ([explainx, secondary](https://explainx.ai/blog/odyssey-2-max-b200-world-model-inference-aws-cuda-graphs-flashattention-4-13-fps-december-2026)).
  - ABot-World's authors say realtime "requires systems co-design beyond few-step sampling" ([HF papers](https://huggingface.co/papers/2607.19191.md)).
  - Fireworks gates FireOptimizer to enterprise customers ([Fireworks](https://fireworks.ai/blog/3d-fireoptimizer-llm-serving)).
- **Competitor gap:** optimisation services are text-centric. No audio- or world-specific product was found, and NVIDIA's FlashDreams serving library is only emerging ([FlashDreams](https://nvidia.github.io/flashdreams/main/)).
- **Fit to Semafore's strengths:** the best of the three. It is the team's exact strength combined with black-box container hosting, and the "time to optimize a new model" metric becomes something the customer pays for.
- **First milestone:** one external realtime model reaching at least 2× its baseline FPS or sessions per GPU at SLA within 4 weeks, running as a dedicated Semafore app, published as a case study. The in-house proof would be Waypoint-1.5 at 20 FPS or more at 720p on one H100, using the existing Waypoint plan and slot_attention kernel (project).
- **Risks:** it is service-heavy and scales with headcount. Engines commoditise (vLLM-Omni, FlashDreams). The customer can take the tuned build elsewhere unless it depends on Semafore's runtime. The moat is weak on its own, but the revenue comes early.

**3. Neutral realtime benchmarks and a GPU-priced simulation fleet.** Semafore would publish sema-bench results with an open methodology. These would cover p50 and p95 first audio, barge-in, false interruptions and sessions per GPU, for each model on stock and Semafore engines. Customers could also run thousands of simulated sessions against their own app at GPU cost.

- **Demand evidence:** Coval's $28M round. Buyers are starting to ask for P50 and P95 reporting ([Futurum](https://futurumgroup.com/insights/voice-agent-latency-why-milliseconds-matter-for-enterprise-ai-adoption/)). Telnyx says existing benchmarks cannot be compared with each other.
- **Competitor gap:** Artificial Analysis does not list most open duplex models. No host publishes independently measured p95 figures. Orchestration-layer observability cannot see queueing, prefill or vocoder time inside the model server ([LiveKit](https://livekit.com/blog/livekit-series-c)).
- **Fit to Semafore's strengths:** high and cheap. sema-bench, the replay-compare playground and the adapter's per-stage timings already exist or are planned (project).
- **First milestone:** a public benchmark page covering PersonaPlex, MiniCPM-o 4.5, Qwen3-Omni and Haru-4B on one H100, with raw data and pinned engine versions.
- **Risks:** a standalone moat is weak. The QA SaaS market is crowding at $100 to $500 a month ([Coval](https://www.coval.ai/blog/hamming-vs-cekura)), and LiveKit is moving in. Its value is as the funnel and the measurement layer for option 1.

**Ranking rationale (Inference).** Option 1 is the only one that builds lasting switching cost, because evals, datasets and adapters stay on the platform. Option 2 is the best fit and the fastest revenue, but its advantage depreciates as open engines catch up. Option 3 is a prerequisite more than a moat.

The options work as a ladder. Option 3 comes first because it is cheap and is needed to price and sell anything. Option 2 is the high-touch entry with design partners, the way Baseten and Applied Compute both began. Option 1 is the product that keeps those partners.

Several alternatives were considered and rejected:

- **A consented production-data flywheel** has strong evidence: David AI raised about $80M for full-duplex data ([Sacra](https://sacra.com/research/david-ai)). It is better treated as phase three of option 1 than as a separate service.
- **A vertical voice-agent app** would compete with Semafore's own customers ([ElevenLabs](https://elevenlabs.io/blog/tender-22bn)).
- **EU residency and telephony co-location** strengthen the core platform, but they are not a second service ([Telnyx](https://telnyx.com/resources/voice-ai-europe-data-sovereignty)).

## Conclusion

The window Semafore is aiming at is real but narrow. Demand for open duplex voice is already measured in hundreds of thousands of monthly downloads, and the only large host serves the one model Semafore cannot list. That gap is the opening. But vLLM-Omni has made a stock-engine preview a commodity, so the lead has to show up in two places: sessions per GPU at a published p95, and what is wrapped around the model.

Two lessons were not obvious at the outset. First, the licence rule, which looked like a guardrail on edge cases, is currently the main blocker to launching the catalog at all, including Semafore's own TTS family. Second, the margin rule is easy to clear on paper at modest concurrency, so the real economic risk is how much of each replica is actually used: cold starts and idle warm pools, not kernel speed.

## Recommendations

| Question | Recommendation |
|---|---|
| **1. Which models** | Serve **MiniCPM-o 4.5, Qwen3-Omni and Haru-4B** on the API now, each once it has a licence record. Run **Qwen3-TTS 1.7B** as the engine showcase. Keep **PersonaPlex and Nemotron VoiceChat** as playground and benchmark baselines. Add **Sophon-Realtime v2** next, and **AmphionLive or Realtime-Venus** as clean-licence duplex alternates. Add Voxtral Realtime, Cohere Transcribe 2.0 and Kokoro only as parts of a bundled cascade. Start **Waypoint-1.5 and Matrix-Game-4.0** in 2027 as the world family. Do not host Fish Realtime1-Mini-Thinker, Sophon-Realtime-4B-Flash or LingBot-World v2. |
| **1a. Pilot order** | Keep Qwen3-Omni first for gateway, playground and billing, with API listing gated on its licence record. Make **MiniCPM-o 4.5 the first full-duplex API pilot** in place of PersonaPlex, and run PersonaPlex in parallel as the baseline. Make **Haru-4B the first engine sessions-per-GPU campaign**. Unblock the H100 worker-readiness refusal before any of this. |
| **1b. Licence rule** | Amend the rule so that the agreeing licence text may come from the publisher's official source repo. Add checks on card prose and on the base-model lineage. Store a dated licence record with URLs and commit hashes for each model. Until then, the API can list only Realtime-Venus and AmphionLive among the candidates checked. |
| **2. Metric targets** | Headline: **≥ 2× the pinned self-hosted baseline in sessions per GPU at the latency bar**, with a floor of 32 per 80 GB GPU for duplex models ≤ 10B. Duplex response onset and barge-in p95 ≤ 250 ms. Turn-based first audio p95 ≤ 300 ms and ≤ 200 ms server-side, with edge p95 ≤ 500 ms published. No quality regression on Full-Duplex-Bench and Big Bench Audio. Duplex catalog price **$0.02 to $0.03 per minute**. Qwen3-TTS server TTFA p95 ≤ 25 and ≤ 34 ms, Coval-method average ≤ 70 ms, ≤ $10 per million characters. Preview within 72 h of a model release and tuned engine within 4 weeks. Track replica utilisation alongside concurrency. |
| **3. Moat** | Build in this order. **Option 3** (public benchmarks) in Q1 2027. **Option 2** (acceleration as a service) with one or two design partners, a world-model team first. **Option 1** (realtime tuning loop) as the moat, starting with Qwen3-TTS voice adapters with hot-swap at ≤ 10% TTFA penalty, then turn-taking tuning on a duplex model. Keep weights exportable and make the platform's evals, datasets and serving co-optimisation the source of lock-in. |

## Open decisions for the user

| Decision | Options | What it unblocks |
|---|---|---|
| Licence rule amendment | Accept the publisher's GitHub licence plus card-prose and lineage checks, or keep the rule literal | Whether any high-demand model, including Qwen3-TTS, can reach the API |
| Haru-4B "released for research" wording | Treat the Apache-2.0 grant as controlling, ask the publisher, or keep it playground-only | Haru-4B as the first engine campaign and as an API model |
| Second pilot | MiniCPM-o 4.5 (recommended), Haru-4B, or keep PersonaPlex | Whether the first duplex pilot can be sold |
| PersonaPlex commercial status | Seek legal review of the NVIDIA Open Model License, or keep it as a baseline permanently | Listing the most-downloaded duplex model |
| Catalog price point | $0.02, $0.03, or match gpt-live at $0.05 | The sessions-per-GPU and utilisation targets the engines must hit |
| GPU cost basis | Use actual Nebius or AWS H100 rates in place of the $2.50/hr assumption | Every margin figure in this report |
| Moat commitment | Fund the option 3 → 2 → 1 ladder, option 2 only, or none for now | Hiring (a forward-deployed engineer, a speech post-training researcher) and design-partner outreach |
| Voice-cloning consent policy | Own-voice verification as ElevenLabs does, signed talent releases, or both | Launching voice adapters without abuse exposure |
| World-model timing | Start Waypoint-1.5 or Matrix-Game-4.0 hosting in Q1 2027, or wait for demand | Option 2's in-house proof and the modality roadmap |
