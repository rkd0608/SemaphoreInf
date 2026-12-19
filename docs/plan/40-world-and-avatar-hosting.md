# Plan 40: world-model and avatar hosting, building blocks before the paid run

_Adopted by the user on 2026-12-19. Orchestrated by the "Model release distribution planning"
session (`local_08ad37f6`). Sources: `reports/Realtime video and world models.md`,
`reports/Realtime video encoding approaches.md` and their notes under `research_notes/`._

## Goal

Host two interactive world models and two realtime avatar models as Semafore realtime sessions.
Before any paid GPU time, build and test locally (CPU, Mac, tiny configs) everything needed so
that one paid campaign can measure each model as a Semafore engine build next to its open
baseline. **No paid run starts without the user's fresh, explicit go.**

| Slot | Model | Baseline | Licence class (provisional) |
|---|---|---|---|
| World 1 | Overworld Waypoint-1.5-1B (`engines/world`, built) | FlashDreams Apache port; GPL `world_engine` only as a separate process | commercial (review: no LICENSE file on HF; GPL code headers upstream) |
| World 2 | Skywork Matrix-Game 3.5 | Matrix-Game 2.0 (MIT) and upstream 3.5 | commercial |
| Avatar 1 | SoulX-FlashHead Lite 1.3B | upstream FlashHead | commercial_conditions (GitHub Apache-2.0 vs HF `license: other`) |
| Avatar 2 | MuseTalk 1.5 (fallback: Ditto with a MediaPipe detector) | upstream MuseTalk | commercial_conditions (HDTF training-data caveat) |

## Decisions (user, 2026-12-19)

1. **Video encoding:** the Runtime SDK (`semafore-media`) owns encoding. On H100 hosts (no NVENC
   on H100/H200/B200/A100/GB200) it encodes **VP8 with libvpx in software on host CPU cores**, one
   encoder per session. NVENC is an optional backend for GPUs that have it (L4, L40S, RTX PRO 6000,
   RTX 4090/5090). The engine hands over host-memory I420 (or RGB) frames with generation
   timestamps, not a CUDA NV12 handle. JPEG/PNG/WebP over `world.stream` stays for development and
   server clients. This supersedes the NVENC-on-engine-GPU wording of
   `semafore-engines/docs/pending-semaphoreinf/video-encoding-ownership.md`.
2. **Codec at preview:** VP8 only. H.264 (OpenH264 built from source, or any server-side H.264)
   waits for a Via LA licence review. x264 is excluded (GPL). AV1 only on hardware encoders, later.
3. **Avatar 2 is MuseTalk 1.5**; Ditto is the fallback if the HDTF check fails.
4. Defaults taken from the encoding report unless the user overrides them: the no-GPL rule covers
   the runtime image as well as engines; apps declare `video_out` streams so the scheduler reserves
   host vCPUs per stream; customer-owned LiveKit rooms are not a launch target (Semafore `/calls`
   and `/v1/realtime` first); encoded egress is recorded per resolution tier and priced in later.
5. Open for the paid-run approval, not now: an RTX 4090 reference leg for avatars, an H200 leg for
   Matrix-Game 3.5 (about 40 GB per session), and an RTX PRO 6000 generate-and-encode leg.

## Building blocks

`[RUN]` blocks gate the paid run; `[LIST]` blocks gate public catalog listing only.

### A. Platform contracts and SDK (SemaphoreInf)

- **A1 [RUN] ADR-154 video encoding ownership** per decision 1 and 2: encoder backend interface,
  frame hand-off, keyframe on PLI/FIR and on `world.control` reset, drop-not-queue (at most one
  frame buffered), congestion feedback to bitrate, per-stream vCPU accounting.
- **A2 [RUN] SDK VP8 encoder and WebRTC video track:** `sdk/crates/semafore-media/src/video/`
  (encoder trait, libvpx VP8 backend, NVENC behind a feature flag), a video RTP track on the
  existing `str0m` stack in `sdk/crates/semafore-server`, `FrameCodec::Vp8` in
  `sdk/crates/semafore-models/src/world.rs`, a gateway glass-to-glass probe in
  `pkg/loadtest/browser.go`. Free benchmark: cores per stream and encode ms/frame (p50/p99) at
  1024×512 and 1280×720 at 30 fps, with 1, 4 and 8 concurrent streams; VP8 vs JPEG bitrate.
- **A3 ADR-151 video addendum (schema shape is [RUN]):** video output formats, `capabilities.video`
  (tier, fps, action schema), avatar audio-in plus reference image, one catalog revision per tier;
  billing clock and payload-blind relay unchanged.
- **A4 [LIST]** `session.heartbeat` while a stream is visible; 60 s idle for classes that hold a
  whole GPU per session.
- **A5 [RUN] ADR-152 frame-rate SLO** replacing the first-audio bar for video classes. World:
  delivered fps ≥ 95% of target, frame-interval p99 ≤ 2× nominal, input-to-frame p95 ≤ 150 ms,
  TTFF p95 ≤ 800 ms end to end. Avatar (provisional): delivered fps ≥ 95% of 25, audio-to-lip
  p95 ≤ 200 ms over playout, A/V offset within −125/+45 ms. Fix Plan 39 §9's margin formula to
  ADR-152's `cost ÷ (1 − margin)`.
- **A6 [LIST]** `pkg/modelapi/catalog.go`: `avatar` category and video fields; migration.
- **A7 [LIST]** reviewed H100 (and later RTX 4090) entries in `infra/provider-catalog/`.
- **A8 [RUN]** apply the staged ADR-136 amendments (no demand gate, world family, no GPL, video
  encoding owner pointing to ADR-154).

### B. Licence records (SemaphoreInf `pkg/modelintake`)

Dated ADR-152 records with source URLs and pinned revisions for Waypoint-1.5, Matrix-Game 3.5 and
2.0, FlashHead Lite and MuseTalk 1.5 (plus Ditto as fallback), each checking base models, VAEs,
audio encoders and face detectors (no InsightFace in a commercial path). Any `non_commercial`
finding stops that model.

### C. Engines (semafore-engines)

- **E1 [RUN] Waypoint correctness and baseline:** uninitialised-buffer guard test (NaN-filled
  buffers must not survive `load_weights`), deterministic CPU golden frames for `waypoint-tiny`, a
  runtime finite/black-frame guard with a metric, FlashDreams baseline pod script, explain the VAE
  hash mismatch.
- **E2 [RUN] Matrix-Game 3.5 port** on the clocked runtime under
  `engines/world/models/matrix_game_3_5/`, reference harnesses for upstream 3.5 and MG 2.0, action
  schema mapped into the world controls, tiny-config CPU forward pass, GPU parity harness ready.
- **E3 [RUN] Avatar class and FlashHead Lite:** `engines/avatar/` (descriptor, audio-in state,
  server, frames out), `models/flashhead_lite/`, driven by recorded TTS/S2S audio at real-time pace.
- **E4 [RUN] MuseTalk 1.5** in `engines/avatar/models/musetalk_1_5/`, batched across sessions.
- **Quality guardrails:** world, VBench subset plus action-following (GameWorld keyboard/mouse
  accuracy for Matrix-Game); avatar, Sync-C/Sync-D, FID against the reference output, identity
  similarity with a non-InsightFace embedder. No PSNR on chunked samplers.

### D. Benchmark harness (semafore-engines `engines/core`)

One shared clocked load client and results schema: TTFF cold/warm/resident, generated and
delivered fps, frame-interval p50/95/99, jitter, deadline-miss rate, action-to-frame and
audio-to-lip latency, sessions-per-GPU sweep reporting the largest count meeting the A5 SLO, soaks
at 1/10/30/60 min, encoded bitrate and encode CPU per frame, clean and 50 ms RTT / 1% loss network
profiles, $/session-minute by the ADR-152 formula. Fixes the `sessions_at_slo` bug. Self-test:
injected late frames must lower `sessions_at_slo`.

## Sessions and file ownership

SemaphoreInf sessions work in their own worktree on a branch cut from
`checkpoint/2026-11-08-black-box-platform`; semafore-engines sessions work in their own worktree on
a branch cut from `main`. The orchestrator reviews, tests and merges with `--no-ff`. Commit only
your own files; never force-push, rebase or `reset --hard`.

| Session | Repo | Blocks | Owns |
|---|---|---|---|
| plan40-contracts | SemaphoreInf | A1, A3, A4 (text), A5, A8 | `docs/adr/`, `docs/plan/39-*` §9 fix |
| plan40-sdk-video | SemaphoreInf | A2 | `sdk/crates/semafore-media`, `semafore-server`, `semafore-models/src/world.rs`, `pkg/loadtest/` |
| plan40-catalog | SemaphoreInf | A6, A7, B | `pkg/modelapi/`, `pkg/modelintake/`, `infra/migrations/`, `infra/provider-catalog/` |
| plan40-waypoint | engines | E1 | `engines/world/` except `models/matrix_game_3_5/` and `client/` |
| plan40-matrix | engines | E2 | `engines/world/models/matrix_game_3_5/`, its tests and pod scripts |
| plan40-avatar | engines | E3, E4 | `engines/avatar/`, avatar changes to `engines/core/src/semafore_core/clocked/` |
| plan40-harness | engines | D | the shared load client and results schema in `engines/core`, `engines/world/client/` |

`UPSTREAMS.md`, `docs/engine/metrics.md` and `docs/CONTINUATION.md` are append-only shared files.
A change another session owns goes to that session (or the orchestrator) by message.

## Ready for the paid run when

- E1–E4 pass on CPU, with golden and NaN-buffer tests.
- Each model has pod scripts for our build plus its baseline, dry-run on CPU.
- The VP8 track streams through the gateway locally and the Chrome probe decodes it; encode cost
  per stream is measured.
- The harness passes its self-test against the A5 SLO.
- Licence records exist for all four models and none is `non_commercial`.
- A1 and A8 are accepted.
- Jobs and resources are registered in the continuation state, and the user gives a fresh go and
  tops up RunPod.

Rough quote only, not an approval: Run A (Waypoint vs FlashDreams, served ladder, 60-minute soak,
encode measured) about 7 H100-hours, about $31; Run B (Matrix-Game 3.5 vs reference and 2.0,
packing sweep; FlashHead and MuseTalk sweep) about 9 H100-hours plus about 4 RTX 4090-hours,
about $43; about $75–80 in all at RunPod prices.
