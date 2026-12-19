# Open-weight interactive world models (action-conditioned, game/world simulators), as of 2026-12

Scope: open-weight models that generate video frames in response to keyboard/mouse/camera/controller actions, for a realtime GPU platform (Semafore) choosing what to host as WebSocket/WebRTC sessions. Closed services appear only as brief context.

Fetch date for all popularity figures: **2026-12-18**. Hugging Face (HF) "downloads" are the `downloads` field of `huggingface.co/api/models/<id>`, a rolling 30-day count. Several repos show **0 downloads while having hundreds of likes** (e.g. `robbyant/lingbot-world-base-cam`: 0 downloads, 349 likes). That is most likely a counting artefact: HF only counts certain files, and custom-layout repos may hold none of them. Read 0 as "not measured", not "unused". GitHub stars come from `gh api repos/<repo>` on the same date. "Trend" is the repo creation and last-push dates only. No historical time series were fetched.

Licence classes used: **commercial** (MIT/Apache-2.0, no field restriction), **commercial_conditions** (commercial use allowed with conditions: territory, monthly-active-user (MAU) caps, acceptable-use policy (AUP)), **needs_agreement** (gated, or a separate licence needed), **non_commercial**.

---

## 1. Catalogue: who released what, and under which licence

### Takeaway
The strongest **permissively licensed** (Apache/MIT) realtime candidates in Dec 2026 are Skywork **Matrix-Game 2.0 / 3.0 / 4.0** (and the community Matrix-Game 3.5), Overworld **Waypoint-1 / 1.5**, **LingBot-World v1** (Apache), **Yume-1.5**, **DreamX-World**, **Evoke**, **MIRA** and **MineWorld**. **LingBot-World v2 (Infinity)**, the 720p/60fps flagship, is **CC-BY-NC-SA-4.0 (non-commercial)**. Tencent's HY-WorldPlay, GameCraft and Voyager are **commercial_conditions**: the licence excludes the EU, UK and South Korea and has an MAU cap. Yan and GameCraft-2 have papers but **no open weights found**.

### Cited Findings — per model

**Skywork Matrix-Game family (SkyworkAI/Matrix-Game, 3,065 stars, pushed 2026-10-29)** — [GitHub API](https://github.com/SkyworkAI/Matrix-Game)
- Matrix-Game 1.0 (`Skywork/Matrix-Game`): MIT; 180 downloads/30d, 48 likes — [HF](https://huggingface.co/Skywork/Matrix-Game)
- Matrix-Game 2.0 (`Skywork/Matrix-Game-2.0`): **MIT**, 1.8B, derived from Wan with the text branch removed and action modules added; 315 downloads/30d, 304 likes — [HF card](https://huggingface.co/Skywork/Matrix-Game-2.0). Class: **commercial**. There are diffusers/FastVideo ports: `diffusers/matrix-game-2-modular` and `FastVideo/Matrix-Game-2.0-Base-Distilled-Diffusers` — [HF search API](https://huggingface.co/api/models?search=matrix-game)
- Matrix-Game 3.0 (`Skywork/Matrix-Game-3.0`, released 2026-03-27): **Apache-2.0**, 5B, 720p, memory-augmented; 229 downloads/30d, 135 likes — [HF card](https://huggingface.co/Skywork/Matrix-Game-3.0); paper [arXiv 2604.08995](https://arxiv.org/abs/2604.08995). Class: **commercial**
- Matrix-Game 4.0 (`Skywork/Matrix-Game-4.0`, 2026-10): **Apache-2.0** (v4 LICENSE file is Apache 2.0). It is a different product type: "scene-specialized causal video renderers". An executable game supplies gameplay, physics and input, and the model re-renders clean low-poly RGB. Three scenes ship (Medieval Castle, Ancient Egypt, City Racing), each a 5.0B BF16 checkpoint built on Wan2.2-Fun-5B-Control. The weights need Skywork's own inference source, not drop-in Diffusers. 753 downloads/30d, 75 likes — [HF card](https://huggingface.co/Skywork/Matrix-Game-4.0); [v4 LICENSE](https://github.com/SkyworkAI/Matrix-Game/blob/main/Matrix-Game-4/LICENSE). Class: **commercial**
- Matrix-Game 3.5 (Riemann-Dynamics/Matrix-Game-3.5, 185 stars, paper 2026-08-30): Apache-2.0, 5B, built on Wan2.2-TI2V-5B, first- and third-person modes, Patch Memory — [GitHub README](https://github.com/Riemann-Dynamics/Matrix-Game-3.5); [arXiv 2608.29910](https://arxiv.org/abs/2608.29910). Whether Riemann-Dynamics is affiliated with Skywork is **unverified**. Class: **commercial**

**Tencent Hunyuan**
- Hunyuan-GameCraft-1.0 (`tencent/Hunyuan-GameCraft-1.0`): 738 downloads/30d, 292 likes. The HF card declares no licence tag — [HF API](https://huggingface.co/api/models/tencent/Hunyuan-GameCraft-1.0). The GitHub LICENSE is the **Tencent Hunyuan Community License**. It "does not apply in the European Union, United Kingdom and South Korea", and licensees with **>100 million MAU** must request a licence — [GitHub LICENSE](https://github.com/Tencent-Hunyuan/Hunyuan-GameCraft-1.0/blob/main/LICENSE). 774 stars, last push 2025-11-28 — [GitHub](https://github.com/Tencent-Hunyuan/Hunyuan-GameCraft-1.0). Class: **commercial_conditions**
- Hunyuan-GameCraft-2 (paper 2025-11-28: "Instruction-following Interactive Game World Model"; text, keyboard or mouse control) — [HF papers / arXiv 2511.23429](https://huggingface.co/papers/2511.23429). **No HF weights found** (the HF search for "GameCraft-2" returned nothing) and no GameCraft-2 GitHub repo was found — [HF API search](https://huggingface.co/api/models?search=GameCraft-2). Treat as **not open-weight (unverified)**
- HY-World 1.5 / **HY-WorldPlay** (`tencent/HY-WorldPlay`, released 2025-12-17): licence `tencent-hy-worldplay-community`; 473 downloads/30d, 318 likes — [HF card](https://huggingface.co/tencent/HY-WorldPlay). The licence excludes the EU, UK and South Korea. Licensees with **>1 million MAU** on the release date must request a licence from Tencent. Use outside the Territory is unlicensed — [License.txt](https://github.com/Tencent-Hunyuan/HY-WorldPlay/blob/main/License.txt). GitHub: 1,650 stars, pushed 2026-11-25 — [GitHub](https://github.com/Tencent-Hunyuan/HY-WorldPlay). Variants: WorldPlay-8B on HunyuanVideo-1.5 (recommended) and WorldPlay-5B on Wan, released 2026-01-06 ("small-VRAM", "compromised quality"). WorldCompass RL post-training code followed on 2026-03-08 — [GitHub README](https://github.com/Tencent-Hunyuan/HY-WorldPlay). Class: **commercial_conditions** (strict: 1M MAU)
- Community "WorldPlay2" (`aejion/WorldPlay2-Fast/-BI/-AR`, 2026-09/10): **CC-BY-NC-4.0**; 0 downloads, 8 likes; card nearly empty (29 bytes) — [HF API](https://huggingface.co/api/models/aejion/WorldPlay2-Fast). Provenance **unverified**. Class: **non_commercial**
- HunyuanWorld-Voyager (`tencent/HunyuanWorld-Voyager`): `tencent-hunyuanworld-voyager-community`; 849 downloads/30d, 331 likes — [HF](https://huggingface.co/tencent/HunyuanWorld-Voyager). Same territory exclusion, **>1M MAU** clause — [LICENSE](https://github.com/Tencent-Hunyuan/HunyuanWorld-Voyager/blob/main/LICENSE). 1,619 stars. It is camera-path RGB-D video generation, not live keyboard play — [GitHub](https://github.com/Tencent-Hunyuan/HunyuanWorld-Voyager). Class: **commercial_conditions**
- HunyuanWorld-1.0 (3,028 downloads/30d, 398 likes) and **HY-World 2.0** (`tencent/HY-World-2.0`, 2026-04-10; 3,619 downloads/30d, 538 likes; 2,966 stars) produce **3D assets, not video**. HY-World 2.0 says it "takes a fundamentally different approach" from pixel-video world models: real 3D assets that "consumer GPUs can render in real time", with first- and third-person navigation and physics collision — [HF card](https://huggingface.co/tencent/HY-World-2.0). This matters as a substitute for, not an instance of, frame-streaming world models
- **Yan** (Tencent, paper 2025-08-12): Yan-Sim claims 1080P/60FPS; Yan-Gen claims 12–17 FPS on one H20 — [arXiv 2508.08601](https://arxiv.org/abs/2508.08601). **No HF model or GitHub repo found**: HF searches for "Yan" turned up only unrelated models — [HF search](https://huggingface.co/api/models?search=yan). Treat as **closed weights (unverified)**

**Ant Group / Robbyant LingBot-World**
- LingBot-World v1 (paper 2026-01-28, [arXiv 2601.20540](https://arxiv.org/abs/2601.20540)): `lingbot-world-base-cam` (Apache-2.0; 349 likes; 0 counted downloads), `lingbot-world-base-act-preview` (Apache-2.0, 24 likes), `lingbot-world-fast` (Apache-2.0; **9,274 downloads/30d**, 24 likes), `lingbot-world-fast-diffusers` (6,148 downloads/30d) — [HF API author listing](https://huggingface.co/api/models?author=robbyant). GitHub Robbyant/lingbot-world: **4,613 stars**, Apache-2.0 — [GitHub](https://github.com/Robbyant/lingbot-world). Class: **commercial**
- LingBot-World v2 / "Infinity" (released 2026-07-09; remaining variants 2026-09-10): 14B causal-fast, 14B causal-pretrain, 14B bidirectional, 1.3B causal-fast — [GitHub README](https://github.com/Robbyant/lingbot-world-v2). HF licence **cc-by-nc-sa-4.0**; 14B causal-fast has 126 likes, 1.3B has 29 likes — [HF API](https://huggingface.co/api/models/robbyant/lingbot-world-v2-14b-causal-fast). The GitHub LICENSE.txt is CC BY-NC-SA 4.0 — [LICENSE.txt](https://github.com/Robbyant/lingbot-world-v2/blob/main/LICENSE.txt). 1,968 stars. Class: **non_commercial**. Its realtime version is hosted commercially on **Reactor** and LingGuang — [HF card](https://huggingface.co/robbyant/lingbot-world-v2-14b-causal-fast). That implies a separate commercial arrangement is possible (**inference; not verified**)
- Third-party ports: `realrebelai/LingBot_World_V2_ComfyUI` (3,150 downloads/30d), `igorls/LingBot-World-V2-14B-Causal-Fast-NVFP4` (380 downloads/30d) — [HF search](https://huggingface.co/api/models?search=lingbot-world)

**Overworld (Waypoint)**
- Waypoint-1-Small (2026-01-20): **Apache-2.0**, 2.3B "control-and-text-conditioned causal diffusion model", rectified flow, self-forcing + DMD distilled; 853 downloads/30d, 122 likes — [HF card](https://huggingface.co/Overworld/Waypoint-1-Small)
- Waypoint-1.1-Small: Apache-2.0; 305 downloads/30d — [HF](https://huggingface.co/Overworld/Waypoint-1.1-Small)
- Waypoint-1.5-1B (2026-04-08) and 1.5-1B-360P: **Apache-2.0**; 1,336 and 888 downloads/30d; 73 and 14 likes — [HF card](https://huggingface.co/Overworld/Waypoint-1.5-1B). Paper on OpenReview — [OpenReview PDF](https://openreview.net/pdf?id=gibJTJA3Fc)
- Runtime: `Overworldai/world_engine`, **GPL-3.0**, 199 stars; client Biome, **GPL-3.0**, 150 stars — [GitHub world_engine](https://github.com/Overworldai/world_engine), [Biome](https://github.com/Overworldai/Biome). Weights are Apache, but the reference engine is GPL. A hosted service may still trigger GPL obligations only on distribution (**inference; get legal review**). Class (weights): **commercial**

**Etched / Decart Oasis**
- `Etched/oasis-500m`: **MIT**, gated "auto" (click-through); 442 downloads/30d, 523 likes; created 2024-10-31 — [HF API](https://huggingface.co/api/models/Etched/oasis-500m). The card is unreadable without login — [HF card](https://huggingface.co/Etched/oasis-500m). The open-oasis GitHub repo (`etched-ai/open-oasis`) returned 404 on 2026-12-18 — [gh api](https://github.com/etched-ai/open-oasis). Class: **needs_agreement (click-through) / MIT**

**Others (open)**
- DIAMOND (eloialonso/diamond): MIT, 2,140 stars, last push 2024-12-06 (stale), Atari and CS:GO world models — [GitHub](https://github.com/eloialonso/diamond). Class: **commercial** for code. CS:GO/Atari game IP in training data is a risk (**inference**)
- MineWorld (Microsoft, microsoft/mineworld): MIT, 499 stars; checkpoints 300M_16f, 700M_16f, 700M_32f. The README says it was "developed for research and experimental purposes" — [GitHub](https://github.com/microsoft/mineworld); [arXiv 2504.08388](https://arxiv.org/abs/2504.08388). Class: **commercial** (MIT), but trained only on Minecraft
- WorldMem (xizaoqu/WorldMem): 405 stars, licence NOASSERTION; HF checkpoints show 0 downloads — [GitHub](https://github.com/xizaoqu/WorldMem); [HF search](https://huggingface.co/api/models?search=worldmem). Research only (Minecraft)
- Lucid-v1 (SonicCodes/lucid-v1): 50 stars, "realtime latent world model inference demo", RTX 4090 "up to 30fps", Minecraft-style maps — [GitHub README](https://github.com/SonicCodes/lucid-v1). Licence not stated in the README (**unverified**)
- Yume-1.5 (`stdstu123/Yume-5B-720P`, 2025-12-26): **Apache-2.0**; **7,879 downloads/30d**, 95 likes; GitHub stdstu12/YUME 690 stars — [HF](https://huggingface.co/stdstu123/Yume-5B-720P); [GitHub](https://github.com/stdstu12/YUME). Class: **commercial**
- Infinite-World (MeiGen-AI, ICML 2026): MIT; HF 0 downloads, 5 likes; GitHub 204 stars — [HF card](https://huggingface.co/MeiGen-AI/Infinite-World); [GitHub](https://github.com/MeiGen-AI/Infinite-World)
- DreamX-World (AMAP-ML / Alibaba Amap, 5B, open-sourced 2026-05-11 and 2026-06-15): the GitHub README says **Apache 2.0**, but the HF tag for `GD-ML/DreamX-World-5B` says **MIT**; 6,439 downloads/30d, 48 likes; 790 stars — [GitHub](https://github.com/AMAP-ML/DreamX-World); [HF API](https://huggingface.co/api/models/GD-ML/DreamX-World-5B). Licence text conflict noted; both are permissive
- Evoke / Evoke-Turbo (AlayaLab): Apache-2.0; HF 8,881 downloads/30d, 4 likes; GitHub 972 stars, pushed 2026-12-19 — [GitHub](https://github.com/AlayaLab/Evoke); [HF API](https://huggingface.co/api/models/AlayaLab/Evoke-Turbo)
- MIRA (mira-wm/mira, Rocket League 2v2, 5B): Apache-2.0, 613 stars — [GitHub](https://github.com/mira-wm/mira)
- minWM (Shengshu, shengshu-ai/minWM): 882 stars. A training and inference framework: bidirectional teacher → 4-step AR DMD student on Wan2.1-1.3B and HunyuanVideo-1.5-8B, including an "HY Action2V (worldplay teacher)" checkpoint. HF `MIN-Lab/minWM` is tagged MIT — [GitHub](https://github.com/shengshu-ai/minWM); [HF API](https://huggingface.co/api/models/MIN-Lab/minWM). The HY-based checkpoints may inherit Tencent licence terms (**inference, unverified**)
- NVIDIA Cosmos-Predict2.5: `nvidia/Cosmos-Predict2.5-2B` (10,489 downloads/30d, 229 likes), `-14B` (4,761 downloads/30d); action-conditioned sample `nvidia/Cosmos-Predict2-2B-Sample-Action-Conditioned` (857 downloads/30d). Licence **nvidia-open-model-license**, gated "auto" — [HF API](https://huggingface.co/api/models/nvidia/Cosmos-Predict2.5-2B). GitHub cosmos-predict2.5 1,412 stars (code Apache-2.0) — [GitHub](https://github.com/nvidia-cosmos/cosmos-predict2.5). The action-conditioned mode targets **robot** actions, not game controls. "Action conditioned inference does not yet support multi-GPU" and does not support context parallelism — [docs](https://github.com/nvidia-cosmos/cosmos-predict2.5/blob/main/docs/inference_robot_action_cond.md). Class: **commercial_conditions** (NVIDIA Open Model License; full terms not re-read this session). NAVER's `naver-ai/seoul-world-model` (Cosmos-based) is CC-BY-NC-4.0 with 2,231 downloads/30d — [HF API](https://huggingface.co/api/models/naver-ai/seoul-world-model)
- Genie-style open replications: `agibot-world/Genie-Envisioner-v1.0` is a robotics world model with 2 downloads/30d, 10 likes and no licence tag — [HF API](https://huggingface.co/api/models/agibot-world/Genie-Envisioner-v1.0). No open model branded as a "Genie 3 replication" with real adoption was found
- Adjacent realtime video (not action-conditioned, but the same serving pattern): Krea Realtime 14B (`krea/krea-realtime-video`): Apache-2.0 on HF, GitHub licence NOASSERTION; 9,726 downloads/30d, 315 likes — [HF](https://huggingface.co/krea/krea-realtime-video). Self-Forcing (`gdhe17/Self-Forcing`): 33,047 downloads/30d; GitHub 3,581 stars, Apache-2.0 — [GitHub](https://github.com/guandeh17/Self-Forcing)

**Dynamics Lab (Magica / Mirage)**: Mirage 2 (Aug 2025) is pitched as "a real-time, general-domain generative world engine" competing with Genie 3 — [Setter VC profile](https://settervc.com/company/dynamics-lab-ai). The company describes Magica as an "AI-native, real-time UGC game engine—powered by World Models" — [LinkedIn](https://www.linkedin.com/company/dynamics-lab-ai). **No open weights found** on HF (the "mirage" and "magica" searches returned unrelated LLMs) — [HF search](https://huggingface.co/api/models?search=mirage). Classify as **closed**.

### Inferences
- For a commercial host, MAU and territory clauses rule Tencent models out for EU/UK/KR users unless Tencent agrees separately. LingBot v2 needs a commercial licence from Ant/Robbyant. Reactor's hosting shows such deals exist.
- HF 30-day downloads are low across the board: hundreds to ~10k. The category is still research-grade. Likes and GitHub stars are better popularity signals here: LingBot-World 4.6k stars, FastVideo 4.9k, Matrix-Game 3.1k, HunyuanWorld 3.0k.

### Gaps
- Full NVIDIA Open Model License terms were not re-read this session.
- Licences for GameCraft-2, Yan, Lucid-v1 and WorldMem weights were not found.
- No download time series, so no real trend data.

---

## 2. Measured latency, FPS, resolution, hardware, GPU memory/count

### Takeaway
Most headline "real-time" claims are **throughput (FPS) on multi-GPU nodes**, not input-to-photon latency. Only a few models publish single-GPU realtime numbers:
- Matrix-Game 2.0: 25 FPS on 1×H100
- Matrix-Game 3.5: 20 FPS at 720p on 1×H100
- Matrix-Game 4.0: ~38 FPS at 864×480 on 1×A100
- Waypoint-1.5: 56–72 FPS on an RTX 5090

Fast flagships need 8 GPUs per session: WorldPlay (24 FPS at 720p on 8×H800), Matrix-Game 3.0 (40 FPS at 720p on 8+1 GPUs) and LingBot v2 (720p/60fps, multi-GPU + TensorRT).

### Cited Findings
- **Matrix-Game 2.0**: "25 FPS generation on a single H100 GPU", minute-long consistency — [arXiv 2508.13009 HTML](https://arxiv.org/html/2508.13009). Few-step AR diffusion, "frame-level mouse and keyboard inputs" — [arXiv abstract](https://arxiv.org/abs/2508.13009). Resolution not captured this session (**gap**)
- **Matrix-Game 3.0**: "720p@40FPS real-time generation with a 5B model" via few-step sampling, INT8 and distillation — [HF card](https://huggingface.co/Skywork/Matrix-Game-3.0). The paper says "8 GPUs are used for DiT inference and 1 GPU is dedicated to VAE decoding" to reach "up to 40 FPS" — [arXiv 2604.08995 HTML](https://arxiv.org/html/2604.08995). The reference command uses 704×1280, 3 inference steps and `--use_int8` — [HF card](https://huggingface.co/Skywork/Matrix-Game-3.0)
- **Matrix-Game 3.5**: "end-to-end steady-state throughput of up to 20 output frames per second at 1280×704 with batch size 1 on a single NVIDIA H100 GPU", including INT8 3-step DiT, memory retrieval and LightVAE decode — [arXiv 2608.29910 HTML](https://arxiv.org/html/2608.29910). Requires "≥40 GB VRAM… 704×1280 generation peaks around 40 GB" — [GitHub README](https://github.com/Riemann-Dynamics/Matrix-Game-3.5)
- **Matrix-Game 4.0**: output 480×864, 4 RGB frames per latent chunk. The realtime preset uses TAEHV codec, 1 denoising step, CUDA graphs, single GPU — [HF card](https://huggingface.co/Skywork/Matrix-Game-4.0). On one A100-SXM4-80GB: ~38–39 FPS (Castle/Egypt, fixed prompt), ~38.5 FPS (Racing fixed), ~28.9 FPS (Racing dynamic prompt). Skywork stresses these are "not browser presentation FPS or action-to-photon latency" — [MG4 README](https://github.com/SkyworkAI/Matrix-Game/blob/main/Matrix-Game-4/README.md). Up to **67 FPS on RTX 5080** and **58 FPS on RTX 5070 Ti** at 864×480 with SageAttention and fixed prompts — [GitHub README](https://github.com/SkyworkAI/Matrix-Game). The card says "There is no guaranteed frame rate, consumer-GPU memory fit" — [HF card](https://huggingface.co/Skywork/Matrix-Game-4.0)
- **HY-WorldPlay**: "interactive streaming experience at 24 FPS and 720p resolution on 8×H800 GPUs" — [arXiv 2512.14614 HTML](https://arxiv.org/html/2512.14614). The released model is 480p only ("Now we only provide the 480p model") — [HF card](https://huggingface.co/tencent/HY-WorldPlay). Inference memory for the AR distilled model (HunyuanVideo-1.5, 125 frames): sp=8 → 28 GB, sp=4 → 34 GB, sp=1 → 72 GB per GPU. The distilled model is 4 steps — [GitHub README](https://github.com/Tencent-Hunyuan/HY-WorldPlay)
- **Hunyuan-GameCraft-1.0**: tested on 8×H20/H800. Minimum 24 GB ("very slow"), 80 GB recommended. Distilled 8-step mode; one action per 33 frames at 25 FPS — [GitHub README](https://github.com/Tencent-Hunyuan/Hunyuan-GameCraft-1.0). Not truly realtime in the open release (**inference**)
- **GameCraft-2** (no weights): 16 FPS after SageAttention, sequence parallelism and other optimisations. The authors say "further optimization is required to reduce latency for highly reactive gameplay" — [arXiv 2511.23429 HTML](https://arxiv.org/html/2511.23429)
- **Yan** (no weights): Yan-Sim 1080P at 50–60 FPS. Yan-Gen "12-17 FPS on a single NVIDIA H20", 30 FPS on 4×H20. DiT and VAE run on separate GPUs connected by a queue — [arXiv 2508.08601 HTML](https://arxiv.org/html/2508.08601)
- **LingBot-World v1 Fast**: "latency of under 1 second when producing 16 frames per second" — [arXiv 2601.20540](https://arxiv.org/abs/2601.20540). "16 fps throughput when processing 480p videos on a system with one GPU node" (a node, not one GPU) — [arXiv HTML](https://arxiv.org/html/2601.20540). The base model is a 28B MoE "comparable to a dense 14B model" in inference memory. Reference commands use 8 GPUs with FSDP + Ulysses — [paper HTML](https://arxiv.org/html/2601.20540); [HF card](https://huggingface.co/robbyant/lingbot-world-fast)
- **LingBot-World v2**: "sufficient to drive 720p video streams at 60 fps", verified by "over an hour of continuous generation without quality loss". The deployment pipeline adds a spatial and temporal refiner (upsampling + frame interpolation) "compiled into TensorRT engines and executed with multi-GPU parallelism" — [arXiv 2607.07534 HTML](https://arxiv.org/html/2607.07534). Reference commands: 14B causal-fast 480P on 8 GPUs, 1.3B causal-fast on 4 GPUs, 4 steps per chunk, no CFG — [GitHub README](https://github.com/Robbyant/lingbot-world-v2). The 60fps figure therefore likely includes frame interpolation (**inference**). The GPU type for the 60fps claim was not found in the paper text (**gap**)
- **Waypoint-1-Small**: RTX 5090 "should achieve 20-30 FPS"; RTX 6000 Pro Blackwell ~35 FPS — [HF card](https://huggingface.co/Overworld/Waypoint-1-Small)
- **Waypoint-1.5-1B**: family target "up to 720p and 60 FPS". Reference GPU RTX 5090, 56 FPS expected. Table: 4-step unquantised on 5090 → 56 FPS; w8a8 on 5090 → 72 FPS; w8a8 on RTX 3090 → 30 FPS. A 360p tier targets broader gaming PCs and Apple Silicon — [HF card](https://huggingface.co/Overworld/Waypoint-1.5-1B). It generates **4 frames per controller input** (temporal compression), 720p I/O shape `[4,720,1280,3]`. The engine recommends pacing each 4-frame batch while generating the next — [world_engine README](https://github.com/Overworldai/world_engine)
- **Evoke**: 3-step, CFG-free; 1.5 s of 384×640 video every 2.11 s on one H200 (slower than realtime). The interactive UI produces 1.5 s chunks in 1.34 s on **five H200s** at 640×384 — [GitHub README](https://github.com/AlayaLab/Evoke)
- **DreamX-World-5B** (Wan2.2-5B base): 5 s of 720P in 26 s at 40 GB peak on 1×H20; 60 s of 720P in 342 s at 72 GB — offline speed, not realtime — [GitHub README](https://github.com/AMAP-ML/DreamX-World)
- **MIRA**: 5B latent diffusion, "a full 2v2 match can be played inside the model at 20 FPS on a single GPU" (GPU model not stated) — [GitHub README](https://github.com/mira-wm/mira)
- **MineWorld**: Diagonal Decoding gives 4–7 FPS; tested on A100/H100 — [GitHub README](https://github.com/microsoft/mineworld); [arXiv 2504.08388](https://arxiv.org/abs/2504.08388)
- **Lucid-v1**: RTX 4090-grade GPUs "upto 30fps" — [GitHub README](https://github.com/SonicCodes/lucid-v1)
- **Yume-1.5**: runs on an RTX 4090 Laptop (16 GB); 4–50 steps adjustable; tested on A100 — [GitHub README](https://github.com/stdstu12/YUME). No FPS figure found (**gap**)
- **HunyuanWorld-Voyager**: 540p, 60 GB peak on a single 80 GB GPU, 50 steps (offline) — [GitHub README](https://github.com/Tencent-Hunyuan/HunyuanWorld-Voyager)
- **Krea Realtime 14B** (adjacent): 11 fps text-to-video on B200 with 4 steps; 40 GB+ VRAM; KV cache up to 25 GB per GPU; ships a WebSocket server (`release_server.py`) that streams frames — [GitHub README](https://github.com/krea-ai/realtime-video)
- **DIAMOND**: play script default `--fps 15` — [GitHub README](https://github.com/eloialonso/diamond)

### Inferences
- **Per-session GPU economics** split into three tiers:
  - Single consumer or datacenter GPU: Waypoint-1.5, Matrix-Game 4.0, Matrix-Game 2.0, Matrix-Game 3.5, Lucid, MIRA
  - 4–8 GPUs per session: WorldPlay, Matrix-Game 3.0 at 40fps, LingBot v1/v2 14B, Yan-Gen at 30fps
  - Offline: GameCraft-1, Voyager, DreamX, Evoke
- Semafore's Plan 38 multi-GPU "GPU set" replica unit (1–8 GPUs) matches the second tier directly.
- Chunked generation sets a latency floor. WorldPlay predicts 16-frame chunks, LingBot uses chunks with 4 steps, and Waypoint-1.5 emits 4 frames per input. At 24 fps a 16-frame chunk is ~0.67 s of video, so action latency is bounded below by roughly chunk duration plus compute. Matrix-Game 4.0 and Waypoint-1.5 (4-frame chunks, about 67 ms at 60 fps) are better suited to twitchy control.

### Gaps
- Almost no vendor publishes **action-to-photon latency**. Matrix-Game 4.0 explicitly disclaims it; LingBot v1 says "<1 s".
- The GPU type behind LingBot v2's 60 fps, and MIRA's GPU, were not found.
- No independent third-party latency benchmarks were found.

---

## 3. Quality evidence (benchmarks and arenas)

### Takeaway
There is no shared leaderboard. Each lab reports on its own benchmark:
- Skywork: GameWorld Score
- Tencent: WorldScore and its own PSNR/LPIPS long-term protocol
- AlayaLab: WBench
- MeiGen: ELO

The only cross-lab comparisons are inside vendor papers.

### Cited Findings
- Matrix-Game 2.0 vs Oasis on **GameWorld Score**: image quality 0.61 vs 0.27; aesthetic 0.50 vs 0.27; temporal consistency 0.94 vs 0.82; keyboard accuracy 0.91 vs 0.73; mouse accuracy 0.95 vs 0.56; object consistency 0.64 vs 0.18; scenario consistency 0.80 vs 0.84 (Oasis better there) — [HF card](https://huggingface.co/Skywork/Matrix-Game-2.0). Benchmark code: [GameWorldScore](https://github.com/SkyworkAI/Matrix-Game/tree/main/GameWorldScore)
- HY-WorldPlay full model, long-term: PSNR 18.94 / SSIM 0.585 / LPIPS 0.371, vs Matrix-Game-2.0 at 9.57 / 0.205 / 0.631 and GameCraft at 10.09 / 0.287 / 0.614. Short-term PSNR 21.92. Table marks WorldPlay and Matrix-Game-2.0 as realtime — [GitHub README](https://github.com/Tencent-Hunyuan/HY-WorldPlay)
- HunyuanWorld-Voyager reports a WorldScore comparison (values in figure, not extracted) — [GitHub README](https://github.com/Tencent-Hunyuan/HunyuanWorld-Voyager)
- LingBot-World v2 benchmarks its distilled model against closed HappyOyster and Genie 3 and open models (vendor claim) — [arXiv 2607.07534 HTML](https://arxiv.org/html/2607.07534)
- Evoke claims state of the art on WBench "as a three-step world model", with an average score of 82.0 in the update — [GitHub README](https://github.com/AlayaLab/Evoke)
- Infinite-World reports motion smoothness, dynamic degree, aesthetic and image quality, memory, fidelity, action and an ELO rating — [HF card](https://huggingface.co/MeiGen-AI/Infinite-World) (values not extracted)
- MineWorld proposes action-following metrics and claims to beat open diffusion world models — [arXiv 2504.08388](https://arxiv.org/abs/2504.08388)
- GameCraft-2 reports FVD, image quality, dynamics, aesthetic, temporal consistency, RPE trans/rot and FPS vs GameCraft — [arXiv HTML](https://arxiv.org/html/2511.23429)
- New 2026 evaluation repos: WorldOracle (action-conditioned world-model benchmark), WorldSimProbe, and Everfold (a multiplayer world-model benchmark, 0 stars) — [GitHub search](https://github.com/search?q=action-conditioned+world+model)

### Inferences
- Semafore would need its own eval harness (keyboard/mouse accuracy à la GameWorld Score, plus drift over N minutes, plus measured action-to-photon latency) to compare models fairly. Vendor tables are not comparable with each other.

### Gaps
- No independent arena (an LMArena-style leaderboard for world models) was found.
- WorldScore leaderboard values were not fetched.

---

## 4. Streaming behaviour, action granularity, session length, memory/drift

### Takeaway
All modern open models are **causal/autoregressive chunk streamers** with KV cache and few-step distillation (Self-Forcing/DMD). The differences are in input type:
- Discrete keyboard + mouse velocity: Matrix-Game, Waypoint, WorldPlay
- Camera poses + text: LingBot, DreamX, Evoke
- An engine's low-poly frames: Matrix-Game 4.0

Long-horizon memory claims range from "minute-level" (Matrix-Game 2.0, LingBot v1) to "over an hour drift-free" (LingBot v2) and 1000+ frames (Infinite-World).

### Cited Findings
- Matrix-Game 2.0: "mouse/keyboard-to-frame" action injection, "frame-level control", minute-level videos — [HF card](https://huggingface.co/Skywork/Matrix-Game-2.0)
- Matrix-Game 3.0: camera-aware memory, error buffer and frame re-injection for long-horizon consistency — [HF card](https://huggingface.co/Skywork/Matrix-Game-3.0)
- Matrix-Game 4.0: the game engine owns gameplay, physics and input. The model re-renders, and "neural output does not change collision or gameplay". Attention cache of 21 latent frames including a sink. "Long sessions can cause appearance drift" — [HF card](https://huggingface.co/Skywork/Matrix-Game-4.0). Browser client (Safari/Chrome); no client GPU needed — [MG4 README](https://github.com/SkyworkAI/Matrix-Game/blob/main/Matrix-Game-4/README.md)
- WorldPlay: Dual Action Representation for keyboard and mouse; Reconstituted Context Memory; Context Forcing distillation; next-chunk (16-frame) prediction — [arXiv 2512.14614](https://arxiv.org/abs/2512.14614); [HF card](https://huggingface.co/tencent/HY-WorldPlay)
- GameCraft-1: keyboard and mouse unified into continuous camera space — [arXiv 2506.17201](https://arxiv.org/abs/2506.17201)
- GameCraft-2: natural-language plus keyboard and mouse instructions; KV-recache for multi-turn — [arXiv 2511.23429](https://huggingface.co/papers/2511.23429)
- LingBot v2: actions are camera poses plus text prompts. There is an agentic harness: a VLM "Director" proposes events and the video model "Pilot" executes them. A wider action set: attacking, archery, spell-casting, shooting. Local attention 18 + sink 6 in the reference command. The authors note "memory cost grows with the horizon while the available budget is bounded" — [arXiv HTML](https://arxiv.org/html/2607.07534); [HF card](https://huggingface.co/robbyant/lingbot-world-v2-14b-causal-fast)
- Waypoint: `CtrlInput(button={...}, mouse=(x,y) velocity)` plus text. The engine does no input reading itself; the app supplies controls — [HF card](https://huggingface.co/Overworld/Waypoint-1-Small); [world_engine README](https://github.com/Overworldai/world_engine)
- Yume-1.5: keyboard exploration (WASD + mouse arrows decoded from camera trajectories); text-triggered events; context compression with linear attention — [GitHub README](https://github.com/stdstu12/YUME); [arXiv 2512.22096](https://arxiv.org/abs/2512.22096)
- Infinite-World: 1000+ frame memory via a pose-free hierarchical memory compressor, trained on real-world video — [HF card](https://huggingface.co/MeiGen-AI/Infinite-World)
- Evoke: bounded context "however long the session runs"; memory and compute grow linearly — [GitHub README](https://github.com/AlayaLab/Evoke)
- DreamX-World: geometry-guided memory retrieval for revisits; coherent "over hundreds of frames" — [GitHub README](https://github.com/AMAP-ML/DreamX-World)
- MIRA: four players' 9-dim multi-hot keyboard actions at 20 FPS; multiplayer in one model — [GitHub README](https://github.com/mira-wm/mira)
- MineWorld: interleaved visual and action tokens; 16- or 32-frame context — [GitHub README](https://github.com/microsoft/mineworld)

### Inferences
- A session protocol for Semafore needs an action schema that covers:
  - discrete keys plus mouse deltas per frame (Matrix-Game, Waypoint, WorldPlay)
  - 6-DoF camera pose plus text events (LingBot, DreamX, Evoke)
  - multi-player action vectors (MIRA)
  - for Matrix-Game 4.0, an engine-frame upstream channel
- Session state means KV cache plus memory buffers on the GPU. Snapshotting and migrating that state is non-trivial but bounded for sink plus local-window designs (Matrix-Game 4.0's 21 latent frames; LingBot's 18+6).

### Gaps
- Session-length limits for hosted demos and per-session KV-cache memory figures were not found for most models.

---

## 5. Serving stack

### Takeaway
Almost everything ships as **custom PyTorch code** (torchrun + FSDP + Ulysses sequence parallelism, FlashAttention-3/SageAttention, INT8/FP8, CUDA graphs). A few paths are reusable:
- Diffusers ports: Matrix-Game 2.0 modular, FastVideo ports of Matrix-Game 2.0 and WorldPlay, LingBot-fast-diffusers
- NVIDIA **FlashDreams**, a new (2026-04) serving library specifically for interactive autoregressive video/world models
- Krea's WebSocket server pattern

### Cited Findings
- NVIDIA FlashDreams: "high-performance inference and serving library for interactive autoregressive video and world models", 553 stars, created 2026-04-23, licence NOASSERTION; Demo API and Inferencing API — [GitHub](https://github.com/NVIDIA/flashdreams). LingBot v2's paper cites it in its deployment section — [arXiv HTML](https://arxiv.org/html/2607.07534)
- FastVideo (hao-ai-lab): 4,897 stars, Apache-2.0. Hosts `FastVideo/HY-WorldPlay-Bidirectional-Diffusers`, `FastVideo/HY-WorldPlay-AR-Diffusers` and `FastVideo/Matrix-Game-2.0-Base-Distilled-Diffusers` — [GitHub](https://github.com/hao-ai-lab/FastVideo); [HF search](https://huggingface.co/api/models?search=worldplay)
- Diffusers: `diffusers/matrix-game-2-modular`; `robbyant/lingbot-world-fast-diffusers`; `robbyant/lingbot-world-v2-14b-causal-fast-diffusers` — [HF search](https://huggingface.co/api/models?search=lingbot-world)
- Matrix-Game 4.0: custom runtime; per-GPU presets (A100 `realtime`, `rtx5090`, `rtx5080`, `rtx5070ti`, plus `-sage`); FP8 linear layers, fused kernels, CUDA graphs; browser streaming client — [MG4 README](https://github.com/SkyworkAI/Matrix-Game/blob/main/Matrix-Game-4/README.md)
- Matrix-Game 3.0: torchrun FSDP, `--fa_version 3`, `--use_int8`, async VAE on a separate GPU — [HF card](https://huggingface.co/Skywork/Matrix-Game-3.0)
- LingBot v2: FSDP + Ulysses (degree must divide 40 heads for 14B, 12 for 1.3B); TensorRT refiner engines — [GitHub README](https://github.com/Robbyant/lingbot-world-v2); [arXiv HTML](https://arxiv.org/html/2607.07534)
- Waypoint: `world_engine`, with backends for NVIDIA, AMD and Apple Silicon. Third-party ports: `Overworld-Models/taehv1_5-coreml`, `dgrauet/matrix-game-4.0-mlx` — [world_engine README](https://github.com/Overworldai/world_engine); [HF search](https://huggingface.co/api/models?search=matrix-game)
- Voyager uses xDiT USP for multi-GPU — [GitHub README](https://github.com/Tencent-Hunyuan/HunyuanWorld-Voyager)
- Cosmos-Predict2.5 ships its own `cosmos` library and diffusers inference docs — [GitHub docs listing](https://github.com/nvidia-cosmos/cosmos-predict2.5/tree/main/docs)
- No SGLang-diffusion or vLLM support for interactive world models was found in this session (**gap / unverified**)

### Inferences
- Semafore would need a per-model adapter around custom code. FlashDreams is the closest thing to a standard engine and is worth evaluating as a backend. Several 2026 models share the **Wan2.1/2.2 + Self-Forcing/DMD + KV-cache + TAEHV** lineage: Matrix-Game 2/3/3.5/4, LingBot, Waypoint (self-forcing), DreamX, minWM, Krea. One optimised Wan-causal runtime could therefore cover many of them.

### Gaps
- FlashDreams' supported-model list and licence were not extracted.

---

## 6. Closed services (brief context only)

### Takeaway
Closed competitors set the bar at 720p/24fps with minutes of consistency (Genie 3). Open models now match or exceed that on paper: Matrix-Game 3.0 at 720p/40fps on 9 GPUs, and LingBot v2 at 720p/60fps (non-commercial).

### Cited Findings
- Genie 3 (Google DeepMind): navigable "in real time at 24 frames per second, retaining consistency for a few minutes at a resolution of 720p" — [DeepMind blog](https://deepmind.google/blog/genie-3-a-new-frontier-for-world-models/)
- Decart: $300M raised May 2026; Amazon reportedly in talks to buy it for ~$7B (Oct 2026); consumer demos and API. Odyssey: $310M Series B at $1.45B (Jun 2026), closed. Runway GWM-1 launched Dec 2025; GWM Worlds 2 research preview Sep 2026 with audio and "no fixed session limit" — [CTAIO, Nov 2026](https://ctaio.dev/en/physical-ai/world-models/world-model-startups/) (secondary source; funding figures not independently verified)
- Runway GWM-1 is a trio of autoregressive models on Gen-4.5 (Worlds, Robotics, Avatars); the robotics SDK is available per request — [Ars Technica](https://arstechnica.com/ai/2025/12/with-gwm-1-family-of-world-models-runway-shows-ambitions-beyond-hollywood/)
- Odyssey-1 is described as "A Playable World Model" — [Odyssey](https://odyssey.systems/introducing-odyssey-1)
- Reactor hosts LingBot-World v2 realtime — [HF card](https://huggingface.co/robbyant/lingbot-world-v2-14b-causal-fast). That makes Reactor a direct competitor for hosted world-model sessions (**inference**)

### Inferences
- The hosted-session market is being contested by Reactor (open models, hosted) and by Decart, Odyssey and Runway (closed). Semafore's differentiation could be multi-model hosting of permissively licensed models plus BYO fine-tunes.

### Gaps
- Pricing for Reactor, Decart and Odyssey was not gathered.

---

## Summary shortlist for hosting (from findings above; ranking is inference)

| Model | Licence class | Realtime evidence | GPUs/session | Notes |
|---|---|---|---|---|
| Matrix-Game 4.0 (5B ×3 scenes) | commercial (Apache) | ~38 FPS 864×480 on 1×A100; 67 FPS on RTX 5080 | 1 | Needs a game engine upstream; scene-specific |
| Waypoint-1.5-1B | commercial (weights Apache; engine GPL-3.0) | 56 FPS (72 w8a8) 720p on RTX 5090 | 1 | 4 frames per input; consumer-first |
| Matrix-Game 3.5 (5B) | commercial (Apache) | 20 FPS 1280×704 on 1×H100, ~40 GB | 1 | First/third person, patch memory |
| Matrix-Game 2.0 (1.8B) | commercial (MIT) | 25 FPS on 1×H100 | 1 | Most-cited baseline; diffusers/FastVideo ports |
| Matrix-Game 3.0 (5B) | commercial (Apache) | 40 FPS 720p on 8+1 GPUs | 9 | Memory-augmented |
| LingBot-World v1 Fast (14B-class) | commercial (Apache) | 16 fps 480p, <1 s latency, one node | ~8 | Highest HF downloads in category (9.3k/30d) |
| LingBot-World v2 14B / 1.3B | **non_commercial** (CC-BY-NC-SA) | 720p/60fps (multi-GPU + TensorRT refiner) | 4–8 | Hosted by Reactor; needs a licence deal |
| HY-WorldPlay 8B/5B | commercial_conditions (no EU/UK/KR; >1M MAU) | 24 FPS 720p on 8×H800; release is 480p | 1–8 (72 GB at sp=1) | Strong long-term consistency numbers |
| Yume-1.5 5B | commercial (Apache) | no FPS found; runs on 16 GB | 1 | Text events |
| MIRA 5B | commercial (Apache) | 20 FPS on 1 GPU | 1 | Rocket League only; multiplayer |
| Oasis-500m | MIT, click-through gate | (not measured this session) | 1 | Legacy baseline; repo 404 |
| Yan, GameCraft-2, Mirage/Magica, Genie 3, Odyssey | closed / no weights found | — | — | Context only |
