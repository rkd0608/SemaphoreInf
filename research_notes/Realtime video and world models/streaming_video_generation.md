# Open-weight realtime and streaming video generation models (as of 2026-12-18)

All Hugging Face (HF) and GitHub figures were fetched on **2026-12-18**. HF figures come from `https://huggingface.co/api/models/<id>` (`downloads` = last 30 days, `downloadsAllTime`, `likes`). GitHub stars come from `gh api repos/<owner>/<repo>`. **A 30-day download count of 0 on HF means the Hub is not counting downloads for that repo**, which happens when it has no standard config file it can count (for example MAGI-1 and LongLive). It does not mean nobody uses the model. Likes and stars are the usable popularity signal for those repos.

Licence classes used below: **commercial** (permissive, e.g. Apache/MIT); **commercial_conditions** (commercial use allowed, with revenue thresholds, attribution or territory limits); **needs_agreement** (a separate deal is needed for this use); **non_commercial**.

## 1. Which open-weight models matter now for streaming / realtime video, and how do they compare?

### Takeaway
The open frontier in December 2026 splits into three tiers:

1. **True frame- or chunk-streaming causal models** that hit realtime on one GPU at 480p–720p:
   - Self-Forcing family: Self-Forcing, CausVid, Rolling Forcing, Krea Realtime 14B
   - NVIDIA LongLive 1.0/2.0
   - Apple FastFrames
   - StreamDiT (paper only)
2. **A new 2026 class of large realtime 1080p systems**: Vidu S3 (Shengshu, a 130B+ MoE streaming 1080p on multi-GPU), plus Vidu S1/S2.
3. **High-quality but offline few-step models** that run "faster than real time" in batch, not as a stream: MiniMax H3 and its distills, LTX-2.x, SANA-Video 2.5, HunyuanVideo 1.5, Wan 2.x plus TurboDiffusion.

Wan 2.1-1.3B/14B, under Apache 2.0, is the base for almost every streaming distill.

### Cited Findings

**Summary table** (details and citations in the per-model entries below)

| Model | Dev / date | Licence class | Streaming? | Best measured speed (hardware) | HF 30-day dl / likes; GH stars |
|---|---|---|---|---|---|
| Self-Forcing (Wan2.1-1.3B) | Huang et al. / Jun 2025 | commercial (Apache-2.0 weights) | chunk-causal, KV cache | 17 FPS, sub-second latency (1×H100) | 33,047 / 131; 3,581★ |
| CausVid (Wan-based 1.3B) | MIT/Adobe / Dec 2024 (weights Mar 2025) | non_commercial (CC-BY-NC-4.0) | chunk-causal | 9.4 FPS, 1.3 s first latency (H100) | n/c / 65; 1,460★ |
| Rolling Forcing (1.3B) | TencentARC / Sep 2025 | commercial (MIT on HF) | rolling window + attention sink | 16 FPS (1 GPU); multi-minute | n/c / 17; 469★ |
| LongLive-1.3B | NVIDIA / Sep 2025 | conflicting: README says Apache-2.0 since 2025-11-01, HF metadata says CC-BY-NC-SA-4.0 | frame-sink causal, KV re-cache for prompt switches | 20.7 FPS (1×H100), 24.8 FPS FP8 | n/c / 49; 2,983★ (whole LongLive family) |
| LongLive-2.0-5B (Wan2.2-TI2V-5B) | NVIDIA / May 2026 | NVIDIA Open Model License (class not verified) | causal, multi-shot sink, SP inference | 24.8 FPS BF16 → 45.7 FPS NVFP4 2-step (1×GB200), 720p | n/c / 31 |
| Krea Realtime 14B (Wan2.1-14B) | Krea / Oct 2025 | weights Apache-2.0 per HF; repo code CC-BY-NC-SA-4.0 | Self-Forcing AR, streaming V2V | 11 FPS, 4 steps (1×B200); ~1 s TTFF | 9,726 / 315; 605★ |
| FastFrames-S 1.3B / -L 14B | Apple / Nov 2026 | non_commercial (Apple AMLR weights) | frame-wise AR, 2-step | 36 ms/frame (28 RPS) on 1×B200; 14B 45 ms on 8×B200, 480p | n/c / 94 and 449 |
| Vidu S3 (Avatar / Editing, Pro MoE 133B/24B active; Mini 19B/12.8B) | Shengshu / Dec 2026 | commercial_conditions (US$1M revenue cap, attribution) | block-causal chunk streaming, H.264 out | "real-time 1080p on consumer GPUs"; bundled config 8 GPUs ≥32 GB | n/c / 854 |
| MAGI-1 4.5B/24B, MAGI-1.1 24B | Sand AI / Apr 2025; 1.1 Jun 2026 | commercial (Apache-2.0) | chunk-AR (natively streamable) | 24B needs 8×H100 (4×H100 for distill+FP8); 4.5B fits 1×4090 | n/c / 616; 3,842★ |
| SkyReels-V2 DF 1.3B/14B | Skywork / Apr 2025 | commercial_conditions (Skywork Community License) | diffusion forcing, infinite length, async | not realtime; 14.7 GB (1.3B) / 43–51 GB (14B) peak at 540P | 1,147 / 33 (DF-14B-720P); 7,879★ |
| StreamDiT-4B | Meta et al. / Jul 2025 | no weights found | streaming | 16 FPS, 512p, 1×H100 | — |
| StreamDiffusionV2 (system, no new weights) | UC Berkeley et al. / Nov 2025 | commercial (Apache-2.0 code) | streaming V2V | 58.28 FPS (14B) / 64.52 FPS (1.3B) on 4×H100; TTFF <0.5 s | 609★ |
| MiniMax H3 (33B, audio+video) | MiniMax / Jul 2026 | commercial_conditions (US$20M revenue cap, attribution) | no (offline 4–15 s clips) | base 50 steps = 129 s per 5 s clip; distills FastH3 / pi-H3 / DWD 3–8 steps | Comfy-Org repack 35.3M / 2,833; official 6.54M / 7,462 |
| LTX-2.5 (22B, audio+video) | Lightricks / Jul 2026 | commercial_conditions (free under US$10M revenue) | no (offline; distilled 8-step) | — (see Gaps) | 3,367,235 / 16,234; LTX-2 repo 10,713★ |
| SANA-Video 2.5 (16B: 14B video + 2B audio) | NVIDIA / Nov–Dec 2026 | commercial (Apache-2.0) | no (offline, few-step) | 5 s clip in 1.4–2.6 s on 1×GB200 at 1344×768 | n/c / 62; Sana repo 10,046★ |
| HunyuanVideo 1.5 (8.3B) | Tencent / Nov 2025 | commercial_conditions (not licensed in EU/UK/South Korea) | no | step-distilled 480p I2V: −75% end-to-end on RTX 4090 | 1,911 / 680; 4,636★ |
| TurboDiffusion (Wan2.1/2.2 accel.) | Tsinghua thu-ml / Dec 2025 | commercial (Apache-2.0) | no | 100–200× end-to-end speedup, 1×RTX 5090 | n/c / 25; 3,876★ |
| FramePack (HunyuanVideo-based) | lllyasviel / Apr 2025 | code Apache-2.0; weights have no HF licence and derive from HunyuanVideo (Tencent licence) | next-frame-section packing (progressive) | not realtime | 354,187 / 135; 17,487★ |
| Open-Sora 2.0 (11B) | HPC-AI Tech / Mar 2025 | commercial (Apache-2.0) | no | — | 6,781 / 193; 29,998★ |

("n/c" = HF reports 0, i.e. downloads not counted.)

#### Self-Forcing (and Self-Forcing++)
- **What it is.** Trains AR video diffusion by simulating inference (an AR rollout with a KV cache) during training. It claims "real-time, streaming video generation on a single RTX 4090", needs a GPU with ≥24 GB (4090, A100 and H100 tested), and 64 GB RAM. — [GitHub README](https://github.com/guandeh17/Self-Forcing)
- **Speed.** 17 FPS with sub-second latency on a single H100. All speed tests were on 1×H100. It claims visual quality slightly better than Wan2.1/SkyReels-V2 at about 150× lower latency. — [arXiv 2506.08009](https://arxiv.org/html/2506.08009)
- **Training cost.** DMD training converges in about 1.5 h on 64 H100s. — [arXiv 2506.08009](https://arxiv.org/html/2506.08009)
- **Popularity.** HF `gdhe17/Self-Forcing`: Apache-2.0, 33,047 downloads in 30 days (247,232 all time), 131 likes, created 2025-06-09. GitHub: 3,581★, last push 2025-09-12. — [HF API](https://huggingface.co/api/models/gdhe17/Self-Forcing), [GitHub](https://github.com/guandeh17/Self-Forcing)
- **Quality.** In the Rolling Forcing paper's VBench quality table, Self Forcing scores 81.39, CausVid 80.89 and Rolling Forcing 84.08 (30 s videos, 16 fps). — [arXiv 2509.25161](https://arxiv.org/html/2509.25161)
- **Self-Forcing++.** The repo `justincui03/Self-Forcing-Plus-Plus` has 274★, was created 2025-10-03, last pushed 2025-10-13, and has no licence file. No HF weights were found. — [GitHub](https://github.com/justincui03/Self-Forcing-Plus-Plus)

#### CausVid
- **Method and speed.** DMD distills a 50-step model into 4 steps. Initial latency is 1.3 s, then about 9.4 FPS streaming with a KV cache. For comparison, the bidirectional teacher takes 219 s for 128 frames. Timings are on H100. — [arXiv 2412.07772](https://arxiv.org/html/2412.07772)
- **Quality and length.** VBench-Long total 84.27. It shows videos longer than 10 minutes; a 14-minute example has "slight overexposure". — [arXiv 2412.07772](https://arxiv.org/html/2412.07772)
- **Licence and popularity.** HF `tianweiy/CausVid`: CC-BY-NC-4.0, 65 likes. GitHub: 1,460★. — [HF API](https://huggingface.co/api/models/tianweiy/CausVid), [GitHub](https://github.com/tianweiy/CausVid)

#### Rolling Forcing
- **Speed and length.** Realtime streaming T2V at 16 FPS on one GPU, multi-minute videos, with an attention sink for long-term memory. — [GitHub README](https://github.com/TencentARC/RollingForcing)
- **Base, drift and trade-off.** Built on Wan2.1-T2V-1.3B. It keeps quality over 2+ minutes where baselines degrade (colour shift, artifacts). The authors note the rolling window "may increase latency in interactive applications" because future frames are partly pre-generated. — [arXiv 2509.25161](https://arxiv.org/html/2509.25161)
- **Licence and popularity.** HF: MIT, 17 likes. GitHub: 469★ (licence NOASSERTION). — [HF API](https://huggingface.co/api/models/TencentARC/RollingForcing), [GitHub](https://github.com/TencentARC/RollingForcing)

#### LongLive (NVIDIA) 1.0 and 2.0
- **LongLive 1.0 speed and training.** 20.7 FPS on a single H100, 24.8 FPS with FP8. Extends a short-clip model to minute-long generation in 32 H100 GPU-days. — [LongLive1.0 README](https://github.com/NVlabs/LongLive/tree/main/LongLive1.0)
- **LongLive 1.0 licence (conflict).** The README says the licence "has been changed from CC-BY-NC-SA 4.0 to **Apache 2.0**" (2025-11-01). The HF repo metadata still reads cc-by-nc-sa-4.0. — [LongLive1.0 README](https://github.com/NVlabs/LongLive/tree/main/LongLive1.0); [HF API](https://huggingface.co/api/models/Efficient-Large-Model/LongLive-1.3B)
- **LongLive 1.0 features.** Accepted at ICLR 2026. On 2026-01-11 it gained KV-cache relative RoPE for "infinite long videos". On 2026-04-12 it gained TriAttention KV compression (50% KV reduction). — [LongLive README](https://github.com/NVlabs/LongLive)
- **LongLive 2.0 (released 2026-05-13).** An NVFP4 parallel infrastructure for training, distillation and inference, with sequence-parallel inference. — [LongLive2.0 README](https://github.com/NVlabs/LongLive/tree/main/LongLive2.0)
- **LongLive 2.0 FPS and VBench** (FPS excludes VAE decode; 2.0 rows measured on 1×GB200):

  | Model | FPS | VBench |
  |---|---|---|
  | LongLive-1.3B | 20.7 | 84.87 |
  | 2.0-5B | 24.8 | 85.06 |
  | 2.0-5B NVFP4 4-step | 29.7 | 84.51 |
  | 2.0-5B NVFP4 2-step | 45.7 | 83.14 |

  — [LongLive2.0 README](https://github.com/NVlabs/LongLive/tree/main/LongLive2.0)
- **LongLive 2.0 end-to-end and memory.** For a 64 s video, BF16 takes 112.9 s end-to-end with 36.4 GB peak memory. The 2-step NVFP4 version with NVFP4 KV and async decoding takes 36.3 s with 19.4 GB, i.e. faster than playback. The paper calls this "real-time 720p". — [arXiv 2605.18739](https://arxiv.org/html/2605.18739)
- **LongLive 2.0 weights.** HF `LongLive-2.0-5B` is under the NVIDIA Open Model License, 31 likes, created 2026-05-17. — [HF API](https://huggingface.co/api/models/Efficient-Large-Model/LongLive-2.0-5B)
- **Ecosystem.** Agentic LongLive (2026-11-24) adds an LLM memory agent and runs on both LongLive-2.0 and MiniMax-H3 generators. LongSANA combines SANA-Video with LongLive. GitHub: 2,983★, last push 2026-12-16. — [LongLive README](https://github.com/NVlabs/LongLive)

#### Krea Realtime 14B
- **What it is and speed.** Distilled from Wan 2.1 14B with Self-Forcing. 11 fps T2V with 4 steps on a single B200. About 1 s to first frame. Prompts can change mid-generation, and it does streaming video-to-video via `video_stream`. Diffusers Modular Pipelines support is available. For H100, Krea recommends torch.compile + SageAttention + FP8 (torchao). — [HF model card](https://huggingface.co/krea/krea-realtime-video)
- **Resources.** 40 GB+ VRAM recommended. KV cache "up to 25GB per GPU". About 30 GB of checkpoints. Ships a WebSocket streaming server. — [GitHub README](https://github.com/krea-ai/realtime-video)
- **Licence (conflict).** HF metadata says weights are apache-2.0, but the GitHub inference code is CC-BY-NC-SA-4.0. A host would need to reimplement or license the serving code. — [HF API](https://huggingface.co/api/models/krea/krea-realtime-video); [GitHub](https://github.com/krea-ai/realtime-video)
- **Popularity.** 9,726 downloads in 30 days (63,133 all time), 315 likes. GitHub: 605★. — [HF API](https://huggingface.co/api/models/krea/krea-realtime-video)

#### Apple FastFrames (new, Nov 2026)
- **Speed.** The 1.3B model runs at 36 ms per frame (28 responses/s) on a single B200 at 832×480. The 14B model runs at 45 ms per frame (22 RPS) on an 8×B200 node. The paper argues that per-frame latency below 50 ms, not throughput FPS, is the right realtime metric. — [arXiv 2611.23226](https://arxiv.org/html/2611.23226)
- **How it gets there.** It swaps the VAE decoder for a ConvNeXt pixel head (147× faster decode) and adds a lightweight KV-refinement network. The baseline Causal Forcing++ pipeline takes 271.8 ms per step. — [arXiv 2611.23226](https://arxiv.org/html/2611.23226)
- **Lineage and licence.** FastFrames-S builds on Causal Forcing++. FastFrames-L is distilled from Wan2.1-14B. Weights are under Apple AMLR, a research licence, so non_commercial. Code is under the Apple Sample Code License. The bundled LingBot-World v2 is CC-BY-NC-SA-4.0. HF likes: 449 (L), 94 (S). — [HF card](https://huggingface.co/apple/FastFrames-L), [GitHub](https://github.com/apple-aiml-research/ml-fastframes)

#### Vidu S3 (Shengshu / GensPI, Dec 2026)
- **What it is.** Two realtime models: Avatar (interactive character with lip sync) and Editing (live camera-feed V2V). Both "stream 1080p video on multiple consumer GPUs".
- **Checkpoints:**
  - Avatar Pro: MoE, 133B total / 24B active, W4A8
  - Avatar Mini: dense 19B, INT8
  - Editing Pro: MoE, 125B total / 16B active
  - Editing Mini: dense 12.8B
  - Shared refiners: 13B / 6B INT8

  — [HF card](https://huggingface.co/GensPI/Vidu-S3)
- **Architecture and serving tricks.** Block-causal attention gives chunk-by-chunk streaming. Realtime 1080p with the 130B+ MoE comes from efficient attention, linear-layer quantization, kernel fusion and multi-GPU parallelism. — [arXiv 2612.05429](https://arxiv.org/html/2612.05429)
- **Stack.** Bundled configs use 8 NVIDIA GPUs (≥32 GB each recommended), with a 4-GPU option and 70–150 GB of disk. Components: S3-Engine (an H.264 streaming engine), S3-Director and S3-Studio. Requires PyTorch 2.11 / CUDA 13.0 and SageAttention / FlashAttention. — [GitHub README](https://github.com/shengshu-ai/Vidu-S3)
- **Licence.** Commercial use is allowed. Licensees with more than US$1,000,000 in annual revenue from Vidu-powered products must notify Shengshu and get separate written authorization. Commercial products must prominently display "Vidu S3". There are flow-down obligations for resellers. — [Vidu S3 licence](https://huggingface.co/GensPI/Vidu-S3/blob/main/LICENSE)
- **Gating and popularity.** The card says to "sign in ... with an account that can access Vidu S3", while HF reports gated=False. 854 likes; created 2026-12-02. — [HF API](https://huggingface.co/api/models/GensPI/Vidu-S3)

#### MAGI-1 / MAGI-1.1 (Sand AI)
- **Architecture.** Chunk-autoregressive with monotonically increasing per-chunk noise, so it "naturally supports streaming generation". — [GitHub README](https://github.com/SandAI-org/MAGI-1)
- **Hardware.**
  - 24B (base or distill): 8×H100/H800.
  - 24B distill+FP8: 4×H100 or 8×RTX 4090 (pp=2, cp=4).
  - 4.5B: 1×RTX 4090 (≥24 GB), or ≥12 GB with window_size=1.

  MagiAttention is recommended on Hopper. MAGI-1.1 24B weights were released 2026-06-17. Apache-2.0. ComfyUI nodes exist. — [GitHub README](https://github.com/SandAI-org/MAGI-1)
- **Popularity.** 616 HF likes; GitHub 3,842★. — [HF API](https://huggingface.co/api/models/sand-ai/MAGI-1)
- **MAGI-2 is not open.** It ranks #11 on the AA T2V board (Elo 1149) but has no HF badge, so treat it as closed. — [AA T2V leaderboard](https://artificialanalysis.ai/video/leaderboard/text-to-video)

#### SkyReels-V2 (diffusion forcing)
- **What it is.** Billed as the first open AR diffusion-forcing model, for infinite-length T2V/I2V with synchronous or asynchronous (`--ar_step 5`) inference. Multi-GPU uses xDiT USP (sequence parallel). — [GitHub README](https://github.com/SkyworkAI/SkyReels-V2)
- **Memory.** At 540P, peak VRAM is about 14.7 GB for the 1.3B model and 43.4–51.2 GB for the 14B. — [GitHub README](https://github.com/SkyworkAI/SkyReels-V2)
- **Successors.** SkyReels-V3 weights were released 2026-01-29. SkyReels V4 (Mar 2026) is on the AA board at Elo 1133 without an HF badge. — [GitHub README](https://github.com/SkyworkAI/SkyReels-V2); [AA T2V](https://artificialanalysis.ai/video/leaderboard/text-to-video)
- **Licence and popularity.** Skywork Community License, which "supports commercial use" subject to its terms. GitHub: 7,879★. — [HF LICENSE](https://huggingface.co/Skywork/SkyReels-V2-DF-14B-720P/blob/main/LICENSE)

#### StreamDiT
- **Speed.** A 4B model reaches 16 FPS at 512p on one H100 with chunk size 2 and 8 steps, no CFG. It was trained on 10 s clips, extends to 1 minute, and has a 5-minute demo. — [arXiv 2507.03745](https://arxiv.org/html/2507.03745)
- **Weights.** No public weights were found.

#### StreamDiffusionV2 (serving system)
- **What it is.** A training-free streaming system with an SLO-aware batching scheduler, adaptive sink / RoPE refresh, and pipeline parallelism across denoising steps.
- **Speed.** TTFF under 0.5 s. 58.28 FPS (14B) and 64.52 FPS (1.3B) on 4×H100 without TensorRT or quantization. With more denoising steps it still holds 31.62 FPS (14B) and 61.57 FPS (1.3B). — [arXiv 2511.07399](https://arxiv.org/html/2511.07399)
- **Licence and popularity.** GitHub: 609★, Apache-2.0. — [GitHub](https://github.com/chenfengxu714/StreamDiffusionV2)

#### Offline-but-fast high-quality open models (context for "near realtime" batch)
- **MiniMax H3.** Omni-modal audio+video, 4–15 s, 24 FPS, 768p default (2K via H3-Regenerate-2K), 32 kHz stereo. — [HF card](https://huggingface.co/MiniMaxAI/MiniMax-H3)
  - Licence: authorization needed above US$20M yearly revenue; must display "MiniMax H3" in commercial UIs. — [licence](https://huggingface.co/MiniMaxAI/MiniMax-H3/blob/main/LICENSE)
  - Popularity: official repo 6,541,954 downloads in 30 days and 7,462 likes; the Comfy-Org repack 35,330,393 and 2,833. — [HF API](https://huggingface.co/api/models/MiniMaxAI/MiniMax-H3), [HF API](https://huggingface.co/api/models/Comfy-Org/MiniMax-H3)
  - Speed: 33B parameters, 50 steps, 129 s per 5 s clip (as reported in the SANA-Video 2.5 card). — [SANA-Video 2.5 card](https://huggingface.co/Efficient-Large-Model/SANA-Video_2.5)
  - Distills: FastVideo FastH3 (8-step, V2 runs on RTX 5090/4090/PRO 6000) — [FastVideo README](https://github.com/hao-ai-lab/FastVideo); pi-H3 (343,756 downloads in 30 days) — [HF API](https://huggingface.co/api/models/Lakonik/pi-H3); DWD UltraFrame (3-step 1080p/2K adapter, 45.6 s for 5 s of 1080p on an RTX 5090; AGPL-3.0) — [HF card](https://huggingface.co/Relic-Studios/DWD-UltraFrame)
  - Arena: leads open-weight models on AA T2V at Elo 1161 (#7 overall). Hyperflow H3 (1156) and Pika H3 Flex (1119), both H3 derivatives, follow. — [AA T2V](https://artificialanalysis.ai/video/leaderboard/text-to-video)
- **LTX-2.5.**
  - Weights and popularity: 22B distilled transformer plus a Gemma-4-12B text encoder, video+audio VAEs and a ×2 latent upscaler. 3,367,235 downloads in 30 days, 16,234 likes, gated="auto". — [LTX-2 README](https://github.com/Lightricks/LTX-2), [HF API](https://huggingface.co/api/models/Lightricks/LTX-2.5)
  - Licence: the LTX-2.x Community License, with a commercial threshold at "annual revenues of at least $10,000,000". — [LICENSE-2_x](https://github.com/Lightricks/LTX-2/blob/main/LICENSE-2_x)
  - Arena: LTX-2.5 Fast 932 and Pro 931 on AA T2V (#38–39); LTX-2.3 Pro 877. — [AA T2V](https://artificialanalysis.ai/video/leaderboard/text-to-video)
  - LTX-2.3 (Mar 2026) distilled = 8 steps, CFG=1. — [HF card](https://huggingface.co/Lightricks/LTX-2.3)
  - Popularity of older versions: LTX-Video (2024) still gets 3,144,806 downloads in 30 days; LTX-2.3 gets 1,278,370. — [HF API](https://huggingface.co/api/models/Lightricks/LTX-Video)
- **SANA-Video 2.5.**
  - Specs: 16B (14B hybrid linear/softmax video stream + 2B audio), 1344×768, 24 FPS, 5/10/15 s, 4- or 8-step few-step model, Apache-2.0.
  - Speed on one GB200: a 5 s clip takes 5.0 s (8 steps, BF16) down to 1.4 s (4 steps, MXFP8 + tiny VAE); a 15 s clip takes 4.7–14.7 s.
  - VBench: 85.50 for the 40-step base.

  — [HF card](https://huggingface.co/Efficient-Large-Model/SANA-Video_2.5)
- **HunyuanVideo 1.5.** 8.3B, 14 GB minimum with offload. The 480p I2V step-distilled model (8–12 steps) cuts end-to-end time by 75% on an RTX 4090. Supported in Diffusers, ComfyUI and LightX2V. — [GitHub README](https://github.com/Tencent-Hunyuan/HunyuanVideo-1.5)
  - Licence: does not apply in the EU, UK or South Korea. — [LICENSE](https://huggingface.co/tencent/HunyuanVideo-1.5/blob/main/LICENSE)
- **TurboDiffusion.** 100–200× end-to-end speedup on a single RTX 5090 via SageAttention + SLA sparse-linear attention + rCM step distillation. Checkpoints for Wan2.1-1.3B/14B and Wan2.2-I2V-A14B; quantized checkpoints for 4090/5090. — [GitHub README](https://github.com/thu-ml/TurboDiffusion)
- **Wan base models** (all Apache-2.0):

  | Model | 30-day downloads | Likes |
  |---|---|---|
  | Wan2.1-T2V-1.3B | 105,909 | 718 |
  | Wan2.1-T2V-14B | 202,272 | 1,607 |
  | Wan2.2-TI2V-5B | 21,197 | 1,232 |

  GitHub: Wan2.1 17,745★, Wan2.2 20,257★. — [HF API](https://huggingface.co/api/models/Wan-AI/Wan2.1-T2V-14B)
  - **Wan 3.0 is closed.** It sits on AA at Elo 1169 with API pricing ($12/min) and no HF badge. The `wanvideo/wan-3-0-video` HF page has no weights or licence and points to a third-party site; treat it as not open. — [AA T2V](https://artificialanalysis.ai/video/leaderboard/text-to-video), [HF page](https://huggingface.co/wanvideo/wan-3-0-video)
- **FramePack.** `FramePackI2V_HY` gets 354,187 downloads in 30 days, 135 likes, with no licence in its HF metadata. GitHub: 17,487★ (Apache-2.0 code). — [HF API](https://huggingface.co/api/models/lllyasviel/FramePackI2V_HY)
- **Open-Sora v2.** Apache-2.0, 6,781 downloads in 30 days, 193 likes; GitHub 29,998★. — [HF API](https://huggingface.co/api/models/hpcai-tech/Open-Sora-v2)
- **Other 2026 entries.**
  - PAN2 / FastPAN2 (IFM, Apache-2.0): a world model. FastPAN2 needs 8 NFE, VSA2 sparse attention and Blackwell (B200/GB200/B300). — [HF card](https://huggingface.co/IFM/FastPAN2)
  - MPEG Diffusion (Roblox, Apache-2.0): mixed-resolution Wan2.1 fine-tunes. — [HF card](https://huggingface.co/Roblox/mpeg-diffusion)

### Inferences
- For a realtime host, the open, commercially clean streaming core is: **Self-Forcing (Apache), Rolling Forcing (MIT), MAGI-1 (Apache), LongLive (Apache per README; reconfirm), plus Wan 2.x bases and LongLive-2.0's NVFP4 stack**.
- Krea 14B weights are Apache, but the serving code is NC. CausVid, FastFrames and LingBot are non-commercial.
- Vidu S3 is the only open model shown doing streaming **1080p** interactive avatar/editing. Its US$1M revenue cap means Semafore would likely need a separate agreement once revenue scales.
- Throughput FPS figures are not comparable across papers. LongLive and Self-Forcing exclude VAE decode, and hardware differs (H100, B200, GB200). FastFrames' per-frame latency (36 ms on B200) is the strictest metric published.
- Blackwell (NVFP4 / MXFP8) gives LongLive-2.0, SANA-Video 2.5 and FastPAN2 large gains, so B200/GB200 is the implied target GPU for 720p+ realtime.

### Gaps
- No measured realtime FPS or TTFF was found for LTX-2.x, MiniMax H3 distills or HunyuanVideo 1.5 in a streaming setting. These are offline clip generators.
- The Vidu S3 paper gives no exact GPU model, FPS or TTFF numbers in the parsed HTML (it only says "consumer GPUs"). Section 3.3 may hold them; I could not extract a figure.
- Self-Forcing++ (minute-scale) numbers and weights were not verified. Seaweed APT2 (ByteDance) has no open weights; it is cited only as a comparison in the Rolling Forcing paper.
- Mochi: `genmo/mochi-1-preview` returned "not found" from the HF API, and `genmoai/mochi` returned 404 on GitHub. It may have been moved or renamed. Unverified.
- The NVIDIA Open Model License text (LongLive-2.0) was not fetched, so its commercial terms are unverified.
- HF reports 0 downloads for many research repos, so their usage cannot be compared by downloads.

## 2. Serving stack, GPU footprint and multi-GPU behaviour

### Takeaway
Streaming causal models still mostly ship with **custom research code**: Self-Forcing, LongLive, Rolling Forcing, FastFrames, Vidu S3-Engine and Krea's WebSocket server. Mainstream engines are catching up:

- **vLLM-Omni** supports Wan, LTX-2.x and SANA-Video, plus experimental causal world models (LingBot-World 2.0 causal-DMD, ABot-World, Cosmos3 causal).
- **SGLang-Diffusion** covers Wan, FastWan and LTX-2.x.
- **FastVideo** offers Self-Forcing causal distillation and realtime apps.
- **xDiT USP** sequence parallelism is used by SkyReels-V2.

Multi-GPU sequence parallelism helps the big models (MAGI-24B, FastFrames-L, Vidu Pro, StreamDiffusionV2). The causal models' short per-step sequences make communication relatively expensive.

### Cited Findings
- **vLLM-Omni supported models** (all marked ✅ unless noted):
  - `WanPipeline` (Wan2.1/2.2 T2V/TI2V)
  - `LTX2Pipeline` / distilled one- and two-stage pipelines for LTX-2, 2.3 and 2.5
  - `SanaVideoPipeline`
  - `LingBotWorldCausalDMDPipeline` (experimental)
  - `ABotWorldCausalPipeline` (experimental)
  - `Cosmos3NanoSimAutoPipeline` (causal rolling, experimental)

  No Self-Forcing, LongLive or Krea Realtime pipeline is listed. GitHub: 8,377★. — [vLLM-Omni supported_models.md](https://github.com/vllm-project/vllm-omni/blob/main/docs/models/supported_models.md)
- **SGLang-Diffusion** lists "Wan, FastWan, ... Krea-2, Cosmos3, LTX-2/LTX-2.3/LTX..." Krea-2 here is Krea's image model, not Realtime 14B. Krea, Modal, fal and Tencent Hunyuan are listed adopters. — [SGLang multimodal_gen README](https://github.com/sgl-project/sglang/tree/main/python/sglang/multimodal_gen)
- **FastVideo** offers causal distillation via Self-Forcing and realtime apps (Dreamverse, Infinite Livestream), with day-0 PAN2 support (2026-11-10) and FastH3. GitHub: 4,897★. — [FastVideo README](https://github.com/hao-ai-lab/FastVideo)
- **Diffusers:**
  - Krea Realtime 14B: Modular Diffusers, including streaming V2V. — [Krea card](https://huggingface.co/krea/krea-realtime-video)
  - HunyuanVideo 1.5: Diffusers collection. — [HY1.5 README](https://github.com/Tencent-Hunyuan/HunyuanVideo-1.5)
  - LTX-2.5: `Lightricks/LTX-2.5-Diffusers`, 51,275 downloads in 30 days. — [HF API](https://huggingface.co/api/models/Lightricks/LTX-2.5-Diffusers)
- **ComfyUI:**
  - MAGI-1 nodes (since 2025-05-30). — [MAGI README](https://github.com/SandAI-org/MAGI-1)
  - HunyuanVideo 1.5. — [HY1.5 README](https://github.com/Tencent-Hunyuan/HunyuanVideo-1.5)
  - MiniMax H3 Comfy-Org repack, the most downloaded. — [HF API](https://huggingface.co/api/models/Comfy-Org/MiniMax-H3)
- **xDiT USP** is used by SkyReels-V2 for multi-GPU. xDiT has 2,762★. — [SkyReels-V2 README](https://github.com/SkyworkAI/SkyReels-V2), [xDiT](https://github.com/xdit-project/xDiT)
- **LightX2V** integrates HunyuanVideo 1.5 and the Wan step/CFG distills; 3,103★. — [HY1.5 README](https://github.com/Tencent-Hunyuan/HunyuanVideo-1.5), [GitHub](https://github.com/ModelTC/LightX2V)
- **TensorRT.** StreamDiffusionV2's numbers are explicitly "without TensorRT or quantization". — [arXiv 2511.07399](https://arxiv.org/html/2511.07399)
- **Multi-GPU and the communication problem.** StreamDiffusionV2 measures that causal DiTs on short sequences (about 4 frames per step) make communication overhead "proportionally heavier". It uses pipeline orchestration across denoising steps instead. — [arXiv 2511.07399](https://arxiv.org/html/2511.07399)
- **LongLive-2.0** supports sequence-parallel inference and NVFP4 KV cache (19.4 GB peak memory for the 5B model). — [arXiv 2605.18739](https://arxiv.org/html/2605.18739)
- **FastFrames-L** needs 8×B200 for 45 ms per frame; FastFrames-S needs 1×B200. — [arXiv 2611.23226](https://arxiv.org/html/2611.23226)
- **GPU footprints:**
  - Self-Forcing: ≥24 GB. — [README](https://github.com/guandeh17/Self-Forcing)
  - Krea 14B: 40 GB+ plus up to 25 GB of KV per GPU. — [README](https://github.com/krea-ai/realtime-video)
  - MAGI-24B: 8×H100. — [README](https://github.com/SandAI-org/MAGI-1)
  - Vidu S3: 8×≥32 GB (or 4) GPUs. — [README](https://github.com/shengshu-ai/Vidu-S3)
- **Session length and drift:**
  - CausVid: 14-minute demo with slight overexposure. — [arXiv 2412.07772](https://arxiv.org/html/2412.07772)
  - Rolling Forcing: multi-minute with an attention sink. — [arXiv 2509.25161](https://arxiv.org/html/2509.25161)
  - LongLive: infinite length via relative-RoPE KV. — [README](https://github.com/NVlabs/LongLive)
  - SkyReels-V2 DF: "infinite-length". — [README](https://github.com/SkyworkAI/SkyReels-V2)
  - StreamDiT: 5-minute demo. — [arXiv 2507.03745](https://arxiv.org/html/2507.03745)

### Inferences
- A Semafore realtime video runtime would need its own session-stateful serving layer: per-session KV cache, a WebSocket/WebRTC frame stream and prompt-switch KV re-cache. Today only custom research servers (Krea, Vidu S3-Engine, StreamDiffusionV2) implement this. vLLM-Omni / SGLang cover offline clip generation, with causal support still experimental.
- KV cache per session (Krea: up to 25 GB/GPU; LongLive-2.0 NVFP4 KV: 19.4 GB total) limits concurrent sessions per GPU. Streaming video is roughly one session per GPU, unlike LLM batching. StreamDiffusionV2's SLO-aware batching is the main published counterexample.

### Gaps
- No public TensorRT or TensorRT-LLM builds were found for any causal streaming video model.
- No independent (third-party) benchmark compares these streaming models on the same hardware. All figures are self-reported.
- There is no arena (AA or otherwise) for realtime/streaming video quality. The AA boards rank offline clip models only.
