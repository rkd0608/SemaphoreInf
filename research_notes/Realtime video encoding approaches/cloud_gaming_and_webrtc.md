# Cloud gaming, pixel streaming and WebRTC infrastructure: how realtime video encoding is architected (as of 2026-12)

Scope: analogues for Semafore (frames generated on H100s, delivered over WebSocket/WebRTC, billed per session-minute). Research done 2026-12-18 with about 20 search/fetch calls. Every claim carries a URL. Lines marked **[unverified]** come from background knowledge that I could not confirm this session; treat them as leads, not facts.

## 1. Cloud gaming: does encoding run on the rendering GPU, and what is the latency budget?

### Takeaway
Commercial cloud gaming encodes on the same GPU that renders, using its fixed-function encoder (NVENC on NVIDIA, AMF on AMD). The whole service is designed around keeping frames in GPU memory from render through encode. Typical targets are under 50 ms input-to-photon, with encode at roughly 2–10 ms per frame. The H100 cannot follow this pattern: NVIDIA's own support matrix lists **0 NVENC engines on H100 SXM/PCIe/NVL, and also on B200/GB200**.

### Cited Findings
- **The H100 has no hardware video encoder.** NVIDIA's support matrix lists H100 SXM, H100 PCIe and H100 NVL with 0 NVENC chips, 0 NVENC engines and encode "N/A". The same is true for HGX B200 and GB200 (0 NVENC) and for A100 (0 NVENC). All of these do have NVDEC decoders: 7 on H100, 7 on B200/GB200, 5 on A100. — [NVIDIA Video Encode and Decode Support Matrix](https://developer.nvidia.com/video-encode-decode-support-matrix)
- **Inference-class GPUs that do have NVENC (same matrix):** L4 (Ada, 8th-gen NVENC) has 2 NVENC engines and AV1 encode. L40/L40S have 3 NVENC with AV1. A10 has 1 NVENC with no AV1. RTX PRO 6000 Blackwell Server Edition has 4 NVENC (9th gen) and the matrix shows full codec support. All of these are listed with "Unrestricted" concurrent sessions. — [NVIDIA support matrix](https://developer.nvidia.com/video-encode-decode-support-matrix)
- GeForce NOW publishes client network guidance of 15 Mbps for HD/60 fps, 25 Mbps for FHD/60 fps, and under 80 ms network latency to an NVIDIA data center. This is quoted from NVIDIA's system-requirements page via a secondary article. — [Crux blog citing GFN system reqs](https://crux.supercraft.host/blog/cloud-gaming-backends-geforce-now-xcloud/), original: [nvidia.com GFN system reqs](https://www.nvidia.com/en-us/geforce-now/system-reqs/)
- A field measurement study of GeForce NOW found that platform latency (1-second averages) stayed under 20 ms (NVIDIA's recommended threshold) 90% of the time in the native app and 70% of the time in the browser. It also found that frame rate varies a lot in practice. — [arXiv 2401.06366, Network Anatomy and Real-Time Measurement of Nvidia GeForce NOW](https://arxiv.org/html/2401.06366v2)
- An illustrative latency budget from a secondary/vendor blog, *not a primary source, so treat with caution*: 5–15 ms one-way network, 8–16 ms render, 6–10 ms encode (NVENC AV1/HEVC), 5–15 ms return, 8–16 ms decode and display, aiming for under 50 ms input-to-photon. The same blog gives codec encode latency at 1080p60 as H.264 2–5 ms, HEVC 3–7 ms, AV1 8–15 ms, and bitrates of H.264 5–8 Mbps, HEVC 3–5 Mbps, AV1 2–4 Mbps. It states that GFN encodes with NVENC to AV1/HEVC over a proprietary UDP protocol (NVIDIA Streaming SDK). — [Crux: How GeForce NOW & Xbox Cloud Gaming Actually Work](https://crux.supercraft.host/blog/cloud-gaming-backends-geforce-now-xcloud/)
- Epic gives measured hardware encode times for Pixel Streaming (see Q2): H.264 on GPU about 8.97 ms at 1080p and 24.17 ms at 4K (RTX 3060), and AV1 on an RTX 6000 Ada about 8.98 ms at 1080p and 15.8 ms at 4K. — [Unreal Pixel Streaming Reference](https://dev.epicgames.com/documentation/unreal-engine/unreal-engine-pixel-streaming-reference?lang=en-US)
- NETINT, a VPU vendor, describes cloud gaming as "a challenging compression environment" because it combines high motion, high resolution and frame rate, low bitrate and ultra-low latency. NETINT markets ROI (region-of-interest) encoding for it. — [NETINT: Evaluating Hardware Transcoder Performance](https://netint.com/research/blog/evaluating-hardware-transcoders-performance/)
- **[unverified]** Background knowledge I could not re-confirm here: Xbox Cloud Gaming runs Xbox Series X console silicon in blades and uses the console's own hardware encoder. Stadia used a custom AMD GPU with on-die encode. Amazon Luna used EC2 G4dn (NVIDIA T4) instances. Boosteroid uses AMD/NVIDIA GPUs. All of them encode on the rendering GPU.

### Inferences
- The industry pattern is a co-located fixed-function encoder on the render GPU. This keeps frames from crossing PCIe and leaves the CPU free. The H100 (and B200) lacks that block, so Semafore cannot copy the cloud-gaming pattern directly. One of these has to happen: (a) frames leave the H100 as raw or lightly compressed data to an encoder elsewhere, (b) encoding happens in CUDA/CPU on the same host, or (c) generation runs on a GPU that has NVENC (L4/L40S/RTX PRO 6000).
- For AI-generated video, "render" time is the model step (often 30–100+ ms per frame chunk). That is far above the 6–10 ms encode slot, so encode latency is a minor part of the budget. Encode **cost and density** matter more than shaving encode milliseconds.
- The RTX PRO 6000 Blackwell Server Edition has both strong inference capability and 4 NVENC. It is the closest "cloud-gaming-style" single-GPU option for generative video, if the models fit and perform acceptably on it. (This is inference: I did not compare it with H100 for model throughput.)

### Gaps
- No primary NVIDIA, Microsoft or Amazon source found this session that gives a numeric render/encode/network/decode breakdown for GFN, xCloud or Luna. The breakdown above comes from a secondary blog.
- I did not confirm Luna's or Boosteroid's current hardware as of 2026.

## 2. Pixel streaming: codec choices, hardware encode, WebRTC

### Takeaway
Pixel streaming products (Unreal Pixel Streaming, and by design also CloudXR, Omniverse and GameLift Streams) send WebRTC from a GPU with NVENC/AMF. The hardware codecs are H.264 and AV1. Software VP8/VP9 is supported but its CPU cost grows linearly with the number of peers. H.264 Constrained Baseline is the default because every WebRTC client can decode it.

### Cited Findings
- Unreal Pixel Streaming requires NVENC-capable NVIDIA GPUs or AMD GPUs with AMF. Supported codecs are H.264, AV1, VP8 and VP9 (`PixelStreaming.Encoder.Codec`, default `H264`). — [Epic Pixel Streaming Reference](https://dev.epicgames.com/documentation/unreal-engine/unreal-engine-pixel-streaming-reference?lang=en-US)
- Epic's encoder table:
  - H.264 on GPU: about 8.97 ms at 1080p and about 24.17 ms at 4K, using one GPU encode session per peer.
  - VP9 on CPU: about 15 ms at 1080p and about 50 ms at 4K. "CPU performance scales linearly with peers."
  - AV1 on GPU (Ada or newer): about 8.98 ms at 1080p and about 15.8 ms at 4K. Epic calls its quality at low bitrate the best of the three, and recommends AV1 when the hardware supports it.
  - The numbers were measured on an RTX 3060 and AMD 3900X; AV1 was measured on an RTX 6000 Ada.
  - — [Epic Pixel Streaming Reference](https://dev.epicgames.com/documentation/unreal-engine/unreal-engine-pixel-streaming-reference?lang=en-US)
- The default H.264 profile is `BASELINE`, because "Baseline is the only profile guaranteed to be supported by WebRTC capable devices on the receiving side". Multipass defaults to FULL, and the max VBR bitrate defaults to 20 Mbps. — [Epic Pixel Streaming Reference](https://dev.epicgames.com/documentation/unreal-engine/unreal-engine-pixel-streaming-reference?lang=en-US)
- Amazon GameLift Streams streams Windows and Linux games at 1080p/60 fps to browsers using "its own streaming technology". It supports on-demand and reserved capacity and offers stream URLs that need no client integration. — [AWS GameLift Streams Developer Guide](https://docs.aws.amazon.com/gameliftstreams/latest/developerguide/what-is-service.html)

### Inferences
- Pixel streaming opens **one hardware encode session per viewer**. For Semafore, one session per generated stream is the natural unit, which matches per-session-minute billing.
- If Semafore uses software encode, VP8/VP9 is the WebRTC-native choice that Epic itself supports on CPU. H.264 Constrained Baseline gives the widest decoder compatibility. AV1 is only practical with hardware.

### Gaps
- I could not fetch the GameLift Streams stream-class page (the URL redirected to the overview), so the GPU types, sessions per GPU and pricing are unconfirmed. **[unverified]** I recall stream classes named gen4n/gen5n/gen6n on NVIDIA T4/A10G/L4-class GPUs, which would mean NVENC-equipped hardware.
- I did not fetch NVIDIA CloudXR or Omniverse streaming docs, or NICE DCV and Parsec codec docs. **[unverified]** DCV and Parsec both use GPU hardware encode (NVENC/AMF/QuickSync) when available, with a CPU fallback.

## 3. WebRTC SFU/media infrastructure (LiveKit, Daily, etc.): do they encode server-side for AI agents, and how do agents publish frames?

### Takeaway
SFUs such as the LiveKit server (Go/Pion) and Daily **forward packets and do not transcode**. Encoding happens at the publishing participant, which here is the AI agent or avatar worker. In LiveKit's Python/Rust SDK, raw frames passed to `VideoSource.capture_frame` are converted to I420 and encoded by the embedded libwebrtc. That uses a hardware encoder if one is present (NVENC, VAAPI, VideoToolbox, Jetson) and **falls back to software otherwise**. The SDK also offers `EncodedVideoSource` for publishing frames that are already encoded, with keyframe-request and rate-control feedback, so the model host can own its encoder. Avatar vendors (Tavus, Simli, Hedra and others) run their own GPU workers that join the room as a participant and publish encoded video.

### Cited Findings
- The LiveKit server "is written in Go, using … Pion WebRTC" and describes itself as "a scalable, distributed WebRTC SFU". It supports SVC codecs (VP9, AV1). — [livekit/livekit GitHub](https://github.com/livekit/livekit)
- LiveKit's Python publishing API looks like this: `rtc.VideoSource(W,H)`, then `LocalVideoTrack.create_video_track`, `publish_track`, and `source.capture_frame(VideoFrame(..., RGBA, buffer))` called for every frame. "The SDK converts an RGB buffer to I420 during capture_frame." Publish options include codec (e.g. `VideoCodec.H264`), `simulcast=True`, and `VideoEncoding(max_framerate, max_bitrate)`. — [LiveKit docs: Video](https://docs.livekit.io/agents/multimodality/vision/video/); [LiveKit docs: Camera & microphone publishing](https://docs.livekit.io/transport/media/publish/)
- **Hardware encoder support in the LiveKit Rust and Python SDKs:** "the SDK uses a hardware encoder when the platform provides one for the negotiated codec, and falls back to software encoding otherwise. No configuration is required." Supported hardware:
  - NVIDIA discrete GPUs via NVENC: H.264, H.265, AV1
  - AMD and Intel via VAAPI: H.264
  - Jetson MMAPI: H.264, H.265, AV1
  - Apple VideoToolbox: H.264, H.265
  - "Encoding video in software adds latency and consumes CPU cycles."
  - — [LiveKit docs: Hardware encoder support](https://docs.livekit.io/robotics/media/video/encoders.md)
- **Pre-encoded publishing:** `rtc.EncodedVideoSource` with `video_encoder=ENCODER_BACKEND_PRE_ENCODED`. The application calls `capture_frame(EncodedVideoFrame(data, codec, frame_type=KEY/…, timestamp_us))`, and "Python does not decode or re-encode the video". `source.take_feedback()` exposes `keyframe_requested` and `rate_control`, which the application forwards to its own encoder. — [livekit on PyPI](https://pypi.org/project/livekit/)
- `VideoSource(is_screencast=True)` changes libwebrtc behaviour: it drops frames rather than downscaling, disables quality scaling and denoising, sets a 1200 kbps bitrate floor, and enables zero-hertz mode. — [python-sdks video_source.py](https://github.com/livekit/python-sdks/blob/6a9520d2aefc6693c68aae36a16626beaf134611/livekit-rtc/livekit/rtc/video_source.py)
- A community issue reports that `rtc.VideoSource().capture_frame` uses high CPU when publishing a 540x960 stream at 25 fps from Python. I did not see an exact CPU figure in the excerpt. — [livekit/python-sdks issue #282](https://github.com/livekit/python-sdks/issues/282)
- LiveKit added video frame metadata (per-frame timestamps and other data that survive transport) in the Rust, Python, C++ and JS SDKs. This is useful for syncing generated video with audio or actions. — [LiveKit blog: frame metadata](https://livekit.com/blog/frame-metadata)
- Pipecat's `TavusVideoService` "proxies audio to Tavus and receives audio and video in return". In the Tavus transport, "the Pipecat bot joins the same virtual room as the Tavus Avatar and the user" (a Daily room). Tavus's GPU fleet therefore renders and publishes the avatar video as its own WebRTC participant. — [Pipecat Tavus docs](https://docs.pipecat.ai/api-reference/server/services/video/tavus); [pipecat transport.py](https://github.com/pipecat-ai/pipecat/blob/da16dadd8aa757c534ce787c221b02c585f3fef5/src/pipecat/transports/tavus/transport.py)
- A Pipecat demo describes the general avatar pattern: the avatar service "sends the TTS audio to its own servers. It renders a video of a face saying it." — [voqalize avatar demo](https://voqalize.com/demos/avatar/)
- Avatar vendors including Avaluma integrate as a LiveKit Python worker that joins the room and drives the avatar through an AvatarSession API. — [Avaluma docs](https://docs.avaluma.ai/en/self-hosting/livekit-agent/overview)

### Inferences
- The **commercial norm is that the AI-video provider owns encoding**: Tavus, Hedra, Simli and Avaluma all publish as a participant. The SFU and transport vendor (LiveKit/Daily) does not encode for you. Semafore should expect to own the encoder for its generated streams, or rely on the customer's agent process to encode (which shifts CPU cost to the customer).
- On an H100 host, LiveKit's automatic encoder selection will not find NVENC. It will **silently fall back to libwebrtc software encoding on host CPU cores**. This is the most likely default path, and its CPU cost per stream needs measuring.
- `EncodedVideoSource` with keyframe and rate feedback is the clean integration point if Semafore runs its own encoder (CPU pool, an NVENC sidecar GPU, or a VPU). It also lets one encoder feed both a WebSocket path and a WebRTC path.

### Gaps
- I did not verify whether Cloudflare Realtime/Calls, Agora or Twilio offer server-side encoding or transcoding for AI agents. **[unverified]** My understanding is that these are SFUs that forward packets and do not encode either; Agora and Twilio offer cloud recording and composition, which does involve encoding.
- No published CPU-per-stream figure for libwebrtc software encode inside the LiveKit SDK was found.

## 4. Software encoding cost and licensing (x264, openh264, libvpx, SVT-AV1)

### Takeaway
At realtime presets, x264 (veryfast/ultrafast, zerolatency) is the cheapest software H.264. One informal measurement puts it at about 12% of a desktop CPU for 1080p30 with about 12 ms encoder latency. SVT-AV1 at fast presets used about 75% of the CPU with about 180 ms latency in the same test, which rules it out for realtime on CPU. On licensing, x264 is GPL. OpenH264 is BSD, but Cisco covers MPEG LA royalties **only for Cisco-distributed binaries downloaded at install time**. Server-side H.264 encoding in your own service is not clearly covered by that arrangement.

### Cited Findings
- Remote-desktop codec test, 1080p30 mixed content, from a vendor blog with informal methodology:

  | Codec | Bitrate | CPU (whole system) | Encoder latency |
  |---|---|---|---|
  | x264 veryfast | 3.5 Mbps | 12% | ~12 ms |
  | x265 | 2.2 Mbps | 28% | ~40 ms |
  | SVT-AV1 | 1.8 Mbps | 75% | ~180 ms |
  | NVENC | 3.2 Mbps | 3% | ~10 ms |

  At 1080p60 high motion: x264 30% / ~16 ms, SVT-AV1 95% / ~200 ms, NVENC 5% / ~12 ms. — [Tenvo: Remote desktop codec comparison](https://tenvoai.com/blog/remote-desktop-codec-comparison)
- A simple x264 live-streaming benchmark harness timed fixed clips: 720p30 ultrafast took 5.57 s and 1080p30 ultrafast took 4.78 s on the author's machine. CPU model and clip length are not given in the excerpt, so these cannot be converted to cores per stream. — [cmoore1776/x264-benchmark](https://github.com/cmoore1776/x264-benchmark)
- Jan Ozer's AWS test (VOD, `veryslow` preset, not realtime): Graviton was the most cost-effective CPU for 1080p30 x264. On 8-core instances, cost per stream stayed flat up to about 12 concurrent encodes on Graviton. "If you're performing a single 1080p x264 encode on an 8-core system, you're probably wasting money." — [Streaming Learning Center: Best AWS CPU for FFmpeg](https://streaminglearningcenter.com/codecs/best-aws-cpu-for-ffmpeg.html)
- Epic measured VP9 software encode at about 15 ms per frame at 1080p and about 50 ms at 4K (AMD 3900X), with CPU scaling linearly with peers. — [Epic Pixel Streaming Reference](https://dev.epicgames.com/documentation/unreal-engine/unreal-engine-pixel-streaming-reference?lang=en-US)
- **OpenH264 licensing:**
  - The source is 2-clause BSD.
  - Cisco pays the MPEG LA AVC royalties only for its own binary module. "Products or projects that utilize it must download it at the time the product or project is installed on the user's computer or device."
  - If you build from source, "the team is responsible for paying all applicable license fees".
  - Cisco gives no guarantee about patent holders outside MPEG LA.
  - The initial code supports baseline profile.
  - — [OpenH264 FAQ](https://www.openh264.org/faq.html)
- A WebRTC server vendor's guidance on H.264: "if you ship any of the binaries in your release then you must pay the corresponding royalties to MPEG". — [LiveSwitch: Support H.264](https://developer.liveswitch.io/liveswitch-server/guides/support-h264.html)
- **[unverified]** x264 is GPLv2 (a commercial licence is available from x264 LLC). libvpx (VP8/VP9) is BSD-licensed, with Google's royalty-free patent grant. SVT-AV1 is BSD-3-Clause-Clear, with AOMedia's royalty-free patent licence.

### Inferences
- For Semafore, **VP8 via libvpx (royalty-free, BSD, natively supported in WebRTC) is the lowest-licensing-risk software path**. H.264 brings patent-pool questions for a server that encodes for paying customers; Via LA (formerly MPEG LA) AVC terms on server-side encoding need legal review. AV1 is royalty-free but too slow in software for realtime.
- Using the informal 12% figure on what was likely an 8–16 thread desktop CPU, x264 veryfast at 1080p30 would need about 1–2 cores per stream, and 720p30 roughly half that. **This needs measurement on Semafore hardware**: the H100 host's own CPUs (typically 2 x 48–56 cores on H100 servers, also unverified) may have spare capacity for software encode of a handful of streams per GPU.

### Gaps
- No rigorous, published cores-per-stream figures were found for openh264 or libvpx VP8 realtime at 720p30/1080p30 on server CPUs. **A local benchmark is recommended** (no paid resources needed: run ffmpeg/libvpx/openh264 on any x86 or ARM machine).
- Via LA's current AVC licence terms for server-side encoding were not fetched.

## 5. GPU options without NVENC: NVJPG, CUDA encoders, NVENC sidecar GPUs, VPUs/ASICs

### Takeaway
Without NVENC on H100, the proven alternatives are:
- the H100's on-die **NVJPG** (JPEG/MJPEG frames over WebSocket);
- a **paired NVENC GPU** (L4 with 2 NVENC and AV1, or L40S with 3) acting as an encode node;
- an **ASIC VPU** such as NETINT Quadra (about 36–40 1080p30 streams per card at live presets) or AMD Alveo MA35D;
- CPU software encode.

No production-grade CUDA H.264/AV1 encoder was found.

### Cited Findings
- **The H100 does have JPEG hardware.** NVIDIA's matrix lists encode "N/A" but NVDEC is present (7 engines). **[unverified]** NVIDIA's H100 architecture whitepaper states 7 NVJPG engines. nvJPEG's hardware backend can use them for decode; whether hardware JPEG *encode* on NVJPG is exposed via nvJPEG on H100 needs confirming in nvJPEG docs. — [NVIDIA support matrix](https://developer.nvidia.com/video-encode-decode-support-matrix)
- LiveKit Agents already uses JPEG for frames sent *to* models: `ImageContent` "encodes video frames as JPEGs at their native size", configurable via `inference_width`/`inference_height`. — [LiveKit docs: Video](https://docs.livekit.io/agents/multimodality/vision/video/)
- NVENC-capable datacenter GPUs: L4 (2 NVENC, AV1), L40S (3 NVENC, AV1), A10 (1 NVENC), RTX PRO 6000 Blackwell Server (4 NVENC). All have unrestricted encode sessions. — [NVIDIA support matrix](https://developer.nvidia.com/video-encode-decode-support-matrix)
- **NETINT Quadra VPU** (ASIC with decode, scaling, encode, overlay and an 18 TOPS AI engine; outputs H.264, HEVC and AV1):
  - H.264 at lowest-latency/lowest-quality settings (lookahead 0, RDO off): **36 x 1080p30 streams per VPU**, with quality slightly better than x264 veryfast.
  - H.264 highest quality: 16 streams, about x264 slow quality.
  - A 40-frame lookahead adds about 1.3 s latency and cuts throughput from 36 to 24 streams.
  - HEVC: up to 40 x 1080p30 streams at about x265 veryfast quality, or 4 streams at about x265 slow quality.
  - — [NETINT: Evaluating Hardware Transcoder Performance](https://netint.com/research/blog/evaluating-hardware-transcoders-performance/)
- One Quadra VPU (T1U or T1A) can decode 48 x 1080p30 live streams. — [NETINT Quadra security brief (PDF)](https://info.netint.com/hubfs/downloads/NETINT-Security-Quadra-Brief.pdf)
- Akamai (Linode) offers NETINT VPUs in cloud regions for AV1, H.264 and H.265 transcoding. This comes from a LinkedIn post by an Akamai staffer, a secondary source. — [LinkedIn: running transcoding in the cloud with a VPU](https://www.linkedin.com/pulse/have-you-ever-thought-running-transcoding-cloud-tried-anders-n%C3%A4sman-lttof)
- **[unverified]** AWS EC2 VT1 instances (Xilinx/AMD Alveo U30) target live transcoding. AMD Alveo MA35D (5 nm ASIC, AV1) was announced in 2023, claiming up to 32 x 1080p60 streams per card. Google built the Argos VCU for YouTube internally; it is not sold as a cloud instance. I could not confirm current (2026) availability or pricing for any of these.

### Inferences
- **The easiest option to deploy is NVJPG/JPEG over WebSocket.** It uses silicon already on the H100, keeps frames on the GPU, adds no inter-frame dependency (so no keyframe or loss recovery is needed), and fits the existing WebSocket delivery path. The cost is bandwidth: MJPEG needs several times the bitrate of H.264/VP8 at similar quality. That makes it reasonable at 512–720p for low-concurrency sessions and costly for egress at scale. (The bandwidth multiplier is an inference; I did not find a citation this session.)
- **An NVENC sidecar** (one L4 per N H100s) matches the cloud-gaming pattern at the price of a PCIe or network hop for raw frames. A 720p30 raw I420 stream is about 41 MB/s (1280x720x1.5x30). That fits in-host over PCIe and is heavy but possible over 100 Gb networks. This favours co-locating an L4/L40S in the same host, which is rare on H100 SKUs, or placing the encoder on the same rack. (Arithmetic inference.)
- **VPUs** give the best per-stream density on paper (about 36 streams per card) but are available from few clouds (Akamai). They would add a vendor dependency, which conflicts with a multi-cloud (AWS/Nebius) footprint.

### Gaps
- Per-stream dollar costs for VPUs and L4 encode nodes were not found. GameLift Streams, VT1 and MA35D cloud prices were not retrieved.
- I did not find whether nvJPEG supports hardware *encode* on H100's NVJPG engines (historically NVJPG was decode-focused on A100). This is a critical item for a follow-up docs check.
- No open-source CUDA H.264/AV1 encoder of production quality was found. **[unverified]** None is known to be in wide production use.

## 6. Low-latency settings and achieved glass-to-glass latency

### Takeaway
Proven low-latency settings are:
- no B-frames and no lookahead (lookahead adds latency equal to its length; 40 frames on Quadra was about 1.3 s);
- constant/capped bitrate;
- infrequent keyframes, with keyframes or intra-refresh on loss feedback;
- WebRTC congestion control (GCC/TWCC) driving the encoder bitrate;
- Constrained Baseline H.264 for decoder compatibility.

Cloud gaming targets under 50 ms input-to-photon. GFN keeps platform latency under 20 ms about 90% of the time in its app.

### Cited Findings
- Lookahead adds latency equal to the lookahead duration. On Quadra, cutting lookahead from 40 to 20 frames saved 0.66 s with little quality loss. — [NETINT](https://netint.com/research/blog/evaluating-hardware-transcoders-performance/)
- Epic's Pixel Streaming defaults are H.264 Baseline, multipass FULL and VBR max 20 Mbps. NVENC CBR mode ignores the max-bitrate setting. — [Epic Pixel Streaming Reference](https://dev.epicgames.com/documentation/unreal-engine/unreal-engine-pixel-streaming-reference?lang=en-US)
- LiveKit's `EncodedVideoSource` feedback surfaces `keyframe_requested` (from receiver PLI/FIR) and `rate_control` (from congestion control) for an external encoder to act on. — [livekit on PyPI](https://pypi.org/project/livekit/)
- libwebrtc screencast mode trades resolution scaling for frame dropping and has a bitrate floor. This is an example of how WebRTC adapts the encoder under congestion. — [python-sdks video_source.py](https://github.com/livekit/python-sdks/blob/6a9520d2aefc6693c68aae36a16626beaf134611/livekit-rtc/livekit/rtc/video_source.py)
- LiveKit supports simulcast (`simulcast=True` in publish options) and SVC codecs (VP9/AV1). — [LiveKit publish docs](https://docs.livekit.io/transport/media/publish/); [livekit GitHub](https://github.com/livekit/livekit)
- GFN latency stayed under 20 ms 90% of the time in the app and 70% in the browser. — [arXiv 2401.06366](https://arxiv.org/html/2401.06366v2)
- For interactive sessions, use a small keyframe interval and x264 `-tune zerolatency`. This is illustrative advice from a vendor blog. — [Tenvo](https://tenvoai.com/blog/remote-desktop-codec-comparison)

### Inferences
- For one generated stream per viewer, **simulcast adds encode cost for little benefit**: it produces multiple renditions per stream. It only pays off when a generated stream is fanned out to many viewers. Per-viewer bitrate adaptation by congestion control on a single encode is the norm in cloud gaming (one encode session per peer, per Epic).
- Generative frame cadence is bursty (chunks of frames per model step). Encoder pacing and timestamps should come from generation time, which is where LiveKit frame metadata helps, rather than from wall-clock capture. Otherwise jitter buffers will add latency.

### Gaps
- I did not fetch NVIDIA's Video Codec SDK programming guide on ultra-low-latency tuning or intra-refresh. **[unverified]** The guide documents `NV_ENC_TUNING_INFO_ULTRA_LOW_LATENCY`, intra-refresh in place of periodic IDR, and slice-level output.
- No primary source was found for glass-to-glass latency of xCloud, Luna or Boosteroid, or of LiveKit/Daily AI-avatar sessions.
