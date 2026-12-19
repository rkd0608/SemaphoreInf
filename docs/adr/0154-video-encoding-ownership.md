# ADR-154 — Video encoding: the Runtime SDK encodes, VP8 in software on the GPU host's CPU

Status — **proposed for acceptance** (Plan 40 A1, a `[RUN]` block: the paid world/avatar run waits
for it). The direction was decided by the user on 2026-12-19 in
[Plan 40](../plan/40-world-and-avatar-hosting.md) decisions 1, 2 and 4; this ADR writes it down as a
contract. Nothing here is built; Plan 40 A2 builds it.

- **Extends** [ADR-125](0125-rust-core-for-semafore-runtime-sdk.md): video encoding joins audio in
  the Runtime SDK's media layer (`semafore-media`) and transport (`semafore-server`).
- **Extends** [ADR-056](0056-black-box-realtime-app-contract.md) with one app-spec field,
  `session.video_out` (§8), and [ADR-138](0138-provider-host-capacity-and-workload-placement.md) with
  a per-stream vCPU term in the replica reservation.
- **Supersedes** the staged proposal `semafore-engines/docs/pending-semaphoreinf/video-encoding-ownership.md`
  (2026-12-14): its owner stands, its NVENC-on-the-engine-GPU design and CUDA NV12 hand-off do not.
  Its three questions are answered in §12.
- **Keeps** [ADR-078](0078-webrtc-resident-reattach.md) (the app owns WebRTC signaling and media) and
  [ADR-151](0151-realtime-speech-api.md)'s payload-blind gateway. Companion to
  [ADR-155](0155-realtime-video-sessions.md) (the session API for video classes) and the frame-rate
  SLO in [ADR-152 §6.5](0152-model-catalog-revisions-licences.md).

Research: [`reports/Realtime video encoding approaches.md`](../../reports/Realtime%20video%20encoding%20approaches.md)
and [`reports/Realtime video and world models.md`](../../reports/Realtime%20video%20and%20world%20models.md).

## 1. Context

World models and avatars stream generated frames: Waypoint-1.5 at 1024×512 and 30–60 fps,
avatars at about 25 fps. Raw RGB at 720p30 is about 83 MB/s per session, so frames must be encoded
before they leave the GPU host. Today the Runtime SDK carries audio only (Opus), and the world
protocol (`world.stream`, `sdk/crates/semafore-protocol/src/world.rs`) sends one still image per
frame (JPEG, PNG, WebP or raw RGB).

Three findings from the encoding report shape the decision:

- **H100 has no NVENC.** NVIDIA's support matrix, as the report reads it, lists 0 NVENC engines on
  H100 SXM, PCIe and NVL, A100, GB200 and GB300; Plan 40 records H200 and B200 the same way. The
  staged proposal's NVENC-on-the-engine-GPU design cannot run on our main GPU.
- **Every documented AI-video provider encodes at the process that generates the frames** and hands
  an encoded track to a packet-forwarding SFU. fal's H100 world-model example hands host `uint8`
  frames to aiortc, a CPU encoder. SFUs (LiveKit, Daily) never transcode.
- **VP8 is the only WebRTC codec with no licence question.** libvpx is BSD-style with Google's
  royalty-free patent cross-licence, and every WebRTC browser must decode it. H.264 built from source
  (OpenH264) leaves the AVC pool royalty with the operator; x264 is GPL.

str0m, the SDK's WebRTC stack, packetises media but encodes nothing, so the SDK is already in the
"pre-encoded track" position and needs an encoder of its own either way.

## 2. Decision summary

| Question | Decision |
|---|---|
| Who encodes | The Runtime SDK (`semafore-media`), one encoder per output stream. Engines never encode for delivery. |
| Where | On the GPU host's own CPU cores, in the app's container, as a library linked into the SDK (no sidecar). |
| Default backend | libvpx VP8, software, real-time mode. |
| Optional backend | NVENC, chosen at session start only when the replica's GPU reports an encoder. |
| Engine hand-off | Host-memory I420 (preferred) or RGB24 frames, each with its generation timestamp. |
| Keyframes | On receiver PLI/FIR, on `world.control` reset (new episode), on stream start. |
| Backpressure | Drop, never queue: at most one frame waits for the encoder. |
| Rate control | Congestion feedback sets the encoder's target bitrate within the stream's tier bounds. |
| Placement | Apps declare `session.video_out`; the scheduler reserves host vCPUs per stream. |
| Codecs at preview | VP8 only. H.264 after a Via LA licence review. No x264. AV1 on hardware encoders only, later. |
| Licence rule | No GPL code in engines **or** in the runtime image. |
| Dev and server clients | JPEG over `world.stream` stays. |

## 3. Ownership

| Piece | Owner |
|---|---|
| Generating frames, converting them to I420 on the GPU, copying them to host memory, stamping generation time | Engine (or customer app code) |
| Encoder backends, rate control, keyframe policy, drop policy | Runtime SDK, `semafore-media` (`sdk/crates/semafore-media/src/video/`) |
| Pacing to the display clock, the WebRTC video track, RTCP feedback (PLI, FIR, REMB/TWCC), JPEG `world.stream` frames | Runtime SDK, `semafore-server` |
| Declaring video streams; reserving vCPUs for them on the host | App spec (§8); placement (ADR-138) |
| Session time, end reasons, billing | Gateway (ADR-151, ADR-155), unchanged and payload-blind |
| Counting delivered bitrate and encode CPU per stream for pricing | Benchmark harness (Plan 40 D) and SDK metrics |

The SDK is a library customers link too (ADR-125). A customer app that emits video gets the same
encoder, the same declaration and the same reservation; nothing in this ADR is specific to a
first-party engine or names a model (ADR-056 rule 4, ADR-136 rule 2).

## 4. Encoder backend interface

`semafore-media` defines one encoder trait; backends implement it.

```rust
pub trait VideoEncoder: Send {
    /// Encodes one frame. Returns zero or more encoded units (RTP payloads are made by the
    /// transport). Never blocks on the network.
    fn encode(&mut self, frame: &VideoFrame, force_keyframe: bool) -> Result<Vec<EncodedUnit>, EncodeError>;
    /// Sets the target bitrate (bits/s), clamped to the stream's bounds.
    fn set_target_bitrate(&mut self, bps: u32);
    fn codec(&self) -> VideoCodec;           // Vp8 at preview
    fn backend(&self) -> EncoderBackend;     // Libvpx or Nvenc
}
```

The exact Rust signature is A2's; the contract is the behaviour below.

- **libvpx VP8 (default, every host).** Real-time deadline, `cpu-used` in the fast range (A2 fixes
  the value from its benchmark), `lag-in-frames` 0 (no lookahead), no alternate-reference frames,
  error-resilient mode, single pass, capped bitrate, one encoder thread per stream unless A2 shows a
  second thread is needed at 720p. Built from source in the SDK image (BSD licence).
- **NVENC (optional).** Behind a cargo feature. Selected only when the replica's GPU reports an
  encoder at start (L4, L40S, RTX PRO 6000, RTX 4090/5090). No B-frames, no lookahead, low-latency
  preset. A failure to open an NVENC session falls back to libvpx for that stream and is reported
  in the SDK's metrics; it never fails the session.
- **Choice is per stream at session start**, never mid-stream.
- **Settings are platform policy, not app configuration.** An app chooses resolution and frame
  rate through `video_out`; it does not tune the encoder. This keeps the per-stream CPU cost the
  platform reserves (§8) honest.

## 5. Frame hand-off

The engine hands the SDK **host-memory frames**, never a CUDA pointer or IPC handle.

| Field | Meaning |
|---|---|
| `format` | `i420` (preferred) or `rgb24` |
| `width`, `height` | Must equal the stream's declared `video_out` size |
| `planes` | Contiguous host buffers; the SDK may borrow them until `encode` returns |
| `pts_ms` | **Generation time**: model time since the episode began, as `WorldFrame.pts_ms` already carries |
| `episode`, `seq` | As today's world frames; `seq` gaps show drops |
| `action_seq` | The newest input the frame reflects (world), for input-to-frame latency |
| `audio_pts_ms` | Avatar only: the audio sample time the frame is lip-synced to (ADR-155 §5) |

- **Convert on the GPU.** Engines convert RGB to I420 on the GPU before the copy: it halves PCIe
  bytes and removes CPU colour conversion, which is often the real CPU cost (python-sdks #282 in the
  report). `rgb24` is accepted so simple apps work; the SDK converts it on CPU and its reservation
  counts that (§8).
- **Timestamps come from generation, not capture.** Generative models emit chunk-sized bursts
  (Waypoint: 4 frames per chunk). The SDK paces frames to the display clock from `pts_ms` and
  derives RTP timestamps from it (90 kHz clock).

## 6. Keyframes

The encoder emits a keyframe:

1. on the first frame of a stream;
2. within one frame of a receiver **PLI or FIR** (RTCP), rate-limited to one per 500 ms per stream
   so a lossy receiver cannot turn the stream into all-intra;
3. on the first frame of a new episode, after a **`world.control` `reset`** (the scene changes
   completely, so a delta frame would be wasted);
4. on the first frame after `resume` from a pause.

No periodic keyframe interval is set beyond libvpx's maximum interval (A2 picks a value of a few
seconds), because loss recovery is driven by PLI.

## 7. Drop, never queue

- At most **one** frame waits for the encoder per stream. A newer frame replaces a waiting one; the
  replaced frame is dropped and counted.
- The encoder never blocks generation, and the transport never blocks the encoder: an encoded frame
  the transport cannot send before its display deadline is dropped, and the next frame is forced to
  a keyframe if the dropped one was referenced.
- This matches the world protocol's existing rule (a frame the transport cannot take is dropped;
  `seq` gaps show it) and the engines' rule (late chunks are dropped, not queued).
- Drops are counted per stream (`frames_dropped_encode`, `frames_dropped_transport`) for the
  delivered-fps SLO (ADR-152 §6.5).

## 8. Declared streams and vCPU reservation

Encoding on CPU makes **host vCPUs a scheduled resource per stream**, replacing the staged
proposal's NVENC sessions.

App spec addition (ADR-056 contract, `pkg/appspec`):

```json
"session": {
  "video_out": [ { "width": 1024, "height": 512, "fps": 30 } ]
}
```

- `video_out` lists the encoded video streams **one session** emits; omitted or empty means none.
  At most 2 streams per session at preview; width and height even, 128–1920 by 128–1080; fps
  1–60. WebSocket or WebRTC apps only.
- The scheduler reserves, per replica,
  `sessions_per_replica × Σ encode_cpu_milli(stream)` CPU milliunits on top of the app's
  `resources.cpu_milli` (or the operator default). `encode_cpu_milli` comes from a **platform
  table** keyed by codec, backend, pixel rate (width × height × fps) and input format, filled from
  A2's measured cores per stream at p99 with 25% headroom. The app does not declare its own encode
  cost, so it cannot under-reserve.
- Until A2 publishes the table, the placeholder is **1,000 milli per 1280×720×30 pixel-rate**,
  scaled linearly by pixel rate and floored at 250 milli per stream. This is a conservative prior
  (the report infers well under one core for 1024×512 at 30 fps); it is replaced by measurement,
  not adjusted by hand.
- The software backend's cost is **always** reserved, even on GPUs with NVENC: NVENC is an
  accelerator that may fall back (§4), never a guarantee placement relies on.
- A host that cannot fit the reservation refuses placement before resource creation, as ADR-138
  already does for other resources. Shared hosts (ADR-131) and the warm host pool (ADR-153) count
  the same reservation.
- Engine capacity measurements (`sessions_per_replica` in the engine registry, ADR-136 amendment 4)
  are taken **with encoding in the loop**, so the declared capacity already includes encode cost on
  the measured host shape.

## 9. Transports

| Transport | Payload | Use |
|---|---|---|
| WebRTC (`/v1/realtime/calls`, `/v1/apps/{app}/webrtc-sessions`) | `video/vp8` RTP track over str0m, pre-encoded | Browsers and customer apps; the product path |
| WebSocket `world.stream` | One still image per frame, `image/jpeg` (PNG, WebP, raw RGB for development) | Development, server-side clients, test harnesses |
| WebSocket encoded VP8 | Not at preview | Later, from the same encoder output, if a server client needs it |

- The app still owns WebRTC signaling and media (ADR-078). The gateway relays signaling and never
  sees media; the SDK inside the app produces the track.
- Customer-owned LiveKit rooms are not a launch target (Plan 40 decision 4). When they become one,
  the SDK's VP8 output is published as a pre-encoded track (LiveKit `EncodedVideoSource`), never
  re-encoded by libwebrtc, so the CPU cost stays where the reservation counts it and no bundled
  OpenH264 reopens the licence question.
- Simulcast is not used: one generated stream per viewer.

## 10. Rate control

- Each stream has **tier bounds**: a minimum, start and maximum bitrate set per resolution tier by
  A2's benchmark (starting priors from the report: about 1.5 / 2.5 / 3.5 Mbps for 720p30).
- The transport's bandwidth estimate (TWCC or REMB from str0m) sets the encoder's target within the
  bounds at most every 250 ms. Under the minimum, the SDK keeps the minimum and lets §7 drop frames
  rather than lowering resolution mid-session.
- Resolution never changes mid-session; a different resolution is a different tier and catalog
  revision (ADR-155 §4).

## 11. Codec and licence policy

- **VP8 only at preview** (user, 2026-12-19).
- **H.264** (OpenH264 built from source, or any server-side H.264 encoder) waits for a **Via LA**
  licence review recorded as a decision. Cisco's royalty arrangement covers only its own binary
  downloaded on the user's device, not a server image.
- **x264 is excluded** (GPL).
- **AV1** only on hardware encoders (L4, RTX PRO 6000), later; software AV1 costs too much CPU and
  latency for realtime.
- **VP9** is not used at preview (higher CPU than VP8 for little gain at these resolutions); it may
  be reconsidered with A2 data.
- **No GPL code in the runtime image** (user, 2026-12-19, default adopted from the report): the
  no-GPL rule of [ADR-136 amendment 3](0136-first-party-realtime-engines.md) covers the Runtime SDK,
  its media libraries and every image Semafore ships, not only engine source. GPL tools may run
  only as separate baseline apps (for example Overworld's `world_engine`), never linked or bundled
  into a Semafore image. The SDK's dependency licence check (A2) enforces it.

## 12. Answers to the staged proposal's questions

1. **Sidecar or library in the app image?** A **library**: the encoder links into the SDK inside
   the app's container, one encoder per stream, on the same host as the engine. A sidecar would add
   an IPC hop for raw frames (about 41 MB/s per 720p30 I420 stream) for no isolation the container
   does not already give.
2. **Does host packing (ADR-131/138) count NVENC sessions?** **No.** It counts **host vCPUs per
   declared stream** (§8). NVENC is optional and may fall back, so it is never a placement
   resource. Revisit only if a GPU SKU is qualified whose driver caps concurrent NVENC sessions and
   NVENC becomes the reserved path there.
3. **Browser-facing only, or also a raw frame socket for server clients?** **Both**: WebRTC VP8 is
   the product path; the existing JPEG `world.stream` over WebSocket stays for development and
   server clients. An encoded-VP8 WebSocket path may follow from the same encoder.

The proposal's other rows are kept: drop-not-queue is shared by engine and SDK, and the gateway
counts session-seconds per resolution tier.

## 13. Metering and egress

- The gateway's billing clock is unchanged (ADR-151 §11.1); it never reads frames.
- Encoded egress is **recorded per resolution tier** from the benchmark (mean and p95 delivered
  bitrate per session) and SDK metrics. It is priced into the session-minute rate **later**
  (Plan 40 decision 4): Nebius egress is free, AWS egress is billed, so the price record will carry
  `egress_gb_per_session_hour` × the provider rate as a separate term once a provider with billed
  egress serves video.

## 14. Consistency

| ADR | How this fits |
|---|---|
| ADR-056 | The gateway stays payload-blind; `video_out` is a generic declaration, not a model name. |
| ADR-076 | The Chrome WebRTC probe with the CPU video fixture becomes A2's glass-to-glass probe (`pkg/loadtest/browser.go`). |
| ADR-078 | The app owns signaling and media; resume renegotiates a new peer connection and the encoder restarts with a keyframe. |
| ADR-125 | Video is added to the SDK's media layer in Rust; no new language. |
| ADR-131 / ADR-138 | The reservation gains a per-stream vCPU term; refusals happen before resource creation. |
| ADR-136 | Engines hand frames over and never grow their own encoder (amendment 5 points here). |
| ADR-152 | Video classes are judged by the frame-rate SLO (§6.5), measured with encoding in the loop. |
| ADR-153 | Encoders are per session and created after a session starts, so no encoder state exists in a snapshot or a warm pool; restore is unaffected. |

## 15. Consequences

- One encoder implementation serves every video app, ours and customers'. Encode is not where
  Semafore differentiates; it only has to stay cheap and off the critical path.
- vCPUs per GPU become a capacity input: Nebius gives 16 per H100, AWS P5 24. By inference this
  covers about four 1024×512@30 Waypoint sessions per H100; encode would limit density only above
  about 8–10 streams per GPU or at 720p60. A2 measures it.
- VP8 compresses somewhat worse than H.264 at equal CPU, and some older iOS hardware prefers H.264.
  Both are accepted to avoid a royalty negotiation before the first video product.
- The JPEG path costs several times VP8's bitrate (to be measured); it is not offered as the
  product path.

## 16. What A2 must show (free, no GPU)

- Cores per stream and encode ms/frame (p50, p99) for libvpx VP8 at 1024×512@30 and 1280×720@30,
  with 1, 4 and 8 concurrent streams; keyframe-on-reset cost included. These fill the §8 table.
- Bitrate and quality (VMAF or SSIM) of VP8 at the tier bounds against JPEG q75/q85 on recorded or
  synthetic high-motion frames.
- RGB→I420 on CPU versus a host copy of pre-converted I420.
- A loopback browser test through the gateway: Chrome decodes the VP8 track; a PLI yields a
  keyframe within one frame; a reset yields a keyframe on the episode's first frame; a stalled
  transport drops frames and never grows a queue.
- The SDK image's dependency licence check finds no GPL component.
