# VP8 encode cost and VP8 vs JPEG bitrate (Plan 40 A2)

_2026-12-18, plan40-sdk-video session. Free local benchmark, no paid resources._

## Setup

- **Machine:** Apple M2 Pro (6 performance + 4 efficiency cores, 16 GB), macOS 26.2. The machine
  was shared with other agent sessions during the runs, so tail figures are pessimistic.
- **Encoder:** `semafore-media` `video::vp8` (libvpx v1.17.0 from Homebrew, BSD-3-Clause) with
  the SDK realtime defaults: one pass CBR, no lookahead (`g_lag_in_frames=0`), error resilient,
  speed 8 (`cpu-used=-8`), **one thread per stream**, target about 0.07 bit/pixel (1.10 Mbit/s at
  1024×512, 1.94 Mbit/s at 1280×720), keyframe every 10 s as a safety net.
- **Harness:** `sdk/crates/semafore-media/examples/vp8_bench.rs`. Each stream is its own thread
  encoding in real time at 30 fps (frames paced, streams staggered across one frame period), as a
  session would. Each frame is converted RGB24 → I420 (BT.601) and then encoded; both are timed.
  20 s per run (600 frames per stream). Process CPU from `/usr/bin/time -l`.
- **Clips** (no W5 pod frames): generated with ffmpeg, raw RGB24, 150 frames looped.
  `mandel` is ffmpeg's `mandelbrot` zoom (every pixel changes every frame, fine detail: a worst
  case for inter coding); `testsrc2` is ffmpeg's moving test pattern (moderate motion).

Reproduce:

```sh
ffmpeg -f lavfi -i "mandelbrot=s=1280x720:rate=30" -frames:v 150 -pix_fmt rgb24 -f rawvideo mandel_1280x720.rgb
cargo run --release -p semafore-media --features vp8 --example vp8_bench -- \
  --clip mandel_1280x720.rgb --width 1280 --height 720 --streams 8 --seconds 20 --psnr
```

## Encode cost at 30 fps

`encode` is libvpx only; `total` adds the RGB24 → I420 conversion (an engine that hands over
I420 skips it). `busy cores/stream` is convert + encode time over wall time; `CPU/stream` is the
whole process (`user+sys` over wall), which also counts frame pacing and, for stream 0, the PSNR
decoder. Late frames finished more than one frame period after their due time.

| Clip | Size | Streams | encode ms p50 / p99 | total ms p50 / p99 | busy cores/stream | CPU/stream | late frames | kbit/s per stream | luma PSNR mean / p5 |
|---|---|---|---|---|---|---|---|---|---|
| mandel | 1024×512 | 1 | 3.95 / 6.89 | 5.27 / 8.94 | 0.161 | 0.223 | 0 / 600 | 1101 | 33.3 / 31.1 |
| mandel | 1024×512 | 4 | 2.70 / 5.03 | 3.51 / 6.74 | 0.109 | 0.117 | 5 / 2400 | 1099 | 33.3 / 31.1 |
| mandel | 1024×512 | 8 | 2.46 / 3.58 | 3.17 / 5.06 | 0.097 | 0.101 | 0 / 4800 | 1098 | 33.3 / 31.1 |
| mandel | 1280×720 | 1 | 5.50 / 7.20 | 7.39 / 11.12 | 0.216 | 0.317 | 1 / 600 | 1934 | 33.5 / 31.1 |
| mandel | 1280×720 | 4 | 3.97 / 4.70 | 5.16 / 6.04 | 0.157 | 0.175 | 0 / 2400 | 1930 | 33.5 / 31.1 |
| mandel | 1280×720 | 8 | 3.85 / 7.18 | 5.00 / 9.37 | 0.156 | 0.161 | 17 / 4800 | 1929 | 33.5 / 31.1 |
| testsrc2 | 1024×512 | 1 | 3.71 / 6.26 | 5.34 / 9.18 | 0.156 | 0.230 | 0 / 600 | 1096 | 39.2 / 38.3 |
| testsrc2 | 1024×512 | 4 | 2.20 / 3.09 | 3.14 / 4.84 | 0.092 | 0.103 | 0 / 2400 | 1096 | 39.2 / 38.3 |
| testsrc2 | 1024×512 | 8 | 1.91 / 2.72 | 2.70 / 4.17 | 0.083 | 0.087 | 0 / 4800 | 1096 | 39.2 / 38.3 |
| testsrc2 | 1280×720 | 1 | 4.61 / 5.55 | 6.73 / 8.08 | 0.198 | 0.295 | 0 / 600 | 1927 | 39.5 / 38.6 |
| testsrc2 | 1280×720 | 4 | 3.04 / 4.30 | 4.31 / 7.63 | 0.133 | 0.147 | 2 / 2400 | 1926 | 39.5 / 38.6 |
| testsrc2 | 1280×720 | 8 | 2.93 / 9.43 | 4.10 / 19.72 | 0.135 | 0.133 | 34 / 4800 | 1926 | 39.5 / 38.6 |

Reading it:

- **One 720p30 VP8 stream costs about 0.15–0.22 of an M2 Pro core** (convert + encode), about
  0.10–0.16 at 1024×512. Encode alone is 3–5.5 ms per 720p frame at p50 against a 33 ms budget.
- Single streams cost *more* per frame than 4 or 8: at low load macOS runs the thread on an
  efficiency core or a down-clocked performance core. The 4- and 8-stream rows are the better
  planning figure for a loaded host.
- With 8 streams on 10 cores the p99 grows and up to 0.7% of frames finish late; this is the
  shared, mixed-core machine, not encoder saturation (busy cores stay flat per stream). Encoding
  never queues: a late frame is replaced by the next one at the one-frame slot.
- Bitrate tracks the CBR target within 0.5%. Two keyframes per stream in 20 s: the first frame
  and the 10 s safety keyframe.

## VP8 vs JPEG bitrate at 1280×720, 30 fps

JPEG through Pillow 10.2 (libjpeg-turbo) on every 5th frame of the same clips; VP8 through the
bench at fixed targets (5 s runs). PSNR is on BT.601 limited-range luma for both.

| Clip | Codec | Setting | kbit/s | luma PSNR mean |
|---|---|---|---|---|
| mandel | VP8 | 1 Mbit/s target | 1379 | 32.3 |
| mandel | VP8 | 2 Mbit/s (default) | 1934 | 33.5 |
| mandel | VP8 | 4 Mbit/s | 3942 | 36.8 |
| mandel | VP8 | 8 Mbit/s | 7890 | 41.9 |
| mandel | VP8 | 14 Mbit/s | 13824 | 46.3 |
| mandel | JPEG | q50 | 13994 | 36.3 |
| mandel | JPEG | q75 | 20578 | 40.3 |
| mandel | JPEG | q85 | 27007 | 43.5 |
| testsrc2 | VP8 | 1 Mbit/s | 981 | 36.9 |
| testsrc2 | VP8 | 2 Mbit/s (default) | 1927 | 39.5 |
| testsrc2 | VP8 | 4 Mbit/s | 3912 | 44.7 |
| testsrc2 | VP8 | 8 Mbit/s | 7833 | 53.5 |
| testsrc2 | JPEG | q50 | 8850 | 40.1 |
| testsrc2 | JPEG | q75 | 11885 | 43.6 |
| testsrc2 | JPEG | q85 | 14543 | 46.4 |

At matched luma PSNR VP8 needs **about 3.5× less bitrate than JPEG on the worst-case zoom**
(36.5 dB: about 4 vs 14 Mbit/s) and **about 3–4× less on the test pattern** (40 dB: about 2.2
vs 8.9 Mbit/s; 46 dB: about 5 vs 14.5 Mbit/s). Typical world-model and avatar output has more
temporal redundancy than either clip, so the gap is expected to be larger there (not measured).
The SDK default (0.07 bit/pixel) trades some PSNR for bitrate; browsers adapt it through the
WebRTC bandwidth estimate.

## How this translates to H100 hosts (inference, not measured)

- An x86 server vCPU is one SMT thread. libvpx's realtime VP8 path has SSE2/SSSE3/AVX2 kernels on
  x86 and NEON on Arm, so per-thread throughput is comparable in kind; a hyperthread typically
  gives 0.5–0.7 of a full core when its sibling is busy. Taking the 4/8-stream rows (about 0.16
  M2 Pro cores per 720p stream including conversion) and assuming an x86 vCPU delivers half an M2
  Pro performance core, **plan on about 0.3–0.4 vCPU per 720p30 stream and 0.2–0.3 per
  1024×512 stream**, with one thread per encoder.
- **Nebius H100 (16 vCPU per GPU):** reserving 4 vCPU for the engine host process and system
  leaves about 12 vCPU, room for about 30 720p30 encoders per GPU. **AWS P5 (24 vCPU per GPU):**
  about 20 vCPU free, about 50 encoders per GPU.
- World models run one or a few sessions per GPU, so encode cost is negligible next to the GPU.
  Batched avatars (MuseTalk, several sessions per GPU) still fit within the per-GPU vCPU budget at
  these rates. The scheduler should still reserve vCPUs per declared `video_out` stream (ADR-154).
- To confirm on the paid run: the same bench on the pod (`vp8_bench`, 8 and 16 streams, with the
  model running), and `encode_us` from the session encoder's counters.

## Related acceptance results (same session)

- `cargo test -p semafore-server --features webrtc,video --test webrtc_video`: a str0m client
  receives the world stream as a VP8 RTP track, every frame decodes, 30 frames span 0.7–1.5 s,
  and each of three PLIs produced a keyframe on the very next frame (about 33 ms, one frame
  interval; 0 inter frames before the keyframe in every round).
  After review, a PLI/FIR (or a frame dropped in transport) gets at most one keyframe per
  500 ms (`KEYFRAME_MIN_INTERVAL`). A request inside that window is held, not dropped. Resets,
  new viewers and encode errors are never rate-limited. Under a PLI on every frame for 2 s the
  test saw 4 keyframes, 503–540 ms apart. A PLI that arrives after the interval still got a
  keyframe on the next frame (0 inter frames in all three rounds, 30–36 ms). The Chrome
  glass-to-glass run after these changes measured 298 frames, p50 38 ms and p95 55 ms.
- Chrome through the gateway (`pkg/gateway/app_webrtc_glass_test.go`,
  `TestGlassToGlassVP8ThroughGatewayWebRTC`): headless Chrome runs the ADR-076 browser load probe
  (`apps/clients/webrtc/load.mjs` via `loadtest.ExecuteBrowser`). It is admitted and signalled
  through the real gateway app proxy, with ICE going straight to the runtime's ICE-lite UDP port
  on loopback. It decodes the VP8 track from the `glass_world` example (1280×720 at 30 fps,
  libvpx speed 8, one thread) and reads the clock burned into each frame against the same
  machine's clock, using the `requestVideoFrameCallback` expected display time. Two runs of
  10 s each:

  | Run | Frames decoded | Glass-to-glass p50 | p95 | max | Counter gaps | Mean frame interval |
  |---|---|---|---|---|---|---|
  | 1 | 297 | 44 ms | 61 ms | 62 ms | 3 | 33.4 ms |
  | 2 | 295 | 55 ms | 57 ms | 57 ms | 3 | 33.7 ms |

  The latency covers frame generation, RGB→I420 conversion, encoding, pacing, RTP over loopback,
  Chrome's jitter buffer, decoding and compositing. The network part is close to zero here.
  Counter gaps are frames that were never displayed, about 1%. They come from startup and from
  the encoder slot replacing frames. Run it with
  `SEMAFORE_GLASS_WORLD=sdk/target/release/examples/glass_world go test ./pkg/gateway -run TestGlassToGlassVP8 -v`;
  the test skips when that variable is unset.
