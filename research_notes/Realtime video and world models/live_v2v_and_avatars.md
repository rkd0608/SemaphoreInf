# Open-weight live video-to-video and realtime avatar / talking-head models (as of 2026-12-18)

Scope: open-weight models only. All popularity figures were fetched on **2026-12-18**: Hugging Face figures from `huggingface.co/api/models/<id>?expand[]=downloads&expand[]=likes` (downloads = HF's rolling ~30-day count), GitHub figures from `gh api repos/<owner>/<repo>` (stargazers_count). "HF dl30 = 0" shows up for many popular repos (MuseTalk, EchoMimic, Hunyuan, Ditto). The API returns `downloadsAllTime: 0` for them too, so **0 means "not counted by HF", not "unused"** (see Inferences). Licence class key: **commercial** = permissive (Apache/MIT) with no known tainting dependency; **commercial_conditions** = commercial allowed but with conditions (territory, MAU cap, use-restrictions, or a non-commercial sub-component such as InsightFace models that must be swapped out); **needs_agreement** = commercial use needs a separately negotiated licence; **non_commercial**.

## Group A: live video-to-video / stream restyling

### Takeaway
StreamDiffusionV2 (Apache-2.0, Wan2.1 1.3B/14B causal-DMD) is the strongest open, commercially usable live V2V engine. Its arXiv figures: first frame in 0.5 s, 64.52 FPS (1.3B) and 58.28 FPS (14B) on 4×H100, no TensorRT. 2026 added JD's JoyAI-Video-Edit (16B, Apache-2.0, 30 FPS 720p on one B200, but single session per process) plus LiveEdit and Helios. StreamV2V (UT Austin research licence), Daydream Scope (CC BY-NC-SA) and LongLive (CC BY-NC-SA weights) are not commercially usable as shipped.

### Cited Findings

**StreamDiffusion (v1, image-diffusion based, per-frame img2img)** (Cumulo-autumn et al.)
- Code licence Apache-2.0. GitHub 10,846 stars; last push 2024-12-04, so it looks stale upstream — [GitHub API cumulo-autumn/StreamDiffusion](https://github.com/cumulo-autumn/StreamDiffusion)
- Up to 91.07 FPS img2img on one RTX 4090. Stream Batch gives ~1.5× and residual CFG up to 2.05× speedup; 59.56× the throughput of Diffusers AutoPipeline — [arXiv 2312.12491](https://arxiv.org/abs/2312.12491)
- Weights come from whatever base model you use (typically SD-Turbo / SDXL-Turbo). `stabilityai/sd-turbo`: HF dl30 349,797, 476 likes, licence field empty in the API (Stability's own licence, not checked this session) — [HF API sd-turbo](https://huggingface.co/stabilityai/sd-turbo)
- Daydream/Livepeer maintain forks: livepeer/StreamDiffusion (28 stars, Apache-2.0, pushed 2025-12-26) and daydreamlive/StreamDiffusion (35 stars, Apache-2.0, pushed 2026-03-24). livepeer/comfystream (ComfyUI streaming node) has 47 stars, MIT, pushed 2026-10-14 — [GitHub API](https://github.com/daydreamlive/StreamDiffusion), [GitHub API comfystream](https://github.com/livepeer/comfystream)
- Streaming: true frame-by-frame. Image model, so temporal consistency is limited, as the StreamDiffusionV2 abstract notes: "hit limits on temporal consistency" — [arXiv 2511.07399](https://arxiv.org/abs/2511.07399)

**StreamDiffusionV2** (Chenfeng Xu et al.; MLSys 2026 Best Research Paper)
- Licence Apache-2.0 (code and checkpoints). Base Wan2.1-T2V-1.3B / 14B (Apache-2.0). Checkpoints `wan_causal_dmd_v2v` and `wan_causal_dmd_v2v_14b` are at HF jerryfeng/StreamDiffusionV2 → class **commercial** — [GitHub README](https://github.com/chenfengxu714/StreamDiffusionV2)
- Popularity: GitHub 609 stars, pushed 2026-09-14. HF jerryfeng/StreamDiffusionV2: 14 likes, dl30 reported 0 — [GitHub API](https://github.com/chenfengxu714/StreamDiffusionV2); [HF API](https://huggingface.co/jerryfeng/StreamDiffusionV2)
- Latency/FPS: without TensorRT or quantisation, first frame within 0.5 s; 58.28 FPS (14B) and 64.52 FPS (1.3B) on four H100s; 1–4 denoising steps; near-linear FPS scaling with pipeline parallelism across steps and layers — [arXiv 2511.07399](https://arxiv.org/abs/2511.07399)
- Example resolution 480×832 at 16 FPS. Modes: `single`, `single-wo`, `pipe` (multi-GPU). Ring-buffer KV cache (Self-Forcing) and Causal DiT (CausVid). Optional TAEHV tiny decoder; `fast=True` enables TAEHV plus TensorRT, though TensorRT is still on the TODO list. PyPI package (2026-03-27); initial Blackwell support 2026-05-17 — [GitHub README](https://github.com/chenfengxu714/StreamDiffusionV2)
- The README gives no VRAM figures — [GitHub README](https://github.com/chenfengxu714/StreamDiffusionV2)

**StreamV2V** (Jeff Liang et al., UT Austin / Meta)
- 20 FPS on one A100; 15×, 46×, 108× and 158× faster than FlowVid, CoDeF, Rerender and TokenFlow. Feature-bank extended self-attention on image diffusion models, no fine-tuning. True streaming, unlimited frames — [arXiv 2405.15757](https://arxiv.org/abs/2405.15757)
- Licence: "UT Austin Research License (Nonconfidential Source Code)". Free only for academic, research, experimental or personal use; any other use needs a purchased licence (licensing@otc.utexas.edu) → class **needs_agreement** — [LICENSE](https://raw.githubusercontent.com/Jeff-LiangF/streamv2v/main/LICENSE)
- GitHub 552 stars, pushed 2025-12-29 — [GitHub API](https://github.com/Jeff-LiangF/streamv2v)

**Daydream Scope** (Daydream / Livepeer ecosystem; a serving tool, not a model)
- Runs StreamDiffusionV2 (T2V and V2V), LongLive (T2V and V2V), Krea Realtime Video (T2V), RewardForcing, MemFlow, and Waypoint-1 via plugins. WebRTC API, NDI, Spout/Syphon, VACE, LoRAs, Docker, RunPod template — [GitHub README](https://github.com/daydreamlive/scope)
- Licence: alpha under **CC BY-NC-SA 4.0 (non-commercial)**. Maintainers say they may relicense once non-commercial dependencies are replaced → class **non_commercial** — [GitHub README](https://github.com/daydreamlive/scope)
- GitHub 467 stars, pushed 2026-07-17 — [GitHub API](https://github.com/daydreamlive/scope)

**JoyAI-Video-Edit** (JD, 2026-08-05) — newest open live V2V editor
- 16B multimodal DiT, causal video VAE, 2-step distilled. Edits a camera feed or uploaded video as frames arrive. Apache-2.0 for checkpoints, deployment code and report; training pipeline not released — [rohitai.com analysis](https://rohitai.com/blog/jd-joyai-video-edit-open-weight-real-time-video-model) (secondary source summarising [arXiv 2608.03974](https://arxiv.org/abs/2608.03974))
- JD-reported, one B200 at 720×1280: 30.19 FPS mean throughput. Neural path 226 ms per 8-frame chunk; full chunk cycle 266 ms; 12 warm-up frames (~0.5 s) before editing starts — [rohitai.com](https://rohitai.com/blog/jd-joyai-video-edit-open-weight-real-time-video-model)
- Serving: FastAPI plus WebSocket, PyTorch 2.9.1, FlashAttention 4 beta. Needs Xiaomi MiMo-VL-7B-RL-2508 as condition encoder. One live session per process (global inference lock); sessions reset every ~45 s by default; no published VRAM figures; RTX 5090 support listed as future work — [rohitai.com](https://rohitai.com/blog/jd-joyai-video-edit-open-weight-real-time-video-model)
- HF jdopensource/JoyAI-Video-Edit: dl30 2,688, 129 likes, apache-2.0. GitHub 2,277 stars — [HF API](https://huggingface.co/jdopensource/JoyAI-Video-Edit); [GitHub API](https://github.com/jd-opensource/JoyAI-Video-Edit)
- Class **commercial** (pending a check of the MiMo-VL licence, not verified)

**Other 2026 streaming V2V / editing candidates (less verified)**
- LiveEdit (ECCV 2026): real-time diffusion streaming video editing built on Wan2.1, checkpoints on HF. GitHub 206 stars, Apache-2.0 — [GitHub](https://github.com/cp-cp/LiveEdit); stars from GitHub API
- Helios (PKU-Yuan, TPAMI 2026): Base, Mid and Distilled weights released 2026-03-04; model table lists V2V and interactive support. GitHub 2,311 stars, Apache-2.0. HF BestWishYsh/Helios-Distilled: dl30 2,067, 50 likes, apache-2.0 — [GitHub](https://github.com/PKU-YuanGroup/Helios); [HF API](https://huggingface.co/BestWishYsh/Helios-Distilled)
- Krea Realtime 14B: T2V (V2V via Scope). Apache-2.0 on HF, ~11 FPS on one B200 per search summary (not fetched). HF krea/krea-realtime-video: dl30 9,726, 315 likes. GitHub krea-ai/realtime-video 605 stars — [HF API](https://huggingface.co/krea/krea-realtime-video); FPS from [ltx.io comparison](https://ltx.io/blog/ai-video-model-speed-comparison) (unverified)
- LongLive (NVlabs): code Apache-2.0 (2,983 stars), but HF Efficient-Large-Model/LongLive-1.3B weights are **cc-by-nc-sa-4.0** → **non_commercial** — [HF API](https://huggingface.co/Efficient-Large-Model/LongLive-1.3B); [GitHub API](https://github.com/NVlabs/LongLive)
- FastFrames (Apple/Cornell): causal video diffusion, 2 steps per chunk, Apple Research Model License (research only) → **non_commercial** — [aifilms blog](https://studio.aifilms.ai/blog/fastframes-apple-open-source-real-time-video-diffusion) (single third-party source, unverified)
- StreamingT2V (Picsart): long-video T2V, offline, not live V2V. GitHub 1,627 stars, licence null on GitHub; HF PAIR/StreamingT2V 48 likes, licence field empty → licence **unverified** — [GitHub API](https://github.com/Picsart-AI-Research/StreamingT2V); [HF API](https://huggingface.co/PAIR/StreamingT2V)
- FlashVSR (CVPR 2026): real-time one-step streaming video super-resolution, a useful post-stage for upscaling live output — [GitHub](https://github.com/OpenImagingLab/FlashVSR) (not examined further)

**Closed context only:** Decart MirageLSD does live V2V restyling at under 40 ms per frame via API only — [search summary of ltx.io/rohitai sources](https://ltx.io/blog/ai-video-model-speed-comparison) (unverified).

### Inferences
- For a commercial platform the deployable live-V2V stack today is StreamDiffusionV2 (Wan 1.3B for single-GPU/cheap tiers, 14B on 4×H100 pipeline mode), optionally with JoyAI-Video-Edit for prompt-driven editing on B200. Scope and LongLive are useful references but their licences block resale.
- StreamDiffusionV2's TTFF of 0.5 s and multi-GPU near-linear scaling line up with Semafore's "GPU set is the unit" multi-GPU model: one stream per 4-GPU set is the published operating point.
- JoyAI's one-session-per-process design means per-stream cost is a whole B200 until someone builds batching. A platform that adds multi-session batching would have an edge over the reference server.

### Gaps
- No published VRAM for StreamDiffusionV2 or JoyAI-Video-Edit; no single-GPU FPS for StreamDiffusionV2 in the README (the paper body may contain it; not read).
- SD-Turbo's exact current licence text was not fetched (the HF API licence field is empty).
- HF downloads for StreamDiffusionV2 are reported as 0, so real usage can't be measured from HF.
- No independent benchmark or arena compares live-V2V quality (no FVD tables were fetched for these systems).
- Krea Realtime's FPS figure and FastFrames details come from secondary blogs only.

## Group B: realtime avatars / talking heads / audio-driven portrait animation

### Takeaway
Avatar models split into (1) **keypoint/motion-space realtime models** (LivePortrait, Ditto, JoyVASA, MuseTalk). These run at ~30+ FPS on one consumer or datacenter GPU, but most carry InsightFace/S3FD/HDTF taint. (2) **Distilled streaming video-DiT avatars from late 2025 to 2026** (SoulX-FlashHead 1.3B ~96 FPS on RTX 4090; LiveAvatar 45 FPS on 5×H800; SoulX-FlashTalk 32 FPS on 8×H800 with 0.87 s startup; AURA 1.3B 20.7 FPS on one H100; Avatar-Forever 27.2 FPS on one H100). (3) **Offline high-quality DiT avatars** (InfiniteTalk, MultiTalk, Wan2.2-S2V, OmniAvatar, Hallo3, HunyuanVideo-Avatar, EchoMimicV3, StableAvatar, FantasyTalking, LongCat-Video-Avatar), which are batch-only. The cleanest commercial realtime picks are SoulX-FlashHead/FlashTalk (Apache-2.0) and LiveAvatar (Apache-2.0, verify its InsightFace use). AURA, AvatarForcing and Sonic are non-commercial.

### Cited Findings

#### B1. Realtime, motion-space / lip-sync models

**LivePortrait** (Kuaishou / Kling)
- Licence: MIT for code and weights, **but** the LICENSE states "The models of InsightFace are for non-commercial research purposes only… should remove and replace InsightFace's detection models" for commercial use → **commercial_conditions** — [LICENSE](https://raw.githubusercontent.com/KlingAIResearch/LivePortrait/main/LICENSE)
- Speed: 12.8 ms per frame on RTX 4090 with PyTorch (~78 FPS). Implicit-keypoint (non-diffusion), trained on ~69M frames — [arXiv 2407.03168](https://arxiv.org/abs/2407.03168)
- Video-driven, not audio-driven; driving video recommended at 512×512 or 256×256. Animals model released 2025-01-01. Community TensorRT port FasterLivePortrait; ComfyUI-LivePortraitKJ uses MediaPipe instead of InsightFace — [GitHub README](https://github.com/KlingAIResearch/LivePortrait)
- Popularity: GitHub 19,804 stars (pushed 2026-06-01). HF KlingTeam/LivePortrait: dl30 32,716, 522 likes, MIT — [GitHub API](https://github.com/KlingAIResearch/LivePortrait); [HF API](https://huggingface.co/KlingTeam/LivePortrait)
- Streaming: frame-by-frame (per-frame warping)

**Ditto** (Ant Group): audio-driven realtime on LivePortrait motion space
- Motion-space diffusion transformer with "streaming processing, real-time inference, and low first-frame delay" aimed at AI assistants — [arXiv 2411.19509](https://arxiv.org/abs/2411.19509)
- Licence Apache-2.0, **but** it ships `insightface_det` / `det_10g.onnx` (an InsightFace detector) and LivePortrait-derived models → **commercial_conditions** (swap the detector). Serving: TensorRT 8.6.1 engines (Ampere+), ONNX, PyTorch (since 2025-07-11); `stream_pipeline_online.py` for streaming; tested on A100. README gives no FPS or VRAM — [GitHub README](https://github.com/antgroup/ditto-talkinghead)
- Popularity: GitHub 950 stars (pushed 2025-11-12). HF digital-avatar/ditto-talkinghead 43 likes, dl30 reported 0 — [GitHub API](https://github.com/antgroup/ditto-talkinghead); [HF API](https://huggingface.co/digital-avatar/ditto-talkinghead)
- LiveKit plugin for Ditto exists (2 stars, community) — [gh search](https://github.com/dionis/develop_livekit_and_external_ai_module)

**MuseTalk 1.5** (Tencent Music Lyra Lab): realtime lip-sync (video-to-video mouth inpainting)
- Code MIT. Weights "available for any purpose", but HDTF-trained weights carry a commercialisation caveat ("communicate with the HDTF owner"); S3FD and face-parsing follow their own terms. FAQ says MIT allows paid hosted services → **commercial_conditions** — [GitHub README](https://github.com/TMElyralab/MuseTalk)
- Speed: "30fps+ on an NVIDIA Tesla V100". Face region 256×256. fp16 inference demo ran on a 4 GB RTX 3050 Ti laptop. v1.5 announced 2025-03-28 with training code 2025-04-05; no quantitative metrics in the README — [GitHub README](https://github.com/TMElyralab/MuseTalk)
- Dependencies: whisper-tiny, sd-vae-ft-mse, DWPose, face-parse-bisent, S3FD/face-alignment. No InsightFace — [GitHub README](https://github.com/TMElyralab/MuseTalk)
- Popularity: GitHub 7,268 stars (pushed 2026-12-17, active). HF TMElyralab/MuseTalk 173 likes, dl30 reported 0 — [GitHub API](https://github.com/TMElyralab/MuseTalk); [HF API](https://huggingface.co/TMElyralab/MuseTalk)

**LatentSync 1.5 / 1.6** (ByteDance): lip-sync, offline-oriented
- HF licence openrail++ (use-restricted but commercial); GitHub repo Apache-2.0. `requirements.txt` includes insightface==0.7.3, mediapipe and face-alignment → **commercial_conditions** — [HF API 1.6](https://huggingface.co/ByteDance/LatentSync-1.6); [requirements.txt](https://raw.githubusercontent.com/bytedance/LatentSync/main/requirements.txt)
- Popularity: HF LatentSync-1.6 dl30 457,619 (94 likes); LatentSync-1.5 dl30 346,466 (96 likes); GitHub 6,413 stars — [HF API](https://huggingface.co/ByteDance/LatentSync-1.5); [GitHub API](https://github.com/bytedance/LatentSync)
- Latency/VRAM not fetched (gap)

**JoyVASA** (JD Health): audio → motion DiT, then LivePortrait-style renderer; also animates animals
- Decoupled static 3D face plus identity-independent motion diffusion; multilingual (Chinese and English) — [arXiv 2411.09209](https://arxiv.org/abs/2411.09209)
- MIT, but requirements include insightface==0.7.3 → **commercial_conditions**. GitHub 891 stars; HF jdh-algo/JoyVASA dl30 2,233, 39 likes — [requirements.txt](https://raw.githubusercontent.com/jdh-algo/JoyVASA/main/requirements.txt); [HF API](https://huggingface.co/jdh-algo/JoyVASA)

**X-Portrait** (ByteDance): video-driven portrait animation
- GitHub Apache-2.0, 540 stars; requirements list face-alignment (no InsightFace) → likely **commercial** (weights licence unverified; HF id ByteDance/X-Portrait not found via API) — [GitHub API](https://github.com/bytedance/X-Portrait)

#### B2. Streaming distilled video-DiT avatars (late 2025 to 2026)

**SoulX-FlashHead** (Soul AI Lab, 2026-02): best single-consumer-GPU realtime option found
- 1.3B. Lite model ~96 FPS on one RTX 4090, or 3 concurrent streams at 25+ FPS each. Pro model 30.6 FPS on RTX 5090 with lossy acceleration (20.2 FPS without); Pro realtime "only on two RTX-5090 with SageAttention". Streaming Gradio demo; ComfyUI node (2026-03-02); report arXiv 2602.07449 — [GitHub README](https://github.com/Soul-AILab/SoulX-FlashHead)
- Licence: GitHub Apache-2.0, but HF model card says `license: other` → **commercial_conditions (unverified)**, so check the HF licence text — [GitHub API](https://github.com/Soul-AILab/SoulX-FlashHead); [HF README](https://huggingface.co/Soul-AILab/SoulX-FlashHead-1_3B)
- Popularity: GitHub 1,320 stars; HF dl30 9,068, 82 likes — [HF API](https://huggingface.co/Soul-AILab/SoulX-FlashHead-1_3B)
- Resolution, latency and VRAM not stated in the README

**SoulX-FlashTalk-14B** (Soul AI Lab, weights 2026-01-08)
- Apache-2.0. Built on InfiniteTalk / Wan2.1 with Self-Forcing and DMD distillation ("self-correcting bidirectional distillation"). **32 FPS on 8×H800; 0.87 s startup latency**. Single GPU needs >64 GB (~40 GB with `--cpu_offload`, not realtime); 4-GPU realtime version "coming soon" → **commercial** — [GitHub README](https://github.com/Soul-AILab/SoulX-FlashTalk)
- Popularity: GitHub 1,588 stars; HF dl30 17,566, 49 likes — [GitHub API](https://github.com/Soul-AILab/SoulX-FlashTalk); [HF API](https://huggingface.co/Soul-AILab/SoulX-FlashTalk-14B)

**LiveAvatar** (Alibaba Quark / USTC; ECCV 2026 Spotlight)
- Apache-2.0 LoRA on Wan2.2-S2V-14B. Block-wise autoregressive, timestep-forcing pipeline parallelism (TPP), DMD to 4 steps, 10,000+ s streams. **45 FPS on 5×H800 (4-step)**; v1.1 (2026-01-20) adds FP8, compile and cuDNN attention for ~2.5× peak / 3× average FPS. ≥80 GB per GPU (FP8 allows 48 GB). Single-GPU scripts released 2025-12-12. No TTFF numbers; streaming UI and TTS integration still TODO — [GitHub README](https://github.com/Alibaba-Quark/LiveAvatar)
- requirements.txt lists `insightface` (how it is used was not verified) → **commercial_conditions pending check** — [requirements.txt](https://raw.githubusercontent.com/Alibaba-Quark/LiveAvatar/main/requirements.txt)
- AURA's paper measured LiveAvatar at 1.9 FPS end-to-end at 480p on a single H100 (DiT 8.4 FPS, VAE 4.3 FPS), versus its multi-GPU claim — [arXiv 2611.26540](https://arxiv.org/html/2611.26540v1)
- Popularity: GitHub 2,591 stars; HF Quark-Vision/Live-Avatar 272 likes, dl30 reported 0 — [GitHub API](https://github.com/Alibaba-Quark/LiveAvatar); [HF API](https://huggingface.co/Quark-Vision/Live-Avatar)

**AURA** (Kyutai, 2026-11-20): open weights but non-commercial
- Single H100: AURA 1.3B gets 20.7 FPS end-to-end at 576×576 / 16 Hz playback (17.3 FPS at 768×512), so it runs realtime. AURA 5B gets 9.7 FPS at 720p / 25 Hz, so it is not realtime. 23× and 17× speedups over the teachers. 4-latent-frame chunks (~0.64 s), 4 steps per chunk, no multi-second audio look-ahead, rolling KV cache. No TTFF or VRAM reported — [arXiv 2611.26540](https://arxiv.org/html/2611.26540v1)
- Quality on the Hallo3 test set (FID/FVD/CSIM/Sync-C/Sync-D): AURA 1.3B 56.8/177.1/0.84/4.07/9.93; AURA 5B 56.9/195.5/0.79/4.30/9.87; LiveAvatar 52.0/181.1/0.77/4.90/9.3; Wan-S2V 57.7/196.4/0.71/5.42/9.0; Hallo3 42.8/183.4/0.74/5.06/9.9. Humans preferred AURA over Hallo3 on all four axes — [arXiv 2611.26540](https://arxiv.org/html/2611.26540v1)
- Licence: HF kyutai/AURA-1.3B **cc-by-nc-4.0**; kyutai/AURA-5B `snap-inc-non-commercial-license` (base snap-research/talkverse-s2v-5b) → **non_commercial**. HF likes 17 (1.3B) and 6 (5B); GitHub kyutai-labs/aura 79 stars — [HF API](https://huggingface.co/kyutai/AURA-1.3B); [HF AURA-5B README](https://huggingface.co/kyutai/AURA-5B); [GitHub API](https://github.com/kyutai-labs/aura)
- Audio encoder for the 1.3B teacher is the Mimi codec (Kyutai's speech codec), so it pairs naturally with Moshi-style S2S — [arXiv 2611.26540](https://arxiv.org/html/2611.26540v1)

**Avatar-Forever** (PolyU / ByteDance / AMD, 2026-08)
- 27.2 FPS at 768×512 end-to-end on a single H100. LTX-2.3 22B-based checkpoint `avatarforever-ltx-2.3-22b.safetensors` (HF LetsThink/AvatarForever). Needs Gemma 3 12B text encoder (gated). Inference code and weights released; training code pending — [ComfyUI-Wiki news](https://comfyui-wiki.com/en/news/2026-08-23-avatarforever-real-time-avatars); paper [arXiv 2608.12107](https://arxiv.org/pdf/2608.12107)
- Licence not stated (HF licence field empty; GitHub NOASSERTION, 62 stars). Inherits LTX-2.3 licence and Gemma terms → **needs_agreement / unverified** — [HF API](https://huggingface.co/LetsThink/AvatarForever); [GitHub API](https://github.com/leeruibin/avatarforever)

**AvatarForcing** (Cui et al., arXiv 2603.14331)
- One-step streaming, local-future sliding-window denoising; **34 ms per frame with a 1.3B student** — [arXiv 2603.14331](https://arxiv.org/abs/2603.14331)
- Weights reportedly CC BY-NC 4.0, per the third-party GGUF port mudler/avatarforcing-cpp-gguf (HF dl30 755). An MLX port exists → **non_commercial** — [HF API](https://huggingface.co/mudler/avatarforcing-cpp-gguf); [GitHub johnrobinsn/avatarforcing-mlx](https://github.com/johnrobinsn/avatarforcing-mlx)

**Avatar Forcing** (KAIST, CVPR 2026): interactive / full-duplex-style avatar
- Reacts to the user's audio **and motion** (nods, laughter) via diffusion forcing; ~500 ms latency, 6.8× speedup vs baseline, >80% preference — [arXiv 2601.00664](https://arxiv.org/abs/2601.00664); [CVPR 2026 poster](https://cvpr.thecvf.com/virtual/2026/poster/37501)
- No official weights found → open status **unverified**

**Other 2026 items seen, not researched in depth:** LeapTalk (realtime talking head, 217 GitHub stars, updated 2026-12-12) — [GitHub](https://github.com/zhangrongxiang/LeapTalk); EasySwitch (streaming avatar reference switching) — [arXiv 2612.05000](https://arxiv.org/pdf/2612.05000); Wan-Streamer v0.1 ("end-to-end real-time interactive foundation models") — [arXiv 2606.25041](https://arxiv.org/pdf/2606.25041).

#### B3. Offline / batch high-quality audio-driven avatars

**InfiniteTalk** (Meituan MeiGen): most downloaded avatar model on HF
- Apache-2.0 → **commercial**. Wan2.1-I2V-14B-480P plus chinese-wav2vec2. 480p/720p. `--mode streaming` means long-video chunking, not live. FP8 single-GPU, FSDP/Ulysses multi-GPU (8-GPU example), LightX2V 4-step LoRA, FusionX 8-step, TeaCache. No speed or VRAM numbers. ComfyUI via WanVideoWrapper and Wan2GP — [GitHub README](https://github.com/MeiGen-AI/InfiniteTalk)
- Popularity: HF dl30 **383,339**, 252 likes; GitHub 8,572 stars — [HF API](https://huggingface.co/MeiGen-AI/InfiniteTalk); [GitHub API](https://github.com/MeiGen-AI/InfiniteTalk)

**MultiTalk** (MeiGen, multi-person conversations): Apache-2.0; HF dl30 2,283, 198 likes; GitHub 3,053 stars — [HF API](https://huggingface.co/MeiGen-AI/MeiGen-MultiTalk); [GitHub API](https://github.com/MeiGen-AI/MultiTalk)

**LongCat-Video-Avatar** (Meituan, Dec 2025; v1.5 announced 2026-05-21)
- MIT weights → **commercial**. Audio-text(-image)-to-video, video continuation, multi-person, 480p/720p. Examples use 2 GPUs with context parallel; batch only; human eval on EvalTalker shown only as a chart — [HF card](https://huggingface.co/meituan-longcat/LongCat-Video-Avatar); v1.5 date from [InfiniteTalk README](https://github.com/MeiGen-AI/InfiniteTalk)
- HF dl30 162, 275 likes; LongCat-Video GitHub 9,962 stars — [HF API](https://huggingface.co/meituan-longcat/LongCat-Video-Avatar); [GitHub API](https://github.com/meituan-longcat/LongCat-Video)

**Wan2.2-S2V-14B** (Alibaba Wan)
- Apache-2.0 → **commercial**. Cinematic audio-driven generation; claims to beat Hunyuan-Avatar and OmniHuman — [arXiv 2508.18621](https://arxiv.org/abs/2508.18621)
- HF dl30 59,430, 517 likes; Wan2.2 GitHub 20,257 stars — [HF API](https://huggingface.co/Wan-AI/Wan2.2-S2V-14B); [GitHub API](https://github.com/Wan-Video/Wan2.2)
- Single H100 speed in AURA's comparison set: Sync-C 5.42 on the Hallo3 test (best lip-sync of the compared models) — [arXiv 2611.26540](https://arxiv.org/html/2611.26540v1)

**OmniAvatar-14B** (Wan2.1-based)
- Apache-2.0 → **commercial**. 480p only. A800: 16.0 s/it at 36 GB; 19.4 s/it at 21 GB; 22.1 s/it at 8 GB; 4×A800 FSDP 4.8 s/it at 14.3 GB per GPU; 20–50 steps → far from realtime — [GitHub README](https://github.com/Omni-Avatar/OmniAvatar)
- HF dl30 401, 114 likes; GitHub 1,877 stars — [HF API](https://huggingface.co/OmniAvatar/OmniAvatar-14B); [GitHub API](https://github.com/Omni-Avatar/OmniAvatar)

**Hallo / Hallo2 / Hallo3** (Fudan)
- MIT, but every version's requirements include insightface==0.7.3 → **commercial_conditions** (Hallo3's CogVideoX base licence also applies; not checked) — [requirements hallo3](https://raw.githubusercontent.com/fudan-generative-vision/hallo3/main/requirements.txt)
- Hallo2: hour-long, 4K output. Hallo3: video-DiT, CVPR 2025 — [arXiv 2410.07718](https://arxiv.org/abs/2410.07718); [arXiv 2412.00733](https://arxiv.org/abs/2412.00733)
- Hallo3 has the best FID/FVD in AURA's table (42.8/183.4) but "visible artifacts" — [arXiv 2611.26540](https://arxiv.org/html/2611.26540v1)
- GitHub stars: hallo 8,676 / hallo2 3,766 / hallo3 1,428. HF hallo dl30 4,072 (99 likes) — [GitHub API](https://github.com/fudan-generative-vision/hallo); [HF API](https://huggingface.co/fudan-generative-ai/hallo)

**EchoMimic V2 / V3** (Ant Group)
- V2: Apache-2.0 (GitHub), mediapipe dependency; GitHub 4,702 stars; HF 137 likes — [GitHub API](https://github.com/antgroup/echomimic_v2); [HF API](https://huggingface.co/BadToBest/EchoMimicV2)
- V3: 1.3B (Wan2.1-Fun-1.3B-InP), Apache-2.0 → **commercial**. 12 GB VRAM (quantised); Flash variant (2026-01-22) does 8 steps, 12 GB, up to 768×768; AAAI 2026; no speed figures. GitHub 1,165 stars; HF 63 likes — [GitHub README](https://github.com/antgroup/echomimic_v3)

**HunyuanVideo-Avatar / HunyuanPortrait** (Tencent)
- Tencent Hunyuan Community License: **does not apply in EU, UK, South Korea**; licensees with >100M MAU must request a licence → **commercial_conditions** — [LICENSE](https://raw.githubusercontent.com/Tencent-Hunyuan/HunyuanVideo-Avatar/main/LICENSE)
- VRAM: 24 GB minimum ("very slow") for 704×768×129f; 96 GB recommended; 10 GB via Wan2GP. 8-GPU sp inference, 50 steps → batch — [GitHub README](https://github.com/Tencent-Hunyuan/HunyuanVideo-Avatar)
- GitHub 2,239 stars (Avatar) and 367 (Portrait); HF 337 and 75 likes — [GitHub API](https://github.com/Tencent-Hunyuan/HunyuanVideo-Avatar); [HF API](https://huggingface.co/tencent/HunyuanVideo-Avatar)
- HunyuanPortrait's licence text was not fetched (GitHub NOASSERTION); assumed similar, **unverified**

**Sonic** (Tencent / ZJU): **CC BY-NC-SA 4.0 → non_commercial**. GitHub 3,284 stars; HF 28 likes — [LICENSE](https://raw.githubusercontent.com/jixiaozhong/Sonic/main/LICENSE); [GitHub API](https://github.com/jixiaozhong/Sonic)

**FantasyTalking** (Alibaba AMAP): Apache-2.0 → **commercial**; GitHub 1,631 stars; HF 42 likes — [GitHub API](https://github.com/Fantasy-AMAP/fantasy-talking); [HF API](https://huggingface.co/acvlab/FantasyTalking)

**StableAvatar** (Fudan / Microsoft): MIT → **commercial**; GitHub 1,278 stars; HF dl30 176, 80 likes — [GitHub API](https://github.com/Francis-Rings/StableAvatar); [HF API](https://huggingface.co/FrancisRing/StableAvatar)

**Closed competitors (context only):** Tavus, HeyGen, D-ID, Hedra and Decart Mirage are API-only. No figures were collected for them this session.

### Inferences
- **Recommended pairing for Semafore's voice engines** (commercial licence and realtime on hardware we run):
  - SoulX-FlashHead Lite: 1.3B, ~96 FPS on one 4090, 3 streams per GPU. This is the best density, once the HF "other" licence is confirmed.
  - Ditto or MuseTalk 1.5: proven 30+ FPS, cheap. Swap Ditto's InsightFace detector, and check MuseTalk's HDTF weights.
  - SoulX-FlashTalk-14B or LiveAvatar for premium full-body/half-body quality on a multi-GPU set (8×H800 and 5×H800 respectively). This fits Semafore's multi-GPU-set model, but the per-stream cost is high.
- AURA is technically the most attractive single-H100 streaming design (Mimi audio input, chunk-causal, no look-ahead). Its non-commercial licence makes it a reference design rather than a product until Kyutai or Snap offers terms.
- InsightFace taint is widespread: LivePortrait, Ditto, JoyVASA, Hallo 1–3 and LatentSync, possibly LiveAvatar. Shipping any of these commercially needs a detector swap (e.g. MediaPipe, which ComfyUI-LivePortraitKJ uses, or YuNet as JoyAI uses).
- HF download counts are only meaningful for repos with a recognised config file. The many "0" values (MuseTalk, Hunyuan, EchoMimic, LiveAvatar, AURA) mean "not counted", so GitHub stars and HF likes are the more comparable popularity signals here. By downloads, InfiniteTalk (383k/month) and LatentSync 1.6 (458k/month) are the clear usage leaders among counted repos.
- Multi-GPU realtime numbers (LiveAvatar 5 GPUs, FlashTalk 8 GPUs, StreamDiffusionV2 4 GPUs) are throughput for one stream. Effective cost per stream-hour is 4–8 GPU-hours unless batching across sessions is added.

### Gaps
- HF downloads are unmeasurable (reported 0) for MuseTalk, Ditto, EchoMimic, Hunyuan, Hallo2/3, LiveAvatar, AURA, StreamDiffusionV2 and Sonic.
- No measured TTFF for most avatar models. Only FlashTalk (0.87 s), Avatar Forcing (~500 ms interaction latency) and StreamDiffusionV2 (0.5 s, V2V) were found.
- VRAM is missing for Ditto, FlashHead, FlashTalk realtime mode, AURA and Avatar-Forever. Resolution is missing for FlashHead and FlashTalk.
- No standardised cross-model benchmark (Sync-C/FID/FVD) covers the realtime models together. AURA's table is the only one found that compares LiveAvatar, Wan-S2V and Hallo3, and it is author-reported.
- Licence texts not verified: SoulX-FlashHead HF "other", Avatar-Forever (LTX-2.3 terms), HunyuanPortrait, X-Portrait weights, EchoMimicV2 HF (no licence field), CogVideoX base for Hallo3, MiMo-VL for JoyAI. LiveAvatar's actual InsightFace usage is also unverified.
- No open "full-duplex interactive avatar" with released weights was confirmed. Avatar Forcing (KAIST) has no weights found; Wan-Streamer v0.1 was not examined.
- Speed and VRAM for InfiniteTalk, Wan-S2V, MultiTalk, LatentSync, FantasyTalking and StableAvatar were not found in the pages fetched.
