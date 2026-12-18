# Open-weight realtime model landscape (as of 2026-12-17)

Method note. Download/like counts, creation dates, licence tags, parameter counts and licence-file presence were read live from the Hugging Face Hub API on 2026-12-17 (`https://huggingface.co/api/models/<repo>`; downloads are HF's rolling ~30-day count). Licence verdicts use Semafore's rule: **API-listable only if Apache-2.0, MIT or BSD and the licence file agrees**; everything else is "playground/bench only until reviewed". "LICENSE file: none" means the HF repo has no licence file, only the card's YAML tag, so the card and file cannot be cross-checked on HF. Vendor benchmark claims are marked as self-reported.

## 1. Model list: open-weight speech-to-speech and omni models

### Takeaway
The open S2S field changed sharply in Oct–Dec 2026: a wave of Apache-2.0 native full-duplex models (Haru-4B/122B, Sophon-Realtime v2/4B, AmphionLive, Sage-Interaction, Realtime-Venus) now joins MiniCPM-o 4.5 and Qwen3-Omni, while the most-downloaded duplex model (NVIDIA PersonaPlex) and the strongest audited open-weight agent "brain" (Fish Realtime1-Mini-Thinker) use non-allowlisted licences. Qwen3.5-Omni and the newer Qwen omni/realtime models are API-only; no Qwen-org weights exist on HF.

### Cited Findings

**Native full-duplex S2S (allowlist candidates: Apache-2.0 / MIT)**
- **Haru-4B** (higurashi-ai): 5.27B params (safetensors), native full-duplex at 7.5 Hz (one 133 ms frame in, one out), continuous 64-dim audio latents with a one-step MeanFlow head, voice cloning from a short clip, character card; languages en, es, pt, de, fr, zh, ja, ru, ko; "about 12 GB" GPU memory; vLLM-Omni plugin; card says "pretrained base model, released for research" yet "weights are released under the Apache License 2.0". Created 2026-11-12; 19,234 downloads, 1,475 likes. HF repo has **no LICENSE file**; GitHub repo licence is Apache-2.0 (1,455 stars). — [HF card](https://huggingface.co/higurashi-ai/Haru-4B); [GitHub](https://github.com/higurashi-ai/Haru)
- **Haru-122B-A10B-Preview**: continually pretrained from Qwen3.5-122B-A10B (10B active), same duplex design; BF16 ~247 GB ("about 250 GB in total", TP across GPUs), NVFP4 build for one Blackwell 96 GB GPU, GGUF build; Apache-2.0 with LICENSE (Apache) and LICENSE-MIT files in repo. Created 2026-11-25; 1,509 downloads, 500 likes. Does **not** fit 1–2 H100s in BF16. — [HF card](https://huggingface.co/higurashi-ai/Haru-122B-A10B-Preview); [LICENSE](https://huggingface.co/higurashi-ai/Haru-122B-A10B-Preview/raw/main/LICENSE)
- **Sophon-Realtime v2 29B** (adventists-ai): full-duplex with a parallel "thinking stream"; built on Qwen3.8-27B; "29B on one GPU. 80 GB full precision", 32 GB 4-bit build, MLX build; 14 languages (en, zh, ja, ko, de, fr, es, ru, it, pt, vi, th, ar, yue); OpenAI Realtime-compatible websocket. Self-reported: 97.1 Big Bench Audio, 0.25 s fastest response on one H100, 49% tool-calling Pass@1 on Full-Duplex-Bench v3. Created 2026-12-05; 1,170 downloads, 267 likes. Card says Apache-2.0; **no LICENSE file in HF repo**; GitHub repo Apache-2.0. Not on the Artificial Analysis leaderboard. — [HF card](https://huggingface.co/adventists-ai/Sophon-Realtime-v2-29B); [GitHub](https://github.com/adventists-ai/sophon-realtime); [AA S2S leaderboard](https://artificialanalysis.ai/speech-to-speech)
- **Sophon-Realtime-4B-Flash**: 4B full-duplex, ~0.2 s answer, voice clone, fine-tunable (LoRA ~12 GB); runs in ~21 GB on one 24 GB GPU; "does not call tools"; langs zh, en, fr, es, it, de, ja; Apache-2.0 with LICENSE file. Created 2026-11-16; 2,133 downloads, 104 likes. Note the 4B "brain" is DuplexJev-4B-Para, which is itself tagged **cc-by-nc-4.0** — licence lineage needs review. — [HF card](https://huggingface.co/adventists-ai/Sophon-Realtime-4B-Flash); [DuplexJev-4B-Para](https://huggingface.co/adventists-ai/DuplexJev-4B-Para)
- **MiniCPM-o 4.5** (OpenBMB): 9B end-to-end (SigLip2 + Whisper-medium + CosyVoice2 + Qwen3-8B); full-duplex, proactive multimodal live streaming (simultaneous video+audio in, text+speech out); real-time speech in **English and Chinese only**; card "Model License: … weights and code are open-sourced under Apache-2.0". Created 2026-02-03; 144,125 downloads, 1,217 likes. No LICENSE file in HF repo; GitHub repo Apache-2.0 (27,269 stars). vLLM-Omni runs all three stages on one 80 GB H100; median commit-to-first-audio fell to 121.2 ms with eight duplex sessions on one H100. — [HF card](https://huggingface.co/openbmb/MiniCPM-o-4_5); [GitHub](https://github.com/OpenBMB/MiniCPM-o); [vLLM-Omni duplex blog, 2026-11-26](https://vllm.ai/blog/2026-11-26-vllm-omni-unified-duplex)
- **Realtime-Venus** (inclusionAI): 9B audio-visual full-duplex model adapted from MiniCPM-o 4.5 (Omni and Audio checkpoints), proactive interaction, semantic interruption, long-video memory; en, zh; Apache-2.0 with LICENSE file (Apache text confirmed). Created 2026-09-16; 3,021 downloads, 158 likes. — [HF card](https://huggingface.co/inclusionAI/Realtime-Venus); [LICENSE](https://huggingface.co/inclusionAI/Realtime-Venus/raw/main/LICENSE)
- **Sage-Interaction** (InternLM): 9B omni interaction model built on MiniCPM-o 4.5; streaming audio+video, interruption, delegates long tasks to a backend LLM; self-reported FD-Bench v1.5 80.73 and 1.29 s turn-taking latency; Apache-2.0 (no LICENSE file). Created 2026-11-23; 4,609 downloads, 49 likes. — [HF card](https://huggingface.co/internlm/Sage-Interaction)
- **AmphionLive-1.0-9B**: multilingual full-duplex, 80 ms frames, tool use and coding-agent delegation; Thinker merged into Xiaomi MiMo-V2.6-Distill-Qwen-9B; Apache-2.0 LICENSE plus MIT LICENSE-MIMO; FP8 build for SGLang-Omni. Created 2026-11-28; 1,032 downloads, 30 likes. — [HF card](https://huggingface.co/AmphionLive/AmphionLive-1.0-9B); [LICENSE-MIMO](https://huggingface.co/AmphionLive/AmphionLive-1.0-9B/raw/main/LICENSE-MIMO.txt)
- **RightNow Duplex v0**: open full-duplex harness (end-of-turn by asking the speech model after 240 ms silence, barge-in, filler sentence while reasoning) around StepFun's Step-Audio R1.1; Apache-2.0 with LICENSE; first words ~1 s after the user stops. Created 2026-11-30; 1,710 downloads, 416 likes. — [HF card](https://huggingface.co/RightNowAI/duplex-v0)
- **tencent/LIVoice-Simul-4B**: 6.3B-param audio-to-audio simultaneous interpretation (zh, en, ja, ko), Apache-2.0 with LICENSE, gated "auto". Created 2026-12-14; 133 downloads. — [HF](https://huggingface.co/tencent/LIVoice-Simul-4B)
- **Ming-3.0-audio-flash** (inclusionAI): audio-to-audio, ~128B params, MIT; en, zh. Created 2026-09-03; 1,743 downloads, 131 likes. AA lists it at 99.8% Big Bench Audio (top speech-reasoning score on the page) but no S2S Index/duplex score. Needs multi-GPU (BF16 ~256 GB). — [HF](https://huggingface.co/inclusionAI/Ming-3.0-audio-flash); [AA](https://artificialanalysis.ai/speech-to-speech)
- **Fun-Audio-Chat-8B** (FunAudioLLM/Tongyi): ~9.5B any-to-any, Apache-2.0, en/zh. Created 2025-12-23 (older); 2,134 downloads, 184 likes. — [HF](https://huggingface.co/FunAudioLLM/Fun-Audio-Chat-8B)
- **Kimi-Audio-7B-Instruct** (Moonshot): MIT, 2025-04-25 (older), 9,777 downloads, 422 likes; turn-based. — [HF](https://huggingface.co/moonshotai/Kimi-Audio-7B-Instruct)
- **Step-Audio 2 mini** (StepFun): Apache-2.0, 2025-08-28 (older), 3,746 downloads, 275 likes; **Step-Audio R1.1** (audio reasoning, Apache-2.0, 2026-01-14, 2,612 downloads). StepFun's newer "StepAudio 3 Realtime" scores 99.7 BBA / 98.9 FDB on AA but I found no open weights for it (no Step-Audio-3 repo on HF). — [Step-Audio-2-mini](https://huggingface.co/stepfun-ai/Step-Audio-2-mini); [R1.1](https://huggingface.co/stepfun-ai/Step-Audio-R1.1); [AA](https://artificialanalysis.ai/speech-to-speech)
- **Ultravox v0.7 (GLM-4.6)** (Fixie): speech-in/text-out (needs separate TTS), MIT card tag, 2025-12-02; latest Llama-based Ultravox builds are 2025 (v0.6). Llama/GLM base licences also apply. — [HF](https://huggingface.co/fixie-ai/ultravox-v0_7-glm-4_6); [list](https://huggingface.co/fixie-ai)

**Turn-based omni (allowlist candidate, needs licence-file check)**
- **Qwen3-Omni-30B-A3B-Instruct**: 35.3B params (MoE, 3B active), Thinker–Talker, turn-based in vLLM-Omni; HF card YAML is `license: other` with `license_name: apache-2.0` and **no LICENSE file**; GitHub repo is Apache-2.0. Created 2025-09-20; 308,587 downloads, 1,069 likes. vLLM-Omni serving uses two 80 GB GPUs (Thinker on GPU 0; Talker + Code2Wav on GPU 1). — [HF](https://huggingface.co/Qwen/Qwen3-Omni-30B-A3B-Instruct); [GitHub](https://github.com/QwenLM/Qwen3-Omni); [vLLM-Omni](https://vllm.ai/blog/2026-11-26-vllm-omni-unified-duplex)
- **Newer Qwen omni releases are not open.** The HF API returns no Qwen-org repo for "Qwen3.5-Omni" (only third-party fine-tunes); AA lists Qwen3.5 Omni Plus/Flash Realtime and Qwen Audio 3.0 Realtime Plus/Flash as hosted products. The Decoder reported at launch that no weights or licence were published; secondary sites claiming an Apache "Light" variant could not be confirmed. — [HF API search](https://huggingface.co/models?search=Qwen3.5-Omni); [AA](https://artificialanalysis.ai/speech-to-speech); [The Decoder](https://the-decoder.com/?p=33841); [unconfirmed: nerdleveltech](https://nerdleveltech.com/en/qwen35-omni-alibaba-omnimodal-ai-model)
- **Qwen2.5-Omni-7B**: older (2025-03-22), `license: other`; 131,246 downloads, 1,984 likes. — [HF](https://huggingface.co/Qwen/Qwen2.5-Omni-7B)

**Non-allowlisted licences (playground/bench only until reviewed)**
- **NVIDIA PersonaPlex-7B-v1**: 8.37B params, full-duplex, persona + voice control, English; **NVIDIA Open Model License** (commercial use allowed per fal listing; not Apache/MIT/BSD); gated "auto". Created 2025-12-31; **313,323 downloads, 3,079 likes** (highest-demand open duplex model). GitHub code is MIT. AA: 91.0 Full Duplex Bench but 19.1 Big Bench Audio (weak reasoning). — [HF](https://huggingface.co/nvidia/personaplex-7b-v1); [GitHub](https://github.com/NVIDIA/personaplex); [AA](https://artificialanalysis.ai/speech-to-speech)
- **kyutai/personaplex-rl-seamless** (RL-tuned PersonaPlex, `other`, 9,147 downloads) and **moshika-rl-seamless** (cc-by-nc-4.0). — [HF](https://huggingface.co/kyutai/personaplex-rl-seamless)
- **NVIDIA NemotronLabs VoiceChat 11B**: full-duplex, Nemotron Nano V2 9B backbone + FastConformer + TTS decoder; "first open full-duplex model to support tool calling"; English; **OpenMDW-1.1**. Created 2026-07-29; 2,649 downloads, 555 likes. AA (V1, March 2026) called Nemotron 3 VoiceChat the strongest open-weights model balancing dynamics and reasoning. — [HF](https://huggingface.co/nvidia/NVIDIA-NemotronLabs-VoiceChat-11B); [AA article](https://artificialanalysis.ai/articles/nemotron-3-voicechat-leader-speech-pareto)
- **Kyutai Moshi** (moshiko/moshika): 2024 (older), weights **CC-BY-4.0** (commercial allowed with attribution; not allowlisted), code Apache-2.0; AA: 4.4 BBA, 61.0 FDB. **Unmute** is a cascaded STT→LLM→TTS stack (GitHub MIT), not a single model. **Hibiki-Zero-3B** (speech translation, 2026-02-09, no licence tag). — [moshiko](https://huggingface.co/kyutai/moshiko-pytorch-bf16); [moshi GitHub](https://github.com/kyutai-labs/moshi); [unmute GitHub](https://github.com/kyutai-labs/unmute); [hibiki-zero](https://huggingface.co/kyutai/hibiki-zero-3b-pytorch-bf16)
- **Fish Audio Realtime1-Mini-Thinker**: 36.2B (35B-A3B MoE) speech-in/text-out reasoning brain of Fish's full-duplex agent; causal streaming encoder; tool calling; en, zh; **Fish Audio Community License 1.1**: free for research/non-commercial and commercial use below a revenue threshold, but "any Hosted Service, requires a separate written license agreement" — **cannot be hosted by Semafore without a deal**. Fish's production agent scores 84.9 S2S Index on AA (99.7 BBA), the highest open-weights-backed entry. Created 2026-12-11; 1,418 downloads, 327 likes. — [HF](https://huggingface.co/fishaudio/realtime1-mini-thinker); [LICENSE](https://huggingface.co/fishaudio/realtime1-mini-thinker/raw/main/LICENSE); [AA](https://artificialanalysis.ai/speech-to-speech)
- **LiquidAI LFM3-Audio-2B / LFM3-Omni-2B**: ~2B, edge-first, voice chat English-only, ASR/TTS/translation in 18 languages, tool calling; **LFM Open License v1.0** (Apache-derived custom licence). LFM3-Audio created 2026-09-08 (17,532 dl, 281 likes; GGUF 407,616 dl); LFM3-Omni 2026-10-21 (27,271 dl, 582 likes). — [LFM3-Audio](https://huggingface.co/LiquidAI/LFM3-Audio-2B); [LICENSE](https://huggingface.co/LiquidAI/LFM3-Audio-2B/raw/main/LICENSE); [LFM3-Omni](https://huggingface.co/LiquidAI/LFM3-Omni-2B)
- **GLM-4-Voice-9B** (Zhipu): 2024-10-24 (older), no licence tag on HF; 3,081 downloads. — [HF](https://huggingface.co/zai-org/glm-4-voice-9b)
- **Sesame CSM-1B**: a conversational TTS (not S2S), Apache-2.0 tag; 2025-03 (older); 2,525 likes. — [HF](https://huggingface.co/sesame/csm-1b)
- **Voxtral**: Mistral's open audio models are ASR/understanding (Voxtral Mini 3B / Small 24B, Apache-2.0) and Voxtral-Mini-4B-Realtime (streaming ASR); Voxtral-4B-TTS is cc-by-nc-4.0. No open Voxtral S2S. — [mistralai on HF](https://huggingface.co/mistralai)

**Leaderboard context**
- AA S2S Index is led by proprietary systems (Gemini Live Duplex 1 at 91, Phonic 1.1 at 90, Meta Muse 87, Grok Voice 3.0 86); open-weights entries are few: Fish Realtime1-Mini 85, PersonaPlex (FDB 91.0 / BBA 19.1), Nemotron Voicechat (FDB 52.9 / BBA 27.0), Moshi, Freeze-Omni, Ming-3.0-audio-flash (BBA 99.8). Haru, Sophon, MiniCPM-o and LFM are not listed. — [AA S2S](https://artificialanalysis.ai/speech-to-speech)
- AA's index (June 2026) averages Big Bench Audio, a Full Duplex Bench subset and τ-Voice. — [AA announcement](https://artificialanalysis.ai/de/articles/announcing-the-artificial-analysis-speech-to-speech-index)

### Inferences
- The best API-listable S2S trio for 1–2 H100s is Haru-4B (small, multilingual, cheap per session), MiniCPM-o 4.5 (demand, vLLM-Omni support, vision) and Sophon-Realtime v2 29B (reasoning + tool calls in one 80 GB GPU), subject to adding/confirming licence files.
- PersonaPlex is where developer demand is today, but its licence keeps it in the playground; it is the natural benchmark baseline for duplex dynamics.
- Self-reported Sophon/Haru claims are unaudited; Semafore's own bench could be the first neutral comparison.

### Gaps
- No exact HF figure for MiniCPM-o 4.5 per-session VRAM beyond "one 80 GB H100 runs all three stages"; Haru-4B and AURA recipes target H200, not H100.
- Sophon v2's base "Qwen3.8-27B" licence, and DuplexJev lineage for the 4B, not verified.
- No open Llama-based (Meta) voice model was found on HF from meta-llama; Meta's "Muse Realtime Voice" on AA appears proprietary.
- No JoyAI or AURA v2 HF repos checked (mentioned in vLLM-Omni post).

## 2. Realtime TTS and ASR

### Takeaway
Allowlisted, high-demand realtime TTS: Qwen3-TTS (Apache), Kokoro-82M (Apache), Chatterbox/Chatterbox-Turbo (MIT), VoxCPM2 (Apache), VibeVoice-Realtime-0.5B (MIT), ZONOS3-Mini (Apache), Dia2 (Apache); Fish S2/Drama-3, Higgs TTS 3, OmniVoice weights and Voxtral TTS are non-commercial or custom. For streaming ASR, Voxtral-Mini-4B-Realtime, Qwen3-ASR, Cohere Transcribe 2.0, Whisper large-v3/turbo and Moonshine streaming are allowlisted; NVIDIA Parakeet/Canary (CC-BY-4.0) and Nemotron ASR (OpenMDW) are not.

### Cited Findings
**TTS** (downloads/likes from HF API 2026-12-17)
- **Qwen3-TTS-12Hz** (0.6B/1.7B; Base, CustomVoice, VoiceDesign): Apache-2.0; 2026-01-21; 1.7B-Base 4,384,217 dl, 1.7B-CustomVoice 1,327,767 dl / 2,335 likes. Hosted: DeepInfra $20.00/M chars with ~97 ms first-byte streaming; Together lists it as "new" (Futurum: launched 2026-11-20, $20/M chars — secondary). — [HF](https://huggingface.co/Qwen/Qwen3-TTS-12Hz-1.7B-CustomVoice); [DeepInfra TTS](https://deepinfra.com/models/text-to-speech); [Together voice](https://together.ai/solutions/voice); [Futurum](https://futurumgroup.com/insights/together-ai-brings-real-time-voice-to-its-open-inference-stack/)
- **Kokoro-82M**: Apache-2.0 (GitHub Apache); 2024-12-26 (older); 13,890,847 dl, 7,546 likes. DeepInfra $0.99/M chars (model listing) — conflicts with a DeepInfra TTS page snippet at $5.00/M; Together hosts; HF providers: deepinfra, fal-ai. — [HF](https://huggingface.co/hexgrad/Kokoro-82M); [DeepInfra](https://deepinfra.com/models/text-to-speech)
- **Chatterbox / Chatterbox-Turbo / Multilingual** (Resemble): MIT; Chatterbox 4,252,677 dl / 1,976 likes; Turbo 2025-12-02 (725 likes). DeepInfra $1.00/M chars (turbo and multilingual); HF providers: deepinfra, fal-ai, replicate. — [HF](https://huggingface.co/ResembleAI/chatterbox); [DeepInfra](https://deepinfra.com/models/text-to-speech)
- **Orpheus-3B-0.1-ft** (Canopy): Apache-2.0 tag (Llama-3.2-3B base — base licence needs review); 2025-03 (older); DeepInfra $7.00/M chars with streaming; Baseten library (incl. WebSockets build); fal. — [HF](https://huggingface.co/canopylabs/orpheus-3b-0.1-ft); [Baseten library](https://www.baseten.co/library/)
- **Sesame CSM-1B**: Apache-2.0 tag, DeepInfra $7.00/M chars. — [DeepInfra](https://deepinfra.com/models/text-to-speech)
- **VoxCPM2** (OpenBMB): 2.29B, Apache-2.0, 2026-04-03, 1,341,361 dl / 1,379 likes; on Baseten library. — [HF](https://huggingface.co/openbmb/VoxCPM2); [Baseten](https://www.baseten.co/library/)
- **VibeVoice-Realtime-0.5B** (Microsoft): ~1.0B params, MIT, English, 2025-12-04; 69,155 dl / 1,321 likes. — [HF](https://huggingface.co/microsoft/VibeVoice-Realtime-0.5B)
- **ZONOS3-Mini** (Zyphra): Apache-2.0, 2026-11-09, 371,093 dl / 500 likes, multilingual. — [HF](https://huggingface.co/Zyphra/ZONOS3-Mini)
- **Dia2-2B / Dia-1.6B** (Nari): Apache-2.0; Dia2 2025-11-15. — [HF](https://huggingface.co/nari-labs/Dia2-2B)
- **Fun-CosyVoice3-0.5B-2512**: Apache-2.0, 125,627 dl. **Ming-3.0-tts-0.5B**: MIT, 18,610 dl. **Libra-TTS** (Ekam, 307M): Apache-2.0, 2026-11-19, 427 likes. **gradium/phonon-31m-en**: Apache-2.0, 477,020 dl (multilingual 40M variant is cc-by-nc-4.0). — [CosyVoice3](https://huggingface.co/FunAudioLLM/Fun-CosyVoice3-0.5B-2512); [Ming-tts](https://huggingface.co/inclusionAI/Ming-3.0-tts-0.5B); [Libra](https://huggingface.co/Ekam/Libra-TTS); [phonon-31m-en](https://huggingface.co/gradium/phonon-31m-en)
- **Non-allowlisted TTS**: Fish S2-Pro (4.56B) and Drama-3 (35.9B) — Fish Audio Research License; Higgs TTS 3 4B — "research and non-commercial" licence; OmniVoice — card says code Apache but "pre-trained model is licensed under the CC-BY-NC" (3,473,736 dl, top trending TTS); Kyutai Pocket-TTS — CC-BY-4.0, 2,512 likes; Voxtral-4B-TTS — cc-by-nc-4.0; MiniMax/Inworld TTS are proprietary. — [s2-pro](https://huggingface.co/fishaudio/s2-pro); [drama-3](https://huggingface.co/fishaudio/drama-3); [higgs-tts-3](https://huggingface.co/bosonai/higgs-tts-3-4b); [OmniVoice](https://huggingface.co/k2-fsa/OmniVoice); [pocket-tts](https://huggingface.co/kyutai/pocket-tts); [Voxtral TTS](https://huggingface.co/mistralai/Voxtral-4B-TTS-2603)

**ASR / streaming transcription**
- **Voxtral-Mini-4B-Realtime-2602**: 4.43B, Apache-2.0, 2026-01-21, 1,400,366 dl / 1,047 likes, ~13 langs; on Baseten library. Arabic variant (2026-10-08) has no licence tag. — [HF](https://huggingface.co/mistralai/Voxtral-Mini-4B-Realtime-2602); [Baseten](https://www.baseten.co/library/)
- **Qwen3-ASR-1.7B / 0.6B**: Apache-2.0, 2026-01-28, 2,101,621 dl; HF providers deepinfra, primeintellect; Baseten library. — [HF](https://huggingface.co/Qwen/Qwen3-ASR-1.7B)
- **Cohere Transcribe 2.0** (2.15B) and **2.0-nano**: Apache-2.0, 2026-12-04, 1,196 likes in two weeks; earlier 03-2026 version on fal. — [HF](https://huggingface.co/CohereLabs/cohere-transcribe-2.0)
- **Whisper large-v3** (Apache-2.0) / **large-v3-turbo** (MIT): providers deepinfra, fal, hf-inference; Fireworks streaming Whisper $0.0032/min (Jan 2025) then $0.0035/min (V2) — older; Together streaming Whisper $0.0035/min (secondary). — [whisper-large-v3](https://huggingface.co/openai/whisper-large-v3); [Fireworks](https://fireworks.ai/blog/streaming-audio-launch)
- **Moonshine streaming** tiny/small/medium: MIT, 2026-01-06. — [HF](https://huggingface.co/moonshine-ai/moonshine-streaming-medium)
- **Microsoft VibeVoice-ASR** (MIT, 718,274 dl) and **VibeVoice-ASR-Streaming-7B** (MIT, 2026-09-02). — [HF](https://huggingface.co/microsoft/VibeVoice-ASR-Streaming-7B)
- **Fun-ASR-Nano-2512** (Apache-2.0); **Reson8 Rumble-2-Flash** (Apache-2.0, on Baseten); **GigaAM-v4** (MIT). — [Fun-ASR](https://huggingface.co/FunAudioLLM/Fun-ASR-Nano-2512); [Rumble](https://huggingface.co/Reson8/Rumble-2-Flash); [GigaAM](https://huggingface.co/ai-sage/GigaAM-v4)
- **Non-allowlisted ASR**: NVIDIA Parakeet-TDT-0.6B-v3 and Canary-1B-v2 (CC-BY-4.0); nemotron-3.5-asr-streaming-0.6b (OpenMDW-1.1, 516,320 dl; providers deepinfra, fal; Together); Nemotron-3.5-Transcribe-30B-A4B (OpenMDW); Kyutai STT 1B/2.6B (CC-BY-4.0). — [parakeet](https://huggingface.co/nvidia/parakeet-tdt-0.6b-v3); [nemotron asr streaming](https://huggingface.co/nvidia/nemotron-3.5-asr-streaming-0.6b); [kyutai stt](https://huggingface.co/kyutai/stt-2.6b-en)

### Inferences
- TTS and batch ASR are already commoditised by DeepInfra/Together/fal/Baseten (Kokoro ~$1/M chars, Chatterbox $1/M); Semafore's differentiation there is latency under concurrency and bundling into realtime sessions, not catalogue breadth.
- Qwen3-TTS at $20/M chars on two hosts suggests room to undercut on a realtime streaming endpoint.

### Gaps
- No current (2026) official per-minute prices verified for Fireworks/Together streaming ASR; Replicate prices not checked.
- OpenMDW-1.1 and CC-BY-4.0 are commercial-friendly but outside Semafore's allowlist; legal review could unlock Parakeet/Nemotron ASR.

## 3. Interactive world, video and avatar models

### Takeaway
Several realtime/interactive world models are now open under Apache/MIT (Waypoint-1.5, Matrix-Game-4.0, LingBot-World-fast, DreamX-World-5B, ABot-World-0, Self-Forcing), and the leading open avatar model LongCat-Video-Avatar 1.6 is MIT; the strongest newer LingBot-World v2 and Tencent HY-WorldPlay/GameCraft carry NC or custom licences.

### Cited Findings
- **Overworld Waypoint-1.5-1B** (1.86B, also 360P build): Apache-2.0, 2026-04-08, 1,388 dl / 73 likes; Waypoint-1-Small 2026-01-20 (122 likes). — [HF](https://huggingface.co/Overworld/Waypoint-1.5-1B)
- **Skywork Matrix-Game-4.0**: Apache-2.0 weights (base Wan2.2-Fun-5B-Control, Apache), 2026-10-12, 761 dl / 75 likes; Matrix-Game-2.0 MIT (304 likes), 3.0 Apache; GitHub MIT. fal publishes a realtime world-model example on Matrix-Game over WebRTC (no price shown). — [HF](https://huggingface.co/Skywork/Matrix-Game-4.0); [GitHub](https://github.com/SkyworkAI/Matrix-Game); [fal example](https://fal.ai/docs/examples/video-generation/deploy-realtime-world-model.md)
- **LingBot-World** (robbyant): base-cam and fast (18.5B) Apache-2.0; **v2 14B/1.3B causal-fast are cc-by-nc-sa-4.0**. fal lists LingBot World 2 as research-only at $0.00125/compute-second (secondary source). — [lingbot-world-fast](https://huggingface.co/robbyant/lingbot-world-fast); [v2](https://huggingface.co/robbyant/lingbot-world-v2-14b-causal-fast); [Magica on fal WMA](https://magica.com/news/fal-worlds-live-browser-showcase)
- **DreamX-World-5B** (MIT, 6,434 dl) and **ABot-World-0-5B-LF** (Apache-2.0). — [DreamX](https://huggingface.co/GD-ML/DreamX-World-5B); [ABot](https://huggingface.co/acvlab/ABot-World-0-5B-LF)
- **Tencent HY-WorldPlay**: "tencent-hy-worldplay-community" licence; **Hunyuan-GameCraft-1.0**: no licence tag (Tencent custom) — playground only. — [HY-WorldPlay](https://huggingface.co/tencent/HY-WorldPlay); [GameCraft](https://huggingface.co/tencent/Hunyuan-GameCraft-1.0)
- **Self-Forcing** (Wan2.1-1.3B autoregressive realtime video): Apache-2.0, 2025-06 (older), 31,093 dl. — [HF](https://huggingface.co/gdhe17/Self-Forcing)
- **Avatars**: LongCat-Video-Avatar-1.6 (MIT, 2026-11-13, 393 likes; 1.5 has 901 likes) — fal hosts LongCat single/multi avatar (offline audio-to-video) at $0.30/video-second 720p, $0.15 480p; Quark-Vision Live-Avatar (Apache-2.0, 272 likes; fal has a live-avatar API page); Chanjing-Avatar V2V 1.3B/5B/14B (Apache-2.0); Wan2.2-S2V-14B (Apache-2.0); HunyuanVideo-Avatar (Tencent licence). — [LongCat 1.6](https://huggingface.co/meituan-longcat/LongCat-Video-Avatar-1.6); [fal LongCat](https://fal.ai/models/fal-ai/longcat-single-avatar/audio-to-video/llms.txt); [Live-Avatar](https://huggingface.co/Quark-Vision/Live-Avatar); [fal live-avatar](https://fal.ai/models/fal-ai/live-avatar/api); [Chanjing](https://huggingface.co/cicada-ai/Chanjing-Avatar-V2V-1.3B); [Wan2.2-S2V](https://huggingface.co/Wan-AI/Wan2.2-S2V-14B)
- **Realtime music**: Google Magenta RealTime 3 (CC-BY-4.0, 2026-12-07, 665 likes). — [HF](https://huggingface.co/google/magenta-realtime-3)

### Inferences
- World models have low HF download counts (hundreds to low thousands) versus speech (hundreds of thousands to millions): demand is early; fal is already building realtime world infrastructure (WMA), so it is the main competitor here.

### Gaps
- Per-model GPU/FPS figures for Waypoint-1.5 and Matrix-Game-4.0 on H100 not collected; no open "Genie-like" model under that name found.

## 4. Hosting and demand

### Takeaway
No major provider hosts an Apache/MIT open full-duplex S2S model. The only open S2S on any big host is PersonaPlex on fal (~$0.001/compute-second, per search snippet; page 404 on direct fetch). Together, DeepInfra, Baseten and Fireworks host cascaded parts (ASR + LLM + TTS) only. That is the gap.

### Cited Findings
- HF Inference Providers mapping (API, 2026-12-17): audio-to-audio — only nvidia/personaplex-7b-v1 (fal-ai); any-to-any — **none** (no MiniCPM-o, Qwen3-Omni, Haru); TTS — Kokoro, Chatterbox, Orpheus (deepinfra, fal), CSM (deepinfra), Chatterbox-Turbo (deepinfra, replicate); ASR — Whisper, Qwen3-ASR, Nemotron ASR, Parakeet, Cohere Transcribe. — [HF providers API](https://huggingface.co/api/models?inference_provider=all&pipeline_tag=audio-to-audio)
- fal PersonaPlex realtime: WebSocket, $0.001 per compute second, "commercial use allowed" (search result; direct fetch returned 404). Also fal hosts xAI Grok Voice. — [fal personaplex](https://fal.ai/models/fal-ai/personaplex/realtime)
- Together voice page lists Qwen3 TTS, Parakeet TDT v3, Nemotron 3.5 ASR, Nemotron ASR streaming, Whisper, Kokoro, MiniMax, Cartesia — **no S2S or full-duplex model**. — [Together voice](https://together.ai/solutions/voice)
- DeepInfra TTS prices: Qwen3-TTS $20/M chars, Orpheus $7, CSM $7, Chatterbox $1, Kokoro $0.99, MiMo-V2.5 TTS $0. — [DeepInfra](https://deepinfra.com/models/text-to-speech)
- Baseten library: Orpheus (incl. WebSockets), VoxCPM2, Qwen3 ASR, Voxtral Mini 4B Realtime, Rumble 2 Flash, Whisper, Nemotron 3 Diarization; Speech-to-Speech category is empty. — [Baseten library](https://www.baseten.co/library/)
- Fireworks: streaming Whisper-quality ASR $0.0032–0.0035/min (2025 posts). — [Fireworks](https://fireworks.ai/blog/streaming-audio-launch)
- Hosted proprietary S2S reference prices: Qwen3.5-Omni Plus Realtime $4.20/$24.80 per M tokens via one gateway (secondary). — [respan](https://www.respan.ai/models/qwen3.5-omni-plus-realtime)
- vLLM-Omni (2026-11-26) now supports MiniCPM-o 4.5, Qwen3-Omni, Haru-4B, Haru-122B, AURA v2, Nemotron VoiceChat, PersonaPlex, JoyAI — so self-hosting is getting easier for everyone. — [vLLM blog](https://vllm.ai/blog/2026-11-26-vllm-omni-unified-duplex)

### Inferences
- Demand without a host: Qwen3-Omni (308k dl/month), MiniCPM-o 4.5 (144k), Haru-4B (1,475 likes in 5 weeks), Sophon v2 and NemotronLabs VoiceChat — none on Together/DeepInfra/Baseten/Fireworks/HF providers.
- vLLM-Omni support lowers the moat; Semafore's edge must be duplex session latency at concurrency, per-second billing and fast day-0 onboarding.

### Gaps
- Replicate and Fireworks catalogues for S2S not exhaustively checked; fal pricing for Matrix-Game/Waypoint not found.

## 5. Recommendation: ranked shortlist (first 6–10 API previews)

### Takeaway
Lead with three Apache full-duplex S2S models that fit one H100 and have no competing host (Haru-4B, MiniCPM-o 4.5, Sophon-Realtime v2 29B), add Qwen3-Omni after licence-file review, keep PersonaPlex and Nemotron VoiceChat as playground baselines, and fill the voice-agent stack with Qwen3-TTS, Voxtral Realtime, Kokoro and Cohere Transcribe 2.0.

### Cited Findings (ranked; evidence in sections above)
1. **Haru-4B** — Apache (card + GitHub; add HF LICENSE check), duplex, 9 languages, ~12 GB so many sessions per H100, 1,475 likes, unhosted. Caveat: "pretrained base … for research" wording. — [HF](https://huggingface.co/higurashi-ai/Haru-4B)
2. **MiniCPM-o 4.5** — Apache, duplex + vision, 1 H100, 144k dl, vLLM-Omni path proven (121 ms first audio at 8 sessions); en/zh only. — [HF](https://huggingface.co/openbmb/MiniCPM-o-4_5); [vLLM](https://vllm.ai/blog/2026-11-26-vllm-omni-unified-duplex)
3. **Sophon-Realtime v2 29B** — Apache, duplex with thinking and tool calls, 80 GB on 1 H100, 14 languages, OpenAI-Realtime-compatible; self-reported scores; base-model licence check. — [HF](https://huggingface.co/adventists-ai/Sophon-Realtime-v2-29B)
4. **Qwen3-Omni-30B-A3B** — biggest demand, turn-based, 2 H100s; listed only after Alibaba's Apache text is confirmed (HF YAML says `other`). — [HF](https://huggingface.co/Qwen/Qwen3-Omni-30B-A3B-Instruct)
5. **Qwen3-TTS-12Hz 1.7B** — Apache, millions of downloads, $20/M chars elsewhere. — [HF](https://huggingface.co/Qwen/Qwen3-TTS-12Hz-1.7B-CustomVoice)
6. **Voxtral-Mini-4B-Realtime** — Apache streaming ASR, 1.4M dl. — [HF](https://huggingface.co/mistralai/Voxtral-Mini-4B-Realtime-2602)
7. **Kokoro-82M** — Apache, cheapest TTS, top downloads. — [HF](https://huggingface.co/hexgrad/Kokoro-82M)
8. **Cohere Transcribe 2.0** (or Qwen3-ASR) — Apache, brand-new, multilingual. — [HF](https://huggingface.co/CohereLabs/cohere-transcribe-2.0)
9. **AmphionLive-1.0-9B** or **Realtime-Venus** — Apache duplex alternates with tool use / vision. — [Amphion](https://huggingface.co/AmphionLive/AmphionLive-1.0-9B); [Venus](https://huggingface.co/inclusionAI/Realtime-Venus)
10. **Playground/bench only**: PersonaPlex-7B (NVIDIA OML), NemotronLabs VoiceChat 11B (OpenMDW), LFM3-Audio (LFM licence), Fish Realtime1-Mini-Thinker (no hosted service without a deal). — [PersonaPlex](https://huggingface.co/nvidia/personaplex-7b-v1); [VoiceChat](https://huggingface.co/nvidia/NVIDIA-NemotronLabs-VoiceChat-11B)
- Later families: Waypoint-1.5 and Matrix-Game-4.0 (Apache world models); LongCat-Video-Avatar 1.6 (MIT) and Live-Avatar (Apache) for avatars. — [Waypoint](https://huggingface.co/Overworld/Waypoint-1.5-1B); [Matrix-Game-4.0](https://huggingface.co/Skywork/Matrix-Game-4.0); [LongCat](https://huggingface.co/meituan-longcat/LongCat-Video-Avatar-1.6)

### Inferences
- Items 1–3 are the clearest gap: open, permissive, single-H100, duplex, and not served by any of the seven named providers.
- Licence-file hygiene is the main blocker: Haru-4B, Sophon v2, MiniCPM-o 4.5 and Qwen3-Omni lack a LICENSE file in the HF repo, so each needs the GitHub licence plus any base-model licence recorded before API listing.

### Gaps
- No Semafore-run benchmarks yet; concurrency per H100 for Haru-4B and Sophon v2 is unmeasured.
