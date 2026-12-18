# Speech output quality, robustness and agentic capability metrics for voice models (as of 2026-12-18)

Cost legend used throughout: **[AUTO]** = cheap, automatic, scriptable; **[LLM-JUDGE]** = automatic but needs an LLM/LALM judge (API cost, judge bias); **[HUMAN]** = needs human raters.

## 1. Naturalness and quality (automatic MOS predictors, human MOS/CMOS, Arena Elo)

### Takeaway
Automatic MOS predictors (UTMOSv2, DNSMOS, NISQA) are cheap but unreliable out of domain and weak at system-level ranking; credible published numbers pair one or two predictors with a small human MOS/CMOS test (ITU-T P.808 style, with 95% CIs) or an external arena Elo. Artificial Analysis's Speech Arena is the de facto public preference leaderboard.

### Cited Findings
- **UTMOSv2 [AUTO]**: official SaruLab implementation (IEEE SLT 2024), MIT licence; "achieved 1st place in 7 out of 16 metrics" and 2nd on the other nine in VoiceMOS Challenge 2024 Track 1; accepts wav or arrays, default 16 kHz; repo says quick-prediction API gives "quick and simple predictions" and points to a separate guide for more accurate inference — [UTMOSv2 repo](https://github.com/sarulab-speech/UTMOSv2)
- **Pitfall: out-of-domain collapse.** TTSDS2 reports correlation of MOS predictors with human ratings drops out-of-domain; UTMOSv2 and Audiobox Aesthetics do well on clean/noisy audiobook speech but weaken on "wild" and kids' speech; NISQA correlations near zero or negative on several sets; of 16 metrics only TTSDS kept Spearman rho > 0.5 on all sets — [TTSDS2, arXiv 2506.19441](https://arxiv.org/html/2506.19441v2)
- **Pitfall: weak system-level ranking.** Raw UTMOSv2 system-level SRCC vs humans was 0.118 in one zero-shot TTS setting, raised to 0.464 only with an iterative aggregation method — [Iterate to Differentiate, arXiv 2603.24430](https://arxiv.org/html/2603.24430v1)
- **Pitfall: rankings depend on corpus.** UTMOSv2 best on BVCC, NISQA best on NISQA test sets, another predictor best on Tencent; rankings change when only predictors not exposed to the test data are compared — [UTMOST, arXiv 2612.00824](https://arxiv.org/pdf/2612.00824)
- **Pitfall: run-to-run variance.** One paper observed significant standard deviation in UTMOSv2 scores across 10 runs on the same audio and chose DNSMOS OVRL as primary metric instead — reported in search over [arXiv 2603.10904](https://arxiv.org/pdf/2603.10904) (snippet-level; not verified by full read)
- **DNSMOS P.835 [AUTO]**: non-intrusive predictor of SIG (speech), BAK (background), OVRL (overall) built on P.808 data; reported correlation with human ratings 0.94 SIG, 0.98 BAK/OVRL; trained on DNS Challenge v3 data for noise-suppression outputs — [DNSMOS P.835, arXiv 2110.01763](https://arxiv.org/pdf/2110.01763.pdf). Designed for noise suppressors, not TTS naturalness; NISQA's dimension definitions differ, so cross-metric comparison needs care — [NTIA WAWEnets paper](https://its.ntia.gov/publications/download/CatellierWAWEnets_IEEEAccess_2023.pdf)
- CV3-Eval (CosyVoice 3) uses DNSMOS for audio quality alongside WER/SIM — [CV3-Eval readme](https://raw.githubusercontent.com/FunAudioLLM/CV3-Eval/main/readme.md); [arXiv 2603.15352](https://arxiv.org/pdf/2603.15352)
- **Newer automatic alternatives**: TTSDS2 distributional score (only metric robust across all its domains) — [TTSDS2](https://arxiv.org/html/2506.19441v2); conversational-speech naturalness predictor — [arXiv 2603.01467](https://arxiv.org/pdf/2603.01467); UTMOST multi-task predictor for emotional TTS — [arXiv 2612.00824](https://arxiv.org/pdf/2612.00824)
- **Human MOS/CMOS [HUMAN]**: ITU-T P.808 covers crowdsourced listening tests on participants' own devices, complementing lab P.800/P.835 — [ITU-T P.808](https://www.itu.int/itu-t/recommendations/rec.aspx?rec=p.808). Report MOS with number of votes and std dev or 95% CI — [P.808 open-source implementation paper, arXiv 2005.08138](https://arxiv.org/pdf/2005.08138). CMOS: raters judge second stimulus vs first on a -3..+3 scale; the P.808 framework uses hearing/environment qualification, gold questions, per-rater clip limits, and reached Spearman 0.90 vs lab MOS (ITU Supplement 23) with reproducible repeat runs — [arXiv 2005.08138](https://arxiv.org/pdf/2005.08138); [CCR in crowdsourcing, arXiv 2104.04371](https://arxiv.org/pdf/2104.04371)
- **Arena Elo [HUMAN, crowdsourced]**: Artificial Analysis TTS Arena: users pick the more natural of two clips of the same text; Elo fitted with a linear-regression model similar to LMSYS Chatbot Arena; separate Provider Voice and Controlled Voice (8 cloned voices, 4 US/4 UK) boards; per-language boards only after enough votes — [AA TTS methodology](https://artificialanalysis.ai/methodology/text-to-speech); [AA Controlled Voice leaderboard](https://artificialanalysis.ai/text-to-speech/leaderboard/controlled-voice). A third-party paper describes forced choice, no ties, >=3 s listening, Bradley-Terry fit, and warns Elo points are not comparable across boards — [Spero-1, arXiv 2612.08475](https://arxiv.org/pdf/2612.08475). Leaderboard snapshots differ by page/date (e.g., main board top Elo ~1208 vs Provider Voice top ~1229) — [AA leaderboard](https://artificialanalysis.ai/text-to-speech/leaderboard); [Provider Voice](https://artificialanalysis.ai/text-to-speech/leaderboard/provider-voice)
- **LALM-as-judge [LLM-JUDGE]**: EmergentTTS-Eval (NeurIPS 2025 D&B): 1,645 prompts over six hard categories (emotions, paralinguistics, foreign words, syntactic complexity, complex pronunciation, questions); a Large Audio Language Model judges prosody, emotion, pronunciation; authors report good correlation with human preference — [arXiv 2505.23009](https://arxiv.org/abs/2505.23009); [NeurIPS listing](https://neurips.cc/virtual/2025/poster/121670)

### Inferences
- For credibility: report UTMOSv2 + DNSMOS OVRL as cheap screens, but anchor claims with a P.808-style CMOS vs a named competitor (with CI and rater count) or an AA Arena entry. Never claim "higher MOS" from a predictor alone across different domains.
- Pin predictor version and inference mode, run multiple seeds for UTMOSv2, and include a ground-truth human-recording row as a ceiling.

### Gaps
- No authoritative minimum rater count for P.808 found in sources; plan from pilot variance.
- Could not confirm which specific commercial vendors (ElevenLabs, Cartesia etc.) publish UTMOS vs human MOS; vendors mostly cite AA Arena Elo.

## 2. Intelligibility and content (WER/CER, Seed-TTS-eval, hallucination, long-form stability)

### Takeaway
Seed-TTS-eval is the standard zero-shot TTS protocol: WER via Whisper-large-v3 (English) and CER via Paraformer-zh (Mandarin), plus WavLM-large SIM, on test-en / test-zh / test-hard. Short-form WER is near saturation; long-form stability (drift, truncation, looping) needs separate long-form benchmarks.

### Cited Findings
- **Seed-TTS-eval [AUTO]**: test-en = 1,000 Common Voice samples; test-zh = 2,000 DiDiSpeech-2 samples; test-hard = Mandarin hard cases (zh/hardcase.lst); also VC lists; WER with Whisper-large-v3 (en) and Paraformer-zh (zh); SIM = cosine between WavLM-large (speaker-verification fine-tuned) embeddings of output and reference — [seed-tts-eval repo](https://github.com/BytedanceSpeech/seed-tts-eval)
- Pitfall: the repo does not specify text normalisation, resampling, or aggregation details — [seed-tts-eval repo](https://github.com/BytedanceSpeech/seed-tts-eval); results across papers are produced under different conditions and are not directly comparable — e.g., dots.tts reports CosyVoice 3 at 3.06% WER and its own SIM 79.2 vs Seed-TTS 77.8 — [dots.tts, arXiv 2606.07080](https://arxiv.org/pdf/2606.07080); CosyVoice 3 reports 44% (zh) / 51% (en) relative WER gains over CosyVoice 2 but lower SIM than Seed-TTS — [CosyVoice 3, arXiv 2505.17589](https://arxiv.org/pdf/2505.17589)
- No official Seed-TTS-eval leaderboard exists; numbers come from individual papers — [community fork](https://github.com/jzq2000/seed-tts-eval); [Raon-OpenTTS, arXiv 2605.20830](https://arxiv.org/pdf/2605.20830)
- **Long-form**: SwanBench-Speech (1,101 samples, 17 scenarios, narration and dialogue) argues WER "has become saturated and correlates poorly with human perception in long-text contexts", decomposing quality into acoustics, semantics, expressiveness — [arXiv 2605.28618](https://arxiv.org/pdf/2605.28618.pdf); other long-form sets cited include MinutesSpeech and LibriSpeech-Long — same source
- Long-form failure studies: [MagpieTTS-LF, arXiv 2606.18485](https://arxiv.org/pdf/2606.18485); [Taming Long-form TTS, arXiv 2609.16989](https://arxiv.org/pdf/2609.16989); CaDiS reports long-form WER together with drift metrics — [arXiv 2611.38447](https://arxiv.org/pdf/2611.38447)
- Real-world evidence of long-form drift in a commercial TTS (voice drift roughly every 120 s on ~10 min generation) — [Google AI developer forum report](https://discuss.ai.google.dev/t/tts-bug-voice-consistency-fails-voice-drift-occurs-every-120-seconds-in-long-audio-generation-10-min/195216) (user report, unverified)

### Inferences
- Hallucination/repetition/truncation are usually derived from WER components [AUTO]: insertions (hallucination/looping), deletions at utterance end (truncation), plus duration-ratio outliers (output duration vs expected chars/sec). Report "catastrophic failure rate" (e.g., % utterances with WER > some threshold) rather than only mean WER, since mean hides rare loops.
- Report both Whisper-large-v3 and a second ASR to show ASR bias does not drive the result.

### Gaps
- Found no single standard published definition/threshold for "hallucination rate" or "repetition rate" in TTS; the threshold-based approach above is an inference.

## 3. Voice consistency (speaker similarity, drift, prosody/emotion)

### Takeaway
SIM via WavLM-large speaker-verification embeddings (Seed-TTS-eval) is standard; CV3-Eval uses ERes2Net instead, so SIM values are embedding-model specific. Long-session drift is measured with windowed embedding similarity (early vs late, slope per minute); emotion is scored with emotion2vec or LALM judges.

### Cited Findings
- SIM = WavLM-large finetuned cosine (Seed-TTS-eval) [AUTO] — [seed-tts-eval](https://github.com/BytedanceSpeech/seed-tts-eval); CV3-Eval uses ERes2Net embeddings and emotion2vec for its emotion metric — [arXiv 2603.15352](https://arxiv.org/pdf/2603.15352); [CV3-Eval readme](https://raw.githubusercontent.com/FunAudioLLM/CV3-Eval/main/readme.md)
- CV3-Eval subsets: multilingual cloning (9 languages, 500 each), cross-lingual (zh/en/ja/ko), emotion cloning (happy/sad/angry, 100 per language, prompts from EmoBox and SeCap) — [CosyVoice 3, arXiv 2505.17589](https://arxiv.org/pdf/2505.17589)
- **Drift [AUTO]**: chunk long outputs into ~2 s windows and compute SIM slope; gold references also show negative drift, so part of the decay is a measurement artifact and needs a gold baseline — cited in [arXiv 2603.15352 / related search](https://arxiv.org/pdf/2603.15352v2) (snippet-level); CaDiS reports whole-clip SIM, early-to-late halves, absolute drift, slope per minute (Resemblyzer windows) — [arXiv 2611.38447](https://arxiv.org/pdf/2611.38447); SwanBench-Speech "Timbre Consistency" = mean cosine of sliding-window speaker embeddings — [arXiv 2605.28618](https://arxiv.org/pdf/2605.28618.pdf); speaker drift detection as a standalone task — [arXiv 2604.06327](https://arxiv.org/pdf/2604.06327)
- Pitfall: classifier-free guidance choices can erode SIM in few-step flow-matching TTS — [arXiv 2611.11179](https://arxiv.org/pdf/2611.11179)
- Emotion/expressiveness: EmergentTTS-Eval LALM judge [LLM-JUDGE] — [arXiv 2505.23009](https://arxiv.org/abs/2505.23009); de-biased emotion reward work notes bias in emotion scorers — [Dr.EMO, arXiv 2612.01849](https://arxiv.org/pdf/2612.01849)

### Inferences
- Publish SIM with the named embedding model; include a ground-truth (real recording vs reference) SIM row as ceiling.
- Pitch (F0) variance / range is a cheap [AUTO] expressiveness proxy but not validated against humans in sources found.

### Gaps
- No source found that validates F0-variance as an expressiveness score against human ratings.

## 4. Robustness (noise/SNR, accents, far-field, codecs/packet loss, code-switching, multilingual)

### Takeaway
VoiceBench is the main published robustness suite for voice assistants (speaker traits, reverberation, compression, noise, clipping, disfluencies); tau-Voice shows accents and realistic audio cut task success substantially. Multilingual TTS coverage is typically reported via CV3-Eval per-language WER/SIM.

### Cited Findings
- **VoiceBench [AUTO + LLM-JUDGE]** (TACL 2026): 6,783 real and synthetic spoken instructions, 8 tasks; robustness over speaker age/accent/pitch, environment (reverberation, compression, noise, clipping), content (grammar errors, disfluencies, mispronunciation) — [arXiv 2410.17196](https://arxiv.org/html/2410.17196v3); [ACL Anthology](https://aclanthology.org/2026.tacl-1.18/)
- VocalBench (~9.4K instances incl. noise robustness) and SD-Eval (7.3K real utterances with paralinguistic/environment labels) — reported in [VoiceBench paper](https://arxiv.org/html/2410.17196v3) and [VoiceAssistant-Eval, arXiv 2509.22651](https://arxiv.org/pdf/2509.22651)
- tau-Voice: best agents completed 31-51% of tasks on clean audio, 26-38% under realistic conditions; with diverse accents, agents retained only 30-45% of text capability — [arXiv 2603.13686](https://arxiv.org/abs/2603.13686); [ICML 2026](https://icml.cc/virtual/2026/poster/66590)
- Full-Duplex-Bench-v3: tool use under real disfluent human speech — [arXiv 2604.04847](https://arxiv.org/html/2604.04847v1)
- Multilingual TTS: CV3-Eval 9-language subsets — [arXiv 2505.17589](https://arxiv.org/pdf/2505.17589); language-specific objective TTS evaluation example (Turkish) — [arXiv 2610.06057](https://arxiv.org/pdf/2610.06057)

### Inferences
- Cheap [AUTO] robustness sweep for input side: mix MUSAN/DNS noise at SNR 20/10/5/0 dB, apply RIRs for far-field, transcode through Opus at low bitrates with packet loss, and report task accuracy or WER delta vs clean. This protocol shape mirrors VoiceBench's environmental perturbations.

### Gaps
- Found no published standard benchmark specifically for Opus low-bitrate / packet-loss effects on speech-to-speech agents; search did not return one.
- No dedicated code-switching TTS/S2S benchmark surfaced in searches.

## 5. Agentic and voice-agent capability (tool calling, instruction following, reasoning, memory, safety)

### Takeaway
The credible public set in late 2026 is: Big Bench Audio (reasoning), tau-Voice (end-to-end agent task success, hardest dimension), Full-Duplex-Bench (conversational dynamics) — together forming the Artificial Analysis Speech to Speech Index — plus OpenAI-popularised ComplexFuncBench-audio and MultiChallenge-audio. Safety is tested with audio jailbreak benchmarks (JALMBench, AJailBench, VoxSafeBench).

### Cited Findings
- **Big Bench Audio [AUTO + LLM-JUDGE]**: 1,000 audio questions from four Big Bench Hard categories (250 each: formal fallacies, navigate, object counting, web of lies), voiced by 23 synthetic voices; LLM judge grades correctness; GPT-4o 92% text vs 66% speech-to-speech at release ("speech reasoning gap") — [HF blog](https://huggingface.co/blog/big-bench-audio-release); [dataset](https://huggingface.co/datasets/ArtificialAnalysis/big_bench_audio); [AA methodology](https://artificialanalysis.ai/methodology/speech-to-speech-benchmarking)
- **AA Speech to Speech Index (June 2026)**: equal weight of Big Bench Audio, Full Duplex Bench subset (pause handling, turn taking, interruption, backchannel) and tau-Voice (airline, retail, telecom). Index: GPT-Realtime-2 (High) 77.2%, Grok Voice Think Fast 1.0 75.7%, GPT-Realtime-1.5 72.0%, Gemini 3.1 Flash Live Preview (High) 69.5%; tau-Voice leader 52.1% (all <53%); Big Bench Audio leader 97.1%; also reports time to first audio (0.44 s to 2.98 s) and $/hour of input audio ($1.50 to $4.14) — [AA announcement](https://artificialanalysis.ai/articles/announcing-the-artificial-analysis-speech-to-speech-index). Note: localized methodology pages describe different weightings/components (older versions) — [AA methodology](https://artificialanalysis.ai/methodology/speech-to-speech-benchmarking); [German version](https://artificialanalysis.ai/de/methodology/speech-to-speech-benchmarking)
- **tau-Voice [AUTO, user simulator + DB check]**: extends tau2-bench to full-duplex voice; 278 customer-service tasks across retail, airline, telecom, each verified against a real database; allows direct voice vs text comparison — [arXiv 2603.13686](https://arxiv.org/abs/2603.13686); [PMLR](https://proceedings.mlr.press/v306/ray26a.html)
- **OpenAI vendor evals (self-reported)**: gpt-realtime Big Bench Audio 82.8% (vs 65.6%), MultiChallenge audio 30.5% (vs 20.6%), ComplexFuncBench audio 66.5% (vs 49.7%) — [OpenAI, Introducing gpt-realtime](https://openai.com/index/introducing-gpt-realtime/)
- **Full-Duplex-Bench [AUTO]**: metrics Takeover Rate (lower better for pauses/backchannels, higher better for turn-taking/interruptions), backchannel frequency and JS divergence vs human timing, turn-taking latency, interruption response latency; v1.5 adds overlap events, behaviour labels (RESPOND/RESUME/UNCERTAIN), stop latency; v2 is multi-turn with automated examiner — [FDB v1, arXiv 2503.04721](https://arxiv.org/html/2503.04721v3); [FDB-v2, arXiv 2510.07838](https://arxiv.org/pdf/2510.07838). AmphionLive self-reports 88.0% interruption response, 0.99 s stop latency on v1.5 — [arXiv 2612.13684](https://arxiv.org/pdf/2612.13684)
- Other multi-turn agent benchmarks: AudioAgentBench (multi-turn voice agents on real tasks) — [arXiv 2612.04598](https://arxiv.org/pdf/2612.04598); DuplexWorld — [arXiv 2608.10716](https://arxiv.org/pdf/2608.10716); FLEXI — [arXiv 2509.22243](https://arxiv.org/pdf/2509.22243)
- **Safety [AUTO + LLM-JUDGE]**: JALMBench: 245,355 audio samples, 12 models, 8 attacks, 5 defenses; defenses gave only ~11.3% average safety gain — [arXiv 2505.17568](https://arxiv.org/abs/2505.17568); AJailBench: 1,495 adversarial audio prompts across 10 categories, no model robust on all — [arXiv 2505.15406](https://arxiv.org/html/2505.15406v1); VoxSafeBench: text-robust safeguards degrade in speech, especially speaker/scene-conditioned risks — [arXiv 2604.14548](https://arxiv.org/html/2604.14548v2)

### Inferences
- For a serving/engine company, the most credible agentic numbers are "same model, our engine vs reference engine" on Big Bench Audio and tau-Voice to show no quality loss from optimisation, since these are the public index components.
- tau-Voice is the hardest and least saturated; Big Bench Audio is near-saturated at the top (97%).

### Gaps
- IFEval-audio and an independent (non-OpenAI) ComplexFuncBench-audio / MultiChallenge-audio release with public data were not confirmed in sources found.
- No dedicated spoken multi-turn memory/context-retention benchmark surfaced beyond FDB-v2 and AudioAgentBench (memory content not verified).
- GPT-4o system card voice-safety evals (unauthorised voice generation, speaker identification) not retrieved.

## 6. Long-session behaviour (30-60 min degradation, KV/context growth)

### Takeaway
No public benchmark was found that standardises latency and quality degradation over 30-60 minute voice sessions; this is an open area where a provider could define its own transparent protocol, borrowing windowed-SIM drift and long-form WER from TTS long-form work.

### Cited Findings
- Long-form TTS drift metrics (windowed SIM slope per minute, early vs late halves, long-form WER) — [CaDiS, arXiv 2611.38447](https://arxiv.org/pdf/2611.38447); [SwanBench-Speech](https://arxiv.org/pdf/2605.28618.pdf)
- Commercial long-generation voice drift report — [Google AI forum](https://discuss.ai.google.dev/t/tts-bug-voice-consistency-fails-voice-drift-occurs-every-120-seconds-in-long-audio-generation-10-min/195216) (unverified user report)
- Multi-turn full-duplex evaluation framework (could host long sessions) — [FDB-v2, arXiv 2510.07838](https://arxiv.org/pdf/2510.07838); context handoff between full-duplex model and external LLM — [Context Spanning, arXiv 2609.33443](https://arxiv.org/pdf/2609.33443)

### Inferences
- Suggested [AUTO] protocol: scripted 60-minute session with a user simulator; per-turn TTFA p50/p95, WER of output, windowed SIM vs minute 0, and UTMOSv2 per 5-minute bucket; log KV-cache/context tokens and GPU memory per turn; report slope per 10 minutes and the turn at which context truncation/summarisation fires. Seed periodic "recall" probes (facts stated at minute 1, asked at minute 45) for memory retention.

### Gaps
- No source found measuring latency growth vs KV/context length for speech-to-speech models in long sessions; no public 30-60 minute benchmark located.
