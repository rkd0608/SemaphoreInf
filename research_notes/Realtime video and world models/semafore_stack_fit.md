# Semafore's own stack: fit for realtime video, avatar and interactive world models

Scope: local files only, read 2026-12-18. SemaphoreInf = `/Users/rakshitdwivedi/SemaphoreInf` (paths below are relative to it unless they start with `semafore-engines/`, which means `/Users/rakshitdwivedi/semafore-engines`). Citations are `path:line`. Nothing was edited or committed in either repo.

## Q1. What the platform already supports and has decided (transport, media, billing, GPU sets, SLOs, pricing)

### Takeaway
The platform is modality-agnostic by rule and will carry video, but only as opaque bytes. The gateway relays WebSocket or WebRTC signalling and never reads payloads, and WebRTC media is owned by the app. The new public `/v1/realtime` API, billing and catalog are written for speech only: the formats are audio-only, the unit is the connected minute, and prices are cost-plus from measured sessions per replica. Nobody owns video encoding (NVENC, WebRTC video tracks) yet. The SDK's world stream sends JPEG/PNG/WebP/RGB24 frames, not encoded video. Only 1-GPU replicas are qualified; 2/4/8 are designed but not proven.

### Cited findings
**Base contract and modality-agnostic rule**
- ADR-056 (accepted 2026-11-07) quotes the user: any realtime model, "realtime voice ai model, realtime world model or anything", should run without the customer worrying about it. The app spec is an image, a port and a protocol ("WebSocket, WebRTC signalling or HTTP streaming"), a health check, GPU type and count, sessions per replica (default 1), and idle and recycle settings. — `docs/adr/0056-black-box-realtime-app-contract.md:11-25`
- The platform "proxies bytes without interpreting them", "meters session-minutes and scales on session demand". No model names, engines or protocols are allowed in base-tier code. — `docs/adr/0056-black-box-realtime-app-contract.md:26-36`
- Standing user rule (2026-11-27): "the platform must stay modality-agnostic - realtime voice, interactive world models, later robotics control. No payload reading or modality switches in platform code; benchmarks cover traffic shapes (conversational, generative stream, control loop)". — `docs/context/CONTINUATION_STATE.json` (constraints list; string beginning "User 2026-11-27")
- Session recordings "carry frames and references, never" decoded media, so platform code stays modality-agnostic. — `docs/adr/0132-session-recording.md:35`
- ADR-129: "A realtime session that slows down is a failed session: audio stutters, video stalls". Under a 10× burst, admitted sessions keep their "frame/audio rhythm". — `docs/adr/0129-overload-protects-admitted-sessions.md:8,33`

**Transport: video passthrough already exercised, but app-owned**
- WebRTC resident reattach keeps "Application signaling and media negotiation ... app-owned". It needs grant admission, mTLS to the worker and a managed TURN relay, with a 30 s grace. — `docs/adr/0078-webrtc-resident-reattach.md:5-8`
- The load harness's WebRTC probe uses Chrome "with the CPU video fixture. It observes decoded pixels and tracks color changes after data-channel controls". So a video-out, control-in WebRTC session through the gateway has been tested on CPU. — `docs/adr/0076-profiled-load-and-decoded-media.md:13-16`
- Client and path timing records "presented frame interval and selected ICE pair RTT" but "does not ... measure video playback delay". — `docs/adr/0083-client-and-path-timing.md:15-18`
- ADR-151 `/v1/realtime/calls`: the gateway sends the SDP offer as one opaque frame and returns the app's first frame as the SDP answer. It "does not parse either". JSON events go over the `oai-events` data channel. TURN credentials come from `client_secrets`. — `docs/adr/0151-realtime-speech-api.md:551-575`

**Media formats: audio only in the public API; stills and raw frames in the SDK**
- ADR-151 formats are `audio/pcm` (24 kHz default), `audio/pcmu` and `audio/pcma`, with Opus over WebSocket deferred to phase 2. "Any other format → `unsupported_parameter`". The `capabilities` object lists only audio input and output formats, voices and turn modes. — `docs/adr/0151-realtime-speech-api.md:263-300`
- Catalog `modality`/categories are `speech_to_speech`, `speech`, `speech_recognition` and `world_model`. A world-model category exists, but nothing video-specific. — `docs/adr/0152-model-catalog-revisions-licences.md:75`; `pkg/modelapi/catalog.go:19`
- Runtime SDK (Plan 30 S3, 2026-12-06), feature `world.stream`:
  - frames are binary kind 4 with a 36-byte header (episode, seq, `action_seq`, `pts_ms`);
  - "a two-frame queue drops rather than waits";
  - the client sends `world.action` (latest wins) and `world.control` (reset/pause/resume);
  - a browser `WorldView` draws "rgb24 or jpeg/png/webp" frames on a canvas.
  — `docs/plan/30-semafore-runtime-sdk.md:283-285`
- The SDK's `FrameCodec` enum is `Jpeg | Png | Webp | Rgb24`. A grep of `sdk/crates` and `pkg` finds no H.264, VP8 or NVENC code; the only hit was the WebP magic bytes in a test. — `sdk/crates/semafore-models/src/world.rs:24-31`; `sdk/crates/semafore-protocol/tests/wire.rs:153`
- Camera input: the user chose "a continuous camera stream at the agreed 1 frame/s ... instead of encoded video now". Stills are capped at 256 KiB. — `docs/plan/30-semafore-runtime-sdk.md:259,262`
- WebRTC in the SDK carries Opus audio RTP plus a `control` data channel. No video RTP track is described. — `docs/plan/30-semafore-runtime-sdk.md:285`
- Video encoding has no owner. The engines repo staged a proposal:
  - SDK `semafore-media` does NVENC, pacing and the WebRTC video track;
  - the engine hands NV12 frames over on the GPU;
  - the gateway counts session-seconds per resolution tier;
  - the app contract may need a "this app emits video" declaration so the platform can reserve NVENC sessions per GPU.

  Status: "Not decided". — `semafore-engines/docs/pending-semaphoreinf/video-encoding-ownership.md:1-34`
- The engines plan notes that raw 720p60 is "about 166 MB/s per session, too much to ship off the GPU host", and that the "SDK today carries audio (Opus) only". — `semafore-engines/docs/engine/world-waypoint-plan.md:107-119`

**Session limits and billing unit**
- Catalog sessions are limited to 60 min max, 120 s idle with no client-to-server frame, and 10 s to the first client event. The idle timer counts client-to-server frames only, so a continuously generating model does not keep an abandoned session alive. — `docs/adr/0151-realtime-speech-api.md:388-400`
- Billing:
  - per connected second from the first upstream frame (`session.created`), or from the SDP answer for `/calls`;
  - "Queueing, cold start, warm-up and failed setup are free";
  - amount = `floor(seconds × price_micros_per_minute / 60)`;
  - "never from the container".

  — `docs/adr/0151-realtime-speech-api.md:578-597`
- Dedicated and own apps are not charged per second. The owner pays per GPU-second of replica time. — `docs/adr/0151-realtime-speech-api.md:711-716`
- B8 dedicated billing:
  - every customer GPU app is charged per GPU-second, from replica ready to release;
  - "Cold starts and failed starts are ours";
  - example: `floor(2 × 90500 × 3e6 / 3.6e6)` µ$ for 2 GPUs at $3/GPU-hour.

  — `docs/plan/39-b8-dedicated-billing.md:104,125-128`
- Engines plan: the unit for world/video is "Session-seconds at a resolution tier; the gateway counts them". — `semafore-engines/docs/engine/world-waypoint-plan.md:136`
- Model APIs plan prices interactive video/world models "per generated second (by resolution) or per session minute", with cost basis "frames per GPU-second". — `semafore-engines/docs/plan/model-apis.md:62-66`

**Pricing formula and margins**
- ADR-152 §6.2:
  - `cost_per_session_minute = gpu_hourly_cost × gpus_per_replica ÷ (60 × sustainable_sessions_per_replica × planned_utilisation)`;
  - `price = cost ÷ (1 − margin)`;
  - utilisation 50% for scale-to-zero previews, 40% for warm pilots;
  - margins: tuned ≥ 70%; preview 50% target with a 40% floor; company ~60%; never below cost;
  - sessions per replica come from "our own measured" capacity-at-SLO report, "never a vendor figure".

  — `docs/adr/0152-model-catalog-revisions-licences.md:200-229`
- Plan 39 §9 writes the same rule as "Price = cost × (1 + margin)". That is inconsistent with ADR-152's `÷ (1 − margin)`: at 50%, ×1.5 versus ×2. ADR-152 is the accepted contract. — `docs/plan/39-open-model-releases.md:259-266`
- Dedicated GPU time: 50% margin ("price ≈ 2× our reviewed cost per GPU-hour"), 40% floor; tuned catalog 70%+. The schema enforces `3 × price ≥ 5 × cost`. — `docs/plan/39-b8-dedicated-billing.md:129-137,152-154`
- Price records are immutable, with frozen inputs and per-minute public units billed per second. Increases need 30 days' notice. — `docs/adr/0152-model-catalog-revisions-licences.md:231-239`
- Preview loss cap: $300 per model per month and $2,000 across all previews. Past the cap a model becomes "start on request". There is a 30-day review. — `docs/adr/0152-model-catalog-revisions-licences.md:241-262`
- If a computed preview price is "far above comparable public prices", the model stays playground-only until tuned. It is not priced below the floor. — `docs/adr/0152-model-catalog-revisions-licences.md:223-225`

**GPU sets (Plan 38)**
- A replica is "one container with a GPU set of 1, 2, 4 or 8 GPUs on one host", allocated all-or-nothing inside one NVLink/NVSwitch domain. "world and large omni models need 2–8". Multi-node is a later primitive, "started when a customer model needs more than 8 GPUs". — `docs/plan/38-multi-gpu-first-class.md:13-27`
- Audit: "Matrix-Game 3.0 deferred because it needs 8+1 GPUs"; "Every first-party app declares 1×H100". — `docs/plan/38-multi-gpu-first-class.md:49`
- Status: "only 1 GPU is qualified until M6 runs". M6 (paid) qualifies 1/2/4/8 on one 8-GPU H100/H200 host. The docs say "Qualified so far: 1 GPU per replica (H100 on Nebius)". — `docs/plan/38-multi-gpu-first-class.md:65,68,85`
- Open question: which design-partner models set the first qualified sizes, "(for example 2×H200 for an omni model, 8×H100 for a world model)". World models are named as a later multi-GPU M6 workload. — `docs/plan/38-multi-gpu-first-class.md:339,349-350`

**Cold start, snapshots, warm pool**
- ADR-153 (2026-12-18) builds cold start in three layers: prepared engines, prepared artifacts (startup cache + GPU snapshot + base layers) and a warm host pool. H100 p95 targets:
  - TTS ≤ 3 s from snapshot;
  - Qwen3-Omni on 2 GPUs (~70 GB) ≤ 20 s;
  - fresh VM ≤ 3–4 min, for ≤ 5% of starts.

  — `docs/adr/0153-modal-level-cold-start.md:1-3,40-50`
- Measured: a fresh Nebius H100 took 557 s to admittable. Engine start-to-ready was 370–600 s, mostly JIT compiles. The warm pool costs "~$2,200–3,300 a month per H100". — `docs/adr/0153-modal-level-cold-start.md:16-17,83`
- ADR-127: "world models with large GPU footprints may gain less" from snapshot restore, which is bounded by snapshot size and disk speed. — `docs/adr/0127-gpu-snapshot-restore.md:69-70`
- Plan 39 B6: cold start measured at about 20 minutes; scale-to-zero previews are "unusable" until it is fixed. — `docs/plan/39-open-model-releases.md:217,323`

**SLO definitions for world models (engines repo, provisional)**
- Family 3 (Waypoint) "at the SLO" means ≥ 95% of target fps, frame-interval p99 ≤ 2× nominal and input-to-frame p95 ≤ 150 ms. Targets:
  - TTFF p95 ≤ 500 ms engine / ≤ 800 ms end to end;
  - ≥ 30 fps at 1024×512;
  - sessions per GPU ≥ 2× the best open baseline;
  - fast refusal (close 1013) past capacity.

  — `semafore-engines/docs/engine/metrics.md:88-118`
- The plan targets "≥ 30 fps at 720p for every session at target load; 60 fps tier priced separately", plus a quality gate (FVD/LPIPS plus action-following). Kill criterion GW3: if the open baseline already meets targets, or ours cannot reach 1.5× its sessions per GPU, stop and serve the open engine. — `semafore-engines/docs/engine/world-waypoint-plan.md:166-186`

### Inferences
- Hosting a customer's realtime video or world container today is a black-box app (ADR-056) whose own process does WebRTC video. The platform relays signalling and TURN and meters time. This is "supported" by contract and by the CPU video probe, but no GPU world model has run through the gateway.
- The `/v1/realtime` catalog path (ADR-151/152) cannot list a video model as written. Formats, `capabilities` and the turn/duplex fields are all speech-shaped. A world/video catalog entry needs an ADR-151 extension, or a sibling front door with video formats, frame-rate and resolution-tier fields. The per-second billing clock and payload-blind relay carry over unchanged.
- Resolution tiers or fps tiers would need either separate catalog revisions/apps per tier or a new price dimension. ADR-152 prices one `micros_per_minute` per revision.
- The NVENC ownership decision is the main platform gap for video. It also touches placement: NVENC sessions per GPU become a schedulable resource (`video-encoding-ownership.md` Q2).

### Gaps
- No ADR in `docs/adr/` (153 files listed, 0001–0153) mentions NVENC, H.264/AV1 or WebRTC video tracks. The ownership question is only in the engines repo's staged folder.
- No SemaphoreInf SLO definition exists for video sessions. The only definitions are the engines repo's provisional Family 3 targets.
- Does ADR-151's 120 s client-to-server idle rule suit passive watch-mode video (prompt-only interactive video with few client events)? Not discussed anywhere.

## Q2. What "Open models targets and moat" already concluded about video and world models, and what it left open

### Takeaway
The report put world and avatar models in a "Later" tier behind open speech-to-speech. It set provisional targets (≥ 20 FPS at 720p, ≤ 150 ms input-to-frame, ≤ $0.50/min). It proposed "realtime acceleration as a service" with a world-model team as the first design partner, and Waypoint-1.5 at ≥ 20 FPS at 720p on one H100 as the in-house proof. It left world-model timing (Q1 2027 or wait), demand size and real GPU cost as open decisions.

### Cited findings
- Executive line: serve open duplex S2S models now, "and Apache-licensed world models after that". — `reports/Open models targets and moat.md:3`
- Open world models under Apache/MIT: Waypoint-1.5, Matrix-Game-4.0, LingBot-World-fast, DreamX-World-5B and ABot-World-0. "Download counts are in the hundreds to low thousands ... so demand is early. fal and Reactor are already building realtime world-model hosting." — `reports/Open models targets and moat.md:44`
- Tiers:
  - "Later": Waypoint-1.5, Matrix-Game-4.0, LongCat-Video-Avatar 1.6 and Live-Avatar;
  - "Do not host": LingBot-World v2 (cc-by-nc-sa) and others.

  — `reports/Open models targets and moat.md:58-59`
- Targets row: "World models | ≥ 20 FPS at 720p, ≤ 150 ms input-to-frame, ≤ $0.50/min | Odyssey's 16 FPS SLA; Decart 22 FPS at $0.02/s; World Labs $0.50/min (all secondary)". — `reports/Open models targets and moat.md:158`
- Moat option 2, acceleration as a service:
  - demand evidence: Odyssey-2 Max at 6.3 FPS on H100 against a 16 FPS SLA (secondary);
  - first milestone: an external model at 2× baseline FPS or sessions per GPU in 4 weeks;
  - in-house proof: "Waypoint-1.5 at 20 FPS or more at 720p on one H100".
  — `reports/Open models targets and moat.md:203-213`
- Recommended build order: option 3 (public benchmarks) in Q1 2027, then option 2 "with one or two design partners, a world-model team first", then option 1. — `reports/Open models targets and moat.md:246`
- Open decision: "World-model timing | Start Waypoint-1.5 or Matrix-Game-4.0 hosting in Q1 2027, or wait for demand". — `reports/Open models targets and moat.md:260`
- GPU cost basis open: "Use actual Nebius or AWS H100 rates in place of the $2.50/hr assumption". — `reports/Open models targets and moat.md:257`
- Notes, competitor metrics:
  - Reactor claims "under 50 ms frame latency", has no public rates and hosts Helios and LingBot-World;
  - Decart Oasis 3: 22 FPS, about $1.20/min (secondary);
  - World Labs: $0.50/min;
  - Odyssey-1: $1–2 per user-hour (dated);
  - "No independent world-model latency measurement exists";
  - "competitive" means ≥ 16 FPS sustained, 20–24 FPS to match Decart and Odyssey.

  — `research_notes/Open models targets and moat/competitor_metrics.md:310-361`
- Notes, landscape:
  - LongCat-Video-Avatar 1.6 is MIT; fal hosts it as offline audio-to-video at $0.30 per video-second (720p);
  - fal lists LingBot World 2 as research-only at $0.00125 per compute-second (secondary);
  - fal publishes a Matrix-Game realtime example over WebRTC;
  - "fal is ... the main competitor here".

  — `research_notes/Open models targets and moat/model_landscape.md:97-113`
- Notes, moats: "No retrieved evidence specific to world-model serving economics or demand size." — `research_notes/Open models targets and moat/platform_moats.md:182`

### Inferences
- That report never used the engines repo's measured H100 numbers (Waypoint, Helios on 2026-12-16). Its world-model section rests on vendor and secondary figures. The new report can be the first to tie measured sessions per H100 to price.
- Its "≥ 20 FPS at 720p on one H100" proof bar is already beaten in fps for Waypoint, at native 1024×512 rather than 720p (see Q3). The open item is now the baseline comparison and quality gate, not raw speed.

### Gaps (left open by that report; do not repeat its content, fill these)
- World-model demand size and who pays (no evidence found).
- Avatar models: only named (LongCat, Live-Avatar), with no realtime targets or economics.
- Real GPU cost basis (it assumed $2.50/hr).
- Timing decision (Q1 2027 or wait).
- Reactor's rates, and any independent latency measurement.
- Video transport and encoding cost (NVENC, egress bandwidth), not covered at all.

## Q3. semafore-engines: `engines/world` and `engines/interactive_video` (files, models, status, results, the W5 bring-up)

### Takeaway
Two clocked-runtime engine classes exist and both have run on rented H100s.

- **World class, Overworld Waypoint-1.5-1B (Apache-2.0 weights):**
  - after three kernel rounds on 2026-12-16 it reaches 106 fps for one session and about 192 frames/s per H100 at 16 sessions (bare engine, no baseline yet);
  - the W5 bring-up pod (RunPod H100 SXM, $4.39/hr, about 24 min, about $1.8) produced the first timings, but its frames were wrong because of an uninitialised buffer, fixed later that day.
- **Interactive-video class, PKU Helios-Distilled 14B:**
  - bit-exact with diffusers, but only 12.3 fps for one session;
  - compute-bound (58% MFU), so no session packing;
  - about 10% slower than the authors' compiled setup, and not realtime on one H100.

### Cited findings
**Architecture**
- Runtimes:
  - `clocked` (built): "each session's next chunk is due at a deadline; input is sampled, never awaited". It serves world, interactive video, avatar and live video-to-video.
  - `job` (offline video, image): planned.
- Classes:
  - `world`: frames on a clock, unit session-seconds, Waypoint-1.5-1B, next Matrix-Game 3.0;
  - `interactive-video`: prompt edits in, Helios-Distilled;
  - `avatar`: "reference image | audio stream | lip-synced frames on a clock", "first model to choose";
  - `video`: job runtime, output-seconds.

  — `semafore-engines/docs/engine/architecture.md:26-41`
- One slot-attention kernel "serves world, interactive video and avatar models", since every clocked DiT has the same slot cache. — `semafore-engines/docs/engine/architecture.md:45-54`
- Stale entry: architecture.md still says Helios has "no H100 run yet". The H100 run happened 2026-12-16 (below). — `semafore-engines/docs/engine/architecture.md:39`

**engines/world (Waypoint-1.5-1B, pin `391f928`)**
- "Keyboard and mouse in, 1024x512 frames out, four frames per chunk". It has its own uv lock (torch 2.13, no transformers or diffusers). — `semafore-engines/engines/world/README.md:5-9`
- File purposes:
  - `descriptor.py`: class, clocked, WebSocket, session-seconds;
  - `controls.py`: held buttons and mouse into `ControlBatch`;
  - `engine.py`: `WorldEngine`;
  - `server/`: `/v1/realtime_video/generate` (SGLang's realtime video shape, MessagePack) plus health, ready and metrics;
  - `client/load.py`: TTFF, input-to-frame, frame-interval p99, sessions at SLO;
  - `models/waypoint/`: `spec`, `dit` (batched across sessions), `kv` (per-slot 16+16 frame rings), `taehv` (decoder), `checkpoint`, `runner` (4 Euler passes + 1 commit pass + decode), `build`;
  - total about 3,400 lines including tests.

  — `semafore-engines/engines/world/README.md:30-49`
- Facts recorded:
  - native output is 1024×512 at 60 fps, "not 720p";
  - one chunk is 5 transformer passes;
  - KV is 0.86 GB per session (bf16);
  - about 10 TFLOP per chunk, so 60 fps needs about 160 TFLOP/s per session.

  — `semafore-engines/engines/world/README.md:53-65`
- Not done: no parity with FlashDreams and no baselines. "Frames leave as JPEG/raw over the WebSocket; NVENC/WebRTC waits on the video-encoding owner (W0)". Seeding a new session stalls the others. — `semafore-engines/engines/world/README.md:74-81`

**The world-w5-bringup pod**
- RunPod pod `511mhg7hpijblb`: 1× H100 80GB HBM3 SXM, secure cloud, AP-IN-2, $4.39/hr. It ran 05:05–05:29 UTC 2026-12-16, "about 24 minutes or $1.8". The cap was set by the RunPod balance ($7.44, about 1.6 GPU-hours). — `semafore-engines/docs/results/2026-12-16-world-w5-bringup-h100.md:3-10`
- Setup:
  - driver 595.112.07, CUDA 13.0, torch 2.13.0+cu130, bf16;
  - server `--max-sessions 16 --fps 60 --cuda-graphs`;
  - warm-up and graph capture 6.2 s;
  - 27.7 GB of GPU memory;
  - the VAE hash differs from FlashDreams' `taehv1_5` record, unexplained.

  — same file `:11-17`
- Tests: 29 of 30 passed on the GPU. The failure was `sessions_at_slo == 0`. — `:21-25`
- Chunk timing (CUDA graphs): batch 1 = 80.6 ms (49.6 fps); throughput saturates at about 66 frames/s from batch 4. — `:27-40`
- Served ladder at 60 fps requested: 1 session 47.9 fps, TTFF p95 388 ms, input-to-frame p95 183 ms, frame-interval p99 24.6 ms. At 30 fps requested, 2 sessions held 29.8–30.1 fps. "Today one H100 serves one session near 48 fps or two at 30 fps". — `:42-67`
- Profile: attention 25.4%, KV gather 13.9%, KV scatter 10.9%. — `:69-82`
- Open problems: the SLO verdict bug, below 60 fps, bucket padding, the VAE hash. No baseline, so "Under ADR-136 no speed-up can be claimed without one". The full W2/W5 run is estimated at 4–6 H100-hours, about $18–26. — `:84-98`
- Outcome:
  - the same pod's later kernel check found that the noise embedding buffer was uninitialised after `to_empty()`, so "The 2026-12-16 bring-up served wrong frames. Its timings stand";
  - the pod was later stopped, then TERMINATED on the user's word (logged 2026-12-19 ~00:25 UTC);
  - total spend on it was about $4.65 across three runs.

  — `semafore-engines/docs/results/2026-12-16-world-kernel-h100.md:56-74`; `semafore-engines/docs/CONTINUATION.md:224`

**Later world results the same day**
- Triton slot-attention kernel (pod `511mhg7hpijblb`, about $1.80): one session 64.5 fps (62.0 ms per chunk), "the first time one H100 session meets Waypoint's native 60 fps"; about 104 frames/s from 4 sessions. — `semafore-engines/docs/results/2026-12-16-world-kernel-h100.md:3-25`
- TAEHV decoder: batch-8 decode went from 44.2 to 10.5 ms. DiT fused kernels cut passes 39% at 1 session and 33% at 16. — `semafore-engines/docs/CONTINUATION.md:323-333`
- K/V write kernel (pod `oik6wmv1zpvdia`, about $0.80), full chunks on the fast plan:
  - 1 session: 37.7 ms per 4 frames = 106.1 fps;
  - 2: 56.5 ms (141.6 frames/s);
  - 4: 89.3 ms (179.2);
  - 8: 167.9 ms (190.5);
  - 16: 332.9 ms (192.3 frames/s).

  GEMMs plus attention are now 79% of GPU time. Next lever: FP8, since Reactor reports NVFP4 attention on Blackwell. — `semafore-engines/docs/results/2026-12-16-world-kv-h100.md:3-50`
- Competitive note: "Overworld runs Waypoint 1.5 on Reactor (reactor.inc case study)". FlashDreams reports 58 frames/s for one session on an RTX PRO 6000. — `semafore-engines/docs/CONTINUATION.md:334-338`

**engines/interactive_video (Helios-Distilled, `BestWishYsh/Helios-Distilled@b991c03`, Apache-2.0)**
- A 14B Wan2.1-T2V DiT producing 384×640 video in 33-frame chunks. The authors report 19.5 fps on one H100. Chunks are due every 1.375 s at 24 fps, and a prompt edit is the input event. — `semafore-engines/engines/interactive_video/README.md:3-25`
- No K/V cache: history is recomputed every pass, "so the world class's `slot_attention` and `write_kv` do not apply". Pyramid DMD runs 2+2+2 passes. — `:27-39`
- Files: `descriptor`, `prompts`, `engine`, and `models/helios_distilled/{spec, schedule, dit, text (UMT5), vae, checkpoint, runner, build}`. — `:49-63`
- Not built: class server, load client, I2V/V2V. A prompt edit re-encodes text with the 5.7B UMT5 on the engine thread, stalling other sessions. — `:68-79`
- H100 result (pod `lix6xqu68wb8d2`, $4.39/hr, about $4.10, terminated):
  - our reference is bit-exact with diffusers over 8 chunks;
  - fast plan 2.69 s per chunk = 12.3 fps (1.36× eager diffusers);
  - about 10% slower than FA3 + `torch.compile` (2.43 s, 13.6 fps);
  - "No arm reaches 24 fps, or the paper's 19.5 fps".

  — `semafore-engines/docs/results/2026-12-16-helios-h100.md:3-38`
- Compute-bound: 1, 2, 4 and 8 sessions all give about 12.3 frames/s in total. "This model does not share an H100 between real-time sessions". — `:40-56`
- PSNR is not a usable quality signal for chunked autoregressive samplers: drift falls to about 16 dB for diffusers' own compiled versus eager runs. — `:58-80`
- Pricing note: "2 H100s per real-time session until the gap closes. Reactor hosts the model at $0.102 per session-minute, so it must run something faster." — `:92-94`

**Plans and decisions**
- World plan accepted 2026-12-14:
  - Waypoint first;
  - Matrix-Game 3.0 runner-up (Wan2.2-5B backbone shared by Self-Forcing, Krea, LingBot, LongLive and Matrix-Game 4.0);
  - "packing several interactive sessions onto one GPU is the open gap" (SGLang serves one session per process; FlashDreams states no multi-session batching).

  — `semafore-engines/docs/engine/world-waypoint-plan.md:1-67`
- Matrix-Game 3.0 was rejected for now because 720p at 40 fps "uses 8 GPUs for the DiT plus 1 for decoding per session". — `:88-94`
- Fit to the platform: the engine ships as an ordinary app, speaks SGLang's `/v1/realtime_video/generate`, and uses the generic `warmup` (ADR-130), honest capacity (ADR-129), snapshot-safe start (ADR-127) and drain (ADR-110). — `:96-105`
- The candidate survey table (licences, sizes, reported fps) has 12 models, including LingBot-World 2.0 (CC BY-NC-SA, "No"), HY-WorldPlay (restricted in the EU, UK and South Korea, and above 1M MAU), Krea Realtime 14B (code CC BY-NC-SA) and LongLive (weights NC). — `:42-61`
- ADR-136 amendments staged (not applied in SemaphoreInf):
  - amendment 2: no demand gate for full duplex, world and video;
  - amendment 3: world models are the third family;
  - "No GPL code in an engine";
  - "Video encoding needs an owner on the platform side".

  — `semafore-engines/docs/pending-semaphoreinf/adr-0136-amendment.md:39-61`
- In SemaphoreInf, ADR-136 still holds the original two-condition gate (open engines miss targets and a named customer) and has only the 2026-12-17 preview-tier amendment. — `docs/adr/0136-first-party-realtime-engines.md:7-11,56-59`

**Earlier platform-side world-model prep**
- In the Plan 25–28 pilot, a "Semafore value for a world model" row pairs direct and proxied Skywork Matrix-Game 2.0 (MIT, 25 FPS on one H100 per its authors). It was prepared on 2026-12-04 (pinned source and weights, 640×352 seed, action trace), but "Neither candidate has a live result". — `docs/verification/semafore-pilot-20261202.md:188,196-202,567-583`
- Plan 30 S3's remaining items include "a real world model on a GPU" (paid backlog). — `docs/plan/30-semafore-runtime-sdk.md:288`

### Inferences
- Bare-engine arithmetic from the K/V table (4 frames per chunk):
  - 30 fps needs a chunk ≤ 133 ms, which 4 sessions meet (89.3 ms) and 8 do not (167.9 ms);
  - 60 fps needs ≤ 66.7 ms, which 2 sessions meet (56.5 ms).

  So roughly 4–6 sessions per H100 at 30 fps and 2 at 60 fps, before gateway and encoding overhead and before the input-to-frame ≤ 150 ms check under load. Not measured served; the served ladder predates the kernels.
- Illustrative cost (inference, not measured served), ADR-152 formula, 50% utilisation, 4 sessions per H100 at 30 fps:
  - at RunPod $4.39/hr: cost about $0.037/min; preview price at 50% margin about $0.073/min; tuned at 70% about $0.12/min;
  - at the $3.0/hr planning figure: about $0.025, $0.05 and $0.083.

  All are below the report's ≤ $0.50/min target.
- Helios at 2 H100s per realtime session (not yet realtime even then): about 8.78/(60 × 1 × 0.5) ≈ $0.29/min cost at $4.39/hr, about 3× Reactor's $0.102 price. Under ADR-152 §6.2 it would stay playground-only until it is faster.
- Waypoint fits a 1-GPU replica (27.7 GB used, 0.86 GB KV per session), so it needs nothing beyond the already qualified 1-GPU size. Matrix-Game 3.0 (8+1 GPUs) and 14B Wan-class models need Plan 38 M6 sizes.

### Gaps
- No FlashDreams or diffusers baseline has run on the same H100 for Waypoint, so no credited speed-up exists (ADR-136 gate).
- The `sessions_at_slo` load-client bug was still open at the last record.
- No served ladder after the kernel rounds, and no quality metric agreed (FVD/LPIPS plus action-following).
- Avatar class: no model chosen. Offline `video` (job runtime): no model chosen.
- The Waypoint VAE hash mismatch is unexplained.

## Q4. Recorded licence records for video and world models

### Takeaway
No ADR-152-style dated licence record exists for any video or world model in SemaphoreInf. The R6 intake dry run drafted only four speech models. The licence evidence for world and video lives in semafore-engines `UPSTREAMS.md` and the world plan. It covers Waypoint (weights Apache-2.0, repo Python GPL-3.0; the user chose on 2026-12-15 to keep Waypoint via FlashDreams' Apache-2.0 port) and Helios (Apache-2.0, no Python in the repo).

### Cited findings
- The R6 intake dry run drafted licence reviews only for Qwen3-Omni, PersonaPlex, MiniCPM-o 4.5 and Haru-4B. — `docs/results/2026-12-17-r6-intake-dryrun/drafts/*/REVIEW.md` (directory listing)
- The licence code in SemaphoreInf (`pkg/modelintake/licence.go`, migration `0115_catalog_licence_classes.sql`) has no Waypoint, Helios or Matrix-Game entries (grep). — `pkg/modelintake/`, `infra/migrations/0115_catalog_licence_classes.sql`
- ADR-152 starting positions name only speech models. Licence classes:
  - `commercial` (Apache/MIT/BSD);
  - `commercial_conditions`;
  - `needs_agreement`;
  - `non_commercial`.

  "Evidence, not file presence." — `docs/adr/0152-model-catalog-revisions-licences.md:129-180`
- Waypoint in `UPSTREAMS.md` (pin `391f928...`):
  - weights and card Apache-2.0, but "Every Python file in the repo ... carries a GPL-3.0 header";
  - the engine loads only safetensors;
  - FlashDreams `integrations_v2/waypoint@056824f` is Apache-2.0;
  - `taehv1_5` is MIT;
  - `world_engine` is GPL-3.0, "Do not vendor or link it".

  — `semafore-engines/UPSTREAMS.md:93-116`
- Decision dated 2026-12-15: "The user chose to keep Waypoint". GPL code runs only as separate baseline processes, and "Asking Overworld to relicense is still worth doing". — `semafore-engines/docs/engine/world-waypoint-plan.md:81-94`
- Helios: `BestWishYsh/Helios-Distilled@b991c03` is Apache-2.0 per card and metadata, "The repo holds no Python". GitHub `f1a8aad` is Apache-2.0. UMT5 is Apache-2.0. — `semafore-engines/UPSTREAMS.md:118-130`
- The Open models report notes that Waypoint has no HF LICENSE file. Under ADR-152 that is not a blocker if another official source carries the text. — `reports/Open models targets and moat.md:5,58`; `docs/adr/0152-model-catalog-revisions-licences.md:145-150`
- Licence flags in the survey: LingBot-World 2.0 is CC BY-NC-SA (not sellable); HY-WorldPlay excludes the EU, UK and South Korea and needs a licence above 1M MAU; Krea's code is NC; LongLive's weights are NC. — `semafore-engines/docs/engine/world-waypoint-plan.md:51-56`
- Risk noted: the Waypoint card "asks users not to remove reasonable safeguards when serving at scale". Content filtering on seed images and prompts "is a platform concern". — `semafore-engines/docs/engine/world-waypoint-plan.md:246`

### Inferences
- Under ADR-152 Waypoint weights and Helios would likely be `commercial`, but a written licence record is still needed. Waypoint's GPL code headers call for a review note: "sources disagree" sends it to review per ADR-152 §5.
- Content safety for seed images and prompts on video and world models has no platform owner.

### Gaps
- No licence record exists for Matrix-Game 3.0/4.0, LongCat-Video-Avatar, Live-Avatar, Self-Forcing or DreamX-World in either repo beyond survey rows.

## Q5. GPU price assumptions in the repos and the session-minute cost formula

### Takeaway
No reviewed GPU price exists in `infra/provider-catalog` for H100 or above; only AWS A10G and L4 instance prices are recorded. Working figures in the docs:

| GPU | Price per GPU-hour | Source in repo |
|---|---|---|
| H100 SXM, RunPod secure | $4.39 | every engines run |
| H200 SXM, RunPod | $5.29 (2× = $10.58) | engines O4 runs and quote |
| H100, Nebius planning figure | ~$3.0 | Plan 39 |
| H100, Nebius on-demand list | $4.50 | ADR-148, cold-start report |
| H100, Lambda 1× SXM | $4.89 | notes |
| H100, Hyperstack PCIe | $2.70 | notes |
| H100 / H200 / B200, Crusoe endpoints | $6.30 / $7.50 / $10.20 | notes |
| B200, fal | $7.99 | corpus |

The formula is ADR-152 §6.2's cost-plus per session-minute.

### Cited findings
- `infra/provider-catalog` holds only `aws-gpu-a10g.json` (`instance_micros_per_hour: 1006000`, $1.006/hr), `aws-gpu-l4.json` (805800, $0.8058/hr) and a zero-priced neocloud example. — `infra/provider-catalog/aws-gpu-a10g.json:7`; `infra/provider-catalog/aws-gpu-l4.json:7`
- "None exists yet for H100 in `infra/provider-catalog` (B8 §9.3), so no price can be published until one is reviewed." — `docs/adr/0152-model-catalog-revisions-licences.md:212-213`
- RunPod H100 80GB HBM3 SXM secure on-demand: $4.39/hr, read live 2026-12-15. — `semafore-engines/docs/engine/world-waypoint-plan.md:231-233`. Used in every world and Helios run. — `semafore-engines/docs/results/2026-12-16-*.md`
- RunPod H200 SXM: $5.29/h. 2× H200 pod: $10.58/h. Account spend limit: $80/h. — `semafore-engines/docs/results/2026-12-14-o4-s5-h200.md:3`; `semafore-engines/docs/engine/2026-12-18-combined-run-quote.md:69,79`
- Plan 39: "One idle 2×H100 replica is about $4,400 a month at ~$3/GPU-hour (RunPod figure from the engines doc; no reviewed H100 price exists)". — `docs/plan/39-open-model-releases.md:255-257`
- Nebius H100 "at the canary's conservative $4.50 per hour". — `docs/adr/0148-r595-worker-image-and-cuda-routing.md:131`. The cold-start report shows Nebius's $4.50 on-demand list price (checked 2026-12-18), "1.5× the planning figure, which only a commitment discount reaches". — `reports/GPU cold start architecture.md:341-342`
- Public H100 list prices (third-party trackers, 2026-12-17): Modal ~$3.95, fal $4.50, Together dedicated and Replicate $5.49, Baseten $6.50. — `docs/plan/39-b8-dedicated-billing.md:132-134`
- Neocloud notes:
  - Lambda 1× H100 SXM $4.89 and PCIe $3.79; 8× $4.59 per GPU-hour;
  - Hyperstack 1× PCIe $2.70;
  - Crusoe endpoints H100 $6.30, H200 $7.50, B200 $10.20 per GPU-hour;
  - Nebius bills per second.

  — `research_notes/GPU cold start architecture/08-neocloud-gpu-facts.md:24,28,51,87,117`
- B200 at fal $7.99/hour (corpus). — `docs/context/CORPUS_SYNTHESIS.md:163`
- The Open models report assumed H100 at $2.50/hr (about $0.042 per minute) and noted Fireworks at $4.00/hr. — `reports/Open models targets and moat.md:129`
- No L40S price appears in either repo. L40S is mentioned only as a Stockholm preset and a Phase 2b baseline. — `docs/verification/semafore-pilot-20261202.md:186,229`
- Formula: `cost_per_session_minute = gpu_hourly_cost × gpus_per_replica ÷ (60 × sustainable_sessions_per_replica × planned_utilisation)`; `price = cost ÷ (1 − margin)`. — `docs/adr/0152-model-catalog-revisions-licences.md:206-210`. The same in the engines quote ("$/GPU-hour ÷ (conversations per GPU × 60 × utilisation)"). — `semafore-engines/docs/engine/2026-12-18-combined-run-quote.md:35`
- Warm pool: about $2,200 a month per H100 at $3.0, or $3,285 at $4.50. — `reports/GPU cold start architecture.md:306`

### Inferences
- For video and world models, the formula only needs `sustainable_sessions_per_replica` defined at a frame-rate SLO (for example Family 3's "at the SLO") rather than a first-audio bar. ADR-152 words it as "first-audio latency bar", so it needs a one-line generalisation.
- Prices will be sensitive to the $3.0 versus $4.39–4.50 basis (1.5×) until a reviewed provider price lands.

### Gaps
- No reviewed provider price for H100, H200, B200 or L40S, and no RTX PRO 6000 or RTX 5090 price (relevant because FlashDreams and Overworld report consumer and workstation Blackwell numbers).
- No figure for NVENC or egress bandwidth cost for streamed video in either repo. ADR-140 mentions only a follow-up bandwidth cap (`docs/adr/0140-public-workload-egress.md:41`).
