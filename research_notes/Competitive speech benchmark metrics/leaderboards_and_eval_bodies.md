# Leaderboards and evaluation bodies for realtime S2S and streaming TTS (as of 2026-12-18)

Notes compiled 2026-12-18. Leaderboard pages are live and carry no explicit "last updated" date. Every value from a live board is a snapshot read on 2026-12-18. Where a figure came only from a search-result summary and not from a fetched page, it is marked "(search snippet)".

## Artificial Analysis (AA): S2S and TTS boards: what is measured, how, and how to get listed

### Takeaway
AA is the board that matters most for S2S. It publishes a composite S2S Index with four equally weighted parts (Big Bench Audio reasoning, τ-Voice 2.0 agentic, human Arena preference, Task Success). Alongside it, it publishes TTFA (mean seconds, measured on Big Bench Audio) and price per hour of input and output audio. For TTS it publishes Elo from a human arena, TTFA (7-day mean, with an RMS audibility threshold), characters per second (3-day median) and price per 1M characters. Listing depends on AA's own judgement of "industry significance" and competitive performance; there is no self-serve submission. AA does not publish where its benchmark clients are located.

### Cited Findings

**S2S Index composition (v2.1, current)**
- Weighting is 25% each for Speech Reasoning (Big Bench Audio), Agentic Performance (τ-Voice 2.0), Arena Preference (Arena Score) and Task Success Rate. A model must have valid results on all four to get an index score. Conversational Dynamics (Full Duplex Bench) was removed from the index in v2.0. — [AA S2S methodology](https://artificialanalysis.ai/methodology/speech-to-speech-benchmarking)
- History: the index was announced on 2026-06-23 with three equally weighted parts, Big Bench Audio, a Full Duplex Bench subset (pause handling, turn taking, interruption, backchannel) and τ-Voice. At launch the top models were GPT-Realtime-2 (High) at 77.2% (TTFA 2.33 s, $4.14 per hour of input audio) and Grok Voice Think Fast 1.0 at 75.7% (BBA 97.1%, τ-Voice 52.1%, TTFA 1.25 s, $3.00/h). This launch data is superseded. — [AA announcement, 2026-06-23](https://artificialanalysis.ai/articles/announcing-the-artificial-analysis-speech-to-speech-index)

**Big Bench Audio (BBA)**
- 1,000 audio questions, 250 in each of four categories: Formal Fallacies, Navigate, Object Counting and Web of Lies. Questions are adapted from Big Bench Hard. An LLM answer-matcher grades each answer against the official answer. v1.1 scores correct answers out of 1,000, so unanswered questions count as wrong, and uses Claude Sonnet 4.6 as judge. v1.2 (current) improves the judge's handling of verbose answers. — [AA S2S methodology](https://artificialanalysis.ai/methodology/speech-to-speech-benchmarking)
- The audio was generated with 23 synthetic voices (search snippet). — [AA S2S leaderboard](https://artificialanalysis.ai/models/speech-to-speech)

**τ-Voice 2.0 (agentic)**
- English only. Domains are airline, retail and telecom, 50 tasks each. Score is pass@1 per domain, averaged over the three domains and then over 3 trials. A task passes when the final database or environment state matches ground truth. The simulated caller is GPT-5.5 (low reasoning effort), voiced with ElevenLabs eleven_v3. Calls are capped at 2,400 s. Infrastructure-error calls are excluded and rerun. Side benchmarks outside the index: τ-Banking (97 tasks) and τ-Entity (200 tasks, Pass^3 across three audio conditions). — [AA S2S methodology](https://artificialanalysis.ai/methodology/speech-to-speech-benchmarking)
- The leaderboard shows τ-Voice only for full-duplex models. — [AA S2S leaderboard](https://artificialanalysis.ai/speech-to-speech)

**Speech Agent Arena and Task Success**
- Human participants hold blind live conversations across 35 scenarios (15 agentic, 20 non-agentic). Ratings are Bradley–Terry maximum-likelihood Elo with Hessian-based 95% CIs, anchored with GPT Realtime 1.5 = 1000. Arena Score = 100 / (1 + 10^((800 − frozen Elo)/400)). The Elo is frozen when the model first becomes eligible. — [AA S2S methodology](https://artificialanalysis.ai/methodology/speech-to-speech-benchmarking)
- Task Success Rate is the percentage of eligible arena conversations that end with the correct final task-completing tool call(s), judged by an LLM. Its 95% CI is a Wilson interval. Results are published only after at least 100 appearances and a 95% CI half-width of 75 or less. — [AA S2S methodology](https://artificialanalysis.ai/methodology/speech-to-speech-benchmarking)

**S2S latency and price**
- TTFA is the average number of seconds to generate the first audio output, across the Big Bench Audio question set. That is one question per turn, not a multi-turn conversation. The methodology page does not specify audio format, sample rate, end-of-speech or VAD handling, client location, number of runs, percentiles or measurement frequency. — [AA S2S methodology](https://artificialanalysis.ai/methodology/speech-to-speech-benchmarking)
- Price: listed USD per hour of input audio and per hour of output audio. There is also a blended "Cost per hour of input audio": the cost of running a fixed 40-question BBA subset, normalised to one hour of input audio. It includes audio and text tokens and separately exposed reasoning tokens. It excludes cached-token discounts and tool-call costs. — [AA S2S leaderboard](https://artificialanalysis.ai/speech-to-speech)

**S2S leaderboard snapshot (read 2026-12-18; 55 models)**
All rows are from [AA S2S leaderboard](https://artificialanalysis.ai/speech-to-speech). Each row gives Index / BBA / τ-Voice 2.0 / Arena Elo / Task Success / TTFA / cost per hour of input audio.
- Google Gemini Live Duplex 1 (Medium): 91 / 98.3% / – / 1109 / 94.7% / 0.58 s / $8.12
- Google Gemini Live 1 (High): 90 / 96.9% / – / 1025 / 95.8% / 0.55 s / $3.59
- Phonic 1.1 (High): 90 / 99.5% / 82.8% / 1041 / 93.2% / 0.80 s / $4.20
- Phonic 1 (High): 89 / 98.9% / 79.9% / 1017 / 94.4% / 0.61 s / $4.20
- Gemini 4 Live (High): 87 / 97.9% / 75.0% / 1017 / 90.7% / 0.41 s / $4.15
- Meta Muse Realtime Voice: 87 / 98.4% / – / 1055 / 82.7% / 0.88 s / $1.41
- Thinking Machines Inkling Interaction: 87 / 97.7% / – / 1041 / 90.4% / 0.63 s
- SpaceXAI Grok Voice 3.0: 86 / 98.5% / 71.6% / 1062 / 94.8% / 0.81 s / $4.80
- Fish Audio Realtime1-Mini: 85 / 99.7% / – / 1002 / 82.6% / 1.45 s / $1.20
- OpenAI GPT-Live-1 (Astra, medium): 84 / 90.1% / 74.5% / 956 / 89.6% / 1.34 s / $5.83
- ElevenLabs Eleven Realtime v1 Max: 80 / 98.8% / 47.6% / 989 / 89.1% / 0.57 s / $4.80
- Alibaba Qwen Audio 3.0 Realtime Plus: 75 / 99.2% / 54.6% / 807 / 86.6% / 1.54 s / $4.42
- OpenAI GPT-Realtime-2.1 High: 73 / 95.8% / 45.7% / 952 / 91.3% / 1.21 s / $10.75
- OpenAI GPT-Realtime-1.5 (Elo anchor): 69 / 81.4% / 38.8% / 1000 / 88.1% / 0.81 s / $11.44; listed $1.15/h input, $4.61/h output
- Amazon Nova 2.0 Sonic (Mar 2026): no index / 88.1% / – / 973 / 64.7% / 1.14 s / $4.89; listed $0.27/h input, $1.08/h output
- Lowest TTFA values on the board: Krafton Raon SpeechChat 0.04 s (BBA only 57.5%), Gemini 4 Live 0.41 s, Deepslate Opal 0.44 s (BBA 85.0%).
- Open-weights or self-hostable models appear without price or index: Kyutai Moshi (BBA 4.4%, Conv. Dynamics 61.0%), NVIDIA PersonaPlex (BBA 19.1%, CD 91.0%), NVIDIA Nemotron Voicechat (27.0%, 52.9%), Freeze-Omni (33.4%, 58.7%), FLM-Audio (16.0%, 62.0%), StepAudio 3 Realtime (99.7%, CD 98.9%, TTFA 8.83 s), Boson Higgs Realtime (68.6%, CD 92.8%, τ 18.6%).
- The page also has a cascaded-system comparison table dated "As of November 2026". — [AA S2S leaderboard](https://artificialanalysis.ai/speech-to-speech)

**TTS methodology**
- Quality is Elo from pairwise human votes (Speech Arena), Bradley–Terry maximum likelihood with one model per arena anchored at 1000. Ratings are recomputed several times a day from all votes with no recency weighting, and shown with 95% CIs and rank ranges. A material model update gets listed as a new dated variant, with fresh votes. — [AA TTS methodology](https://artificialanalysis.ai/methodology/text-to-speech)
- TTFA runs from submitting the complete text to the first audible speech, so initial silence counts. Audible means the first 10 ms window with RMS above −40 dBFS. Each model runs once a day at a random time with a random English voice: one unscored warm-up, then 12 scored prompts, three in each length band (20–45, 60–120, 180–300 and 450–700 characters). The headline is the 7-day mean. The variance chart shows median, P25–P75 and P10/P90. Non-streaming models are measured until the full response arrives. — [AA TTS methodology](https://artificialanalysis.ai/methodology/text-to-speech)
- Throughput is the median characters per second over the past 3 days: prompt characters divided by time to generate and receive the clip, including download when a URL is returned. Measured 4 times a day, with prompts of about 500 characters, batch size 1 and a random voice. — [AA TTS methodology](https://artificialanalysis.ai/methodology/text-to-speech)
- Price is per 1M input characters. Subscriptions are converted using the cheapest plan with at least 1M characters at 80% utilisation. Token-priced models are converted at 150 wpm (about 825 characters per minute). Open-weights models are listed without a price unless a paid API exists. — [AA TTS methodology](https://artificialanalysis.ai/methodology/text-to-speech)
- AA gives no client region for TTS. — [AA TTS methodology](https://artificialanalysis.ai/methodology/text-to-speech)

**TTS leaderboard snapshot (Provider Voice arena, read 2026-12-18)**
- Elo and price per 1M characters: Qwen-Audio-3.1-TTS-Plus 1357 ($19.31); Eleven v4 Turbo 1344 ($40); Fish Audio S3 Pro 1343 ($15); Eleven v4 1340 ($80); StepAudio 3 TTS 1311 ($14); MOSS-TTS-2.0-Pro-Preview 1308 ($2.99); Speechify Simba 3.5 1297 ($6.58); Cartesia Sonic 3.6 1296 ($49); Gemini 3.8 Flash TTS 1286 ($16.49); Smallest.ai Lightning V3.1 Pro 1281 ($19.50); Inworld Realtime TTS-2 1276 ($20.83). Ranks 18–22 are tied within CIs. — [AA TTS leaderboard](https://artificialanalysis.ai/text-to-speech/leaderboard)
- AA also runs separate open-weights arena views, for example Fish Audio S2 Pro at about 1,110 Elo in March 2026 snapshots (old; search snippet). — [AA open-weights TTS arena](https://artificialanalysis.ai/text-to-speech/leaderboard/open-weights)

**Listing**
- AA includes models and providers by "industry significance" and competitive performance. It says the criteria are being refined and asks for feedback through its contact page. It says it receives no compensation for listings. — [AA TTS methodology](https://artificialanalysis.ai/methodology/text-to-speech)
- S2S results publish only after at least 100 arena appearances with a CI half-width of 75 or less, and the index needs all four components. — [AA S2S methodology](https://artificialanalysis.ai/methodology/speech-to-speech-benchmarking)
- AA also has inference methodologies for LLM providers (`/methodology/performance-benchmarking`, `/system-load-test`, `/agentperf`), but none of them is tied to speech workloads. — [AA methodology index](https://artificialanalysis.ai/methodology)

### Inferences
- AA lists S2S by model, not by inference provider. The TTS board, by contrast, lists "provider voice" with per-provider price. A Semafore-hosted open model (for example a Qwen Omni or Moshi-class model) would most likely appear as a provider row for an existing model, or not at all. Matching AA's TTFA protocol exactly is the practical way to publish comparable numbers, since there is no submission path.
- For S2S comparability, Semafore could run the public Big Bench Audio set through its endpoint and report BBA accuracy (v1.1 scoring, unanswered = wrong) plus mean TTFA, and price per hour of input and output audio. τ-Voice 2.0 and the human arena are much harder to reproduce independently.
- For TTS comparability, Semafore could copy AA's TTFA recipe exactly: 10 ms window, −40 dBFS, 12 prompts across the four length bands, 1 warm-up, a 7-day mean, and the P10/P25/P50/P75/P90 distribution.
- Omitting client region is a known weakness of AA. Semafore could state its client region explicitly; that is better practice than AA's own reporting.

### Gaps
- AA's S2S TTFA has no published audio format, sample rate, client region, run frequency or percentile set. Its exact start event (end of the input audio upload, or request start) is unconfirmed.
- AA TTS per-model TTFA and characters-per-second values could not be extracted: the latency page URL tried returned 404, and the leaderboard page did not render those columns.
- No public form or application process for listing was found, beyond the contact page.

## Coval: what it publishes and how it measures

### Takeaway
Coval (benchmarks.coval.ai) runs an open-source (Apache-2.0) runner from AWS us-east-1 roughly every 30 minutes. It publishes TTS TTFA (perceived: request to first audible sample), STT TTFS and WER, and S2S voice-to-voice latency plus instruction adherence under noise personas. Results are 30-day averages with p50, p95, max and sample counts. The current "55–66 ms" fastest TTS figures are Coval's. Inference providers appear on the board: Baseten was listed as a host of Qwen3 ASR and Qwen3 TTS, a direct precedent for Semafore.

### Cited Findings
- **Metrics**
  - TTFA (TTS): from sending the synthesis request to the first audible sample. Before May 2026 the clock stopped at the first audio byte.
  - TTFS (STT): from end of the caller's speech, marked by one shared VAD, to the final transcript.
  - Time to first partial transcript.
  - Voice-to-voice latency (S2S): from the caller's last word to the first audible reply, timed from the call recording.
  - WER: since September 2026 it is pooled across the test set, normalised with Whisper's EnglishTextNormalizer. For TTS, Coval transcribes the output with whisper-1 and scores it against the prompt.
  - Instruction adherence (S2S): share of requirements satisfied across multi-turn simulated calls.
  - Source: [Coval methodology](https://www.coval.ai/blog/voice-ai-benchmark-methodology/)
- **Conditions and test sets**
  - Connection setup (TCP, TLS and session setup) is excluded for every provider. Workers run in us-east-1.
  - Each run draws one random sample, and every model in a category is scored on that same draw. Models are called by exact versioned IDs.
  - STT test data: six WildASR sets (accents, clean, clipping, far-field, noise gaps, phone codec; 284–897 clips each) plus Pipecat's public set (897 clips).
  - TTS test data: 30 short customer-service prompts plus longer agent passages.
  - Results use a rolling 30-day window. The headline is the 30-day average, shown with p50, p95, max and sample count.
  - Source: [Coval methodology](https://www.coval.ai/blog/voice-ai-benchmark-methodology/)
- Some search summaries describe a rolling 7-day window. That conflicts with the 30-day window on the methodology page, which is the newer and primary source. — [search snippet, Coval](https://www.coval.ai/blog/voice-ai-benchmark-methodology/)
- **Runner**
  - The scheduler runs every 30 minutes plus a daily suite. Clips are loudness-normalised to −20 dBFS RMS and pinned by SHA-256.
  - HTTP clients are pre-warmed over HTTP/2.
  - Each provider is one adapter file in `runner/src/coval_bench/providers/`. To add one, open an issue first; the repository shows "Only collaborators can create PRs".
  - Providers named include AssemblyAI, Alibaba, Azure, Baseten, Cartesia, Deepdub, Deepgram, ElevenLabs, Fish, Fluxions, Gemini, Gladia, Google, Gradium, Groq, Inworld, LMNT, MiniMax, Mistral, Modulate, Murf, Nari, OpenAI, Palabra, Rev.ai, Rime, Smallest, Soniox, Speechify, Speechmatics, Together AI, xAI and Zoom. The repository says it covers almost 40 providers.
  - Source: [coval-ai/benchmarks GitHub](https://github.com/coval-ai/benchmarks)
- **TTFA audibility rule:** remove the DC offset, slide a 10 ms window in 1 ms steps, and stop at the first window with RMS above 0.01 of full scale (about −40 dBFS). Pre-May-2026 numbers are not comparable with current ones. Example: Gradium went from 171.9 ms (old method) to 429.6 ms (2026-06-03, new method), because its median leading silence was 225 ms. Gradium's own figure was 148 ms. — [Coval TTFA post](https://www.coval.ai/blog/time-to-first-audio-ttfa-benchmark/)
- **Current TTS leaders (30 days ending 2026-12-10):** Deepdub PhantomZ 4.0 55 ms, Palabra TTS 57 ms, Inworld TTS Flash 2 60 ms, Gradium Default 66 ms (3 ms leading silence). The median model was 243 ms. — [Coval TTFA post](https://www.coval.ai/blog/time-to-first-audio-ttfa-benchmark/)
- **Example full cell, Cartesia Sonic 3.5 (30 days to 2026-10-28):**
  - TTFA: average 291 ms, p50 279 ms, p95 394 ms, max 6,167 ms, n = 2,875. The 291 ms average splits into 160 ms to first byte and 131 ms of leading silence.
  - WER: average 1.6%, p95 13.2%, n = 2,822.
  - Source: [Coval methodology](https://www.coval.ai/blog/voice-ai-benchmark-methodology/)
- **Older leader data:** on 2026-07-23 Palabra TTS v1 led with 103 ms median TTFA, and Gradium was #1 in May 2026 (search snippets). — [Coval TTS latency 2026](https://www.coval.ai/blog/tts-latency-benchmark-2026/); [Gradium blog](https://gradium.ai/blog/coval-tts-benchmarks-may-2026)
- **S2S voice-to-voice latency, mean ms, 30 days to 2026-11-04 (36–95 calls per cell; clean / office noise / speakerphone / poor cell / far speakerphone):**
  - GPT Realtime 2: 1,523 / 1,629 / 1,743 / 1,755 / 1,573
  - GPT-Live-1: 1,755 / 1,393 / 1,366 / 1,387 / 1,279
  - Gemini 3.1 Flash Live: 1,012 / 950 / 961 / 910 / 1,375
  - Gemini 3.8 Live: 912 / 813 / 878 / 1,025 / 1,653
  - Source: [Coval GPT Realtime vs Gemini Live](https://www.coval.ai/blog/gpt-realtime-vs-gemini-live)
- **S2S instruction adherence, clean to far speakerphone (80–274 calls per cell, bank scenario):** GPT Realtime 2 falls from 92% to 62%. GPT-Live-1 holds at 92–93%. Gemini 3.1 Flash Live scores 91–96% and Gemini 3.8 Live 84–88%. GPT-Live-1 p95 latency was 2,390 ms. — [Coval GPT Realtime vs Gemini Live](https://www.coval.ai/blog/gpt-realtime-vs-gemini-live)
- **Inference-provider precedent:** Baseten was listed on Coval with Qwen3 ASR 1.7B Streaming and Qwen3 TTS 1.7B, as standard API endpoints on dedicated inference. It claims STT about 5x faster than OpenAI with the best WER, on the quality-latency Pareto frontier (as of 2026-10-01). Baseten argues benchmarks should cover the full turn (VAD, telephony, networking) and report p50 against p95. — [Baseten blog](https://www.baseten.co/blog/baseten-leads-covals-voice-ai-benchmark/)

### Inferences
- Coval is the most realistic listing target for Semafore. It already lists inference hosts (Baseten, Groq, Together AI), and adding one is an adapter file plus an issue. Placing Semafore's serving region in or near us-east-1 matters, because Coval's clock includes network round-trip from us-east-1.
- The two audibility thresholds roughly agree. Coval's RMS above 0.01 of full scale is about −40 dBFS, matching AA's −40 dBFS. A single TTFA implementation could therefore report both "AA-style" and "Coval-style" numbers. The remaining differences are that AA's clock includes connection time while Coval's excludes it, and AA reports a 7-day mean while Coval reports a 30-day mean with p50/p95.
- Leading silence is a known trap for open TTS models; Gradium's score more than doubled under the new rule. Semafore should trim or measure leading silence before publishing.

### Gaps
- The live benchmarks.coval.ai board did not render, so the full current S2S table and its p50/p95 values could not be read.
- Coval publishes no audio sample rate or encoding, and does not say whether it uses WebSocket or HTTP per provider.
- No written process for getting listed beyond "open an issue" was found.

## Other evaluation companies: Scale, Labelbox, Hume (VoiceEQ), Daily/Pipecat, Cekura, OpenBenchmarks, Stream/LiveKit, Hamming, Vapi/Retell

### Takeaway
Most other bodies publish quality and preference metrics, not serving metrics. Scale runs Voice Showdown (human-preference arena, S2S mode) and Audio MultiChallenge. Hume runs RW-Voice-EQ (more than 1M human ratings). Labelbox has older speech-generation and EchoChain boards. Pipecat publishes multi-turn accuracy and STT benchmarks with a roughly 700 ms latency budget. Voice-platform latency comparisons (Cekura, OpenBenchmarks, Stream) measure whole agent stacks, not models. None of these is a natural fit for an inference provider except as a host of a listed model.

### Cited Findings
- **Scale Voice Showdown** (launched 2026-03-20): a blind head-to-head preference arena with Dictate and Speech-to-Speech modes. At launch it had 11 models across 52 model-voice pairs; the Dictate board had 8 models and the S2S board 6. Gemini 3 Pro and Gemini 3 Flash were statistically tied for first (search snippets; the primary page returned 404). Old (March 2026) data. — [VentureBeat](https://venturebeat.com/data/scale-ai-launches-voice-showdown-the-first-real-world-benchmark-for-voice-ai); [Scale Labs blog](https://labs.scale.com/blog/voice-showdown)
- **Scale Audio MultiChallenge:** audio-native multi-turn capability judged on the final turn of a fixed context. It covers long-horizon reasoning, speech-context integration and robustness to acoustic variability (search snippet). — [Scale AudioMC leaderboard](https://scale.com/leaderboard/audiomc)
- **Labelbox:** the speech generation (TTS) leaderboard was last updated 2025-03-11 (old). EchoChain, updated 2026-03-10, is a full-duplex audio reasoning benchmark (search snippets). — [Labelbox speech generation](https://labelbox.com/leaderboards/speech-generation/); [Labelbox EchoChain](https://labelbox.com/leaderboards/echochain/)
- **Hume Real World VoiceEQ** (2026-07-15): more than 15 dimensions and 60 metrics across TTS, S2S, Speech Understanding and ASR Robustness. Built from more than 1M human ratings (785k TTS, 48k S2S) on Hume's Kairos platform. It reports no latency or cost. Listing goes through Hume's sales form (paid or commissioned evaluations). — [HF blog: Real World VoiceEQ](https://huggingface.co/blog/real-world-voiceeq)
- **Daily/Pipecat multi-turn LLM benchmark (~Feb 2026):** tests tool calling, instruction following and grounding in long conversations, for both text LLMs and S2S models. GPT Realtime scored 86.7% against 94.9% for GPT-4.1; Ultravox 0.7 was called the first S2S model to do well. Older data. — [Daily blog](https://www.daily.co/blog/benchmarking-llms-for-voice-agent-use-cases/)
- **Pipecat research page:**
  - Voice readiness (2026-08-18): 46 configs from 7 providers over scripted 30-turn conversations, re-ranked within a roughly 700 ms latency budget.
  - STT (2026-08-26): 1,000 samples, scored on semantic WER and TTFS.
  - PhoneBench Alpha 1 (2026-08-27): 15 models, scored on dialogue quality, time-to-first-answer-token and estimated cost per minute.
  - PhoneBench Alpha 2 (2026-10-15): 14 models, scored on tool-call failure rate and major-error rate.
  - Source: [Pipecat benchmarks](https://www.pipecat.ai/benchmarks)
- Pipecat co-creator Kwindla Hultman Kramer recommends targeting 800 ms median voice-to-voice latency (search snippet via MarkTechPost). — [MarkTechPost 2026-08-30](https://www.marktechpost.com/2026/08/30/lowest-latency-inference-apis-for-voice-and-realtime-agents-a-time-to-first-token-ttft-first-benchmark/)
- **Cekura production-agent board:** 9 real agents on public phone lines, 10 scenarios × 3 runs = 270 calls, reporting median turn latency. Its v1 board reported means only, over provider-chosen configurations (secondary write-up, unverified). — [Retell AI summary](https://www.retellai.com/learn/voice-ai-latency-benchmarks-comparing-real-time-response-performance)
- **OpenBenchmarks:** reports TTFAB (time to first audio byte) p50 and p95 by platform. Bland, Retell and Vapi each exceed 2 s at p95 (search snippet). — [openbenchmarks-labs/voice-agent-latency](https://github.com/openbenchmarks-labs/voice-agent-latency)
- **Telnyx** compiled Twilio at 491 ms p50 and 713 ms p95 (vendor-compiled, search snippet). — [Telnyx](https://telnyx.com/resources/voice-ai-agents-compared-latency.md)
- **Stream vs LiveKit (vendor-run, 2026-12-08, GCP us-east4):** Stream's router-side time from end of speech to audible output was p50 1,601 ms and p95 2,750 ms over 55 turns. The client adds 60–160 ms. LiveKit's session setup took 722–1,197 ms p50. — [Stream benchmarks](https://getstream.io/agents/docs/benchmarks/)
- **Hamming, and Vapi/Retell as publishers:** no first-party latency or quality benchmark from Hamming was found. Retell publishes explanatory "learn" pages rather than a measured board. — [Retell learn page](https://www.retellai.com/learn/voice-ai-latency-benchmarks-comparing-real-time-response-performance)

### Inferences
- The common latency language across these bodies is voice-to-voice p50 and p95, measured from end of user speech to first audible output. The practical bar is about 700–800 ms median. On Coval, top S2S models are around 800–1,000 ms mean on clean calls; on AA, TTFA (which excludes turn detection) is 0.4–0.9 s for leaders.
- Quality bodies (Scale, Hume, Labelbox, AA arena) rank models, not hosts. An inference provider would gain from these only by serving a model that ranks well.

### Gaps
- No first-party Hamming benchmark was found. Cekura's original report was not fetched. Scale's current S2S rankings could not be read because the page returned 404. LiveKit's own eval numbers were not found.

## Arena-style human-preference boards (TTS and S2S): what metrics they produce

### Takeaway
Arena boards produce Bradley–Terry Elo with confidence intervals, and sometimes win rates. AA's Speech Arena (TTS) and Speech Agent Arena (S2S) are the most cited. TTS Arena V2 on Hugging Face is the community board. Scale Voice Showdown and Hume RW-Voice-EQ add S2S preference data. None of them measures latency or cost.

### Cited Findings
- AA Speech Arena (TTS): Bradley–Terry Elo, one model anchored at 1000, 95% CIs and rank ranges, recomputed several times a day. — [AA TTS methodology](https://artificialanalysis.ai/methodology/text-to-speech)
- AA Speech Agent Arena (S2S): live blind conversations across 35 scenarios; Elo anchored with GPT Realtime 1.5 = 1000; Task Success rate with Wilson CI. — [AA S2S methodology](https://artificialanalysis.ai/methodology/speech-to-speech-benchmarking)
- TTS Arena V2 (TTS-AGI on Hugging Face): V1 is frozen and deprecated, and V1 votes do not carry over. V2 adds conversational, podcast-style models, and login is optional for voting (search snippets). — [TTS Arena V2 about](https://tts-agi-tts-arena-v2.hf.space/about); [HF TTS-AGI](https://huggingface.co/TTS-AGI)
- Scale Voice Showdown: blind pairwise battles in Dictate and S2S modes. — [VentureBeat](https://venturebeat.com/data/scale-ai-launches-voice-showdown-the-first-real-world-benchmark-for-voice-ai)
- Hume RW-Voice-EQ: rated human dimensions rather than pairwise Elo. — [HF blog](https://huggingface.co/blog/real-world-voiceeq)

### Inferences
- An arena entry needs a stable public endpoint and enough votes; AA requires at least 100 appearances. For Semafore, arena Elo belongs to the model, so serving the same weights should inherit the model's rating. Speed and price are where a host differs from others.

### Gaps
- Current TTS Arena V2 standings were not retrieved; the live Space was not read.

## Standard reporting: concurrency, throughput, cost-normalised throughput, reliability or uptime, multilingual

### Takeaway
No speech board found publishes concurrency, load-tested throughput, cost per concurrent stream, or uptime and error rate for S2S or streaming TTS. The serving-side metrics in use are single-stream latency (AA TTFA mean; Coval p50, p95 and max with n), TTS characters per second at batch size 1, and list price. Multilingual coverage is thin: AA's τ-Voice is English only, and its TTFA uses English voices. These are open gaps that a provider could fill credibly.

### Cited Findings
- AA TTS throughput is characters per second at batch size 1. It is a single-request speed measure, not a concurrency measure. — [AA TTS methodology](https://artificialanalysis.ai/methodology/text-to-speech)
- AA has a system load test and agent-performance methodology for LLM inference, but none for speech. — [AA methodology index](https://artificialanalysis.ai/methodology)
- AA's S2S cost metric normalises the actual cost of a 40-question BBA run to one hour of input audio. This is the closest thing to cost-normalised reporting. — [AA S2S leaderboard](https://artificialanalysis.ai/speech-to-speech)
- Coval reports max latency and sample counts. Max values such as 6,167 ms for Sonic 3.5 expose tail reliability indirectly, but Coval publishes no error rate or uptime figure. — [Coval methodology](https://www.coval.ai/blog/voice-ai-benchmark-methodology/)
- AA's τ-Voice 2.0 is English only, and its TTS TTFA uses a random English voice. — [AA S2S methodology](https://artificialanalysis.ai/methodology/speech-to-speech-benchmarking); [AA TTS methodology](https://artificialanalysis.ai/methodology/text-to-speech)
- Coval's S2S board does stress-test robustness under acoustic degradation (office noise, speakerphone, poor cell, far speakerphone). — [Coval GPT Realtime vs Gemini Live](https://www.coval.ai/blog/gpt-realtime-vs-gemini-live)
- Baseten publicly argued for adding p50 against p95 consistency and full-turn (VAD, telephony, network) measurement. — [Baseten blog](https://www.baseten.co/blog/baseten-leads-covals-voice-ai-benchmark/)

### Inferences
- To be comparable, Semafore needs at least:
  - AA-style TTFA: −40 dBFS audibility, 7-day mean, P10–P90.
  - Coval-style TTFA and voice-to-voice latency: 30-day average with p50, p95, max and n, run from us-east-1 with connection setup excluded.
  - BBA accuracy, if it serves an S2S model.
  - Price per hour of input and output audio (S2S) or per 1M characters (TTS).
- To differentiate, Semafore could add metrics no board publishes:
  - Latency at N concurrent streams per GPU (p50/p95 TTFA against concurrency).
  - Cost per concurrent stream-hour.
  - Error rate and dropped sessions, and real-time factor under load.
  - Multilingual TTFA and WER.
  - Cold-start time.
- Publishing these is plausible, but they would be self-reported unless a third party runs them.

### Gaps
- No public speech benchmark with concurrency or uptime was found. The search was limited to about 20 tool calls, so smaller or newer boards may exist.
