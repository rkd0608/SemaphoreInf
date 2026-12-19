# How realtime video generation and interactive world models are measured (as of 2026-12)

Scope note: research done 2026-12-18 with about 22 search and fetch calls. Paper numbers come from arXiv abstract or HTML pages. Some company numbers came only from aggregator pages, and those are labelled. Several primary pages could not be fetched: Decart's Mirage publication page returned 404, Odyssey's own blog returned no results, and the Artificial Analysis arena page gave only UI text. Treat any claim marked "aggregator" as unverified.

## 1. Latency and throughput metrics in use

### Takeaway
Papers converge on two headline numbers: **throughput FPS** (sustained frames generated per second on a named GPU) and **first-frame latency** (time to the first frame, sometimes called TTFF). StreamDiffusionV2 is the only source found that frames the problem as serving SLOs: minimal TTFF, a per-frame deadline, and low jitter. No paper or company found publishes frame-time p50/p95/p99, action-to-frame latency or glass-to-glass WebRTC latency with a stated method. That gap is an opening for Semafore.

### Cited Findings
- **Self-Forcing** (NeurIPS 2025 Spotlight) reports both throughput and first-frame latency, with every speed test on one NVIDIA H100. Results: chunk-wise model 17.0 FPS with sub-second latency, and they call that low enough for live streaming. — [arXiv HTML 2506.08009](https://arxiv.org/html/2506.08009v1)
- Self-Forcing figures: chunk-wise 17.0 FPS with 0.69 s latency, frame-wise 8.9 FPS with 0.45 s latency. "Latency" means time to the first frame. — [alphaXiv summary](https://www.alphaxiv.org/abs/2506.08009); the project page says about 16 FPS on H100 and about 10 FPS on a 4090 with optimizations — [self-forcing.github.io](https://self-forcing.github.io/)
- Implication: chunk-wise generation trades higher first-frame latency for higher throughput, compared with frame-wise generation. Chunk size is therefore a first-class benchmark parameter — [arXiv HTML 2506.08009](https://arxiv.org/html/2506.08009v1)
- **StreamDiffusionV2** (MLSys 2026) states the serving framing: "time-to-first-frame must be minimal, and every frame must meet a per-frame deadline with low jitter." Offline systems "primarily optimize throughput by batching", while live streaming runs under strict SLOs. — [arXiv 2511.07399](https://arxiv.org/abs/2511.07399)
- StreamDiffusionV2 numbers: first frame within 0.5 s; 58.28 FPS with a 14B model and 64.52 FPS with a 1.3B model, both on **four H100s**, with no TensorRT or quantization. It uses an SLO-aware batching scheduler, pipeline parallelism across denoising steps and layers ("near-linear FPS scaling without violating latency guarantees"), and 1 to 4 denoising steps. — [arXiv 2511.07399](https://arxiv.org/abs/2511.07399)
- **LongLive** sustains 20.7 FPS on one H100, supports videos up to 240 s on one H100, and offers INT8 inference with "marginal quality loss". — [arXiv 2509.22622](https://arxiv.org/abs/2509.22622)
- **Matrix-Game 2.0** (Skywork) is an interactive world model taking frame-level mouse and keyboard actions. It generates "minute-level videos … at 25 FPS". The abstract names no GPU or resolution. — [arXiv 2508.13009](https://arxiv.org/abs/2508.13009). A GitHub issue is titled "Independent single-GPU runtime measurement of Matrix-Game 2.0 — your 25 fps claim reproduces" (issue #96, title only, body not read) — [SkyworkAI/Matrix-Game issues](https://github.com/SkyworkAI/Matrix-Game/issues)
- Matrix-Game 3.0 is described as 720p realtime with long-horizon memory, "up to 40" FPS (aggregator review, not verified) — [themoonlight.io review](https://www.themoonlight.io/en/review/matrix-game-30-real-time-and-streaming-interactive-world-model-with-long-horizon-memory)
- **Krea Realtime 14B**: 11 FPS on one NVIDIA B200. Users see first frames within about 1 s, and prompts can change mid-stream. — [Krea blog](https://www.krea.ai/blog/krea-realtime-14b)
- **Decart MirageLSD**: "less than 40 milliseconds" latency at 24 FPS, for unlimited-length video-to-video (aggregator; Decart's own page returned 404) — [aisharenet](https://aisharenet.com/en/miragelsd/), [AIbase](https://www.aibase.com/news/19763). Decart's site describes "realtime world models" running "at millisecond latency" — [decart.ai](https://decart.ai/publications/mirage)
- **Odyssey-2**: 20 FPS per one directory; Odyssey-2 Pro at 24 FPS and 720p per another (aggregators, not verified) — [aixploria](https://www.aixploria.com/en/odyssey-2-ai-video-generator/), [SourceForge](https://sourceforge.net/software/product/Odyssey-2-Pro/)
- **Glass-to-glass method** (Amazon IVS example): the broadcaster burns a QR-code clock into each frame, and the viewer decodes it and subtracts from its own clock. Both clocks must be synchronized. Measured 225 to 265 ms under good conditions against a claim of under 300 ms. — [AWS Builder Center](https://builder.aws.com/content/3HSKUExqs1fPmQLt7pX5Kk1Qvjp/benchmarking-glass-to-glass-latency-for-amazon-ivs-real-time-streaming)
- Definition: glass-to-glass latency is the time from capture at the source lens to display on the receiving screen — [Transitive Robotics](https://transitiverobotics.com/blog/webrtc-latency-breakdown/), [RidgeRun](https://developer.ridgerun.com/wiki/index.php/Jetson_glass_to_glass_latency). Typical WebRTC production latency is 300 to 800 ms (vendor blog) — [RTC League](https://rtcleague.com/blogs/realtime-streaming-best-practices)

### Inferences
- "FPS" in papers is model throughput on a warm GPU with batch 1. It is not the frame rate delivered to the user over a network. "Latency" in papers means TTFF, not per-action latency. A credible Semafore benchmark should report both lab numbers (so they compare with papers) and delivered numbers (WebRTC receiver FPS, glass-to-glass latency).
- For chunked autoregressive models, per-action latency is bounded below by chunk duration plus chunk compute time. Report chunk size (frames), chunk compute time and resulting action-to-frame latency together.
- Multi-GPU results (StreamDiffusionV2 uses 4×H100) must be normalized as FPS per GPU or sessions per GPU, or they are not comparable to single-GPU papers.

### Gaps
- CausVid's eval section was not fetched, so its exact latency and FPS definitions are unconfirmed.
- No source found publishes frame-time p95/p99, jitter distributions or action-to-photon latency for any generative video model.
- fal's realtime latency claims were not found.

## 2. Quality metrics

### Takeaway
**VBench** (16 dimensions) is the default quality score in realtime papers (Self-Forcing, LongLive), and VBench-2.0 adds 18 "intrinsic faithfulness" dimensions. For world models, **WorldScore** (controllability, quality, dynamics) is the unified benchmark. Since 2026 a wave of memory and action benchmarks has appeared: MIND, WorldMemBench, WBench-Long, R2M-Bench, CohereBench, iWorld-Bench. Human preference is captured by the Artificial Analysis Video Arena (Elo).

### Cited Findings
- **VBench** splits quality into 16 dimensions: subject consistency, background consistency, temporal flickering, motion smoothness, dynamic degree, aesthetic quality, imaging quality, object class, multiple objects, human action, color, spatial relationship, scene, appearance style, temporal style and overall consistency. — [VBench project](https://vchitect.github.io/VBench-project/). Most dimensions correlate with human judgment at ρ > 0.9; the lowest is Color at ρ = 0.6 (secondary summary) — [Medium explainer](https://medium.com/@aminfadaeinejad.edu/vbench-why-we-needed-to-rethink-how-we-evaluate-video-generation-bddb8350f897)
- **VBench-2.0** has 5 categories (Human Fidelity, Controllability, Creativity, Physics, Commonsense) and 18 fine-grained dimensions — [VBench GitHub](https://github.com/Vchitect/VBench), [HF papers](https://huggingface.co/papers?q=VBench), [arXiv 2503.21755](https://arxiv.org/html/2503.21755v1)
- Self-Forcing claims the highest VBench scores among the models it compared, at realtime throughput — [arXiv HTML 2506.08009](https://arxiv.org/html/2506.08009v1). LongLive reports "strong performance on VBench in both short and long videos" — [arXiv 2509.22622](https://arxiv.org/abs/2509.22622)
- **WorldScore** (Duan, Yu, Chen, Fei-Fei, Wu): 3,000 test examples spanning 3D, 4D, image-to-video and text-to-video models. Two aggregate scores: WorldScore-Static (controllability + quality) and WorldScore-Dynamic (adds dynamics). Sub-metrics: Camera Ctrl, Object Ctrl, Content Align, 3D Consist, Photo Consist, Style Consist, Subjective Qual, Motion Acc, Motion Mag, Motion Smooth. — [WorldScore site](https://haoyi-duan.github.io/WorldScore/), [arXiv 2504.00983](https://arxiv.org/html/2504.00983v2). Example rows: Gen-3 Static 60.71 / Dynamic 57.58; Wan2.1 57.56 / 52.85 — [WorldScore site](https://haoyi-duan.github.io/WorldScore/)
- **MIND** (2026): a closed-loop "revisited" benchmark for memory consistency and action control. 250 videos at 1080p and 24 FPS: 100 first-person + 100 third-person in a shared action space, plus 25 + 25 across varied action spaces (movement speeds, camera rotation angles), over 8 scenes. — [arXiv 2602.08025](https://arxiv.org/abs/2602.08025)
- **CohereBench** (CohereWorld, 2026-12) evaluates cross-action-branch consistency and long-horizon loop consistency, alongside action following and visual quality — [arXiv 2612.02452](https://arxiv.org/html/2612.02452v1)
- **WorldMemBench** (2026) covers revisit consistency and coherent world evolution. It cites WBench (multi-turn interaction), WorldMark (standardized control across model interfaces), MBench and STEVO-Bench. MBench and STEVO-Bench "report that models with strong spatial consistency tend to keep scenes static", a known gaming risk for consistency metrics. — [arXiv 2610.19063](https://arxiv.org/html/2610.19063v1)
- R2M-Bench measures revisit memory — [arXiv 2608.27328](https://arxiv.org/html/2608.27328v1). iWorld-Bench measures interaction abilities — [arXiv 2605.03941](https://arxiv.org/html/2605.03941v1). ReWorld tests revisits at k=48 and k=96 steps and notes that "a shorter path generally yields higher revisit scores", so path length must be controlled — [arXiv 2608.23565](https://arxiv.org/html/2608.23565v1)
- **Human preference**: the Artificial Analysis Video Arena collects blind pairwise votes ("choosing your preferred video without knowing the provider"). It now includes audio and recommends headphones. — [Artificial Analysis Video Arena](https://artificialanalysis.ai/video/arena). AA also runs an AA-Video-Editing benchmark ranked by Elo — [AA on X](https://x.com/ArtificialAnlys/status/2128653360329093465). Lambda ran a text-to-video Elo leaderboard of open models with published generation parameters — [Lambda T2V leaderboard](https://t2vleaderboard.lambda.ai/leaderboard)

### Inferences
- For a first Semafore run, VBench (selected dimensions) is the only quality metric with broad comparability to realtime papers. WorldScore and MIND suit world models. Serving infrastructure should not change quality unless it quantizes or changes step count. So the key quality claim is "**no VBench delta versus reference**" at a given FPS, not a new absolute score.

### Gaps
- No primary source fetched for FVD use in realtime papers, or for lip-sync metrics (Sync-C/Sync-D, LSE-C/LSE-D) in realtime avatar work. The searches returned only vendor blogs. Treat avatar lip-sync metrics as unverified here.
- The VBench-Long protocol details (how long videos are split and scored) were not fetched.
- The current Artificial Analysis arena methodology page (vote counts, Elo/Bradley-Terry details) was not retrievable.

## 3. Long-session behaviour: drift and error accumulation

### Takeaway
Drift is now measured explicitly. WBench-Long (2026-12) runs sessions from 1 minute to 1 hour and shows sharp memory decay: the best model passes 82.52% of revisits within 2 minutes but only 19.39% beyond 10 minutes. Industry write-ups (Krea) name error accumulation, first-frame distribution shift and repetitive motion as the long-form failure modes.

### Cited Findings
- **WBench-Long**: 840 first-person navigation sessions across 120 environments, lasting 1 minute to 1 hour, run on 17 open-weight models. The method uses equal-duration inverse-action scripts, local motion estimation (to limit pose-estimation drift) and gated revisit verification (to exclude stationary or collapsed rollouts). It was validated with controlled failure tests and human studies. Findings: nearly half the models hit their native generation limits within minutes; of the 9 models that generate for an hour, 6 show a statistically significant rise in rotation error on identical commands; revisit success falls as the interval grows (82.52% within 2 min vs 19.39% beyond 10 min for the strongest model). — [arXiv 2612.05396](https://arxiv.org/abs/2612.05396)
- **WorldPager** ran a 37.5-minute session with long-gap recall, measuring revisit consistency as an LPIPS difference with confidence intervals. — [arXiv 2610.35529](https://arxiv.org/html/2610.35529v1)
- **Krea** names the long-form challenges as first-frame distribution shift, error accumulation, repetitive motion and performance. Mitigations: first-frame anchoring, KV-cache recomputation, a shorter context window, KV-cache attention bias and prompt interpolation. — [Krea blog](https://www.krea.ai/blog/krea-realtime-14b)
- LongLive: up to 240 s on one H100 using frame sink plus short-window attention and KV-recache for prompt switches — [arXiv 2509.22622](https://arxiv.org/abs/2509.22622). StreamDiffusionV2 uses a sink-token-guided rolling KV cache — [arXiv 2511.07399](https://arxiv.org/abs/2511.07399)
- A world-model benchmark covering 600+ cases with 10 to 60 s of WASD interaction ("WorldRoamBench", arXiv 2606.31672) appeared in search snippets, but the ADS record returned "not found" — [ADS link](https://ui.adsabs.harvard.edu/abs/arXiv:2606.31672). Treat as unverified.

### Inferences
- A platform benchmark should also measure **systems drift**: FPS, frame-time p99 and GPU memory at t = 1, 5, 10, 30 and 60 min. KV-cache growth and rolling-cache strategies can degrade throughput or cause OOM in long sessions, separately from visual drift. This is where infrastructure claims ("stable p99 over 60 minutes") are credible and rarely published.

### Gaps
- No standard published metric was found that pairs per-minute VBench-style quality curves with session length for text-to-video streaming models (as opposed to world models).

## 4. Cost metrics

### Takeaway
Realtime vendors price **per second of active generation**. Decart charges $0.01 to $0.04 per second at 720p, i.e. $0.60 to $2.40 per minute. No one found publishes sessions per GPU or $ per session-minute from the operator's side. Artificial Analysis quotes $/minute for (non-realtime) video models.

### Cited Findings
- **Decart realtime pricing** at 720p: Lucy 2.6 / 2.5 / VTON 3.6 / 3.5 at $0.02/sec ($0.04/sec in "fast mode"); Lucy Restyle 2 at $0.01/sec. Batch video models cost $0.04/sec at 720p. — [Decart pricing docs](https://docs.platform.decart.ai/getting-started/pricing)
- Lucy 2.5 realtime is also sold through fal at $0.02/sec — [LiteLLM model catalog](https://models.litellm.ai/models/lucy-2-5-realtime)
- A third-party blog cites about $0.05/sec and "$9.00 per user session" for Lucy 2.0 virtual try-on. This conflicts with the current $0.02/sec docs and is probably an older price. — [genlook blog](https://genlook.app/blog/decart-ai-lucy-2-realtime-virtual-try-on)
- Artificial Analysis reports $/min alongside Elo (e.g. a model "at $6.26/min" in its AA-Video-Editing refresh) — [AA on X](https://x.com/ArtificialAnlys/status/2128653360329093465)

### Inferences
- $0.02/sec equals $72 per session-hour. At an H100 rental cost of a few dollars per hour, one realtime session per GPU leaves large gross margin. Two numbers Semafore can publish that vendors don't: **sessions per GPU at an SLO** (e.g. ≥24 FPS delivered, p99 frame time ≤ 1.5× the frame interval) and **$ per session-minute at cost**.

### Gaps
- Odyssey's and fal's own per-minute or per-hour prices, and any public "sessions per GPU" figure, were not found.

## 5. Leaderboards specific to realtime, streaming or world models

### Takeaway
No public leaderboard ranks **realtime serving performance** (latency, FPS, cost) for video or world models. Quality leaderboards exist: VBench and VBench-2.0, WorldScore, the Artificial Analysis Video Arena, and paper-hosted benchmarks such as MIND, WBench-Long and WorldMemBench.

### Cited Findings
- VBench leaderboard — [VBench project](https://vchitect.github.io/VBench-project/)
- WorldScore leaderboard (3D, 4D, image-to-video, text-to-video) — [WorldScore site](https://haoyi-duan.github.io/WorldScore/)
- Artificial Analysis Video Arena (blind preference, audio-aware) — [AA Video Arena](https://artificialanalysis.ai/video/arena)
- WBench-Long (17 open-weight models, 1 min to 1 h) — [arXiv 2612.05396](https://arxiv.org/abs/2612.05396); MIND — [arXiv 2602.08025](https://arxiv.org/abs/2602.08025); WorldBench (physics concepts) — [world-bench.github.io](https://world-bench.github.io/)

### Inferences
- A "realtime video serving" leaderboard (TTFF, delivered FPS, frame-time p99, glass-to-glass latency, sessions per GPU, $/session-minute) appears to be unclaimed ground.

### Gaps
- It is not confirmed whether Artificial Analysis publishes realtime-specific speed metrics for video (it does publish LLM speed per provider).

## 6. Practical benchmark-design advice

### Takeaway
Anchor to what papers report (one named GPU, warm, batch 1, FPS + TTFF, VBench) so numbers compare. Then add the serving layer papers skip: delivered FPS, frame-time percentiles and jitter, action-to-frame and glass-to-glass latency, concurrency (sessions per GPU at an SLO), cold vs warm start, and hour-long stability.

### Cited Findings
- Common operating points in sources: 16 to 17 FPS (Self-Forcing, H100), 20.7 FPS (LongLive, H100), 24 FPS (MirageLSD per aggregators; MIND's dataset), 25 FPS (Matrix-Game 2.0), 11 FPS (Krea 14B, B200), 58 to 64 FPS (StreamDiffusionV2, 4×H100) — [Self-Forcing](https://arxiv.org/html/2506.08009v1), [LongLive](https://arxiv.org/abs/2509.22622), [aisharenet](https://aisharenet.com/en/miragelsd/), [MIND](https://arxiv.org/abs/2602.08025), [Matrix-Game 2.0](https://arxiv.org/abs/2508.13009), [Krea](https://www.krea.ai/blog/krea-realtime-14b), [StreamDiffusionV2](https://arxiv.org/abs/2511.07399)
- Resolution tier: 720p is the commercial pricing tier at Decart — [Decart pricing](https://docs.platform.decart.ai/getting-started/pricing). Odyssey-2 Pro is described at 720p/24 FPS (aggregator) — [SourceForge](https://sourceforge.net/software/product/Odyssey-2-Pro/)
- Step count is a quality and latency knob: StreamDiffusionV2 supports 1 to 4 denoising steps for ultra-low-latency vs higher-quality modes — [arXiv 2511.07399](https://arxiv.org/abs/2511.07399)
- Serving SLO framing: TTFF, per-frame deadline, low jitter — [arXiv 2511.07399](https://arxiv.org/abs/2511.07399)
- Glass-to-glass method: timestamp/QR overlay with synchronized clocks; test the variables that change results — [AWS Builder Center](https://builder.aws.com/content/3HSKUExqs1fPmQLt7pX5Kk1Qvjp/benchmarking-glass-to-glass-latency-for-amazon-ivs-real-time-streaming)
- Long-horizon protocols: inverse-action scripts and gated revisits avoid rewarding static or collapsed rollouts — [WBench-Long](https://arxiv.org/abs/2612.05396); consistency metrics can be gamed by static scenes — [WorldMemBench](https://arxiv.org/html/2610.19063v1)

### Inferences (proposed first-run design for Semafore; not sourced practice)
- **Models**: one open text-to-video streaming model (Self-Forcing or LongLive, 1.3B) and one open world model (Matrix-Game 2.0). Both have paper baselines to reproduce first, which proves the setup is honest.
- **Tiers**: 480p (the paper-native, comparable tier) and 720p (the commercial tier); targets of 16, 24 and 30 FPS delivered.
- **Metrics per run**: TTFF (cold, warm-pool, and warm with model resident); sustained generated FPS; delivered FPS at the WebRTC receiver; frame-time p50/p95/p99 and jitter (standard deviation of inter-frame interval); deadline-miss rate (% of frames later than 1/target FPS); chunk compute time; action-to-frame latency (inject a keystroke, detect the visual change); glass-to-glass latency (timestamp overlay); GPU memory and FPS at 1, 10, 30 and 60 min.
- **Concurrency**: sweep sessions per GPU (1, 2, 4, …) and report the maximum count that meets the SLO; derive $/session-minute from GPU hourly cost.
- **Network**: test clean LAN plus emulated profiles (e.g. 50 ms RTT, 1% loss, jitter) and report how delivered FPS and latency degrade.
- **Quality guardrail**: VBench subset (subject/background consistency, motion smoothness, imaging/aesthetic quality) versus the reference implementation, to show the optimizations cost no quality. Add WorldScore or a MIND-style revisit check for the world model.
- **Disclosure**: GPU model and count, driver, precision (BF16/INT8/FP8), steps, chunk size, resolution, prompt set, seeds and run date.

### Gaps
- No published industry standard was found for action-to-photon measurement in generative world models, or for network-jitter testing of generative video streams. The proposals above are inferences, not established practice.
