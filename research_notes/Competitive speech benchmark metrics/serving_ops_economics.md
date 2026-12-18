# Serving, operations and economics metrics for realtime audio serving (as of 2026-12-18)

Scope: how inference providers and benchmark standards publish capacity, cost and reliability numbers, and what that implies for a realtime speech provider that wants numbers comparable with Fireworks, Together, Baseten, Modal, fal, Replicate, Groq, Cerebras, Deepinfra. Research was web-based on 2026-12-18; dates of each source are noted where the source gives one.

## Benchmark standards (MLPerf, InferenceMAX/InferenceX, Artificial Analysis)

### Takeaway
MLPerf defines the vocabulary everyone borrows: Server = Poisson arrivals, metric is maximum sustainable rate at a 99th-percentile latency bound, at least 600 s runs. Its only speech task is Whisper-Large-v3 ASR (since v5.1, Sept 2025), scored in tokens/s with no server latency bound and no TTS task. InferenceMAX (renamed InferenceX) made "throughput per GPU against interactivity, turned into cost per million tokens on a stated TCO" the buyer-facing norm. Artificial Analysis is the de-facto cross-provider scoreboard: it measures from one cloud region on a fixed schedule and includes network time. Its TTS page has a dedicated Time to First Audio metric and prices per 1M characters.

### Cited Findings
**MLPerf Inference rules**
- Scenarios: in Single Stream the next query is sent once the previous one completes (metric: p90 latency, 600 s). Multistream sends 8 samples per query (p99). In Server/Interactive, "LoadGen sends new queries to the SUT according to a Poisson distribution", the latency tail percentile is 99%, and the metric is the maximum Poisson throughput parameter supported. Offline sends all samples in one query (≥24,576 samples, ≥600 s); its metric is throughput — [MLCommons inference_rules.adoc](https://github.com/mlcommons/inference_policies/blob/master/inference_rules.adoc)
- LLM Server vs Interactive TTFT/TPOT bounds. Llama3.1-8B summarization: 2000 ms/100 ms Server, 500 ms/30 ms Interactive. Llama2-70B: 2000/200 vs 450/40. Llama3.1-405B: 6000/175 vs 4500/80. DeepSeek-R1: 2000/80 vs 1500/15. GPT-OSS-120B: 3000/80 vs 2000/20 — [MLCommons inference_rules.adoc](https://github.com/mlcommons/inference_policies/blob/master/inference_rules.adoc)
- Whisper: the Datacenter Server latency constraint is listed as "N/A", and Edge is Offline only. The rules use early stopping, which lets shorter runs count with a percentile penalty. Up to two submissions are audited per round — [MLCommons inference_rules.adoc](https://github.com/mlcommons/inference_policies/blob/master/inference_rules.adoc)
- Whisper-Large-v3 replaced RNN-T in v5.1. The dataset is LibriSpeech dev-clean plus dev-other, re-cut to just under 30 s. Accuracy is WER, and submissions must reach ≥99% of the reference accuracy (reference ≈97.93% word accuracy). The performance metric is generation-phase tokens/s, chosen over real-time factor "to align with other transformer models". TTS, speech translation, LID and VAD were considered but not selected — [MLCommons Whisper v5.1 article](https://mlcommons.org/2025/09/whisper-inferencev5-1/)
- The v5.1 "interactive" scenario was introduced for LLM workloads with tighter latency targets — [GlobeNewswire MLCommons v5.1 release, 2025-09-09](https://www.globenewswire.com/fr/news-release/2025/09/09/3147136/0/en/MLCommons-Releases-New-MLPerf-Inference-v5-1-Benchmark-Results.html); [HPCwire, 2025-09-10](https://www.hpcwire.com/aiwire/2025/09/10/mlperf-inference-v5-1-results-land-with-new-benchmarks-and-record-participation/)
- MLPerf Inference v6.0 results were released 2026-04-01. The new datacenter tests are GPT-OSS-120B, DLRMv3, a VLM (Qwen3-VL) and text-to-video. Whisper is still present: Red Hat submitted it on H200 and L40S with vLLM, for example 2×L40S offline at 3,647 tokens/s on 1,633 LibriSpeech samples (~30 h) — [HPCwire v6.0, 2026-04-01](https://www.hpcwire.com/aiwire/2026/04/01/mlcommons-releases-new-mlperf-inference-v6-0-benchmark-results/); [Red Hat blog](https://www.redhat.com/en/blog/red-hat-ai-tops-mlperf-inference-v60-vllm-qwen3-vl-whisper-and-gpt-oss-120b)

**InferenceMAX / InferenceX (SemiAnalysis)**
- Launched 2025-10-09. Metrics: throughput per GPU (tok/s/GPU), interactivity (tok/s/user), a Pareto frontier across configurations, cost per million tokens ("the true north star"), and tokens per provisioned MW (TDP-estimated, not measured). Runs nightly on hundreds of chips via GitHub Actions, with open code at github.com/InferenceMAX/InferenceMAX — [SemiAnalysis InferenceMAX launch](https://newsletter.semianalysis.com/p/inferencemax-open-source-inference)
- Method: ISL/OSL of 1K/1K, 1K/8K and 8K/1K, with input randomised to 80–100% of target. Random data defeats prefix caching. Infinite request rate with a max-concurrency sweep (4, 8, 16, 32, 64…) plus TP/DP/EP sweeps. Warmup was disallowed, and the dispute over it was disclosed publicly — [SemiAnalysis InferenceMAX launch](https://newsletter.semianalysis.com/p/inferencemax-open-source-inference)
- TCO assumptions: three buyer segments (hyperscaler-owned, 4-year life; neocloud-owned, 4-year; renting from a neocloud on a 3-year contract with 25% upfront). Cost inputs are proprietary (SemiAnalysis TCO model and a rental survey of 70+ clouds). Colocation plus power are said to be under 20% of TCO — [SemiAnalysis InferenceMAX launch](https://newsletter.semianalysis.com/p/inferencemax-open-source-inference)
- Renamed InferenceX (v2) — [SemiAnalysis InferenceX v2](https://newsletter.semianalysis.com/p/inferencex-v2-nvidia-blackwell-vs)
- Cost formula as NVIDIA characterises it: cost per 1M tokens = $/GPU-hr ÷ (tokens/GPU/s × 3600) × 1e6 — [NVIDIA FAQ](https://perspectives.nvidia.com/task/faq/independent-ai-benchmarking-token-cost-efficiency/). NVIDIA (vendor claim) cites gpt-oss-120b on B200 at 100 tok/s/user falling from $0.11 to $0.02 per M tokens — [NVIDIA blog](https://developer.nvidia.com/blog/nvidia-blackwell-leads-on-new-semianalysis-inferencemax-benchmarks)

**Artificial Analysis (LLM providers)**
- Output speed = output tokens ÷ (time from request sent to final token), including TTFT and reasoning tokens. TTFT is measured to the first token (first reasoning token for reasoning models). A separate "time to first answer token" exists — [AA performance methodology](https://artificialanalysis.ai/methodology/performance-benchmarking)
- Workloads are ~1k, 10k and 100k input tokens plus multi-turn agentic workloads, measured under concurrent load. Runs every 6 hours. Each run's value is the median, and an endpoint's value is the average of run medians over the past 5 days. Tests run from Google Cloud Run us-central1, and latency includes network time, so location helps or hurts providers — [AA performance methodology](https://artificialanalysis.ai/methodology/performance-benchmarking)

**Artificial Analysis (TTS)**
- Time to First Audio (TTFA) runs from submitting the complete text until a listener would first hear speech, and leading silence counts. "Audible" means the first 10 ms window with RMS above −40 dBFS. Each run has one unscored warm-up and 12 scored prompts in four length bands (20–45, 60–120, 180–300, 450–700 chars). TTFA runs once per day at a random time with a random English voice. The headline is the 7-day average, shown with a P25–P75 box and P10/P90 whiskers. Throughput runs 4 times per day (3-day median). Prices are per 1M input characters, with conversions at 150 wpm ≈ 825 chars/min where needed — [AA TTS methodology](https://artificialanalysis.ai/text-to-speech/methodology)
- At launch, secondary coverage reported streaming TTS models at a median 376 ms TTFA versus 2.0 s for non-streaming models (secondary source; may have changed) — [Hermes-AI coverage](https://hermes-ai.net/news/artificial-analysis-tracks-how-fast-voice-ai-actually-starts-speaking/); [AlphaSignal](https://alphasignal.ai/news/artificial-analysis-tracks-how-fast-voice-ai-actually-starts-speaking)

### Inferences
- No standard body publishes a realtime TTS or streaming-ASR latency-bounded scenario, so a speech provider has to define its own. The credible way is to borrow MLPerf's structure: Poisson arrivals, a p99 bound, at least 600 s runs, and an accuracy floor relative to a reference (for example WER within 1% of fp16/bf16). Re-express the latency bounds in audio terms: TTFA, chunk inter-arrival or real-time factor, and ASR finalisation latency.
- Buyers will compare TTS TTFA directly with the AA numbers. Our TTFA must follow the AA definition (leading silence included, −40 dBFS threshold), or the numbers will look better than they are and get attacked.
- InferenceX's "Pareto against interactivity" maps onto speech as concurrent streams per GPU against p99 TTFA (or real-time factor per stream).

### Gaps
- I found no MLPerf Whisper Server or Interactive latency bound; it is "N/A" in the rules. I could not confirm whether any v6.0 Whisper results are non-Offline.
- I did not find AA STT methodology (speed factor, WER, price per 1000 min) during this session. It likely exists at artificialanalysis.ai/speech-to-text but was not fetched.
- SemiAnalysis's $/GPU-hr inputs are paywalled or proprietary.

## Capacity under a latency SLO (goodput, Pareto, SLO-crossing concurrency)

### Takeaway
"Goodput" (from DistServe) is the accepted term. It means the maximum request rate per GPU at which a target fraction of requests meet the latency SLO. The accepted presentation combines a throughput-against-interactivity Pareto frontier (InferenceX) with MLPerf's "max Poisson rate at p99". For realtime audio, the equivalent is "max concurrent sessions per GPU at which p99 TTFA and real-time factor stay within SLO".

### Cited Findings
- DistServe defines per-GPU goodput as "the maximum request rate that can be served adhering to the SLO attainment goal (say, 90%)". Example: one A100 reaches ~1.6 rps. A 2-prefill plus 1-decode setup gives 10 rps, or 3.3 rps per GPU. Higher per-GPU goodput "directly translates into lower cost per query" — [DistServe arXiv](https://arxiv.org/html/2401.09670v3); [OSDI'24 paper](https://usenix.org/system/files/osdi24-zhong-yinmin.pdf)
- Goodput counts completed requests per second that meet TTFT and TPOT SLOs. Example: 10 rps throughput but only 3 within SLO gives goodput of 3 — [Hao AI Lab DistServe blog](https://hao-ai-lab.github.io/blogs/distserve)
- NVIDIA AIPerf has a goodput mode for benchmarking against SLO thresholds — [NVIDIA AIPerf goodput tutorial](https://docs.nvidia.com/aiperf/latest/tutorials/metrics-analysis/benchmark-goodput-with-ai-perf)
- A critique argues that TTFT/TPOT SLOs and goodput miss aspects of user experience, such as streaming smoothness — [Revisiting SLO and Goodput Metrics in LLM Serving, arXiv 2410.14257](https://arxiv.org/html/2410.14257v2)
- InferenceMAX argues for analysing "throughput at various levels of interactivity/latency instead of just looking at maximum achieved throughput". It presents a Pareto frontier from concurrency sweeps — [SemiAnalysis InferenceMAX launch](https://newsletter.semianalysis.com/p/inferencemax-open-source-inference)
- MLPerf Server's headline is the maximum Poisson arrival rate at which the p99 latency bound still holds — [MLCommons inference_rules.adoc](https://github.com/mlcommons/inference_policies/blob/master/inference_rules.adoc)

### Inferences
- Recommended chart set for a speech engine:
  - p50/p95/p99 TTFA (and real-time factor per stream) against concurrent sessions per GPU, with the SLO line drawn and the crossing concurrency labelled ("p99 crosses 300 ms at N sessions").
  - Goodput: sessions per GPU at ≥99% SLO attainment.
  - A Pareto chart of sessions per GPU against per-session interactivity (for example RTF or TTFA), across batch, precision and GPU configurations.
- Use closed-loop concurrency sweeps (InferenceX-style) and also open-loop Poisson session arrivals (MLPerf-style). Realtime sessions are long-lived, so report session arrival rate and hold time.
- The DistServe critique matters more for audio than for text. Audio needs a stall or underrun metric: the share of sessions with any chunk later than its playout deadline. TTFA alone can hide choppy playback.

### Gaps
- I found no published standard for "session-based" goodput, meaning long-lived duplex streams. This would be our own definition and should be stated explicitly.

## Cost metrics (per audio-minute, sessions per GPU, per 1M characters, normalisation across GPUs)

### Takeaway
The industry norm is to turn measured throughput per GPU at a stated interactivity into $ per unit using an explicit $/GPU-hour (InferenceX) or a TCO model. For speech the buyer-facing units are $ per 1M characters for TTS (the AA norm) and $ per audio-minute or hour for STT and S2S. GPU types are compared at matched interactivity, not at peak throughput.

### Cited Findings
- Cost per 1M tokens = $/GPU-hr ÷ (tokens/GPU/s × 3600) × 1e6 (NVIDIA's statement of the InferenceMAX method) — [NVIDIA FAQ](https://perspectives.nvidia.com/task/faq/independent-ai-benchmarking-token-cost-efficiency/)
- InferenceMAX normalises across H100/H200/B200/GB200/MI300X/MI355X in four ways: it compares at matched interactivity, converts throughput to $/M tokens with a TCO model (a faster but pricier GPU can lose), reports tokens per provisioned MW, and states the ownership model (owned versus rented on a 3-year contract) — [SemiAnalysis InferenceMAX launch](https://newsletter.semianalysis.com/p/inferencemax-open-source-inference)
- NVIDIA (vendor claim): at ~75 tok/s/user interactivity, H200 costs $1.56/M tokens against just over $0.10 for GB200 NVL72. This illustrates how much cost depends on the interactivity point chosen — [NVIDIA Blackwell InferenceMAX blog](https://developer.nvidia.com/blog/nvidia-blackwell-leads-on-new-semianalysis-inferencemax-benchmarks)
- AA prices TTS per 1M input characters and converts duration-priced providers at 150 wpm ≈ 825 chars/min — [AA TTS methodology](https://artificialanalysis.ai/text-to-speech/methodology)
- SemiAnalysis (2024-02-21) on Groq: comparing at equal per-user speed ignores system cost and how many concurrent users each system serves. Performance per TCO is the key metric. Groq needed 576 chips for Mixtral, and the article questioned whether $0.27/M pricing reflected real economics — [SemiAnalysis Groq tokenomics](https://newsletter.semianalysis.com/p/groq-inference-tokenomics-speed-but)
- Third-party analysis: Cerebras generates 3–6× more tokens/s, but its price per token is only 40–70% higher than Groq's. Speed and price do not scale together (low-authority source) — [Spheron blog](https://www.spheron.network/blog/groq-lpu-vs-cerebras-wse-cheapest-inference-2026/)

### Inferences
- Publish cost per unit as a formula with every input visible: $/GPU-hr (state whether list rental, reserved or owned, and the provider), sessions per GPU at the SLO, and the utilisation assumption (for example 60% average occupancy of the warm fleet). For example: $/audio-min = $/GPU-hr ÷ (sessions/GPU at SLO × 60 × utilisation).
- Report $/1M chars for TTS (AA-comparable), $/audio-hour for STT, and $/session-minute for S2S. Also give sessions per GPU per GPU type at the same p99 TTFA target, so H100, H200 and B200 are compared like-for-like.
- Expect the SemiAnalysis style of attack on any "fastest" claim that does not state concurrency and cost at the same time.

### Gaps
- I found no published sessions-per-GPU or $/audio-minute methodology from any provider. Providers publish prices, not the unit economics behind them.
- I found no public H100/H200/B200 normalisation specific to speech models.

## Cold start and scale-up

### Takeaway
Providers publish cold starts inconsistently, and usually as case studies, not SLAs. The phases that matter are GPU acquisition (scheduling), image pull, weight load and engine init or compile. Snapshotting (CPU or GPU memory) and fast weight distribution are the levers they advertise. Credible reporting names the phases and the model size.

### Cited Findings
- Modal GPU memory snapshots (2025-07-30) — [Modal blog](https://modal.com/blog/gpu-mem-snapshots). Modal plus Mistral 3 (2025-12-02): GPU snapshotting cut median cold start "from almost two minutes to about ten seconds" for some models — [Modal Mistral 3 blog](https://modal.com/blog/mistral-3). Modal's docs say snapshots generally will not help if most init time is weight loading, and call the feature experimental — [Modal memory snapshot docs](https://modal.com/docs/guide/memory-snapshots)
- Modal CPU snapshots: ComfyUI fell from 10–15 s to under 3 s on average — [Modal blog, 2025-02-28](https://modal.com/blog/comfyui-mem-snapshots). Stable Diffusion fell from ~13 s to 3.5 s — [Modal blog, 2025-01-28](https://modal.com/blog/mem-snapshots)
- Baseten defines startup time as the time from replica creation to readiness and tells users to benchmark their own deployment — [Baseten cold-start docs](https://docs.baseten.co/deployment/autoscaling/cold-starts). It says weight transfer dominates cold start for large models, and claims 2–3× faster cold starts with the Baseten Delivery Network — [Baseten BDN blog](https://www.baseten.co/blog/how-the-baseten-delivery-network-bdn-makes-cold-starts-fast/)
- fal defines cold start as PENDING→IDLE, with phases PENDING (GPU acquisition), DOCKER PULL and setup. Example: 26 s to acquire a B200, 1.56 s pull, 496 s setup (an outlier) — [fal H3 Max blog](https://fal.ai/blog/h3-max-built-with-fal-inference-and-training); [fal cold-start docs](https://docs.fal.ai/serverless/deployment-operations/optimize-cold-starts)
- NVIDIA describes GPU workload snapshot/restore "in seconds" — [NVIDIA blog](https://developer.nvidia.com/blog/start-and-restore-gpu-workloads-in-seconds-with-nvidia-snapshot)

### Inferences
- Report cold start as a phase breakdown (capacity acquisition, image pull, weight load, engine warm or compile, first-token ready), with p50 and p95 over N trials, model size, and GPU type. Separately report "time to first served session after a scale-up signal", which is what a realtime buyer feels.
- For realtime, also publish warm-pool policy and the scale-up rate (sessions of new capacity per minute). Refused or queued sessions during scale-up belong in the reliability metrics.

### Gaps
- I found nothing authoritative on Replicate cold-boot publication. A third-party cross-provider cold-start "showdown" (hostfleet.pages.dev) exists but has no methodology and was not used.

## Network and edge latency (client vs server, transport, mouth-to-ear)

### Takeaway
Voice platforms split "mouth-to-ear turn gap" (client-observed, includes the network or PSTN) from "platform turn gap" (server-side). Twilio publishes both (1,115 ms against 885 ms median, Nov 2025). The commonly cited target is about 800 ms voice-to-voice. Engine metrics (TTFA, TTFT) are only one slice, and vendors who quote platform-only numbers are called out for it.

### Cited Findings
- Twilio (2025-11-17): mouth-to-ear turn gap target 1,115 ms (upper limit 1,400) and platform turn gap 885 ms (upper 1,100). Component targets: STT 350/500, LLM TTFT 375/750, TTS TTFB 100/250, media edge ingress ~40, jitter buffering ~30, decoding ~25, ~10 ms per inter-service hop. Twilio notes other vendors often measure only platform processing. ConversationRelay reports p50 491 ms and p95 713 ms. Its advice: co-locate media, STT and TTS near the user; avoid co-hosting STT and TTS on one machine because overlapping turns cause tail spikes; match audio formats to avoid transcoding — [Twilio core latency guide](https://www.twilio.com/en-us/blog/developers/best-practices/guide-core-latency-ai-voice-agents)
- Daily's voice AI primer treats ~500 ms as achievable, recommends 800 ms voice-to-voice as a target, and warns that endpointing variation and network RTT go unmeasured. It notes most observability tools measure only time to first audio byte, not true voice-to-voice. Pipecat reached 500 ms by co-locating all models in one GPU cluster — [voiceaiandvoiceagents.com (Daily)](https://voiceaiandvoiceagents.com/); [Daily primer](https://daily-co.github.io/voice-ai-primer-web)
- Modal (2025-11-04) defines voice-to-voice as the time from when the user stops speaking to when they first hear the response. It measures by recording at the client, which captures hardware too. Median ~1 s with client and containers nearby. WebRTC (Pipecat SmallWebRTCTransport) carries client↔bot traffic, and WebSockets carry bot↔STT/TTS. Pinning region (Bay Area versus Virginia) mattered — [Modal low-latency voice bot](https://modal.com/blog/low-latency-voice-bot)
- Community guidance: under 800 ms p50 and under 1,500 ms p95; endpointing 150–200 ms; TTS TTFB 150–300 ms — [Twig blog](https://www.twig.so/blog/voice-ai-agents-latency-budget-800ms); [AWS Builder Center](https://builder.aws.com/content/3JDFAfXBiuwPP5MPzgf4RUWSAIp/the-800ms-rule-budgeting-latency-for-a-real-time-voice-agent-on-aws)
- AA LLM latency includes network from us-central1, which biases by provider location — [AA performance methodology](https://artificialanalysis.ai/methodology/performance-benchmarking)

### Inferences
- Publish three layers with the measurement point stated:
  - Engine (GPU-side TTFA or ASR finalisation).
  - Platform (gateway ingress to first audio egress).
  - Client-observed (from the client's VAD end-of-speech, or measured playout, to first audible audio at the client), per region and transport (WebRTC against WebSocket).
  Add client↔edge RTT, jitter and packet loss as test conditions.
- Use the AA-style audibility threshold for "first audible" so client-observed numbers are comparable.
- For S2S, the buyer metric is the turn gap. Report endpointing or turn-detection delay separately, because it can dominate.

### Gaps
- I found no authoritative source specifying how to report jitter and packet loss in voice AI benchmarks (WebRTC getStats-style metrics are the obvious basis, but no source was fetched). LiveKit's own latency-budget article was not found in this session.

## Reliability (error rate under load, SLAs, rate limits, admission refusal)

### Takeaway
Providers publish uptime SLAs (Baseten advertises 99.99% on dedicated deployments; Together's contractual figure is 99% with 99.9% delivered or optional) and rate or concurrency limits. Error rate under load and admission-refusal rate are rarely published, which makes them a differentiator if measured honestly.

### Cited Findings
- Baseten dedicated deployments advertise 99.99% uptime — [Baseten dedicated deployments](https://www.baseten.co/products/dedicated-deployments/). Its SLA excludes rate-limiting, queuing or reduced throughput caused by the customer not reserving enough GPUs or committed capacity — [Baseten SLA](https://www.baseten.co/service-level-agreement/)
- Together provisioned throughput lists a 99% uptime SLA with guaranteed tokens per minute — [Together provisioned throughput](https://www.together.ai/provisioned-throughput). Together's blog cites 99.9% delivered against a contractual single-DC 99% — [Together 99.9% blog](https://www.together.ai/blog/99-9-uptime-for-inference). Its dedicated endpoints have no fixed rate caps and are limited only by hardware capacity and autoscaling bounds — [Together dedicated endpoints docs](https://docs.together.ai/docs/dedicated-endpoints/overview)
- Fireworks: no published dedicated-deployment uptime SLA was found. A 2024 announcement set serverless defaults at 600 requests/min (per search summary; not independently fetched) — [Fireworks blog](https://fireworks.ai/blog/dedicated-deployments-postpaid-billing-update)
- LeadDev argues synthetic benchmarks hold variables constant and miss tail latency under real traffic — [LeadDev](https://leaddev.com/ai/your-llm-inference-benchmark-is-lying-to-you)

### Inferences
- In every load test, report error rate (5xx and stream aborts), admission refusals (429 or capacity refused) and mid-session failures, each as a function of offered load alongside the latency curves. Goodput then also excludes refused and failed sessions.
- State the uptime SLA, the measurement basis (per region, per month, excluded causes) and the concurrency limits per tier. Baseten's exclusion clause is a model for honest scoping.

### Gaps
- I found no provider that publishes error rate or refusal rate under load as a benchmark metric.
- Groq, Cerebras, Deepinfra, fal and Replicate SLAs were not checked in this session.

## Reproducibility norms and benchmark disputes

### Takeaway
Credible benchmarks are open-harness, version-pinned, re-run continuously, report medians and spreads over many runs, include accuracy floors, and disclose who supplied hardware and configs (InferenceX, AA, MLPerf audits). Attacks follow when numbers omit precision or quantisation, compare mismatched software versions, quote only peak throughput or only per-user speed, or rely on flags that flip results.

### Cited Findings
- MLPerf: at least 600 s runs, early-stopping statistics (24,576 samples for p90 at 99% confidence), accuracy at 99% of the reference, and random plus committee audits — [MLCommons inference_rules.adoc](https://github.com/mlcommons/inference_policies/blob/master/inference_rules.adoc)
- InferenceMAX: open source and nightly. It publicly disclosed a warmup dispute affecting NVIDIA's submission and its own rule-setting error. It also discloses that AMD donated hardware and NVIDIA provided access via OCI. Criticisms: proprietary TCO inputs, vendor-tuned configs of uneven quality, TDP-estimated power — [SemiAnalysis InferenceMAX launch](https://newsletter.semianalysis.com/p/inferencemax-open-source-inference)
- AA: same prompts to every endpoint, runs every 6 h (LLM) or daily at random times (TTS TTFA), and multi-day aggregation with distributions — [AA performance methodology](https://artificialanalysis.ai/methodology/performance-benchmarking); [AA TTS methodology](https://artificialanalysis.ai/text-to-speech/methodology)
- Groq against Cerebras: Cerebras said Groq runs most models at 8-bit, trading accuracy for speed (Groq cites "TruePoint" numerics). Cerebras claimed 450 tok/s at 16-bit for $0.60/M against Groq's ~250 tok/s at 8-bit for $0.64/M on Llama 3.1 70B (2024) — [Cerebras blog](https://www.cerebras.ai/blog/cerebras-cs-3-vs-groq-lpu); [The Next Platform, 2024-09-10](https://nextplatform.com/2024/09/10/the-battle-begins-for-ai-inference-compute-in-the-datacenter); [Cerebras model-quality evaluation](https://cerebras.ai/blog/llama3.1-model-quality-evaluation-cerebras-groq-together-and-fireworks)
- Vendor speed claims diverge from independent measurement. For Groq Llama 3.3 70B, Cerebras's page cites 403–750 tok/s, while AA measured 293.6 tok/s (per third-party summary) — [deploybase.ai](https://deploybase.ai/articles/groq-vs-cerebras-pricing-speed-and-benchmark-comparison)
- NVIDIA's Groq 3 LPX claimed 3,400 tok/s on Gemma 4 31B (4× Cerebras's 882), measured across 50 back-to-back requests. Coverage says "the math is more complicated" — [The Decoder](https://the-decoder.com/nvidia-says-its-groq-3-lpx-is-four-times-faster-than-cerebras-but-the-math-is-more-complicated/)
- SemiAnalysis attacked per-user-speed framing that ignores chips needed and concurrency (2024-02-21) — [SemiAnalysis Groq tokenomics](https://newsletter.semianalysis.com/p/groq-inference-tokenomics-speed-but)
- vLLM against SGLang: a widely cited 29% gap came from pairing SGLang v0.2.3 with vLLM 0.11.0, roughly two years apart in releases — [DeepInfra blog](https://deepinfra.com/blog/vllm-vs-sglang). In a community benchmark the conclusion flipped when the prompt count changed from 50 to 200, and an SGLang maintainer submitted a PR to fix flags and add warmup — [r/LocalLLaMA thread](https://redlib.librenode.com/r/LocalLLaMA/comments/1k45plp/a_collection_of_benchmarks_for_llm_inference). Results depend on traffic shape and tuning — [ZenML benchmark](https://zenml.io/benchmarks/sglang-vs-vllm.md); [GPUStack Kimi-K3 test](https://dev.to/gpustack/gpustack-day-0-support-for-kimi-k3-vllm-vs-sglang-inference-benchmark-on-8xb300-gpus-2g0g)

### Inferences
- Credibility checklist for publishing speech numbers:
  - Open harness and published raw per-request data.
  - Exact pins: engine commit, model weights hash, precision, driver/CUDA, GPU SKU.
  - An accuracy floor alongside speed: WER for ASR, and MOS/UTMOS or speaker-similarity for TTS, against a bf16 reference.
  - At least 600 s steady-state runs with warmup excluded and disclosed.
  - Multiple runs (for example 3–5) with medians and bootstrap CIs, plus p50/p95/p99.
  - Same prompts or audio as baselines, and baselines run at the latest versions with tuned flags.
  - Concurrency and cost stated next to every latency figure.
  - The client's measurement location stated.
- The most attackable mistakes would be: quoting single-stream TTFA as capacity, comparing against stale baseline versions, hiding quantisation, and quoting platform-only latency as end-to-end.

### Gaps
- I found no primary 2024 vLLM-against-SGLang dispute post or official response. Evidence here is community and secondary sources.
- I found no Groq rebuttal on quantisation.
- I found no published norm on the number of seeds or runs for inference benchmarks beyond MLPerf's statistical sample counts.
