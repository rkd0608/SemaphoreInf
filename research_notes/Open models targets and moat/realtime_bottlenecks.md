# Realtime AI bottlenecks beyond raw inference (voice/S2S, realtime TTS, world/video/avatar models), as of 2026-12-17

Method note: about 20 web searches and fetches on 2026-12-17. Many figures are vendor-reported or come from competitor blogs; those are labeled. Search-engine summaries were cross-checked against the cited page wherever the page was fetched (fetched pages: AssemblyAI report blog, LiveKit Series C post, Coval "Hamming vs Cekura" post, AAIF failure-modes post). Everything else rests on search-result snippets and should be treated as lower confidence.

## 1. Evaluation and testing of voice agents (simulated callers, regression, scoring): who sells it, traction, pricing

### Takeaway
Voice-agent QA is a real, funded category but still early. Coval is the only clear scale-up ($28M Series A, 2026). Hamming, Cekura, Bluejay and Roark are seed-stage YC companies with $2-5M each. The orchestration layer (LiveKit) partners with them today and has said it is "exploring" bringing simulation in-house. Pricing sits at roughly $100-$4,500+/month or about $0.25 per test minute. All of them sit outside the serving layer.

### Cited Findings
- Coval raised a $28M Series A ($31M total since its 2024 launch). The platform covers pre-deployment simulation, production monitoring, human review and structured evaluation. Reported June 2026. — [TheNextWeb](https://thenextweb.com/news/coval-28m-series-a-voice-ai-testing); [Fierce Healthcare](https://www.fiercehealthcare.com/ai-and-machine-learning/coval-raises-28m-series-address-ai-voice-agent-reliability-compliance); [Dealroom](https://dealroom.co/news/135855-coval-raises-28m-series-a-to-stress-test-voice-ai-agents/)
- Coval's own pricing: Starter $100/mo, Growth $500/mo, Enterprise from $4,500. It claims 60+ organizations as users, names Chime and Perplexity, and offers trained human reviewers plus simulated callers with accents and background noise. These are vendor claims from a Coval blog post dated 2026-11-04. — [Coval blog](https://www.coval.ai/blog/hamming-vs-cekura)
- Cekura pricing, as reported by competitor Coval: $0.25 per test minute, $0.05 per monitored call, Startup plan $500/mo with 10 seats. Coval describes Cekura as "mostly early-stage teams". Hamming lists no prices and sells by test volume. Coval says both offer SOC 2 Type II and HIPAA, self-hosting for enterprise, and CI integration. — [Coval blog](https://www.coval.ai/blog/hamming-vs-cekura) (competitor source)
- Hamming raised a $3.8M seed led by Mischief with YC participation (December 2024). No Series A was found as of 2026. A review site and Coval both claim Hamming's CTO left (unverified). — [Axios Pro](https://www.axios.com/pro/media-deals/2024/12/18/hamming-ai-voice-agent-testing); [American Bazaar](https://americanbazaaronline.com/2024/12/19/y-combinator-backed-hamming-ai-raises-3-8-million-to-make-voice-ai-agents-more-reliable-457844/); [nubiapage review](https://nubiapage.com/hamming-ai-yc-s24-review-2026-login-revenue-funding-pricing-alternatives/)
- Cekura (formerly Vocera, YC) raised a $2.4M seed in mid-2025. PitchBook puts total funding at about $2.9M. — [CallCentreHelper](https://www.callcentrehelper.com/cekura-raises-2m-test-voice-ai-259565.htm); [PitchBook](https://pitchbook.com/profiles/company/691516-09); [YC launch](https://www.ycombinator.com/launches/M57-cekura-formerly-vocera-testing-monitoring-for-ai-voice-agents)
- Bluejay (YC) raised a $4M seed in August 2025 at a reported $16M valuation, with Homebrew, Floodgate and Peak XV. Its products are Mimic (simulated customers) and Skywatch (production observability). — [NewsBytes](https://www.newsbytesapp.com/news/business/bluejay-raises-4-million-to-test-ai-voice-agents/tldr); [Dealroom](https://dealroom.co/companies/bluejay-1/); [YC launch](https://www.ycombinator.com/launches/NY0-bluejay-quality-assurance-for-ai-voice-agents)
- Roark (YC W25) does observability and testing for voice AI and replays real production calls against an updated agent. It raised a seed in March 2025; the amount is not disclosed. — [YC launch](https://www.ycombinator.com/launches/Mnq-roark-the-observability-testing-platform-for-voice-ai); [Caplight](https://www.caplight.com/company/roark-ai)
- LiveKit names Bluejay, Hamming and Roark as simulation partners, where "one voice agent calls another across thousands of conversations", and says it is "exploring how to bring simulation directly into its platform". It argues that non-deterministic models make simple assertions useless, so testing has to be statistical. — [LiveKit Series C blog](https://livekit.com/blog/livekit-series-c)

### Inferences
- Opinion: the test vendors compete on judge accuracy and human review, not on infrastructure. None of them owns the GPUs or the model, so none can replay a call against a modified model checkpoint deterministically, or run thousands of simulated sessions at cost price. A serving platform can do both.
- Opinion: the market is crowding at the low end ($100-$500/mo). An infra platform should probably bundle simulation as a feature that drives GPU usage, not sell it as a standalone SaaS.

### Gaps
- No primary pricing pages were fetched for Hamming, Cekura, Bluejay, Roark, or the Vapi and Retell built-in test suites. Vapi test-suite details were not researched.
- No ARR or revenue figures were found for any eval vendor.

## 2. Observability for realtime sessions (per-turn latency breakdown, interruptions, audio quality, replay)

### Takeaway
Observability is being absorbed by the orchestration layer: LiveKit launched "Agent Observability" and markets it as the first Datadog for voice. The specialist QA vendors bundle production monitoring. Practitioners say averages hide the failures, and they want per-stage and tail-latency attribution plus interruption metrics.

### Cited Findings
- LiveKit raised a $100M Series C led by Index at a $1B valuation (2026-01-22). It claims 1M+ monthly downloads of LiveKit Agents and "billions of calls a year". Agent Observability offers session replays, traces, time-aligned transcripts, average turn latency and tool-call correctness. LiveKit states there "was no Datadog-equivalent built for voice agents" before it. — [LiveKit blog](https://livekit.com/blog/livekit-series-c)
- AAIF (2026-10-27) says teams need per-stage latency attribution (end of speech to turn commitment, end of speech to playback) and tail tracking, because "averages hide tradeoffs". Evaluation should measure premature completion and unnecessary waiting, not just detector accuracy. — [AAIF blog](https://aaif.io/blog/where-voice-agents-fail-in-production-part-1-latency-turns-and-interruptions)
- One developer post reports typical 2026 production deployments at about 680 ms p50 and 1,180 ms p95. Another argues that barge-in interrupt rate is the key metric and that most teams do not measure it (anecdotal). — [dev.to search result](https://dev.to/dishant_sethi/building-production-voice-ai-agents-latency-architecture-and-what-nobody-tells-you-3jhj); [dev.to barge-in](https://dev.to/realmarcuschen/voice-agent-latency-is-a-lie-the-number-you-care-about-is-barge-in-interrupt-rate-38fc)
- Futurum argues enterprise buyers are starting to demand latency budgets and P50/P95 reporting. — [Futurum](https://futurumgroup.com/insights/voice-agent-latency-why-milliseconds-matter-for-enterprise-ai-adoption/)
- Telnyx says four third-party latency benchmarks measured different things and cannot be compared directly. — [Telnyx](https://telnyx.com/resources/voice-ai-agents-compared-latency)

### Inferences
- Opinion: the one thing orchestration-layer observability cannot see is inside the model server: queueing, prefill vs. first-audio-token, GPU contention, and codec/vocoder time. A GPU platform that emits standardized per-stage server timings (an OpenTelemetry span per stage) owns ground truth that LiveKit and the QA vendors can only infer. That is defensible data, and it also supports latency SLAs.
- Opinion: the lack of a standard latency benchmark (Telnyx point) is an opening for a neutral, published measurement methodology.

### Gaps
- No data was found on audio-quality observability (MOS, packet loss) for AI sessions specifically.

## 3. Turn-taking, VAD and interruption handling

### Takeaway
Turn-taking remains the most-cited quality failure. Open models exist (LiveKit turn detector, TEN VAD and turn detection, Pipecat Smart Turn) and STT vendors bundle proprietary endpointing (Deepgram Flux, AssemblyAI). The unsolved part is evaluation and tuning per domain and language, plus state correctness after an interruption.

### Cited Findings
- LiveKit ships an open-weights, context-aware turn detector on top of VAD or STT, plus "adaptive interruption handling" that separates backchannels from real interruptions. — [LiveKit docs](https://docs.livekit.io/agents/logic/turns/)
- Agora/TEN offers open-source TEN Turn Detection (English and Chinese) for full duplex, and TEN VAD, which it claims beats Silero and WebRTC VAD on its own test set (vendor benchmark). — [Agora blog](https://www.agora.io/en/blog/making-voice-ai-agents-more-human-with-ten-vad-and-turn-detection)
- Deepgram Flux and AssemblyAI provide built-in turn detection. ElevenLabs Agents and OpenAI's realtime offerings run turn-taking server-side. — [LiveKit docs](https://docs.livekit.io/agents/logic/turns/); [Pydantic docs](https://pydantic.dev/docs/ai/realtime/turns/)
- AAIF lists these failure modes: premature responses during thinking pauses, excessive waiting, talking over corrections, backchannels treated as interruptions, echo, unplayed text saved as heard, irreversible tool actions continuing after an interrupt, stale confirmations, and speculative state mixed with authoritative state. It cites human turn gaps of about 200 ms versus more than 600 ms speech-planning time. It reports no false-interruption rates. — [AAIF blog](https://aaif.io/blog/where-voice-agents-fail-in-production-part-1-latency-turns-and-interruptions)
- AssemblyAI's 2026 survey (455+ builders) found 55% of users' top frustration is "having to repeat themselves", and 75% of builders struggle with technical reliability. — [AssemblyAI blog](https://assemblyai.com/blog/new-2026-insights-report-what-actually-makes-a-good-voice-agent)
- An Indian developer survey (Gnani, n=852, March 2026) reportedly ranks production latency among five unsolved gaps and multilingual support as the top criterion. The report is gated, so this rests on a snippet only. — [Gnani](https://gnani.ai/resources/state-of-asr-models-2026)

### Inferences
- Opinion: in a full-duplex S2S model (Moshi-class), turn-taking lives inside the model, so improving it requires fine-tuning on overlapping-speech data. That ties this pain to data (section 4) and customization (section 5), which are the platform's domain.
- Opinion: an infra platform could offer a turn-taking benchmark harness: replay a labelled corpus of pauses, backchannels and barge-ins against any hosted model or VAD, and report premature-cut and over-wait rates.

### Gaps
- No independent head-to-head benchmark of open turn detectors was found for 2026.
- The NVIDIA turn-detection model is mentioned only in an unverified LinkedIn snippet.

## 4. Data: conversational audio collection, labelling, consent, synthetic data, production flywheels

### Takeaway
Full-duplex training data (speaker-separated, overlapping, natural conversation) is scarce and expensive enough that a pure data vendor, David AI, raised about $80M in its first 18 months. Consent and provenance are becoming buying criteria, driven by California AB 2013 (in force 2026-01-01) and the EU AI Act. Turning a customer's production calls into training data inside a compliant boundary is largely unserved by inference hosts.

### Cited Findings
- David AI raised a $50M Series B (October 2025, Meritech-led with NVIDIA participating), about $80M total. It records paid contributors on separate mic channels to capture turn-taking, interruptions and overlap for full-duplex models, and claims more than 10,000 hours of speaker-separated multi-speaker data (company claim). — [Bloomberg](https://www.bloomberg.com/news/articles/2025-10-08/david-ai-raises-50-million-to-bring-audio-data-to-ai-models); [Contrary Research](https://research.contrary.com/company/david-ai); [Sacra](https://sacra.com/research/david-ai)
- Voices' CTO says voice training data is shifting from scraped volume to consented fine-tuning sets. California AB 2013, effective 2026-01-01, requires generative-AI developers to publish training-data summaries, including whether data was licensed. — [TechBuzz](https://techbuzz.ai/articles/ai-voice-training-data-is-now-a-quality-problem-says-voices-cto-dheeraj-jalali)
- Consent scope has to cover training, synthetic voice creation and the downstream use; consent given for broadcast does not cover AI training (vendor blog). — [Dataforce](https://www.dataforce.ai/blog/who-owns-ai-voice-consent-licensing-and-future-voice-talent)
- Defined.ai runs a marketplace for speech data, and Alconost documents consent per talent, including voice-cloning rights. — [Defined.ai FAQ](https://defined.ai/faq); [Alconost](https://alconost.com/en/services/voice-speech-data)
- A secondary site reports that Anthropic began asking users to opt in to sharing voice data on 2026-10-05. This is unverified; no primary source was found. — [Emergent](https://emergent.sh/news/anthropic-asks-users-share-voice-data-ai)
- A 2026 full-duplex model paper (JoyAI-Talker) credits its gains over Qwen3-Omni to SFT on text agent data plus speech-specific tool-calling data. — [arXiv 2608.01119](https://arxiv.org/pdf/2608.01119)

### Inferences
- Opinion: a "production calls to consented, labelled, fine-tune-ready dataset" pipeline is the natural flywheel for a platform that already hosts the sessions. It needs per-session consent flags, PII redaction, speaker-separated capture (the platform already has separate in and out streams), auto-labelling of turn events, and residency-pinned storage. Neither test vendors nor data vendors sit on the live stream.
- Opinion: synthetic data for S2S (TTS-generated dialogue with injected overlaps) is a GPU-heavy job a GPU platform can price cheaply.

### Gaps
- No pricing for licensed conversational audio per hour was found.
- No quantitative evidence on synthetic versus real data quality for S2S was found in this pass.

## 5. Customizing open speech-to-speech models (persona, voice, domain, function calling)

### Takeaway
Open S2S models (Moshi, Qwen3-Omni and successors) exist, but customizing them is research-grade work. Spoken function calling degrades versus text, voice and persona tuning needs paired data, and licenses vary. Customization is mostly offered as consulting today, not as a product.

### Cited Findings
- Moshi is a 7B full-duplex model at about 200 ms latency on an L4. Qwen3-Omni is described as the first native S2S model with function calling via tool-call tags. — [arXiv 2603.05413](https://arxiv.org/pdf/2603.05413)
- Spoken function calling is much harder than text, mainly through ASR error propagation, and models sometimes answer conversationally instead of emitting a call. — [arXiv 2608.05126](https://arxiv.org/pdf/2608.05126)
- LoRA/QLoRA makes a 3B TTS model trainable on a single 16 GB GPU, and quality depends heavily on the data. — [Speechmatics](https://www.speechmatics.com/company/articles-and-news/the-voice-revolution-will-be-fine-tuned-exploring-the-future-of-voice-ai)
- Agencies such as Softcery sell voice-model fine-tuning as a service. They warn that many open speech models have non-commercial weights or paid serving containers, and recommend bootstrapping with validated synthetic data. — [Softcery](https://softcery.com/services/voice-ai-model-fine-tuning)

### Inferences
- Opinion: the infra gap is end to end. It spans data prep in codec-token format, LoRA training for audio-token LMs, eval for persona, tool-call accuracy and turn-taking, and hot-swapping adapters on a realtime server without breaking latency. A host that serves the base model can offer "fine-tune and deploy on the same engine" with adapter swapping. This is the Fireworks/Together pattern applied to S2S, where nobody yet productizes it (no S2S-specific fine-tune product was found in this pass).

### Gaps
- No public data on how many teams attempt open S2S fine-tuning. No managed S2S fine-tuning product was found; absence is not proven.

## 6. Latency optimization as a service ("make my model fast")

### Takeaway
Optimization services exist for LLMs (Fireworks FireOptimizer and 3D FireOptimizer, Pipeshift MAGIC), but they are enterprise-gated and text-centric. Interactive video/world models show that distillation, quantization and VAE pruning are what make realtime possible at all. Audio and video equivalents (for example speculative decoding for audio tokens) were not found as a product.

### Cited Findings
- FireOptimizer (August 2024) uses adaptive speculative execution, with a vendor-claimed hit-rate improvement from 29% to 76% and up to 3x latency gains. 3D FireOptimizer (June 2025) searches across hardware, quantization and speculation configs. Access is enterprise-only or behind a contact form. — [Fireworks FireOptimizer](https://fireworks.ai/blog/fireoptimizer-adaptive-speculative-decoding); [3D FireOptimizer](https://fireworks.ai/blog/3d-fireoptimizer-llm-serving)
- Pipeshift's MAGIC optimization framework was listed on the Armada Bridge Marketplace in 2026. — [Pipeshift](https://pipeshift.com/all-posts/pipeshift-armada-bridge-marketplace)
- Matrix-Game 3.0 reaches up to 40 FPS at 720p with a 5B model via DMD distillation, quantization and VAE decoder pruning. — [arXiv 2604.08995](https://arxiv.org/html/2604.08995v2)

### Inferences
- Opinion: a "bring your realtime model, we return a distilled or quantized build with a latency SLA on our engine" offering is credible for Semafore and maps to its owned-engine strategy. It is high-touch at first (forward-deployed), like Baseten's model.

### Gaps
- No source was found on Baseten forward-deployed engineering or its pricing. No audio-specific speculative decoding product was found.

## 7. Deployment constraints: edge and on-prem, residency, telephony/SIP, global regions

### Takeaway
Regulated buyers (EU, healthcare, banks) increasingly need in-region STT, LLM and TTS together. Most US voice platforms reportedly cannot offer EU residency at the platform layer. Telephony adds 100-400 ms and jitter that teams fight manually.

### Cited Findings
- Deepgram and Fortanix announced fully on-prem voice AI for hospitals, banks and legal firms (June 2026). The same source dates EU AI Act high-risk requirements to August 2026 (unverified against the regulation text). — [EnterpriseDNA](https://enterprisedna.co/resources/news/deepgram-fortanix-private-voice-ai-regulated-2026)
- Telnyx says EU residency is "generally not available at the platform layer" for most US-headquartered voice platforms, and that compliance requires all inference on EU infrastructure (vendor with an interest). — [Telnyx](https://telnyx.com/resources/voice-ai-europe-data-sovereignty)
- Parloa (November 2026) says most enterprises settle on regional hosting and reserve on-prem for isolated workloads. — [Parloa](https://www.parloa.com/knowledge-hub/on-premise-ai-customer-service-platforms/)
- Twilio says latency stacks across hops and that jitter buffers and transcoding add orchestration latency. Telnyx cites 600-900 ms round trip on real calls. — [Twilio](https://www.twilio.com/en-us/blog/developers/best-practices/guide-core-latency-ai-voice-agents); [Telnyx](https://telnyx.com/resources/how-to-build-a-voice-ai-product-that-does-not-fall-apart-on-real-calls)

### Inferences
- Opinion: in-region GPU capacity with co-located SIP ingress (GPU next to the carrier POP) is an infra-native advantage. It is infrastructure, not a "second service", though it strengthens one.

### Gaps
- No quantitative share of deals lost to residency requirements was found.

## 8. World, video and avatar models: bottlenecks

### Takeaway
Realtime world models reach 16-60 FPS only through heavy distillation and systems co-design, often on many GPUs. A serving-layer standard is just emerging (NVIDIA FlashDreams). Avatar APIs cost $0.05-$1.00/min with roughly 0.6-1.4 s reply latency, and idle minutes cost money.

### Cited Findings
- ABot-World-0: 16 FPS at 720p on one RTX 5090 with 1.2 s action-to-first-frame. The authors say realtime "requires systems co-design beyond few-step sampling". DreamX-World 1.0: 16 FPS but on 8x RTX 5090. LingBot-World-Infinity claims 720p at 60 FPS (abstract-level, unverified). — [HF papers 2607.19191](https://huggingface.co/papers/2607.19191.md); [DreamX-World](https://huggingface.co/papers/2606.16993.md); [HF papers 2607.07534](https://huggingface.co/papers/2607.07534.md)
- NVIDIA FlashDreams is a serving library for interactive autoregressive video and world models that treats a session as persistent and fixed-pace, unlike offline video inference. — [FlashDreams](https://nvidia.github.io/flashdreams/main/)
- Avatar prices: Simli about $0.05/min (face only), Anam about $0.11/min overage, Tavus quoted anywhere from $0.10 to $1.00/min (sources conflict). Managed APIs run about $0.09-$0.35/min versus about $0.06-$0.12 raw compute for a custom stack. — [HeyGen blog](https://www.heygen.com/blog/best-real-time-ai-avatar-platforms); [Fora Soft](https://forasoft.com/blog/article/interactive-ai-avatar-development); [samy-portfolio](https://samy-portfolio.pages.dev/blog/2026/ai-avatar-platforms-compared)
- Anam's own benchmark (October 2026) puts its median reply latency at 1.24 s, the best among those tested; vendors measure different segments. — [Anam compare](https://anam.ai/compare); [LemonSlice](https://lemonslice.com/i/best-real-time-avatar)

### Inferences
- Opinion: world-model teams lack action-conditioned fine-tuning pipelines, fixed-pace multi-GPU session serving, and WebRTC video egress. The last two fit a realtime GPU platform that already does multi-GPU replicas.

### Gaps
- No primary data on Decart or Genie 3 serving internals. Action-labelled training data was not researched in depth.

## 9. Practitioner-reported top pains (surveys, community)

### Takeaway
Builders rank reliability and accuracy above raw latency, with testing and statistical evaluation close behind. No authoritative December 2026 "State of Voice" survey ranking pains was found, and a16z's last dedicated voice report is from January 2025.

### Cited Findings
- AssemblyAI (2026-01-22, n=455+): 75% struggle with technical reliability, 76% rate STT accuracy critical, and 47.5% use more than 95% transcription accuracy as their main KPI. — [AssemblyAI](https://assemblyai.com/blog/new-2026-insights-report-what-actually-makes-a-good-voice-agent)
- Futurum 1H 2026 (n=820, not voice-specific): 55% cite reliability and hallucinations as the top challenge. — [Futurum](https://futurumgroup.com/insights/voice-agent-latency-why-milliseconds-matter-for-enterprise-ai-adoption/)
- a16z's last dedicated voice report (2025-01-29): YC voice founders concentrate in B2B (about 69%) and healthcare (about 18%). Its "Big Ideas 2026" episode frames voice around high-stakes trust. — [a16z 2025 update](https://a16z.com/ai-voice-agents-2025-update/); [a16z podcast](https://a16z.com/podcast/big-ideas-2026-voice-agents-and-high-stakes-trust/)
- LiveKit says stateful, long sessions break web infra, and that provider regional latency and outages make conversations choppy. — [LiveKit](https://livekit.com/blog/livekit-series-c)
- A secondary write-up of a January 2026 ElevenLabs developer survey (5,000+ developers) says scripted bots fell from 65% to 18%. This is unverified; the original was not found. — [CallSphere](https://www.callsphere.ai/blog/elevenlabs-voice-agents-conversational-ai-developer-trends-2026)

### Inferences
- See section 10.

### Gaps
- No Reddit or HN threads were read directly; the community evidence here is dev.to and blog posts only. Deepgram's and Cartesia's 2026 State of Voice reports were not found.

## 10. Which pains an infrastructure platform could take on (synthesis; all opinion)

### Takeaway
The strongest second-service candidates for Semafore are those that need the live audio stream plus GPUs and the model itself, which QA SaaS and orchestration vendors lack: (1) a closed-loop "simulate, evaluate, fine-tune, redeploy" service for hosted open and custom S2S models, and (2) a consented production-data flywheel. Both are underpinned by server-side per-stage telemetry.

### Cited Findings
- Simulation is currently done by partners at the orchestration layer and LiveKit is moving in-house. — [LiveKit](https://livekit.com/blog/livekit-series-c)
- Fine-tune-plus-serve optimization exists for LLMs (Fireworks) but is enterprise-gated. — [Fireworks](https://fireworks.ai/blog/3d-fireoptimizer-llm-serving)
- Full-duplex data is scarce and highly valued (David AI's $80M). — [Sacra](https://sacra.com/research/david-ai)

### Inferences
- Ranking by moat strength:
  1. **Closed-loop eval and fine-tune on the serving engine.** This means GPU-priced simulation at scale, deterministic replay against any checkpoint, judge scoring, and turn-taking metrics, feeding LoRA training and adapter hot-swap. It creates switching cost because eval history, datasets and adapters live with the platform.
  2. **Production-call data flywheel** with consent, redaction and residency, producing speaker-separated, auto-labelled data.
  3. **Server-side realtime observability**, an OpenTelemetry standard for per-stage timings including model-internal ones. It is cheap to build and makes the first two credible, but it is weak as a standalone moat because LiveKit is already there.
  4. **"Make my model fast"** distillation and quantization for customer realtime models, including world models. It is high-value but service-heavy.
  5. **Residency and telephony co-location.** This strengthens the core platform rather than standing as a separate service.
- Avoid competing head-on with $100-$500/mo QA SaaS on judge UX; partner with or integrate the existing vendors instead.

### Gaps
- No direct evidence of willingness to pay for bundled eval plus fine-tune from an inference host. Customer interviews would be needed.
