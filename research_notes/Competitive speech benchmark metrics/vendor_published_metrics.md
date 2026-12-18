# Vendor-published performance and quality metrics for realtime speech-to-speech and streaming TTS (as of 2026-12-18)

Scope note: research done 2026-12-18 with a hard budget of about 15 tool calls. Primary pages read in full: OpenAI gpt-realtime launch, ElevenLabs models page and latency-methodology page, Artificial Analysis (AA) speech-to-speech leaderboard and TTS Provider Voice leaderboard, a Datastudios comparison of Gemini 4 Live and GPT-Live-1.1 (secondary, dated 2026-12-04), a Cekura benchmark summary (secondary, vendor of testing tools), a Deepgram blog (competitor-authored), the Cartesia Sonic page and the Ultravox pricing page. Many vendors in the brief (Hume, Kyutai, Sesame, Rime, PlayHT, Inworld TTS, Speechmatics, AssemblyAI STT, Nova Sonic docs) were NOT read directly and are listed as gaps. Labels used: **[MKT]** = vendor marketing claim without a published method; **[DOC]** = vendor documents its method; **[IND]** = third-party measurement.

Important context: the market moved a lot in 2026. The flagship models are no longer gpt-realtime (Aug 2025) and Gemini 2.5 native audio. As of December 2026 the AA leaderboard lists GPT-Live-1 / GPT-Live-1.1 (OpenAI, full duplex), GPT-Realtime-2 / 2.1, Gemini 4 Live, Gemini Live Duplex 1, Gemini Live 1, Gemini 3.8 Live, Phonic 1.1, Grok Voice 3.0, Eleven Realtime v1 Max/Mini, Nova 2.5 Sonic, Qwen Audio 3.0 Realtime, Muse Realtime Voice, Realtime1-Mini and others.

## Speech-to-speech and voice-agent vendors: which metrics they publish

### Takeaway
The de facto buyer yardstick for speech-to-speech in late 2026 is the Artificial Analysis Speech to Speech Index: Big Bench Audio (reasoning), tau-Voice 2.0 (agentic task completion), blind Speech Agent Arena Elo (preference), task success rate, plus time to first audio (TTFA) and cost per hour of input audio. Vendors' own launch posts publish a few audio-converted text benchmarks: Big Bench Audio, MultiChallenge-audio, ComplexFuncBench-audio, tau-Voice and Full Duplex Bench. They mostly give latency only qualitatively. To be competitive a new provider needs roughly: Big Bench Audio at least 95%, tau-Voice 2.0 at least 75%, TTFA under 0.6 s, conversational dynamics at least 95%, and cost at or below about $4 to $5 per hour of input audio on AA's method.

### Cited Findings
**OpenAI gpt-realtime (2025-08-28 launch post) [DOC-lite: datasets named, harness not published]**
- Big Bench Audio 82.8% (vs 81.5% gpt-4o-realtime-preview-2025-06-03, 65.6% Dec-2024 preview). Big Bench Audio = Big Bench Hard questions adapted to audio by Artificial Analysis — [OpenAI](https://openai.com/index/introducing-gpt-realtime/)
- MultiChallenge (audio) instruction following 30.5% (vs 26.5%, 20.6%). OpenAI made it by converting "an audio-friendly subset" of MultiChallenge with TTS — [OpenAI](https://openai.com/index/introducing-gpt-realtime/)
- ComplexFuncBench (audio) function calling 66.5% (vs 58.9%, 49.7%). Text prompts were converted into speech — [OpenAI](https://openai.com/index/introducing-gpt-realtime/)
- Other claims, all qualitative and labelled internal: better alphanumeric detection in Spanish, Chinese, Japanese and French; asynchronous function calling; no latency number given [MKT] — [OpenAI](https://openai.com/index/introducing-gpt-realtime/)
- Pricing: $32 per 1M audio input tokens ($0.40 cached) and $64 per 1M audio output tokens, a 20% cut from gpt-4o-realtime-preview — [OpenAI](https://openai.com/index/introducing-gpt-realtime/)

**OpenAI GPT-Live-1 / GPT-Live-1.1 (secondary source, read 2026-12-04)**
- GPT-Live-1 reached ChatGPT on 2026-07-08 and the API on 2026-09-10. GPT-Live-1.1 reached the API on 2026-11-19 as a "full-duplex voice model" that hands reasoning and tools to a separate backend model — [Datastudios](https://www.datastudios.org/post/gemini-4-live-vs-gpt-live-1-1-comparison)
- The GPT-Live-1 launch claimed a "30-percentage-point gain on Full Duplex Bench over GPT-Realtime-2.1" and first place on Tau3 when paired with GPT-6 Astra (medium). Per Datastudios the text gave no underlying scores. OpenAI published no numeric latency, and no new benchmarks for 1.1 [MKT] — [Datastudios](https://www.datastudios.org/post/gemini-4-live-vs-gpt-live-1-1-comparison)
- Pricing changes unit: $0.05 per active minute and $0.02 per standby minute (WebRTC, inference paused), billed per second, with the backend model billed separately (e.g. GPT-6.2 Sol at $2/$10 per 1M tokens) — [Datastudios](https://www.datastudios.org/post/gemini-4-live-vs-gpt-live-1-1-comparison)
- OpenAI states concurrent-session limits exist but publishes no numbers — [Datastudios](https://www.datastudios.org/post/gemini-4-live-vs-gpt-live-1-1-comparison)

**Google Gemini Live family**
- Gemini 3.1 Flash Live (2026-03-26): ComplexFuncBench Audio 90.8% — [MarkTechPost](https://www.marktechpost.com/2026/03/26/google-releases-gemini-3-1-flash-live-a-real-time-multimodal-voice-model-for-low-latency-audio-video-and-tool-use-for-ai-agents/)
- Gemini 3.8 Live and 3.8 Live Extended Thinking reached GA on 2026-09-15. The marketing says "sub-second conversational latency", affective dialogue, proactive audio and async function calling, with no number [MKT] — [Google AI Studio changelog](https://aistudio.google.com/docs/changelog)
- Gemini 4 Live (2026-12-02): Google reports Tau Voice v2 79.6% (vs 65.1% for 3.8 Live). OmniInteract and ProactiveVideoQA leads are shown only in charts. Google claims TTFA about 0.39 s, "more than three times faster than Gemini 3.8 Live" — [Datastudios](https://www.datastudios.org/post/gemini-4-live-vs-gpt-live-1-1-comparison); [Stackademic](https://stackademic.com/blog/building-production-voice-agents-with-gemini-4-live-latency-thinking-levels-and-tool-use)
- Gemini 4 Live pricing: audio in $3.00 per 1M tokens (about $0.005/min), audio out $12.00 per 1M (about $0.018/min), text in $0.75, text and thinking out $4.50, video $1.00 per 1M (about $0.002/min). Free tier available. Limits: 128K/64K context, 15-minute audio-only sessions without compression, about 10-minute connections resumable for 2 hours — [Datastudios](https://www.datastudios.org/post/gemini-4-live-vs-gpt-live-1-1-comparison)
- Gemini Live Duplex 1 launched around 2026-12-16 as Google's "first full-duplex model that can see, listen, and talk at once" — [Techmeme](https://www.techmeme.com/261216/p62)

**Phonic, Grok, ElevenLabs, Nova Sonic, Ultravox (mostly from the AA leaderboard)**
- Ultravox (now acquired by Inworld per its pricing page): $0.05/min, SIP $0.005/min, a hard cap of 5 concurrent calls on Pay-as-you-go, no cap on Pro ($100/mo), "Never" surge pricing, response SLA on Enterprise only — [Ultravox pricing](https://www.ultravox.ai/pricing)
- ElevenLabs publishes complete agent model configurations `eleven_realtime_v1_mini` and `eleven_realtime_v1_max` in 90+ languages — [ElevenLabs models](https://elevenlabs.io/docs/overview/models)
- Amazon Nova Sonic, Nova 2.0 Sonic (Mar 2026) and Nova 2.5 Sonic appear on AA's Arena and Task Success charts (see the independent section below). I did not read an AWS primary page.

### Inferences
- Vendor launch posts are converging on the same benchmark list (Big Bench Audio, ComplexFuncBench-audio, MultiChallenge-audio, tau-Voice, Full Duplex Bench). A new provider should report on these exact sets so buyers can line it up.
- Frontier vendors now often publish no numeric latency, leaving latency to AA's TTFA. A provider that publishes p50/p95 TTFA with a method would stand out.

### Gaps
- Hume EVI, Kyutai Moshi/Unmute, Sesame, Phonic and Amazon Nova Sonic primary pages were not read: no vendor-stated latency or benchmark numbers captured for them. (Moshi scores 4.4% on AA Big Bench Audio, last on the chart — see the next section.)
- The OpenAI GPT-Live-1 primary page and the Google Gemini 4 Audio model card were not read directly. Their figures here come via Datastudios.

## Independent re-tests that buyers reference (Artificial Analysis, Cekura)

### Takeaway
AA is the common yardstick and documents its method. Its December 2026 leaders: Gemini Live Duplex 1 (Index about 91), Phonic 1.1 (about 90), Muse Realtime Voice and Gemini 4 Live (about 87). Best TTFA is Gemini 4 Live at 0.41 s, then Eleven Realtime v1 Max at 0.57 s and Gemini Live Duplex 1 at 0.58 s. Cekura's live WebRTC test shows much slower real-world medians (1.3 to 2.9 s) and much lower reliability than headline benchmarks suggest.

### Cited Findings
- **AA Speech to Speech Index method [IND, DOC]:** an equal-weighted mix of Big Bench Audio, tau-Voice 2.0, Arena Score and Task Success Rate. Arena Score = 100/(1+10^((800-frozen Elo)/400)), with the Elo frozen when a model is first eligible — [AA S2S](https://artificialanalysis.ai/speech-to-speech)
- **Index values on the AA page (read 2026-12-18):** Gemini Live Duplex 1 (Medium) 91, Phonic 1.1 (High) 90, Muse Realtime Voice 87, Gemini 4 Live (High) 87, Grok Voice 3.0 86, Realtime1-Mini 85, GPT-Live-1 (Astra, medium) 84, Eleven Realtime v1 Max 80, Qwen Audio 3.0 Realtime Plus 75. Values are read from the chart in rank order — [AA S2S](https://artificialanalysis.ai/speech-to-speech). On 2026-12-04 Datastudios read Gemini 4 Live at 83.4, GPT-Live-1 Astra at 83.2 and Sol at 80.1. The gap with today's 87 for Gemini 4 Live is unexplained (possible re-weighting or update) — [Datastudios](https://www.datastudios.org/post/gemini-4-live-vs-gpt-live-1-1-comparison)
- **TTFA on Big Bench Audio (AA, seconds):** Gemini 4 Live 0.41, Eleven Realtime v1 Max 0.57, Gemini Live Duplex 1 0.58, Phonic 1.1 0.80, Grok Voice 3.0 0.81, Muse 0.88, GPT-Live-1 Astra 1.34, Realtime1-Mini 1.45, Qwen Audio 3.0 Plus 1.54 — [AA S2S](https://artificialanalysis.ai/speech-to-speech). Earlier reads: Gemini 3.8 Live 1.18 s, 3.8 Extended Thinking 1.35 s, GPT-Live-1 Sol 1.24 s — [Datastudios](https://www.datastudios.org/post/gemini-4-live-vs-gpt-live-1-1-comparison)
- **Cost per hour of input audio (AA; cost to run a fixed 40-question Big Bench Audio subset, normalised per hour):** Realtime1-Mini $1.20, Muse $1.41, Gemini 4 Live $4.15, Phonic 1.1 $4.20, Qwen Plus $4.42, Grok Voice 3.0 $4.80, Eleven Realtime v1 Max $4.80, GPT-Live-1 Astra $5.83, Gemini Live Duplex 1 $8.12 — [AA S2S](https://artificialanalysis.ai/speech-to-speech)
- **Big Bench Audio (AA):** 1,000 audio questions in 4 categories of 250 each, audio in and audio out, graded correct or incorrect. The top of the chart is 99.8% and Moshi is last at 4.4%. Named readings: Gemini 4 Live 98.3%, GPT-Live-1 Astra 90.1%, GPT-Live-1 Sol 89.0% — [AA S2S](https://artificialanalysis.ai/speech-to-speech); [Datastudios](https://www.datastudios.org/post/gemini-4-live-vs-gpt-live-1-1-comparison)
- **tau-Voice 2.0 (AA, Sierra):** a simulated caller (GPT-5.5 low effort, voiced by ElevenLabs eleven_v3) with 50 English tasks in each of airline, retail and telecom. Calls are capped at 2,400 s. A task passes when the final database state matches. Score is pass@1 averaged over domains and 3 trials. Only full-duplex models are tested. The top score is 87.1%. Gemini 4 Live scores 75.0%, GPT-Live-1 Astra 74.5%, Sol 59.3% — [AA S2S](https://artificialanalysis.ai/speech-to-speech); [Datastudios](https://www.datastudios.org/post/gemini-4-live-vs-gpt-live-1-1-comparison)
- **Conversational dynamics (AA, a Full Duplex Bench v1/v1.5 subset):** pause handling (% where the model correctly does not interrupt), turn taking, user-interruption handling, and backchannel handling (continues after "yeah"). Top: StepAudio 3 Realtime 98.9%, LingX-Live-1 98.8%, Qwen Audio 3.0 Plus 98.4%, GPT-Live-1 Sol 97.3%, Grok Voice 3.0 97.0%. Bottom: Moshi about 61% and Gemini 2.5 native audio previews 30 to 44% — [AA S2S](https://artificialanalysis.ai/speech-to-speech)
- **Speech Agent Arena Elo (AA):** blind pairwise human preference after completing the same scenario (e.g. booking a dental appointment). Bradley-Terry fit with GPT Realtime 1.5 anchored at 1000. The top is 1112 (Cartesia Managed Agents, a cascaded system), then Gemini Live Duplex 1 at 1109. Hosted cascades (Cartesia, ElevenLabs Agents Oct 2026) rank at or near the top. Deepgram Voice Agent and Inworld Realtime cascades rank low — [AA S2S](https://artificialanalysis.ai/speech-to-speech). Gemini 4 Live 945±26 (741 samples) vs GPT-Live-1 Sol 1019±25, Astra 1004±25 — [Datastudios](https://www.datastudios.org/post/gemini-4-live-vs-gpt-live-1-1-comparison)
- **Task Success Rate (AA):** % of conversations with the correct final task-completing tool call. The top is 95.8% (Gemini Live 1 High). Nova 2.5 Sonic about 89%, Nova 2.0 Sonic (Mar 2026) about 64.7%, original Nova Sonic about 60% — [AA S2S](https://artificialanalysis.ai/speech-to-speech) (Nova values matched by chart order; treat as approximate)
- **Cekura benchmark [IND, but Cekura sells testing tools]:** 12 S2S models plus a cascade reference, 82 scenarios × 3 runs, live WebRTC calls (3,198 calls), the same Pipecat agent for all. Metrics: reliability pass³, calls passed, data accuracy, median and P95 response. Gemini 3.1 Flash Live Preview: pass³ 62.2%, median 2.88 s, P95 4.41 s. Gemini 3.8 Live: pass³ 41.5%, median 1.91 s, P95 2.43 s. Cascade reference: pass³ 82.9%, median 2.17 s. Fastest: Grok Voice 3.0 at 1.34 s. Published 2026-09-23, updated 2026-10-22. The judge prompt is not public — [Cekura](https://www.cekura.ai/blogs/gemini-live-api)

### Inferences
- The metrics buyers will compare against are AA's six: the Index, Big Bench Audio, tau-Voice 2.0, conversational dynamics, Arena Elo, TTFA, plus $/hour of input audio. Getting listed on AA is close to a requirement for credibility.
- Speed and preference diverge: Gemini 4 Live is fastest but loses the arena to GPT-Live-1. Turn-taking quality and naturalness appear to drive preference more than raw TTFA.
- Cekura-style end-to-end telephony numbers (median and P95 response over WebRTC, pass³ reliability) are the realistic production view. They are 3 to 7 times slower than AA TTFA.

### Gaps
- Exact per-model AA values for tau-Voice and task success beyond the named rows were matched by chart order and may contain misalignment.
- The AA methodology page itself (region, network, sampling cadence, percentile used for TTFA) was not read. I could not confirm whether TTFA is a median.

## TTS and STT vendors: latency, quality and limits

### Takeaway
TTS vendors headline a single "model latency" number around 90 to 165 ms. Only ElevenLabs documents exactly what it means: server-side p50 on production WebSocket traffic with warm voices, excluding network. Independent and competitor tests put real client TTFB at about 2 to 3 times that. Quality is benchmarked on AA's blind TTS arena (Elo). As of Dec 2026 the top cluster is about 1340 to 1357 Elo (Qwen-Audio-3.1-TTS-Plus, Eleven v4 Turbo, Fish Audio S3 Pro, Eleven v4).

### Cited Findings
**ElevenLabs [DOC]**
- Published medians: Eleven v4 Turbo ~100 ms, Flash v2.5 ~100 ms, Flash v2 ~135 ms, v3 Conversational ~165 ms (all server-side latency); Scribe v2 Realtime ~150 ms (time to committed transcript) — [ElevenLabs methodology](https://elevenlabs.io/docs/eleven-api/concepts/latency-methodology)
- Method: p50 measured on production traffic, WebSocket streaming, warm voices. It excludes the network round trip, upstream LLM time and player buffering. Medians are highest at peak hours. Figures last updated 2026-10-29. ElevenLabs explicitly says these are not comparable with client TTFB/TTFA and that buyers should "measure TTFA for each from the same client, region and voice type" — [ElevenLabs methodology](https://elevenlabs.io/docs/eleven-api/concepts/latency-methodology)
- No latency is published for v4, v3, Multilingual v2, Scribe v3 or Scribe v3 Live — [ElevenLabs methodology](https://elevenlabs.io/docs/eleven-api/concepts/latency-methodology)
- The historic Flash launch claim was "75ms + application & network latency" [MKT, Dec 2024] — [ElevenLabs blog](https://elevenlabs.io/blog/meet-flash). The current docs say ~100 ms.
- Languages: v4/v4 Turbo 90+, v3 70+, Flash v2.5 32, Multilingual v2 29. Character limits: e.g. Flash v2.5 40,000 and v3 5,000 — [ElevenLabs models](https://elevenlabs.io/docs/overview/models)
- STT is marketed as relative WER deltas on FLEURS: Scribe v3 has "27% fewer word errors than Scribe v2"; Scribe v3 Live has "44% lower semantic WER than Scribe v2 Realtime"; Scribe v2 Medical has "35% fewer transcription errors on clinical audio" — [ElevenLabs models](https://elevenlabs.io/docs/overview/models)
- Concurrency by plan, as reported by competitor Deepgram: Free 4, Starter 10, Creator 15, Pro 20, Scale/Business 30, Enterprise custom. Flash/Turbo use 0.5 to 1.0 credits per character — [Deepgram blog, 2026-07-07](https://deepgram.com/blog/is-elevenlabs-real-time-what-developers-need-to-know) (competitor source; not verified on an ElevenLabs page)

**Cartesia Sonic 3.6 [MKT]**
- "sub-90ms model latency", 49 languages (the page title says 44, which is inconsistent), and "#1 ranked on independent blind benchmarks for naturalness". Claims higher accuracy on alphanumerics and heteronyms. Credits SSM architecture with lower cost and higher concurrency. No method published. Deployable on-prem, in a VPC or via OEM. Free tier 20K credits; Pro $5/mo for 100K credits — [Cartesia Sonic](https://cartesia.ai/sonic)
- Earlier Sonic-3 marketing: "90ms model latency → 190ms end-to-end" — [LinkedIn post](https://www.linkedin.com/posts/leadgenmanthan_%F0%9D%97%98%F0%9D%98%83%F0%9D%97%B2%F0%9D%97%BF%F0%9D%98%86%F0%9D%97%BC%F0%9D%97%BB%F0%9D%97%B2%F0%9D%98%80-%F0%9D%97%AF%F0%9D%98%82%F0%9D%97%B6%F0%9D%97%B9%F0%9D%97%B1%F0%9D%97%B6%F0%9D%97%BB%F0%9D%97%B4-%F0%9D%98%83%F0%9D%97%BC-activity-7389636212560642049-7fvc) (third-party repost)
- The "#1" claim conflicts with the AA Provider Voice arena, where Sonic 3.6 is 8th at 1296 Elo — [AA TTS](https://artificialanalysis.ai/text-to-speech/leaderboard)

**Deepgram (competitor-authored claims) [MKT]**
- Claims Aura-2 has a "34% faster median TTFB" than ElevenLabs, with flat-rate pricing of $4.50 per hour. Claims STT under 300 ms. Cites Podcastle's independent test showing ElevenLabs Flash at 255 ms median TTFB including network, a 180 ms gap over the claimed inference time — [Deepgram blog](https://deepgram.com/blog/is-elevenlabs-real-time-what-developers-need-to-know); underlying [Podcastle benchmark](https://podcastle.ai/blog/tts-latency-vs-quality-benchmark/) (not read directly)

**AA TTS Provider Voice Arena [IND] (read 2026-12-18; Elo with 95% CI; price per 1M characters)**
- Qwen-Audio-3.1-TTS-Plus 1357 ($19.31), Eleven v4 Turbo 1344 ($40), Fish Audio S3 Pro 1343 ($15), Eleven v4 1340 ($80), StepAudio 3 TTS 1311 ($14), MOSS-TTS-2.0-Pro 1308 ($2.99), Simba 3.5 1297 ($6.58), Sonic 3.6 1296 ($49), Gemini 3.8 Flash TTS 1286 ($16.49), Realtime TTS-2 1276 ($20.83), v3 Conversational 1217 ($50), AssemblyAI-TTS-1 1204 ($15), Eleven v3 1197 ($100), Flash v2.5 1074 ($50), GPT-Realtime-2 1071 ($191.56), Octave 2 (Hume) 1060 ($87.50), Kokoro 82M 1060 ($0.65). Zonos-v0.1 is the anchor at 1000 — [AA TTS](https://artificialanalysis.ai/text-to-speech/leaderboard)

### Inferences
- "Model latency" claims (75 to 100 ms) are effectively marketing unless the vendor discloses a method like ElevenLabs does. A new provider should publish both server-side p50 and client TTFA p50/p95 from named regions, to avoid the gap competitors exploit (e.g. Deepgram's attack on ElevenLabs).
- Quality: buyers compare AA arena Elo. Beating about 1300 Elo puts a TTS in the top 10, and about 1340 or more puts it at the top.
- The price spread is enormous ($0.65 to $191 per 1M characters). The quality leaders now cost $15 to $40 per 1M characters, pressuring premium pricing such as ElevenLabs v4 at $80.

### Gaps
- Rime, PlayHT, Inworld TTS, Speechmatics and AssemblyAI STT: not researched directly. No WER, latency or price figures captured, except AssemblyAI-TTS-1 and Hume Octave on the AA arena.
- MOS and speaker-similarity numbers: I found none published by these vendors in the pages read. Buyers now see arena Elo rather than MOS.
- Uptime SLAs: none found in the pages read, apart from Ultravox ("Response SLA" on Enterprise only) and Cartesia ("higher SLAs" on Enterprise, no number).
- Deepgram's exact per-minute/per-character list prices: the pricing page scrape returned no figures.

## Duplex and conversational claims (turn-taking, interruptions, backchannels, expressiveness)

### Takeaway
The standard metric is Full Duplex Bench (v1: pause handling and turn taking; v1.5: interruption and backchannel handling), as aggregated by AA. Vendors claim it (OpenAI: +30 points for GPT-Live-1 over GPT-Realtime-2.1), and Google claims async tool use and proactive audio. Expressiveness is shown through arena preference and qualitative demos, not a numeric metric.

### Cited Findings
- AA conversational dynamics = a weighted average of pause handling, turn-taking, interruption handling and backchannel handling from Full Duplex Bench v1/v1.5 — [AA S2S](https://artificialanalysis.ai/speech-to-speech)
- OpenAI GPT-Live-1: "30-percentage-point gain on Full Duplex Bench over GPT-Realtime-2.1" [MKT, no score in text]. GPT-Live listens while speaking, handles acknowledgements and pauses, and keeps talking while backend work is pending — [Datastudios](https://www.datastudios.org/post/gemini-4-live-vs-gpt-live-1-1-comparison)
- Gemini 4 Live acknowledges the user and continues while tools run (async function calling in fast mode) — [Datastudios](https://www.datastudios.org/post/gemini-4-live-vs-gpt-live-1-1-comparison). Gemini 3.8 Live marketing names "affective dialogue, proactive audio" [MKT] — [AI Studio changelog](https://aistudio.google.com/docs/changelog)
- Cekura scores behavioural robustness by scenario category, e.g. "caller changes their mind" (Gemini 3.8 Live 38% vs a median of 81%) and "accent and slow speech" (50% vs 83%) — [Cekura](https://www.cekura.ai/blogs/gemini-live-api)
- gpt-realtime claims it captures non-verbal cues (laughs), switches language mid-sentence and follows tone instructions [MKT] — [OpenAI](https://openai.com/index/introducing-gpt-realtime/)
- Cartesia claims laughter and emotional expressiveness in Sonic 3.6 [MKT] — [Cartesia Sonic](https://cartesia.ai/sonic)

### Inferences
- A competing duplex/S2S engine should report the four Full Duplex Bench sub-scores separately, not just a composite. It should also add end-of-turn latency (user stop to first audio) as p50/p95, which no frontier vendor publishes numerically.

### Gaps
- No vendor in the pages read publishes a numeric end-of-turn detection latency or false-interruption rate. Kyutai, Sesame and Hume, the vendors most associated with duplex and empathic voice, were not researched directly.

## Price normalisation

### Takeaway
Units vary: tokens (Google, older OpenAI realtime), per active minute (GPT-Live, Ultravox), characters or credits (TTS vendors), and per hour (Deepgram claim). AA normalises S2S to $/hour of input audio on a fixed task. In Dec 2026, typical S2S costs run from about $1.2 to $8 per hour on that basis. List per-minute prices range from about $0.023/min (Gemini 4 Live, input plus output) to $0.05/min plus the backend (GPT-Live-1.1, Ultravox).

### Cited Findings
- gpt-realtime: $32 per 1M audio input tokens and $64 per 1M audio output tokens (Aug 2025) — [OpenAI](https://openai.com/index/introducing-gpt-realtime/)
- Gemini 4 Live: about $0.005/min of input audio and $0.018/min of output audio. GPT-Live-1.1: $0.05/min active and $0.02/min standby, plus the backend model. Datastudios' example 6-minute call: $0.084 on Gemini vs $0.336 on GPT-Live-1.1 with GPT-6.2 Sol (author's assumptions) — [Datastudios](https://www.datastudios.org/post/gemini-4-live-vs-gpt-live-1-1-comparison)
- Ultravox: $0.05/min, SIP $0.005/min — [Ultravox](https://www.ultravox.ai/pricing)
- AA cost per hour of input audio: $1.20 to $8.12 across the top S2S models — [AA S2S](https://artificialanalysis.ai/speech-to-speech)
- TTS per 1M characters (AA list): from $0.65 (Kokoro) through $15 to $50 (most) up to $100 or more (Eleven v3, Speech 2.8 HD) and $191.56 (GPT-Realtime-2 audio). ElevenLabs credits are 0.5 to 1.0 credits per character on Flash/Turbo — [AA TTS](https://artificialanalysis.ai/text-to-speech/leaderboard); [Deepgram blog](https://deepgram.com/blog/is-elevenlabs-real-time-what-developers-need-to-know)
- Deepgram positions Aura-2 at a flat $4.50/hour against per-character pricing [MKT] — [Deepgram blog](https://deepgram.com/blog/is-elevenlabs-real-time-what-developers-need-to-know)

### Inferences
- For a per-second GPU-billed realtime product, the comparable buyer anchors are about $0.02 to $0.05 per conversation minute for S2S and about $15 to $50 per 1M characters for top-quality TTS. Publishing a $/hour figure on AA's 40-question Big Bench Audio method would allow direct comparison.

### Gaps
- Amazon Nova Sonic, Hume EVI, Kyutai and Sesame list prices: not collected.

## Methodology transparency: who publishes how they measure

### Takeaway
Only ElevenLabs (among the vendors read) documents its latency method precisely (p50, server-side, production WebSocket traffic, warm voices, with an update date). OpenAI and Google name their benchmark datasets but give latency only qualitatively or as a single figure. Cartesia and Deepgram give marketing-only numbers. Percentiles beyond p50 (p90/p95/p99), region and network details come only from third parties (AA for TTFA; Cekura gives median and P95 over live WebRTC).

### Cited Findings
- ElevenLabs: p50 only, production traffic, server-side, warm voices, peak-hour variation acknowledged, updated 2026-10-29 [DOC] — [ElevenLabs methodology](https://elevenlabs.io/docs/eleven-api/concepts/latency-methodology)
- OpenAI: names Big Bench Audio, MultiChallenge (TTS-converted subset) and ComplexFuncBench (TTS-converted); no harness, no latency figure — [OpenAI](https://openai.com/index/introducing-gpt-realtime/)
- Google: Gemini 4 Live TTFA about 0.39 s (claim) and Tau Voice v2 79.6%; other benchmarks are chart-only — [Datastudios](https://www.datastudios.org/post/gemini-4-live-vs-gpt-live-1-1-comparison)
- Cartesia "sub-90ms model latency" has no method on the page [MKT] — [Cartesia Sonic](https://cartesia.ai/sonic)
- AA documents its benchmark composition, the tau-Voice caller setup, its Elo fitting and its cost normalisation [IND] — [AA S2S](https://artificialanalysis.ai/speech-to-speech)
- Cekura publishes methods, test cases, agent code and recordings, but not its judge prompt; it discloses its conflict of interest — [Cekura](https://www.cekura.ai/blogs/gemini-live-api)

### Inferences
- A differentiator for a new provider: publish p50/p95/p99 TTFA and end-of-turn latency, measured from named client regions over WebRTC and over SIP, with the server-side vs client split stated (mirroring ElevenLabs' honesty but adding tail percentiles). Also publish Big Bench Audio, tau-Voice 2.0, the Full Duplex Bench sub-scores and $/hour on AA's normalisation.

### Gaps
- I could not verify AA's TTFA percentile, region and network conditions in this pass. Its methodology page was not fetched.
