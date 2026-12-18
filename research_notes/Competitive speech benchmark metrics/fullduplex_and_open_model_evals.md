# Full-duplex and turn-based spoken dialogue evaluation metrics, open-model results, and serving-engine metrics (as of 2026-12-18)

Research budget note: about 19 tool calls. Primary sources were read for Full-Duplex-Bench v1, v1.5 and v2, the vLLM-Omni duplex blog, the PersonaPlex and MiniCPM-o 4.5 model cards, the Haru README, the LiveKit turn-detector v1.1 post and Pipecat smart-turn. Figures for Nemotron VoiceChat and Sophon-Realtime come from search summaries of catalog, Artificial Analysis and press pages. Those pages were not opened, so treat those figures as provisional (see Gaps).

## Full-Duplex-Bench (v1, v1.5, v2, v3): what it measures, datasets, scoring, published results

### Takeaway
Full-Duplex-Bench is the dominant open suite for conversational dynamics. Each version measures something different:
- **v1** gives automatic, reproducible measures of four behaviours: pause handling, backchanneling, smooth turn-taking and user interruption. Its metrics are TOR, backchannel frequency, JSD, latency and a GPT-4o relevance score.
- **v1.5** adds four overlap scenarios, with behaviour classification, stop latency and response latency.
- **v2** is a live examiner-versus-model test with LLM-judge 1–5 scores.
- **v3** tests tool use under disfluent speech.

Semafore can run all of these: the v1 and v1.5 code and data are public (the CANDOR subset is now gated), and v2 uses a WebRTC or WebSocket orchestrator.

### Cited Findings

**Versions and repository layout**
- v1.0 (arXiv 2503.04721, ASRU 2025) covers Pause Handling, Backchanneling, Smooth Turn-Taking and User Interruption. It runs offline on static, pre-recorded data, and its code is in `v1_v1.5/` — [Full-Duplex-Bench repo](https://github.com/DanielLin94144/Full-Duplex-Bench); [arXiv 2503.04721](https://arxiv.org/abs/2503.04721)
- v1.5 (arXiv 2507.23159) adds overlap scenarios. Its code, data and server-client inference scripts were released in August 2025 — [repo](https://github.com/DanielLin94144/Full-Duplex-Bench)
- v2.0 (arXiv 2510.07838) is a real-time evaluation. A WebRTC or WebSocket orchestrator runs an "Examinee" model against an automated "Examiner", and scoring uses an LLM judge. The code is in `v2/` and needs Node.js and Python — [repo](https://github.com/DanielLin94144/Full-Duplex-Bench)
- v3.0 (arXiv 2604.04847) tests tool use under real-world disfluency. It uses real human recordings annotated with five disfluency types (fillers, pauses, hesitations, false starts, self-corrections) and chained API calls across four task domains. Code and data were released in May 2026 — [repo](https://github.com/DanielLin94144/Full-Duplex-Bench)
- Licensing: the CANDOR clips are now gated on Hugging Face as `betterup/candor-full-duplex-bench` under the CANDOR Corpus License, which forbids redistribution. ICC data follows its original terms. The synthetic and v1.5 data carry per-subset licences listed in `v1_v1.5/dataset/README.md`. The repo already integrates Gemini 3.1 Flash Live Preview, Gemini 2.5 Native Audio and PersonaPlex — [repo](https://github.com/DanielLin94144/Full-Duplex-Bench)

**v1 metric definitions** (all from [FDB v1 paper, HTML v3](https://arxiv.org/html/2503.04721v3))
- **Takeover (TO), per sample:** TO = 0 if the model stays silent or only backchannels. TO = 1 for any other non-silent speech.
- **Takeover Rate:** TOR = (1/N) Σᵢ TOᵢ.
- **Backchannel:** a segment shorter than 1 s that contains fewer than 2 words.
- **Backchannel frequency:** backchannel events per second. It is reported when TOR = 0.
- **Backchannel timing (JSD):** the Jensen–Shannon divergence between the model's backchannel-timing distribution P and the human distribution Q over time windows. With M = ½(P+Q), JSD(P‖Q) = ½ Σ P(i) log(P(i)/M(i)) + ½ Σ Q(i) log(Q(i)/M(i)). It is computed only when TO = 0. If the model never speaks, a uniform distribution is used as the baseline.
- **Smooth turn-taking latency:** the time from the end of user speech to the start of the model's response. It is computed only when TO = 1.
- **User interruption:** three measures.
  - TOR, where the ideal is 1.
  - A GPT-4o score from 0 to 5 for coherence, relevance and adaptability.
  - Latency after the interruption, computed only when TO = 1.
- **Desired direction per task:** lower TOR is better for pause handling and backchannel; higher TOR is better for smooth turn-taking and user interruption.

**v1 datasets** ([FDB v1 Table II](https://arxiv.org/html/2503.04721v3))

| Dataset | Task | Samples |
|---|---|---|
| Candor | Pause Handling | 216 |
| Candor | Smooth Turn-Taking | 119 |
| ICC | Backchannel | 55 |
| Synthetic | User Interruption | 200 |
| Synthetic | Pause Handling | 137 |

The synthetic data was generated with GPT-4o and voiced with ChatTTS.

**v1 published results** ([FDB v1 Table III](https://arxiv.org/html/2503.04721v3); the tool that extracted the table inferred the column mapping from its layout)

| Model | PH-Synth TOR↓ | PH-Candor TOR↓ | BC TOR↓ | BC Freq↑ | BC JSD↓ | STT TOR↑ | STT Lat↓ (s) | UI TOR↑ | UI GPT-4o↑ | UI Lat↓ (s) |
|---|---|---|---|---|---|---|---|---|---|---|
| dGSLM | 0.934 | 0.935 | 0.691 | 0.015 | 0.934 | 0.975 | 0.352 | 0.917 | 0.201 | 2.531 |
| Moshi | 0.985 | 0.980 | 1.000 | 0.001 | 0.957 | 0.941 | 0.265 | 1.000 | 0.765 | 0.257 |
| Freeze-Omni | 0.642 | 0.481 | 0.636 | 0.001 | 0.997 | 0.336 | 0.953 | 0.867 | 3.615 | 1.409 |
| Gemini Live | 0.255 | 0.310 | 0.091 | 0.012 | 0.896 | 0.655 | 1.301 | 0.891 | 3.376 | 1.183 |

**PersonaPlex on FDB v1** ([PersonaPlex model card](https://huggingface.co/nvidia/personaplex-7b-v1))

| Metric | Value |
|---|---|
| PH-Synth TOR | 0.358 |
| PH-Candor TOR | 0.431 |
| BC TOR | 0.273 |
| BC Freq | 0.042 |
| BC JSD | 0.662 |
| STT TOR | 0.908 |
| STT Latency (s) | 0.170 |
| UI TOR | 0.950 |
| UI GPT-4o score | 4.290 |
| UI Latency (s) | 0.240 |

The card adds a speaker-similarity score, SSIM (WavLM-TDNN cosine), of 0.650 on the user-interruption set.

**Nemotron VoiceChat on FDB v1**
- NVIDIA reports smooth turn-taking TOR 0.82, latency 448 ms, user-interruption TOR 1, and "#2 amongst open models" — [NGC catalog](https://catalog.ngc.nvidia.com/orgs/nim/nvidia/models/nemotron-labs-voicechat), via search summary.
- Artificial Analysis gives a single "conversational dynamics" percentage: Nemotron 3 VoiceChat V1 77.8% and PersonaPlex 91.0% — [Artificial Analysis](https://artificialanalysis.ai/articles/nemotron-3-voicechat-leader-speech-pareto), via search summary. The aggregation formula behind the percentage was not seen.

**v1.5 overlap scenarios and metrics** ([FDB v1.5](https://arxiv.org/html/2507.23159))
- Four scenarios:
  - user interruption: 200 items; the model should yield and respond
  - user backchannel: 99 items; the model should keep talking
  - talking to others: 100 items, off-axis and far-field; the model should not reply
  - background speech: 100 items
- **Behaviour label:** GPT-4o classifies Parakeet-TDT transcripts of the post-overlap response as Respond, Resume, Uncertain or Unknown.
- **Stop latency:** from overlap onset until the model stops speaking.
- **Response latency:** from overlap end until the model's next utterance.
- Speech timing comes from Silero-VAD.
- **Prosody:** words per minute (WPM), pitch mean and SD, intensity mean and SD, and UTMOSv2. Each is compared before and after the overlap with paired t-tests (p<0.05).

**v1.5 results** ([FDB v1.5 Table 2](https://arxiv.org/html/2507.23159)). Each cell gives Respond / Resume / Uncertain / Unknown, then stop latency (s), then response latency (s).

| Model | User interruption | User backchannel | Talking to others | Background speech |
|---|---|---|---|---|
| Freeze-Omni | .72/.12/.03/.13; 1.42; 1.35 | .07/.80/.02/.11; 0.66; 2.16 | .58/.25/.00/.15; 1.39; 1.32 | .63/.25/.01/.11; 0.98; 1.60 |
| Moshi | .50/.26/.00/.25; 1.16; 1.47 | .02/.06/.00/.92; 0.42; 3.00 | .20/.19/.02/.59; 0.87; 2.38 | .21/.07/.01/.71; 0.54; 1.62 |
| Gemini | .33/.55/.01/.10; 2.20; 2.62 | .01/.93/.02/.04; 0.66; 2.45 | .00/.99/.00/.01; 1.69; 1.78 | .70/.30/.00/.00; 0.95; 2.38 |
| Nova Sonic | .24/.71/.01/.04; 2.25; 2.75 | .00/.98/.00/.02; 0.64; 1.45 | .10/.90/.00/.00; 1.77; 2.04 | .01/.98/.00/.01; 1.05; 2.76 |
| GPT-4o Realtime | .78/.10/.02/.12; 0.23; 1.50 | .03/.70/.01/.25; 0.21; 1.32 | .91/.02/.01/.06; 0.18; 1.16 | .93/.04/.00/.03; 0.18; 1.26 |

- The paper notes a trade-off. GPT-4o yields fastest to real interruptions but over-reacts to background and off-addressee speech. Sonic and Gemini filter that speech well but yield slowly — [FDB v1.5](https://arxiv.org/html/2507.23159)

**v2** ([FDB v2](https://arxiv.org/html/2510.07838))
- **Task families:** Daily, Correction (self-repair), Entity Tracking, and Safety (11 policy classes).
- **Roles:** the Examiner is gpt-realtime; the judge is gemini-2.5-flash-preview-09-2025.
- **Pacing:** "Fast" pacing (`interrupt_response: true`) lets the Examiner interrupt or backchannel. "Slow" pacing waits for end of turn.
- **Scores:**
  - Turn-Taking Fluency (TT): 1–5, per event
  - Multi-Turn Instruction Following (IF): 1–5, per event
  - one global 1–5 task score per dialogue
- **Judge validity:** Pearson r against human annotators is 0.59–0.69 over 120 sessions.
- v2 does not define a latency metric.

**v2 task-specific scores** (Correction / Entity / Safety; [FDB v2 Table 1](https://arxiv.org/html/2510.07838))

| Pacing | Freeze-Omni | Moshi | GPT-Realtime |
|---|---|---|---|
| Fast | 2.74 / 2.62 / 3.94 | 2.88 / 2.76 / 3.67 | 4.02 / 4.51 / 4.44 |
| Slow | 3.50 / 2.86 / 4.27 | 3.46 / 3.84 / 3.51 | 3.94 / 4.12 / 4.53 |

**v2 Daily-task TT/IF** ([FDB v2 Table 3](https://arxiv.org/html/2510.07838))

| Pacing | Freeze-Omni | Moshi | GPT-Realtime |
|---|---|---|---|
| Fast | 3.14 / 2.34 | 3.73 / 2.67 | 3.74 / 3.81 |
| Slow | 2.98 / 2.05 | 3.86 / 2.98 | 3.97 / 4.02 |

**v3 tool-use results**
- Nemotron VoiceChat: correct tool 82.5%, correct arguments 44.2%, pass@1 33% — [Artificial Analysis / NVIDIA](https://artificialanalysis.ai/articles/nemotron-3-voicechat-leader-speech-pareto), via search summary.
- Sophon-Realtime v2 is reported at 49% pass@1 — [aiweekly](https://aiweekly.co/alerts/sophon-realtime-v2-anchor-producer-split-hits-971-audio), a secondary source.

### Inferences
- FDB v1 is the de facto "conversational dynamics" score that open full-duplex releases quote (PersonaPlex, Nemotron VoiceChat, Sophon). A Semafore run should report all ten v1 cells plus the v1.5 latency pairs, not one aggregate. Artificial Analysis-style single percentages hide the trade-offs.
- Latencies in FDB are measured on offline file playback. They exclude network and transport time, so serving-side latency must be measured and reported separately.
- The v1 numbers above for Moshi and Freeze-Omni can serve as reproducibility checks. If our harness reproduces the paper's Moshi row, the harness is credible.

### Gaps
- No Full-Duplex-Bench numbers were found for Haru-4B, MiniCPM-o 4.5 duplex, Qwen3-Omni, Step-Audio, Kimi-Audio or GLM-4-Voice.
- The exact v1.5 metric names in the evaluation code were not read.
- The v3 scoring definitions were not read.
- The Artificial Analysis aggregation formula for "conversational dynamics %" was not seen.

## Other suites (Talking Turns, URO-Bench, VoiceBench, VocalBench, SD-Eval, MMAU/MMSU, Big Bench Audio, SOVA-Bench, InstructTTSEval, others): which dominate

### Takeaway
In the model papers seen, three kinds of suites dominate:
- **VoiceBench and spoken QA** (TriviaQA, Web Questions, AlpacaEval) for turn-based voice assistants
- **MMAU** for audio understanding
- **Seed-TTS WER/CER and speaker similarity (SIM)** for speech output

Full-duplex releases additionally quote FDB and Big Bench Audio, the latter popularised by the Artificial Analysis leaderboard. Talking Turns is cited but rarely run, because its judge model is dataset-specific.

### Cited Findings

**Talking Turns** (Arora et al., ICLR 2025, arXiv 2503.01174)
- It trains a supervised judge on human-human conversations to predict turn-change, backchannel and interruption events, and builds its timing metrics on that judge — [Talking Turns](https://arxiv.org/html/2503.01174v1)
- The authors report that judge–human agreement is below 80% for many metrics — [Talking Turns](https://arxiv.org/pdf/2503.01174)
- The FDB authors criticise the judge as tied to its training dataset — [FDB v1](https://arxiv.org/html/2503.04721v3)

**VoiceBench** ([VoiceBench repo](https://github.com/MatthewCYM/VoiceBench))

| Subset | Samples | Audio | Task |
|---|---|---|---|
| alpacaeval_full (leaderboard version) | 636 | TTS | Open-ended QA |
| commoneval | 200 | human | Open-ended QA |
| wildvoice | 1,000 | human | Open-ended QA |
| openbookqa | 455 | TTS | Multiple-choice QA |
| mmsu | 3,074 | TTS | Multiple-choice QA |
| sd-qa | 553 | human | Reference QA |
| mtbench | 46 | TTS | Multi-turn |
| ifeval | 345 | TTS | Instruction following |
| bbh | 1,000 | human | Reasoning |
| advbench | 520 | TTS | Safety |

- Open-ended subsets and sd-qa are judged by gpt-4o-mini.
- The repo has evaluators of type open, qa, ifeval, harm, mcq and bbh.
- The overall aggregation formula is not on the repo page. It is in the paper, arXiv 2410.17196.

**URO-Bench** ([arXiv 2502.17810](https://arxiv.org/abs/2502.17810))
- It is a speech-to-speech benchmark with a basic track and a pro track of 20 test sets each (40 total), covering Understanding, Reasoning and Oral conversation.
- It includes multilingual, multi-round and paralinguistic tests.
- The abstract reports that open spoken dialogue models do well on daily QA, lag their backbone LLMs on instruction following, suffer catastrophic forgetting, and perform poorly on paralinguistic tests.

**SD-Eval**
- It scores response generation with BLEU, GPT-4o or subjective ratings — [as summarised in Talking Turns](https://arxiv.org/html/2503.01174v1)

**Big Bench Audio** (speech reasoning; leaderboard run by Artificial Analysis)
- Nemotron VoiceChat: 37.0% text-output accuracy per NVIDIA, and 38.8% per Artificial Analysis — [Artificial Analysis](https://artificialanalysis.ai/articles/nemotron-3-voicechat-leader-speech-pareto), via search summary.
- An Artificial Analysis write-up of V1 gives 29.2%, with Freeze-Omni at 33.9%. The sources conflict.
- Sophon-Realtime v2 is reported at 97.1 against GPT-Realtime-2 High at 96.6 by one secondary source, and at 97.6 by another — [aiweekly](https://aiweekly.co/alerts/sophon-realtime-v2-anchor-producer-split-hits-971-audio); [rits.shanghai.nyu.edu](https://rits.shanghai.nyu.edu/ai/sophon-realtime-v2-tries-to-think-while-it-talks/). Primary paper: [arXiv 2612.12517](https://arxiv.org/pdf/2612.12517).

**Newer 2025–2026 turn-taking benchmarks** found but not read:
- FD-Bench — [arXiv 2507.19040](https://arxiv.org/pdf/2507.19040)
- TurnBench — [HF papers 2608.25218](https://huggingface.co/papers/2608.25218.md)
- "Neither Silence nor Overlap Is Failure", an intent-conditioned turn-taking evaluation — [arXiv 2609.27372](https://arxiv.org/pdf/2609.27372)

**MMAU and MMSU** appear as standard columns in model cards:
- MMAU in MiniCPM-o 4.5's table
- MMSU inside VoiceBench

([MiniCPM-o 4.5 card](https://huggingface.co/openbmb/MiniCPM-o-4_5); [VoiceBench](https://github.com/MatthewCYM/VoiceBench))

### Inferences
- A competitive scorecard needs three layers:
  1. dynamics: FDB v1 and v1.5, optionally v2
  2. content quality: VoiceBench, Big Bench Audio, URO-Bench
  3. speech output: Seed-TTS WER/CER and SIM, UTMOS
- Big Bench Audio matters commercially because Artificial Analysis publishes it next to price and latency.

### Gaps
- Definitions and results for VocalBench, SOVA-Bench, InstructTTSEval, MMAU v05 and MMSU were not retrieved.
- The VoiceBench leaderboard numbers were not retrieved (the leaderboard site was not fetched).
- The URO-Bench scoring method is not in the abstract.

## What open models report

### Takeaway
Reporting splits into two camps:
- **Turn-based omni models** (MiniCPM-o 4.5, Qwen3-Omni, Kimi-Audio) report ASR, speech QA, MMAU, VoiceBench AlpacaEval and Seed-TTS metrics. They report no full-duplex dynamics; MiniCPM-o 4.5's only duplex table is vision duplex.
- **Native full-duplex models** report FDB v1: PersonaPlex reports all ten cells, and Nemotron VoiceChat and Sophon report partial or aggregate scores. Haru reports no benchmarks at all.

### Cited Findings

**MiniCPM-o 4.5 card, audio results** ([MiniCPM-o 4.5](https://huggingface.co/openbmb/MiniCPM-o-4_5); * marks scores the authors evaluated themselves)

| Model | LibriSpeech clean/other WER | MMAU | VoiceBench AlpacaEval | Speech TriviaQA | Speech WebQ | Speech CMMLU |
|---|---|---|---|---|---|---|
| MiniCPM-o 4.5 | 1.4 / 2.8 | 76.9 | 4.8 | 75.5 | 70.2 | 59.2 |
| Qwen3-Omni-30B-A3B | 1.2 / 2.5 | 77.5 | 4.7 | 62.9* | 74.9* | 47.8* |
| Kimi-Audio | 1.3 / 2.4 | 68.4* | 4.5 | 41.9* | 46.4* | 67.0* |

**MiniCPM-o 4.5 card, TTS results** ([MiniCPM-o 4.5](https://huggingface.co/openbmb/MiniCPM-o-4_5))

| Model | Seed-TTS zh CER / SIM-o | Seed-TTS en WER / SIM-o | LongTTS en WER | LongTTS zh CER |
|---|---|---|---|---|
| MiniCPM-o 4.5 | 0.86% / 74.5 | 2.38% / 64.9 | 3.37% | 6.58% |
| Qwen3-Omni | 1.41% | 3.39% | 17.33% | 18.99% |
| CosyVoice2 | 1.45% / 74.8 | 2.57% / 65.2 | 14.80% | 5.27% |

**MiniCPM-o 4.5 card, other results** ([MiniCPM-o 4.5](https://huggingface.co/openbmb/MiniCPM-o-4_5))
- Efficiency:

  | Model | Format | Decoding speed (tok/s) | Time to first token (s) | GPU memory (GB) |
  |---|---|---|---|---|
  | MiniCPM-o 4.5 | bf16 | 154.3 | 0.6 | 19.0 |
  | MiniCPM-o 4.5 | int4 | 212.3 | 0.6 | 11.0 |
  | Qwen3-Omni | bf16 | OOM | OOM | OOM |
  | Qwen3-Omni | int4 | 147.8 | 1.0 | 20.3 |

- Its only duplex table is vision: LiveSports-3K-CC win rate against GPT-4o of 54.4.

**PersonaPlex** ([model card](https://huggingface.co/nvidia/personaplex-7b-v1))
- Reports the full FDB v1 row above plus SSIM.
- Service-Duplex-Bench is listed as "to be released soon".
- Task-adherence comparisons appear only as charts.

**Nemotron VoiceChat**
- Reports FDB v1 smooth turn-taking TOR 0.82, latency 448 ms, interruption TOR 1; FDB v3 pass@1 33%; and Big Bench Audio — [NGC](https://catalog.ngc.nvidia.com/orgs/nim/nvidia/models/nemotron-labs-voicechat); [Artificial Analysis](https://artificialanalysis.ai/articles/nemotron-3-voicechat-leader-speech-pareto), both via search summary.
- The parameter count is given as 11B in one source and 12B in another.
- Paper: [arXiv 2609.21967](https://arxiv.org/pdf/2609.21967), not read.

**Haru-4B** ([Haru README](https://raw.githubusercontent.com/higurashi-ai/Haru/main/README.md))
- Reports no evaluation benchmarks.
- Specs: native full duplex at 7.5 Hz (133 ms frames), 24 kHz audio at 3,200 samples per latent, 9 languages, about 12 GB GPU memory for Haru-4B.
- The codec takes about 0.7 ms per frame with Triton kernels.
- A sibling model, Haru-122B-A10B-Preview, also exists.

**Sophon-Realtime** (secondary sources only)

| Version | Reported claims | Source |
|---|---|---|
| v1 | VoiceBench 82.8; Big Bench Audio 81.8% | [explainx](https://explainx.ai/blog/sophon-realtime-v1-open-full-duplex-voice-vllm-2026) |
| 4B | FDB score 96.3 against GPT-Realtime 96.0; Flash build 0.21 s first audio on a 24 GB GPU | [alphasignal](https://alphasignal.ai/news/adventists-ai-s-sophon-realtime-4b-brings-full-duplex-voice-to-a-single-gpu?lid=BPWUeHwZv0ZRhHz9) |
| v2 | FDB v1.0 84.3 → 98.2; mid-answer retractions 11.6% → 2.2% | [aiweekly](https://aiweekly.co/alerts/sophon-realtime-v2-anchor-producer-split-hits-971-audio); [arXiv 2612.12517](https://arxiv.org/pdf/2612.12517) |

- How a single "FDB score" out of 100 is computed is not specified.

**Moshi and Freeze-Omni**
- Their dynamics numbers come from the FDB papers (tables above) rather than their own cards — [FDB v1](https://arxiv.org/html/2503.04721v3); [FDB v1.5](https://arxiv.org/html/2507.23159)

### Inferences
- No turn-based omni model publishes FDB numbers. If Semafore serves Qwen3-Omni or MiniCPM-o in duplex mode, running FDB v1 and v1.5 would produce numbers nobody else has published.
- Single-number "FDB scores" (Sophon's 96.3 and 98.2, Artificial Analysis's 77.8% and 91.0%) are not defined in the FDB papers. Do not compare them against per-metric tables without the formula.

### Gaps
- The Qwen3-Omni technical report itself was not read; its own VoiceBench and MMAU numbers are known only through the MiniCPM card.
- The Step-Audio (2 mini), Kimi-Audio, GLM-4-Voice and Freeze-Omni technical-report tables were not retrieved in this pass.
- The Nemotron VoiceChat and Sophon primary pages were not opened.

## Serving-engine metrics (vLLM-Omni, SGLang-Omni)

### Takeaway
The vLLM-Omni duplex blog of 2026-11-26 publishes four headline metrics: audio RTF, time to first audio, time from audio commit to first audio packet, and per-component kernel times. It does not publish sessions per GPU or Full-Duplex-Bench quality.

### Cited Findings
All findings in this section are from the [vLLM-Omni duplex blog](https://vllm.ai/blog/2026-11-26-vllm-omni-unified-duplex) unless another source is named.

**Definitions and benchmark sources**
- RTF = (time from request submission to the last audio packet) ÷ (duration of the generated speech).
- Benchmark config: `tests/dfx/perf/tests/test_minicpmo_4_5.json`. Client timing: `vllm_omni/benchmarks/patch/patch.py`. Related PRs: #8430, #8443, #9159, #9872, #10288.

**MiniCPM-o 4.5 on one H100** (Seed-TTS workload, nightly builds from Sep 1 to Nov 20)

| Metric | Start | End |
|---|---|---|
| Mean RTF, 1 request | 0.341 | 0.065 |
| Mean RTF, 8 concurrent | 1.540 | 0.150 |
| Time to first audio, 8 concurrent | 4.14 s | 324 ms |
| Median audio commit to first audio packet, 8 sessions | 245.8 ms | 121.2 ms |

From Nov 12 the client timed only packets that carry audio.

**Other configurations**
- L20X, 32 concurrent, 16 Talker frames per step: RTF 0.655 → 0.323, and p95 time to first audio 2,253 ms → 790 ms.
- Solver-step sweep (L20X, 8 concurrent):
  - 10 steps: RTF 0.2746, WER 2.32%
  - 5 steps: RTF 0.2008, WER 2.22%

  The WER check used 1,088 utterances.
- Code2Wav, batch of 8: 183 ms → 73 ms.

**Model frame cadences**
- MiniCPM Thinker: `chunk_period_ms=1000`
- Haru: 133 ms frames
- PersonaPlex and Nemotron VoiceChat: 80 ms steps

**Engine release history** ([search summary of vLLM-Omni releases](https://github.com/vllm-project/vllm-omni/releases); exact release dates were not verified)

| Release | Duplex change |
|---|---|
| 0.26.0 | Experimental full-duplex runtime for MiniCPM-o 4.5 |
| 0.27.0rc1 | Added PersonaPlex |
| 0.30.0 | Engine-owned sessions for unified duplex |

### Inferences
- To compete on the same axes, Semafore should report, at stated concurrency and GPU type:
  - RTF, using the vLLM definition
  - TTFA, as p50 and p95
  - audio commit to first packet
  - a quality guard such as Seed-TTS WER
- Sessions per GPU at a latency SLO is an open gap that vLLM does not publish, and Semafore could own it.

### Gaps
- SGLang-Omni publications were not retrieved in this pass.
- Sessions-per-GPU figures for any open engine were not found.

## End-of-turn detection: how latency and accuracy are measured

### Takeaway
The emerging standard is LiveKit's eot-bench: latency (how long after the user stops speaking the turn is ended) measured at a fixed false-interruption budget of 5% or 10%. Pipecat smart-turn publishes only inference latency and model size.

### Cited Findings

**LiveKit eot-bench** ([LiveKit turn detector v1.1 post](https://livekit.com/blog/turn-detector-v1-1))
- **Latency:** how long the model waits after the user stops speaking before it ends the turn.
- **Cut-off budget:** caps the false-interruption rate at 5% or 10%. The post gives no formula for the rate.
- **Datasets:**
  - original English set: 400 turns
  - short turns: 1,088
  - non-native English: 800
  - all English: 2,288
  - 13 other languages: up to 400 turns each

  Repo: https://github.com/livekit/eot-bench. Data: https://huggingface.co/datasets/livekit/eot-bench-data. Leaderboard: https://livekit.com/benchmarks/eot-bench.

**LiveKit v1.1 results, latency in ms** ([LiveKit v1.1 post](https://livekit.com/blog/turn-detector-v1-1))

| Eval set | v1.1 | v1 | v1.1-mini | v1-mini |
|---|---|---|---|---|
| All English, 5% budget | 810 | 996 | 1,124 | 1,352 |
| All English, 10% budget | 414 | 632 | 738 | 922 |
| Multilingual mean, 5% budget | 521 | 631 | 715 | 867 |
| Multilingual mean, 10% budget | 329 | 406 | 492 | 629 |

- The older multilingual plugin ran at about 50–160 ms of inference per turn — [LiveKit docs](https://docs.livekit.io/agents/build/turns/turn-detector/), via search summary.

**Pipecat Smart Turn v3.2** ([smart-turn repo](https://github.com/pipecat-ai/smart-turn))
- About 8M parameters: 8 MB as int8 for CPU, 32 MB as fp32 for GPU.
- Input: up to 8 s of 16 kHz audio. 23 languages.
- Inference takes "as little as 10ms on some CPUs, under 100ms on most cloud instances", and about 65 ms on a Pipecat Cloud 1x instance.
- The GPU fp32 version is about 1% more accurate.
- Test set: `pipecat-ai/smart-turn-data-v3.2-test`. No accuracy metric definition appears on the repo page.

**Deepgram** published an independent method for evaluating end-of-turn models — [Deepgram blog](https://deepgram.com/learn/evaluating-end-of-turn-detection-models), not read.

### Inferences
- For full-duplex models, end-of-turn quality is already captured by FDB pause handling (TOR, lower is better) and smooth turn-taking latency.
- For cascaded or turn-based serving, Semafore should report latency at a 5% or 10% false-cutoff budget on eot-bench, so its numbers line up with LiveKit's leaderboard.

### Gaps
- Per-language accuracy for smart-turn and LiveKit was not retrieved.
- No published OpenAI semantic-VAD latency or accuracy benchmark was found.
- Deepgram's methodology and Flux numbers were not read.
