# How commercial realtime AI-video companies encode and deliver video (as of 2026-12-18)

Scope: world models, live video-to-video (V2V) and avatars, with a focus on generation on datacenter GPUs that have no NVENC. Every claim has a source. Labels: **Documented** = read on a primary page during this research. **Inference** = my reasoning from documented facts. **Secondary** = a third-party aggregator.

Budget note: about 20 tool calls. Odyssey, Runway, Genie, Krea internals, Hedra, Tavus/HeyGen/D-ID server internals and per-stream CPU encode cost are only lightly covered or not covered. See the Gaps sections.

## 1. Hardware facts: which NVIDIA GPUs have NVENC, and session caps

### Takeaway
None of the main AI training/inference GPUs (A100, A30, H100 SXM/PCIe/NVL, GB200, GB300) has any NVENC. H200 and B200 are not listed in NVIDIA's matrix, but they are the same Hopper and Blackwell datacenter dies. The datacenter parts that do have NVENC are the graphics/inference SKUs: L4 (2), L40/L40S (3), A10/A40/A2 (1), A16 (4 chips × 1) and RTX PRO 6000 Blackwell Server Edition (4). All of them have unrestricted sessions. GeForce cards are capped by the driver at **12** concurrent NVENC sessions.

### Cited Findings
- NVIDIA's official Video Encode and Decode Support Matrix (datacenter table) lists **Total # of NVENC = 0, sessions N/A** for: NVIDIA GB200, GB300, H100 SXM, H100 PCIe, H100 NVL, A100, A30 — [NVIDIA Support Matrix](https://developer.nvidia.com/video-encode-decode-support-matrix) (Documented)
- The same matrix lists NVENC counts and session limits: **L4: 2 NVENC (8th gen), Unrestricted; L40 and L40S: 3 NVENC, Unrestricted; A10: 1; A40: 1; A2: 1; A16: 4 chips × 1 = 4; RTX PRO 6000 Blackwell Server Edition: 4 NVENC (9th gen), Unrestricted** — [NVIDIA Support Matrix](https://developer.nvidia.com/video-encode-decode-support-matrix) (Documented)
- Decode (NVDEC) is present on the parts without NVENC. H100 SXM/PCIe/NVL: 7 NVDEC. GB200/GB300: 7 NVDEC. A100: 5 NVDEC. L4: 4 NVDEC. L40S: 3. RTX PRO 6000 Server: 4 — [NVIDIA Support Matrix](https://developer.nvidia.com/video-encode-decode-support-matrix) (Documented)
- Workstation RTX PRO 6000 Blackwell (Workstation and Max-Q editions): 4 NVENC, Unrestricted sessions. RTX 6000 Ada: 3 NVENC, Unrestricted — [NVIDIA Support Matrix](https://developer.nvidia.com/video-encode-decode-support-matrix) (Documented)
- GeForce consumer cards are listed at "Max # of concurrent sessions" **12**. RTX 5090: 3 NVENC (9th gen). RTX 5080/5070 Ti: 2. RTX 4090: 2 NVENC (8th gen). RTX 4080: 2. RTX 3090: 1 — [NVIDIA Support Matrix](https://developer.nvidia.com/video-encode-decode-support-matrix) (Documented). Some low-end pro laptop parts (RTX A500/A1000, RTX 500/1000 Ada) are capped at 8.
- NVIDIA Dynamo docs (search snippet; the page has moved since) state that NVENC is "the hardware encoder, which NVIDIA omits from datacenter parts", with a table row "H100, H200 | Hopper | 7 engines [NVDEC] | none [NVENC]" — [NVIDIA Dynamo docs (snippet, page now 404 at this URL)](https://docs.nvidia.com/dynamo/multimodal/video-decode-gpu-requirements); current location may be [Dynamo v1.7.1](https://docs.nvidia.com/dynamo/v1.7.1/multimodal/video-decode-gpu-requirements) (not opened)
- The NVENC Programming Guide: GPUs "based on NVIDIA Kepler and later GPU architectures and NVIDIA Jetson Thor" contain NVENC (H.264/HEVC/AV1). That is a family statement, not a per-SKU one; the matrix is the per-SKU authority — [NVENC Programming Guide 13.0](https://docs.nvidia.com/video-technologies/video-codec-sdk/13.0/nvenc-video-encoder-api-prog-guide/index.html) (Documented)
- **JPEG on H100:** nvJPEG documents hardware-accelerated JPEG **decode** on Ampere (A100, A30), Hopper, Ada and Blackwell. Hardware-accelerated JPEG **encode** is available only on Jetson Thor. On H100, nvJPEG encode runs as CUDA kernels, not on the NVJPG engines — [nvJPEG docs §1.5](https://docs.nvidia.com/cuda/nvjpeg/index.html) (Documented)
- A community project (hjpg) reports batched JPEG encode on H100 SXM at q75, batch 64. 1080p: 1.63 ms with hjpg (Tensor Core DCT) vs 8.44 ms with nvJPEG CUDA. 4K: 6.59 ms vs 15.16 ms — [gagikh/hjpg](https://github.com/gagikh/hjpg) (Documented, but unreviewed third-party code)

### Inferences
- Any company generating on H100/H200/B200/GB200 must encode in one of three places: (a) on the host CPU in software, (b) in CUDA kernels (JPEG or a custom codec), or (c) on a separate NVENC-capable device (L4/L40S/RTX PRO 6000) or media server. The silicon gives no other option.
- The RTX PRO 6000 Blackwell Server Edition is the one current "big-VRAM AI GPU" with NVENC (4 engines, unrestricted). If a model fits in 96 GB and runs fast enough on it, generation and encode can share one card.
- B200 and H200 are inferred to have no NVENC. They are missing from the matrix, but GB200 (same Blackwell compute die) and H100 (same Hopper die as H200) are listed with 0. Dynamo's snippet explicitly says H200 has none.

### Gaps
- B200 and H200 rows are not in NVIDIA's matrix page as scraped. No NVIDIA datasheet line saying "B200: no NVENC" was opened.
- NVIDIA's CUDA nvJPEG encode throughput on H100 for 720p frames (single-stream latency) was not found from NVIDIA itself.

## 2. Decart (Mirage/MirageLSD, Lucy, Oasis)

### Takeaway
Decart runs its models on NVIDIA Hopper with a custom "mega kernel". It delivers over **WebRTC through LiveKit media servers**, at its own domains (`lk.decart.ai`, `*.lkc.decart.ai`), with regional edge servers worldwide. Each session is capped at about 3.5 Mbps per direction at 30 fps. No public source says where Decart's server-side encode runs (GPU node CPU, separate encoder, or the media server).

### Cited Findings
- Decart's founding member Kfir Aberman says LSD v2 was optimized for "Nvidia Hopper GPU infrastructure" by building a single "mega kernel". The target is under 40 ms per frame. The article does not discuss encoding or transport — [Techzine, Nov 2025](https://www.techzine.com/experts/analytics/136536/how-our-team-optimizes-infrastructure-for-minimal-ai-video-processing-latency/) (Documented)
- Decart's firewall docs list `lk.decart.ai` for "Realtime media signaling (US-West)" and `*.lkc.decart.ai` for "regional edge servers". Sessions "are routed to the nearest regional media server based on client geography, worldwide". Staging uses `livekit.stage-decart.com` — [Decart Network Requirements](https://docs.platform.decart.ai/integrations/network-requirements) (Documented)
- Ports: TCP 443 for signaling, **UDP 7882 for WebRTC media** (LiveKit's default single-port UDP mux), UDP 3478 for TURN. Media is DTLS/SRTP. "Media-server IPs are dynamic" — [Decart Network Requirements](https://docs.platform.decart.ai/integrations/network-requirements) (Documented)
- Bandwidth: a session is "roughly symmetric … at 30 fps", "1.3–2.4 Mbps in each direction" in production measurements, with "3.5 Mbps per direction (the bitrate cap per stream)". Provision 4 Mbps — [Decart Network Requirements](https://docs.platform.decart.ai/integrations/network-requirements) (Documented)
- Client hardware: "Hardware H.264/VP9/AV1 encode + decode" is recommended, which implies those codecs may be negotiated — [Decart Network Requirements](https://docs.platform.decart.ai/integrations/network-requirements) (Documented)
- React Native realtime "runs on LiveKit's React Native stack". The SDK accepts `preferredVideoCodec: "vp8"` and "negotiates the codec" — [Decart Streaming Best Practices](https://docs.platform.decart.ai/models/realtime/streaming-best-practices) (Documented)
- White-label HTTP signaling proxy: "Frame access: No — media bypasses your proxy" — [Decart HTTP Signaling](https://docs.platform.decart.ai/integrations/signaling-proxy-http) (Documented, search snippet)
- An older XR cookbook used `wss://api3.decart.ai/v1/stream-trial?model=lucy_v2v_720p_rt` — [Decart Cookbook](https://cookbook.decart.ai/decart-xr) (Documented, snippet; likely an older WebSocket-signaled path)
- fal lists Decart Lucy 2.5/2.6/VTON as "WebRTC video models": "WebSocket for signaling only. After the handshake, video flows over WebRTC between the browser and the model provider" — [fal realtime docs](https://fal.ai/docs/documentation/model-apis/inference/real-time) (Documented)

### Inferences
- "lkc" is most likely a LiveKit Cloud custom domain or a self-hosted LiveKit cluster; UDP 7882 is the LiveKit server default. Either way, Decart's GPU workers publish into a LiveKit SFU, and the SFU forwards to clients. The GPU worker must therefore produce an encoded WebRTC track (VP8/H.264/etc.) itself. A LiveKit SFU does not transcode.
- On Hopper with no NVENC, Decart's worker-side encode is probably CPU software (libvpx/openh264/x264 via LiveKit's server SDKs) or a custom GPU path. This is **not documented**.
- 1.3–2.4 Mbps at 720p30 is a useful production benchmark for Semafore's egress budgeting.

### Gaps
- No Decart engineering post on the server-side encoder, codec choice or encoder placement. Etched Sohu usage for Oasis was not re-verified in this pass.

## 3. World-model and V2V platforms: Reactor, fal, Odyssey, others

### Takeaway
The two hosts that let developers deploy their own realtime world models (Reactor and fal WMA) both put **WebRTC tracks** in front of the model. Both have the model hand **raw uint8 frames on the host (CPU)** to a runtime that paces and sends them. fal's runtime is aiortc (Python WebRTC, VP8/H.264), even for an H100 Matrix-Game example. fal's simpler "realtime WebSocket" path sends **JPEG/images in msgpack**, not video codecs.

### Cited Findings
- **Reactor:** "stream live, steerable AI video over WebRTC from JavaScript, React, or Python" — [Reactor llms.txt](https://docs.reactor.inc/llms.txt) (Documented). Model API reference: live sessions "receive media over WebRTC" — [Reactor Model API Reference](https://docs.reactor.inc/model-api-reference) (Documented, snippet)
- Reactor runtime: "Frames and audio reach every client over WebRTC as your model produces them, paced so playback stays smooth". The example model code does `frames = self.engine.gen_frame(ctrl=ctrl).cpu().numpy()` before handing frames to the runtime — [Reactor model development overview](https://docs.reactor.inc/deploy/development/overview.md) (Documented)
- Reactor tracks are server-driven and declared in a schema (`main_video` recvonly, `webcam` sendonly, etc.) — [Reactor Tracks](https://docs.reactor.inc/concepts/tracks.md) (Documented). Genie 4 on Reactor: `main_video` 1280×720 at 24 fps plus `main_audio` 48 kHz mono — [Reactor Genie 4 schema](https://docs.reactor.inc/model-api-reference/genie-4/schema) (Documented, snippet)
- **fal WMA (World Model Accelerator):** use `fal.wma.App` and `fal.wma.AiortcPeer` "to connect a Python media pipeline". WMA apps get `aiortc` in their runner requirements. The example video app runs on an XS **CPU** runner — [fal WMA](https://fal.ai/docs/documentation/development/wma.md) (Documented). fal WMA also documents "Relay a partner media server" (section heading) — [fal WMA](https://fal.ai/docs/documentation/development/wma.md) (Documented, heading only)
- fal Matrix-Game 2.0 example: one H100, about 14 GB VRAM. Video 640×352 played at 25 fps; generation about 19–23 fps; first frame 1–4 s. `step()` returns `uint8` frames `[T,H,W,3]` into a bounded queue; `make_video_queue_track` plays the queue as the video track and "`AiortcPeer` sends it to the client". Billing is per delivered frame — [fal Matrix-Game WMA example](https://fal.ai/docs/examples/video-generation/deploy-realtime-world-model.md) (Documented)
- aiortc supports "Sending and receiving video (VP8 / H.264)" — [aiortc README](https://github.com/aiortc/aiortc) (Documented)
- fal WebSocket realtime: binary **msgpack** by default. Inputs are base64 data URLs, e.g. "send 704x704 JPEG images at 50% quality" for FLUX.2 klein Realtime — [fal realtime docs](https://fal.ai/docs/documentation/model-apis/inference/real-time) (Documented)
- fal "realtime session" models (Krea 3 Realtime, MiniMax H3 Max Reference Director, Lingbot World 2, Abot World 0) have model-specific connection details — [fal realtime docs](https://fal.ai/docs/documentation/model-apis/inference/real-time) (Documented)
- Krea Realtime 14B open code ships a WebSocket server (`release_server.py`) that streams frames, at 11 fps on B200 — [krea-ai/realtime-video](https://github.com/krea-ai/realtime-video) (from prior Semafore notes, not re-opened)
- **Odyssey:** serves its realtime model on Crusoe Cloud "to hundreds of thousands of happy users" — [Crusoe customer story](https://www.crusoe.ai/resources/customers/odyssey) (Documented, snippet). Secondary: 30 fps streaming at about $1–2 per user-hour — [C# Corner](https://www.c-sharpcorner.com/news/odysseys-ai-world-model-brings-video-to-life-in-realtime) (Secondary)
- Daydream Scope (open-source realtime V2V tool) offers a "WebRTC API, NDI, Spout/Syphon" — [daydreamlive/scope](https://github.com/daydreamlive/scope) (from prior Semafore notes)

### Inferences
- aiortc encodes in software on the CPU: VP8 via libvpx and H.264 via libx264, through PyAV. So fal's own H100 world-model reference encodes on the H100 host CPU, at a modest 640×352. This is inference from aiortc's design; the fal page does not say "CPU encode".
- Reactor's `.cpu().numpy()` hand-off strongly suggests the Reactor runtime also encodes off-GPU (CPU) or in a sidecar. The encoder is not documented.
- The industry default for interactive world models is WebRTC with raw frames handed from the model to a runtime-owned encoder. JPEG-over-WebSocket is used for image-rate or prototype endpoints (fal FLUX klein realtime, Krea open server, Semafore's current engine).

### Gaps
- No public detail on encoding for Odyssey, Runway GWM realtime, Dynamics Lab (Magica), Overworld, Google Project Genie's own streaming, Krea's hosted realtime or Hedra Live. Searches returned only marketing and news pages.
- Livepeer/Daydream transcoding-network details: the search returned nothing relevant.

## 4. Avatar companies: Tavus, HeyGen LiveAvatar, Simli, Anam, bitHuman, D-ID

### Takeaway
Avatar vendors deliver over WebRTC through a hosted SFU: LiveKit or Daily, sometimes Janus or Pion. The avatar worker usually **joins the room as its own participant and publishes already-encoded audio+video**. The encode therefore happens on the vendor's render node or the customer's agent host, not in the SFU. bitHuman explicitly runs on CPU.

### Cited Findings
- LiveKit's avatar integrations: Anam, Beyond Presence, bitHuman, Keyframe, LemonSlice, LiveAvatar (HeyGen), Simli, Tavus, and others — [LiveKit avatar overview](https://docs.livekit.io/agents/models/avatar.md) (Documented)
- Mechanism: "The plugin adds a separate participant, the avatar worker, to the room. The agent session sends its audio output to the avatar worker … which the avatar worker uses to publish synchronized audio + video". "To minimize latency, the avatar provider joins the LiveKit room directly as a secondary participant" — [LiveKit avatar overview](https://docs.livekit.io/agents/models/avatar.md) (Documented)
- bitHuman runs "either locally or in the cloud". "Local .imx models use more CPU" (agents consume more CPU) — [LiveKit bitHuman plugin](https://docs.livekit.io/agents/models/avatar/plugins/bithuman.md) (Documented)
- Secondary (Aug 2026): Tavus, Simli and LemonSlice use WebRTC via Daily. HeyGen, Beyond Presence and bitHuman use LiveKit. D-ID uses Janus. Anam uses Pion. Ojin uses WebSocket. Anam Cara-4 runs at 25 fps, 1152×768 — [meetcody.ai](https://meetcody.ai/blog/real-time-ai-avatar-models-compared/) (Secondary, from prior Semafore notes). Note that Tavus and Simli also ship LiveKit plugins, so "Daily" describes their own hosted rooms, not every integration.
- Secondary: "Most real-time AI avatar APIs render the avatar on a GPU server and stream it to the viewer as WebRTC video, typically 1–2 MB/s" (search snippet; units are ambiguous, likely Mbit/s) — search result titled "9 Best Real-Time AI Avatar APIs in 2026" (Secondary, URL was a Google redirect, not opened)
- **NVIDIA Tokkio (ACE reference):** the Unreal Engine variant streams through "Unreal Engine Pixel Streaming through WebRTC" and needs "A coturn server for webRTC communications". Minimum GPU list: **T4, L4, A10**, all NVENC-capable rendering GPUs — [Tokkio 4.1 UE workflow](https://docs.nvidia.com/ace/tokkio/4.1/reference-workflows/tokkio-ue.html) (Documented, snippet). Tokkio flavors: Omniverse 3D, Unreal 3D, A2F-2D — [nvidia/ace Tokkio README](https://github.com/nvidia/ace/blob/92a0ac1af1644429e9b3639985ebcdb9a824d2a6/workflows/tokkio/4.1/README.md) (Documented, snippet)

### Inferences
- NVIDIA's own avatar reference targets NVENC GPUs (T4/L4/A10), not H100. That is evidence that NVIDIA expects encode-plus-render on graphics SKUs.
- Avatar vendors' worker-as-participant model means the encoder sits wherever the avatar model runs. For a GPU-rendered avatar on H100, that is the host CPU or a sidecar. On L4/L40S nodes it would be NVENC through LiveKit or Daily server SDKs. Which one each vendor uses is not public.

### Gaps
- No primary engineering source for where Tavus, HeyGen, Simli, Anam or D-ID encode (GPU NVENC vs CPU), or which GPUs they render on. Job postings were not searched within the budget.

## 5. Patterns and costs: JPEG/WebSocket vs CPU encode vs separate encoder or media server

### Takeaway
Three patterns are documented in production. (1) WebRTC track encoded by the generating process, then an SFU (Decart via LiveKit, avatars via LiveKit/Daily, fal WMA/aiortc, Reactor). (2) JPEG or image frames over WebSocket in msgpack/binary (fal WebSocket realtime, Krea open server). (3) Rendering on NVENC-capable GPUs (NVIDIA Tokkio on T4/L4/A10). No company found publicly runs a dedicated L4 "encode tier" behind H100 generators. 720p30 production bitrates of about 1.3–2.4 Mbps (Decart) set the egress scale.

### Cited Findings
- Decart: 1.3–2.4 Mbps per direction measured, cap 3.5 Mbps per stream, 30 fps — [Decart Network Requirements](https://docs.platform.decart.ai/integrations/network-requirements) (Documented)
- fal: WebSocket realtime uses binary msgpack with image payloads (JPEG data URLs). WebRTC is used for video models — [fal realtime docs](https://fal.ai/docs/documentation/model-apis/inference/real-time) (Documented)
- fal WMA example on H100 sends via aiortc (VP8/H.264) at 640×352 / 25 fps — [fal Matrix-Game example](https://fal.ai/docs/examples/video-generation/deploy-realtime-world-model.md); [aiortc README](https://github.com/aiortc/aiortc) (Documented)
- GPU JPEG encode on H100 is CUDA-only, not hardware engines (nvJPEG docs). 1080p batch-64 encode takes about 1.6–8.4 ms depending on library — [nvJPEG docs](https://docs.nvidia.com/cuda/nvjpeg/index.html); [hjpg](https://github.com/gagikh/hjpg) (Documented)
- Semafore's current state (for context): engine frames leave as JPEG/raw over WebSocket; NVENC/WebRTC is waiting on a "video-encoding owner"; the SDK `FrameCodec` is `Jpeg|Png|Webp|Rgb24` — prior notes citing `semafore-engines/engines/world/README.md` and `sdk/crates/semafore-models/src/world.rs` ([prior notes](../Realtime%20video%20and%20world%20models/semafore_stack_fit.md))

### Inferences
- The proposed Semafore design ("SDK `semafore-media` does NVENC") **cannot work on H100**. NVENC does not exist there. Ownership should instead default to a runtime/SDK media layer that encodes on host CPU cores (libvpx/openh264/x264, or SVT-AV1 at low resolution), with an optional NVENC path when the GPU has it (L4/L40S/RTX PRO 6000). That matches what fal (aiortc) and, by inference, Reactor do.
- JPEG-over-WebSocket costs far more bandwidth than inter-frame codecs. At 720p30, q~75 JPEG frames of tens of KB each come to roughly 5–15 Mbps, versus 1.3–2.4 Mbps for Decart's WebRTC. This estimate is not sourced. JPEG is acceptable for prototypes and low resolution, but it is not how commercial V2V and world-model players ship.
- A per-GPU "NVENC session" scheduling resource only matters on NVENC SKUs. On H100 fleets, the schedulable resource is **host CPU cores per encode stream**.

### Gaps
- No measured, sourced figure for CPU cost per 720p30 realtime stream (x264 ultrafast/zerolatency, libvpx realtime, openh264) was found in this pass. This needs a separate benchmark search or a local measurement.
- No public case study of a company pairing H100 generation with an L4/L40S encode tier or an egress transcoder (e.g., LiveKit Egress). LiveKit Egress, Janus and mediasoup costs were not researched.
- NVIDIA Holoscan, DeepStream, Maxine and Cosmos streaming demos were not covered.
