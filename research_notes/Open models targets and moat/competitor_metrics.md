# Competitor latency, capacity and pricing metrics for realtime voice and world models (as of 2026-12-17)

Source-quality legend used throughout:
- **[OFFICIAL]**: the vendor's own pricing page or docs, fetched in this session (2026-12-17).
- **[INDEPENDENT]**: a third-party measurement with published methodology.
- **[VENDOR CLAIM]**: a number the vendor states about itself, often server-side and excluding network time.
- **[SECONDARY]**: a blog or aggregator found through search, not checked against a primary source. Treat it as indicative only. Several of these SEO-style sites disagree with each other.
- **[COMMUNITY]**: unmerged PRs or issues on GitHub (work in progress).

Scope note: 16 tool calls in total. Primary pages fetched were the OpenAI pricing page, the Google AI Studio pricing page, the Deepgram pricing page, the Coval TTFA benchmark, and the arXiv Qwen3-Omni abstract. Everything else comes from search-result summaries and is marked [SECONDARY].

---

## 1. Speech-to-speech APIs (closed and hosted)

### Takeaway
List prices for hosted S2S fall into three bands:
- **About $0.02/min:** token-priced "flash" tier. Gemini Live is $0.005/min audio in and $0.018/min audio out. Nova Sonic is token-priced at the same $3/$12 per 1M.
- **$0.05 to $0.09/min:** session-priced full-duplex. OpenAI gpt-live is $0.05/min active. Gemini live-duplex is $0.09/min.
- **$0.05 to $0.15/min effective:** premium token-priced gpt-realtime.

Few providers publish first-audio or barge-in latency as a p50/p95 SLA. The best published full-duplex number is NVIDIA PersonaPlex's 170 ms turn-taking (open model; see section 4).

### Cited Findings
**OpenAI** [OFFICIAL] — [OpenAI API pricing](https://developers.openai.com/api/docs/pricing)
- Token prices per 1M tokens (audio in / audio out / cached in):

  | Models | Audio in | Audio out | Cached in |
  |---|---|---|---|
  | gpt-realtime, gpt-realtime-1.5, gpt-realtime-2, gpt-realtime-2.1 | $32.00 | $64.00 | $0.40 |
  | gpt-realtime-mini, gpt-realtime-2.1-mini | $10.00 | $20.00 | $0.30 |

- Session-priced GPT-Live (gpt-live-1, gpt-live-1.1): **$0.05/min active and $0.02/min standby**, billed per second. Backend model and tool charges are added on top.
- gpt-realtime-translate costs $0.034/min.
- Third-party per-minute conversions for gpt-realtime-2.1 [SECONDARY]:
  - About $0.0192/min listening and $0.0768/min speaking.
  - About $0.05 to $0.15/min effective once context replay is counted.
  - About $0.02 to $0.05/min for the mini model.
  - Sources: [forasoft](https://www.forasoft.com/blog/article/openai-realtime-api-pricing), [cekura](https://www.cekura.ai/blogs/openai-realtime-api-pricing), [synthorai](https://synthorai.io/blog/gpt-realtime-api-pricing/).
- These are conversions, not OpenAI figures. Token-priced realtime cost grows with session length, because the context is re-billed on every turn.

**Google Gemini Live** [OFFICIAL] — [Google AI Studio pricing](https://aistudio.google.com/docs/pricing) (redirect target of ai.google.dev/gemini-api/docs/pricing)
- Five models share one price list: gemini-live-1, gemini-4-live, gemini-3.8-live, gemini-3.8-live-extended-thinking and gemini-3.1-flash-live-preview.
  - Per 1M tokens: **$3.00 audio in, $12.00 audio out**, $0.75 text in, $4.50 text out.
  - Google's own per-minute equivalents: **$0.005/min audio in and $0.018/min audio out**. Video in is $0.002/min (gemini-live-1 lists about $0.015/min at 1 FPS).
- Session-priced full-duplex model gemini-live-duplex-1:
  - **$0.09/min audio session**, billed per second.
  - $0.105/min for audio plus 1 FPS video.
  - $0.02/min standby, listed as "coming soon".
  - Thinking tokens are billed separately: $1.50 per 1M in and $7.50 per 1M out.
  - A WebRTC session has a 15 s minimum.
  - **Idle sessions end after a 60 s session_idle_timeout.**
- Translation models (gemini-4-live-translate, gemini-3.5-live-translate-preview): about $0.0368/min combined. Audio is billed at 25 tokens per second.
- The page points to a separate rate-limits page for concurrent-session caps. That page was not fetched, so concurrency is a gap.

**Amazon Nova Sonic** [SECONDARY]
- $3.00 per 1M speech input tokens and $12.00 per 1M speech output tokens.
- Nova 2.5 Sonic is priced the same as Nova 2 Sonic. Some regions cost more.
- An estimated **$0.011 per minute** for a 50/50 talk split.
- Sources: [techplained](https://www.techplained.com/amazon-nova-2), [hokai.io](https://hokai.io/hub/models/nova-2.5-sonic), [micdrop.dev](https://micdrop.dev/blog/top-speech-to-speech-apis-voice-agents).
- Not checked against aws.amazon.com/bedrock/pricing.

**Deepgram Voice Agent API** (cascaded STT+LLM+TTS sold per minute) [OFFICIAL] — [Deepgram pricing](https://deepgram.com/pricing)
- Prices per minute:

  | Configuration | Pay as you go | Growth |
  |---|---|---|
  | Standard | **$0.075** | $0.068 |
  | Standard, BYO TTS | $0.056 | $0.051 |
  | Custom, BYO LLM | $0.065 | $0.059 |
  | Custom, BYO LLM and TTS | **$0.050** | $0.040 |
  | Advanced | $0.163 | $0.146 |

- **Concurrency on Growth: up to 60 agents in North America, 45 in Europe, Australia and India.**
- Flux end-of-turn latency is "about 260 ms" [VENDOR CLAIM via SECONDARY, [poly.ai](https://poly.ai/blog/best-voice-agent-api)].

**ElevenLabs Agents** [SECONDARY]
- About **$0.08/min** beyond the included minutes. The LLM is billed separately unless on a managed tier.
- Sources: [voiceagentprices.com](https://voiceagentprices.com/), [techsy.io](https://techsy.io/en/blog/ai-voice-agent-pricing).

**Orchestration platforms, for price context** [SECONDARY]
- Retell: about $0.07 to $0.31/min. 20 concurrent calls included, then $8 per call per month.
- Vapi: $0.05/min platform fee only.
- Bland: $0.12 to $0.14/min, with 10 concurrent calls on the free tier.
- The all-in market range is about **$0.07 to $0.15/min**.
- Sources: [techsy.io](https://techsy.io/en/blog/ai-voice-agent-pricing), [aliteq](https://aliteq.com/ai-voice-agent-cost-per-minute-2026), [apptycoons](https://apptycoons.com/blog/ai-voice-agent-cost).

### Inferences
- Gemini's $0.023/min (audio in plus audio out) is the de facto price floor for hosted token-priced S2S. Nova Sonic is in the same band.
- OpenAI's $0.05/min and Google's $0.09/min session prices are the reference points for "dedicated full-duplex session" billing. That matters for Semafore's per-second realtime billing shape.
- Google's 60 s idle timeout and 15 s minimum set a published norm for session lifecycle that a competitor can match or beat.

### Gaps
- No primary-source published p50/p95 first-audio or barge-in latency was found for:
  - OpenAI Realtime or GPT-Live
  - Gemini Live
  - Nova Sonic
  - Azure Voice Live
  - ElevenLabs Agents
  - Hume EVI
  - Ultravox
  - Sesame
  - Kyutai's hosted offering
- Price, latency and concurrency for Azure, Hume EVI, Ultravox, Sesame and Kyutai's hosted product were not found in this pass.
- Concurrency and session-length caps for OpenAI and Gemini were not fetched (rate-limit pages).
- Nova Sonic and ElevenLabs prices are unverified against primary pages.

---

## 2. TTS providers

### Takeaway
Independent end-to-end TTFA, measured from us-east-1 to the first audible sample:
- The best models are now **55 to 110 ms on average**: Deepdub, Palabra, Inworld TTS Flash 2, Gradium, Rime Coda, Speechify Simba, Murf, and Baseten-served Qwen3 TTS at 105 ms.
- Incumbents sit around 210 to 300 ms: Deepgram, ElevenLabs Flash v2.5 and Cartesia Sonic 3.6.
- Vendor claims are 2 to 4 times lower than independent measurements.
- Published prices run from about $7 to $30 per 1M characters.

### Cited Findings
**Coval TTFA leaderboard** [INDEPENDENT] — [Coval TTFA benchmark](https://www.coval.ai/blog/time-to-first-audio-ttfa-benchmark/)
- The leaderboard is a 30-day rolling average ending 2026-12-10.
- Clock start is when the synthesis request is sent. Clock stop is the first audible sample, so leading silence counts. Connection setup is excluded. The methodology is Apache-2.0 on GitHub.

  | Model (provider) | TTFA avg | Other published stats |
  |---|---|---|
  | Deepdub PhantomZ 4.0 | **55 ms** | — |
  | Palabra | 57 ms | — |
  | Inworld TTS Flash 2 | **60 ms** | p90 64 ms |
  | Gradium | 66 ms | — |
  | Rime Coda | **83 ms** | — |
  | Speechify Simba 3.2 | 83 ms | — |
  | Murf Falcon 2 | 93 ms | — |
  | Qwen3 TTS 1.7b served by Baseten | **105 ms** | — |
  | Nari Labs Qwen3 TTS Fast | 108 ms | — |
  | Inworld TTS 2 | 175 ms | — |
  | Deepgram Flux TTS | 211 ms | — |
  | ElevenLabs Eleven v4 Turbo | 226 ms | — |
  | Deepgram Aura 2 | **273 ms** | — |
  | ElevenLabs Flash v2.5 | **289 ms** | median 226 ms, p95 250 ms |
  | Cartesia Sonic 3.6 | **295 ms** | p95 394 ms |
  | Rime Mist v3 | 346 ms | — |
  | Google Chirp 3 | 560 ms | p95 811 ms |
  | Alibaba Qwen3 TTS Flash Realtime | 709 ms | — |

- The board-wide median model is 243 ms.

**Vendor claims, for contrast** [VENDOR CLAIM]
- ElevenLabs Flash v2.5: "~100 ms", median, server-side ([Coval](https://www.coval.ai/blog/time-to-first-audio-ttfa-benchmark/)).
- Inworld TTS Flash 2: "20 ms TTFB" at P90, server-side ([Coval](https://www.coval.ai/blog/time-to-first-audio-ttfa-benchmark/)).
- Cartesia Sonic 3.6: under 90 ms. Deepgram: as low as 80 ms. Rime Mist v3: 37 ms median.
  - These three come through secondary pages ([bland.ai](https://www.bland.ai/blog/tts-latency-explained), [micdrop.dev](https://micdrop.dev/blog/top-text-to-speech-apis-voice-agents)).

**Pricing**
- Deepgram Aura-2: **$0.030 per 1k characters** pay as you go ($30 per 1M), $0.027 on Growth [OFFICIAL, [Deepgram pricing](https://deepgram.com/pricing)].
- Inworld TTS-2 Flash: $15 per 1M characters on demand, $7 on Growth [SECONDARY, [haass.io](https://haass.io/blog/best-tts-api-2026)].

### Inferences
- As a rule of thumb, about 750 to 1,000 characters is one minute of speech. That is an assumption, not sourced. On that basis, $30 per 1M characters is roughly $0.02 to $0.03 per minute of output, and $7 to $15 per 1M is roughly $0.005 to $0.015 per minute.
- An open-model host serving Qwen3-TTS or Orpheus-class models already reaches about 105 ms (Baseten on Coval). "Competitive" therefore means under 100 ms average and under 150 ms p95 from us-east-1, measured with Coval's method.

### Gaps
- Not found: current prices per character or minute for Cartesia, ElevenLabs Flash, Rime, PlayHT, Pipeshift, Baseten (Orpheus) and fal.
- PlayHT, Pipeshift and fal do not appear on the Coval board.
- Baseten Orpheus TTFA was not found. Only Qwen3 TTS served by Baseten is listed.

---

## 3. ASR and streaming transcription

### Takeaway
Streaming ASR list prices are **$0.0042 to $0.0078 per minute** ($0.25 to $0.47 per hour) at Deepgram, about $0.005 per minute at AssemblyAI, and $0.017 per minute for OpenAI live transcription. Vendor-reported partial latency is about 300 ms p50, and turn-final latency is about 450 to 650 ms. English streaming WER claims are 5 to 7%, but they are vendor-run and not comparable across vendors.

### Cited Findings
**Deepgram** [OFFICIAL] — [Deepgram pricing](https://deepgram.com/pricing)
- Nova-3 monolingual: **$0.0048/min** pay as you go, $0.0042 on Growth. Multilingual: $0.0058 and $0.0050.
- Flux English: $0.0065 and $0.0057.
- These are marked promo pricing.
- **Streaming concurrency: 150 connections on pay as you go, 225 on Growth.**

**OpenAI** [OFFICIAL] — [OpenAI pricing](https://developers.openai.com/api/docs/pricing)
- Live transcription (gpt-live-transcribe, gpt-realtime-whisper): **$0.017/min**.
- Batch: gpt-transcribe $0.0045/min, gpt-4o-transcribe $0.006/min, gpt-4o-mini-transcribe $0.003/min.

**AssemblyAI** [SECONDARY]
- About $0.30 per hour of session time on its current streaming model. An older Universal-Streaming listing was $0.15/hr.
- Latency on AssemblyAI's own benchmark: P50 303 ms for Universal-Streaming versus 449 ms for Nova-3. A newer model is reported at P50 632 ms to turn-final transcript (November 2026).
- English streaming WER: 4.9% for the new model, 7.4% for Universal-Streaming.
- Multilingual average WER: 11.77% for AssemblyAI versus 12.76% for Nova-3.
- Sources: [AssemblyAI blog](https://www.assemblyai.com/blog/introducing-multilingual-universal-streaming), [forasoft](https://www.forasoft.com/learn/ai-for-video-engineering/articles-ai/streaming-asr-deepgram-whisper-assemblyai-2026), [codesota](https://www.codesota.com/guides/speech-recognition).

**Deepgram Nova-3 latency and WER** [SECONDARY]
- Latency is described as about 450 ms median and under 300 ms p95. That pairing is internally odd, because a p95 should not sit below the median, so treat it as unreliable.
- Streaming WER is about 6.8%.
- Sources: [rework](https://resources.rework.com/tools/ai-data-infra/best-speech-to-text-apis-2026), [apiscout](https://apiscout.dev/guides/speech-to-text-api-comparison-2026).

**Speechmatics** [SECONDARY]
- Streaming costs about $0.24 to $0.40/hr depending on tier.
- First-word latency is about 700 ms.
- Source: [vexascribe](https://vexascribe.com/compare/best-transcription-api-for-developers).

### Inferences
- A competitive open ASR host should target:
  - partials under 300 ms p50
  - turn-final under 500 ms p95
  - English WER at or below 7% on a standard set
  - price at or below $0.005/min
- Deepgram's 150 to 225 concurrent streams per account is the published capacity norm to match or exceed.

### Gaps
- No independent, cross-vendor streaming ASR latency benchmark was found in this pass. Coval and Artificial Analysis STT boards were not fetched.
- Speechmatics and AssemblyAI official pricing pages were not fetched.

---

## 4. Open-engine baselines (vLLM-Omni Qwen3-Omni, NVIDIA PersonaPlex, Kyutai Moshi)

### Takeaway
- Open full-duplex models publish model-level latencies of **170 to 240 ms**: PersonaPlex turn-taking 170 ms and interruption 240 ms, and Qwen3-Omni first packet 234 ms (theoretical, cold start). Moshi's widely cited figures are 160 ms theoretical and about 200 ms practical.
- No official sessions-per-GPU figure is published.
- Community vLLM-Omni work shows about **80 concurrent PersonaPlex sessions on one A800**. It is unmerged and uses a synchronized-start test.

### Cited Findings
**NVIDIA PersonaPlex** [VENDOR CLAIM via SECONDARY]
- Turn-taking latency of **170 ms** and interruption latency of **240 ms**, measured on an 80 GB A100.
- The released checkpoint reports a 95% interruption-takeover rate. Earlier figures of 70 ms and 100% describe a different setup.
- Sources: [rywalker.com](https://rywalker.com/research/nvidia-personaplex), [pasqualepillitteri.it](https://pasqualepillitteri.it/en/news/26826/nvidia-personaplex-explained-full-duplex-voice-ai).

**PersonaPlex capacity on vLLM-Omni** [COMMUNITY] — [vllm-omni PR #8329](https://github.com/vllm-project/vllm-omni/pull/8329)
- One A800 went from fewer than 16 to **80 concurrent sessions** passing the client check.
- Time to first packet at 16 sessions fell from 3,079 ms to **371 ms** with a session-setup cache.
- All sessions were opened at the same instant.

**PersonaPlex H100 baseline** [COMMUNITY] — [sglang-omni fork issue](https://github.com/yaourt137/sglang-omni/issues/1)
- Cold first audio was **7.93 to 16.71 s** after the server reported ready.
- Warm repeats were 55.9 to 78.4 ms.
- Two concurrent calls without MPS failed.

**PersonaPlex on a consumer GPU (RTX 5080, 16 GB)** [COMMUNITY] — [vllm-omni PR #10362](https://github.com/vllm-project/vllm-omni/pull/10362)
- First PCM packet about **301 ms** median warm.
- Turn gap 292 to 324 ms with two sessions.

**PersonaPlex reference implementation** [COMMUNITY] — [TensorRT-Model-Connect issue #504](https://github.com/NVIDIA/TensorRT-Model-Connect/issues/504)
- The implementation performs 17 synchronized host round trips per generated frame, which leaves headroom for optimization.
- There is also an sglang-omni roadmap for PersonaPlex full-duplex serving: [sgl-project/sglang-omni #3083](https://github.com/sgl-project/sglang-omni/issues/3083).

**Qwen3-Omni** [VENDOR CLAIM] — [arXiv 2509.17765](https://arxiv.org/abs/2509.17765)
- "Theoretical end-to-end first-packet latency of 234 ms" in cold-start settings.
- Streaming starts from the first codec frame through a causal ConvNet.
- This is the paper's figure, dated September 2025. No vLLM-Omni-published measured TTFA for Qwen3-Omni was found.

**Kyutai Moshi** [VENDOR CLAIM] — [arXiv 2410.00037](https://arxiv.org/abs/2410.00037) (September 2024)
- 160 ms theoretical latency and about 200 ms in practice.
- This comes from background knowledge of the paper and was **not re-fetched this session**. Verify before quoting.

### Inferences
- With an optimized engine, 50 to 80 concurrent full-duplex sessions per 80 GB GPU looks reachable for a 7B-class Moshi-architecture model, based on the A800 PR. Cold-start and MPS failure modes, as seen in the H100 issue, are the practical risks.
- Model-level latency of about 200 ms means a host's own overhead (WebRTC, queueing, admission) decides whether p95 first audio lands under 500 ms or not.

### Gaps
- No official NVIDIA sessions-per-GPU figure was found.
- No vLLM-Omni Qwen3-Omni measured latency or throughput post was found.
- No Moshi multi-session throughput figure was found.

---

## 5. Voice-agent end-to-end benchmarks (what practitioners call "good")

### Takeaway
- The human turn gap is about **200 ms**.
- The industry target is about **800 ms voice-to-voice p95**, with 500 ms the aspiration. Experience degrades near **1.2 s**.
- Independent end-to-end measurements of cascaded platforms are far worse than vendor claims: **2 to 3 s p50**.

### Cited Findings
**Targets** [SECONDARY]
- Daily (the Pipecat maintainer) is described as publishing an 800 ms median voice-to-voice target and demonstrating 500 ms.
- The platform consensus is 500 to 800 ms. Conversation degrades near 1,200 ms.
- Human turn-taking gaps average about 200 ms.
- Sources: [eightpine.xyz](https://eightpine.xyz/blog/voice-ai-agents-2026-latency-cost/), [deskcaller](https://deskcaller.com/blog/voice-ai-latency-budget), [agnost.ai](https://agnost.ai/blog/voice-agent-latency/).

**Vendor targets** [VENDOR CLAIM via SECONDARY]
- Vapi: sub-500 ms p50 and p95 under 800 ms.
- Retell: about 600 ms in production, against a 700 ms "feels human" threshold.
- Sources: [particula.tech](https://particula.tech/blog/vapi-vs-retell-vs-livekit-vs-pipecat-voice-agent-platform), [pkgpulse](https://www.pkgpulse.com/guides/vapi-vs-pipecat-vs-retell-voice-ai-agents-2026).

**Independent measurement (Cekura)**
- Over more than 1,000 turns on a fixed stack, measured p50 per turn was:
  - Retell 1.96 s
  - Vapi 2.34 s
  - LiveKit 2.46 s
  - Pipecat 3.15 s
- Cited through search summaries. The primary Cekura post was not fetched. Source: [futureagi](https://futureagi.com/blog/smart-voice-ai-integration-2025/) and related results.

**Independent academic study** [INDEPENDENT] — [arXiv 2611.19118](https://arxiv.org/pdf/2611.19118)
- Externally measured Spanish phone calls.
- LiveKit was 474 ms behind Pipecat and 645 ms behind GPT-Live.
- Much of LiveKit's delay was attributed to its end-of-turn detector. Native S2S (GPT-Live) was fastest.

**Measurement caveat**
- Telephony transport adds a few hundred ms, so latency should be measured on recorded calls rather than from server timings ([agnost.ai](https://agnost.ai/blog/voice-agent-latency/)).

### Inferences
- Native S2S beats cascades by hundreds of ms in independent tests. An open full-duplex host that publishes **independently measured** p95 numbers would be differentiated, since almost no vendor does.

### Gaps
- The primary Pipecat, Daily, LiveKit, Vapi and Retell posts were not fetched. Their figures come through secondary summaries.
- No Artificial Analysis speech-to-speech latency board was fetched.

---

## 6. Interactive world and video models

### Takeaway
- Published frame rates cluster at **16 to 24 FPS at about 720p**.
- Claimed latency is under 200 ms for Decart and under 40 to 50 ms for the Reactor platform (vendor and investor claims).
- Prices: World Labs **$0.50/min** and Decart Oasis 3 about **$1.20/min** ($0.02/s).
- Reactor bills usage-based by model type, with no public rates.

### Cited Findings
**Reactor** [VENDOR CLAIM]
- Came out of stealth in May 2026 with $59M.
- Pricing is usage-based, billed by model type. No dollar rates were found.
- Sources: [AWS press](https://press.aboutamazon.com/aws/2026/5/reactor-emerges-from-stealth-with-59m-to-build-the-platform-for-real-time-ai-worlds), [newswire.ca](https://www.newswire.ca/news-releases/reactor-emerges-from-stealth-with-59m-to-build-the-platform-for-real-time-ai-worlds-813500054.html).
- Latency claims:
  - "Under 50 ms frame latency" ([Lightspeed](https://lsvp.com/stories/the-developer-platform-for-world-models-our-series-a-in-reactor/)).
  - "Above 60 FPS, under 40 ms" ([36Kr](https://eu.36kr.com/en/p/4025492182241154)).
- Hosts Helios and LingBot-World / Lingbot-World-2, with WASD control, through a JS SDK and session-scoped tokens ([TanStack docs](https://tanstack.com/ai/latest/docs/adapters/reactor.md), [digg](https://digg.com/tech/vcttm5e1)).

**Decart Oasis 3** [VENDOR CLAIM]
- Under 200 ms latency at **22 FPS** (512×768) ([Decart](https://decart.ai/oasis)).
- API price **$0.02 per second** (about $1.20/min, or $72/hr). This was seen through aggregator pages ([5app.ai](https://5app.ai/app/decart/)) and not on Decart's own pricing page [SECONDARY].

**Odyssey**
- Odyssey-2 Pro: 720p at 22 FPS, with multi-minute sessions.
- Odyssey-2 Max on H100: 6.3 FPS, against a **16 FPS SLA**. Raised to 13.3 FPS on B200, a 2.1x improvement.
- Sources: [explainx](https://explainx.ai/blog/odyssey-2-max-b200-world-model-inference-aws-cuda-graphs-flashattention-4-13-fps-december-2026), [pivotnews](https://pivotnews.ai/five/odyssey-s-world-model-reaches-2-1x-h100-speed-on-nvidia), [SECONDARY].
- Odyssey-1 was $1 to $2 per user-hour in 2025, which is dated ([GitHub skill file](https://github.com/calesthio/generative-media-skills/blob/main/skills/providers/world-models/odyssey-interactive-video/SKILL.md)).

**World Labs Atlas**
- 15 FPS research preview, billed at **$0.50 per minute** (about $30/hr).
- Source: [The Inference](https://theinference.org/article/amd-s-8-2-billion-world-labs-bills-its-world-model-at-50-cents-a-minute-and-shuts-the-old-api-on-january-8) [SECONDARY].
- The source's dates are inconsistent: one mention says January 8, another December 8.

**LingBot-World (open)**
- Built on Wan2.2, with latency under 1 s at **16 FPS**.
- Source: [spheron](https://www.spheron.network/blog/gpu-infrastructure-world-models-2026/) [SECONDARY].

**Genie 4**
- An estimated $6.05 per generated minute.
- Unverified developer-blog math ([dev.to](https://dev.to/eth_shihao_26864ff19b7b61/ai-video-and-world-model-api-cost-math-in-2026-357f)).

### Inferences
- "Competitive" for a hosted world model is:
  - at least 16 FPS sustained, with 20 to 24 FPS to match Decart and Odyssey
  - input-to-frame latency under 200 ms
  - price at or below $0.50/min
- Odyssey's 16 FPS SLA is a useful published contract floor.

### Gaps
- Dynamics Lab (Mirage) and Overworld / Waypoint: no FPS, latency or pricing found in this pass.
- No independent world-model latency measurement exists in what was found.
- Reactor rates are unpublished.

---

## 7. Synthesis: target numbers for a clearly competitive open-model host

### Takeaway
Proposed targets, each tied to the published reference it beats:

| Metric | Target | What it beats |
|---|---|---|
| S2S first audio | ≤ 300 ms p50 and **≤ 500 ms p95**, server-edge | Model-level 170 to 240 ms plus host overhead; 800 ms industry p95 ceiling |
| S2S barge-in | ≤ 250 ms p95 | PersonaPlex 240 ms |
| S2S price | **≤ $0.02/min** blended, or ≤ $0.04/min session-billed | Gemini Live $0.023; gpt-live $0.05; gemini-live-duplex $0.09 |
| Full-duplex sessions | ≥ 32 per 80 GB GPU at the p95 target (stretch 64 to 80) | Community A800 result of 80 sessions |
| TTS first audio | **≤ 100 ms average and ≤ 150 ms p95** on Coval's method | Coval top tier |
| TTS price | ≤ $15 per 1M characters | Inworld on-demand, below Deepgram $30 |
| ASR partials | ≤ 300 ms p50 | Vendor claims ~300 ms |
| ASR final | ≤ 500 ms p95 | Vendor claims 450 to 650 ms |
| ASR price | ≤ $0.005/min | Deepgram and AssemblyAI band |
| World models | ≥ 20 FPS at 720p, ≤ 150 ms input-to-frame, ≤ $0.50/min | Odyssey SLA, Decart, World Labs |

### Cited Findings
- The references in the table are cited in sections 1 to 6:
  - Gemini $0.005 + $0.018 per minute and duplex $0.09/min ([Google](https://aistudio.google.com/docs/pricing))
  - gpt-live $0.05/min ([OpenAI](https://developers.openai.com/api/docs/pricing))
  - Coval top-tier TTFA of 55 to 108 ms ([Coval](https://www.coval.ai/blog/time-to-first-audio-ttfa-benchmark/))
  - PersonaPlex 170 / 240 ms ([rywalker](https://rywalker.com/research/nvidia-personaplex))
  - 80 sessions per A800 ([vllm-omni #8329](https://github.com/vllm-project/vllm-omni/pull/8329))
  - Deepgram STT and TTS prices ([Deepgram](https://deepgram.com/pricing))
  - Odyssey 16 FPS SLA ([explainx](https://explainx.ai/blog/odyssey-2-max-b200-world-model-inference-aws-cuda-graphs-flashattention-4-13-fps-december-2026))
  - World Labs $0.50/min ([The Inference](https://theinference.org/article/amd-s-8-2-billion-world-labs-bills-its-world-model-at-50-cents-a-minute-and-shuts-the-old-api-on-january-8))

### Inferences
- **Unit economics check (assumption, not sourced):**
  - Assume an H100-class GPU costs about $2 to $3 per hour.
  - At 32 sessions per GPU, cost is about **$0.001 to $0.0016 per session-minute**. At 64 sessions, about $0.0005 to $0.0008.
  - A $0.02/min price would then clear the 50% dedicated-margin rule and the 70% catalog-margin rule by a wide margin.
  - Sessions per GPU, rather than price, is the lever. Below about 8 sessions per GPU, cost rises to about $0.004 to $0.006 per minute and the price advantage over Gemini narrows.
- **Moat-relevant gap in the market:**
  - Almost no hosted vendor publishes independently measured p95 first-audio or barge-in numbers.
  - Independent tests show cascaded platforms at 2 to 3 s p50.
  - Publishing Coval-style, open-methodology p95 numbers for S2S would itself be differentiating.
- **Lifecycle norms to match:**
  - Billing per second (Google and OpenAI both do this).
  - Idle timeout at or below 60 s (Google).
  - No 15 s minimum, which would beat Google.

### Gaps
- No primary-source latency SLAs exist from closed S2S vendors to anchor p95 targets. The targets above extrapolate from model-level open numbers and practitioner consensus.
- GPU hourly cost was not researched here. Use the project's own Nebius or AWS figures.
