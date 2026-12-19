# ADR-155 — Realtime video sessions: world models and avatars on `/v1/realtime`

Status — **proposed for acceptance** (Plan 40 A3 and A4). The schema shape (§3–§5) is a `[RUN]`
block: the paid world/avatar run measures sessions in this shape. The heartbeat and idle rule (§7)
gate public listing only. Nothing here is built.

**Addendum to [ADR-151](0151-realtime-speech-api.md)**, written as its own ADR. Everything in
ADR-151 applies to video sessions unless a section below says otherwise. Companions:
[ADR-154](0154-video-encoding-ownership.md) (who encodes and how) and
[ADR-152](0152-model-catalog-revisions-licences.md) (catalog, prices, and the frame-rate SLO in
§6.5).

**Why a separate ADR rather than a section of ADR-151.** ADR-151 is accepted, is built against by
three sessions (R2, R3, R4), and is scoped to speech with the OpenAI Realtime vocabulary. Video
classes share its front door, credentials, control channel, limits and billing, but not its event
vocabulary: stock OpenAI clients cannot drive a world model or render an avatar track. A separate
record lets the user accept the video shape on its own, keeps ADR-151's text stable for its builders,
and gives the video rules one place to change. ADR-151 carries a one-line pointer here.

## 1. Context

Plan 40 hosts two world models (Waypoint-1.5-1B, Matrix-Game 3.5) and two avatar models
(SoulX-FlashHead Lite, MuseTalk 1.5) as Semafore realtime sessions. They differ from speech in
three ways that the API must state:

- **Output is video**, encoded by the Runtime SDK (ADR-154), at a fixed resolution and frame rate.
- **Input is different**: a world model takes keyboard and mouse actions; an avatar takes audio
  (from a TTS or speech-to-speech model, or a microphone) plus a reference image of the face.
- **One session often holds a whole GPU** (Matrix-Game 3.5 needs about 40 GB; avatars may pack a
  few per card), so an abandoned session is expensive.

The Runtime SDK already has a world protocol: `world.action` (latest wins, `action_seq`),
`world.control` (`reset`, `pause`, `resume`), `world.status`, and binary world frames
(`sdk/crates/semafore-protocol/src/world.rs`, `binary.rs`). This ADR reuses those names.

## 2. What is unchanged from ADR-151

- Endpoints and credentials: `wss://api.semafore.app/v1/realtime?model=`, `POST /v1/realtime/calls`
  (WebRTC, one-shot SDP), `client_secrets` for browsers, the model reference grammar (§3), licence
  gating.
- The gateway is **payload-blind** (ADR-056): it never parses a frame, video or otherwise. Grant
  claims at attach and control messages over HTTP (§9) are unchanged; `claims.transport` is
  `websocket` or `webrtc` as today.
- **The billing clock** (§11.1): from the first upstream → client frame on WebSocket, which must be
  `session.created`; from the SDP answer on `/calls`; per connected second at the revision's
  `price_micros_per_minute`, frozen at admission; never from the container. Credit regimes,
  accrual, holds, caps and settlement (§11.2–§11.10) are unchanged.
- Maximum session (60 min for catalog models), first-event timeout (10 s), drain and going-away,
  typed end reasons, errors and the honesty rules (`unsupported_operation`,
  `unsupported_parameter`, effective values in `session.updated`).
- Opt-in: only apps that declare `session.realtime_adapter` are reachable through `/v1/realtime`.

## 3. Protocol for video classes

The envelope follows ADR-151 §5: JSON events with `type` and `event_id`; the adapter's **first**
server frame is `session.created` (load-bearing for billing); platform events keep the `semafore.`
prefix. The vocabulary differs by class, which the revision's `capabilities.class` states.

| Class | Client → server | Server → client |
|---|---|---|
| `world` | `session.update` (episode setup: `prompt`, `image`, `seed`, `output_format`); `world.action` (`action_seq`, `value` per the action schema; latest wins); `world.control` (`op`: `reset`, `pause`, `resume`); `session.heartbeat` (§7) | `session.created`, `session.updated`, `world.status`, frames (§4), `error`, `semafore.*` |
| `avatar` | `session.update` (`avatar.reference_image`, input format); `input_audio_buffer.append` (OpenAI name; audio per §5); `input_audio_buffer.clear`; `session.heartbeat` | `session.created`, `session.updated`, frames (§4), output audio aligned to the frames (§5), `error`, `semafore.*` |

- World episode rules are the SDK's: after a `reset` is accepted, no frame of an older episode is
  sent, and the first frame of the new episode is a keyframe (ADR-154 §6). Each frame carries the
  newest `action_seq` it reflects, so clients measure input-to-frame latency.
- Event names follow the SDK's `semafore-protocol` crate, so the SDK, the playground and the
  adapter share one schema. Stock OpenAI clients are not supported for video classes; the model
  page says so, and the Semafore JS SDK and playground are the supported clients.
- Speech classes and video classes never share a session at preview. A voice agent that drives an
  avatar runs two sessions (speech model → avatar), chained by the customer's app or SDK.

## 4. Output formats and `capabilities.video`

| Format | Transport | Use |
|---|---|---|
| `video/vp8` | WebRTC video track (`/v1/realtime/calls`) | Browsers and apps; the product path |
| `image/jpeg` | WebSocket, one binary frame per video frame (the SDK's world-frame layout: episode, seq, `action_seq`, `pts_ms`, payload) | Development and server-side clients |

`video/vp8` over WebSocket is not offered at preview (ADR-154 §9). Any other format →
`unsupported_parameter`. WebRTC sessions also carry JSON events on the `oai-events` data channel, as
ADR-151 §10 does.

The revision's `capabilities` object (ADR-151 §5.3; also returned by `GET /v1/models/{ref}`) gains
two fields for video classes; speech-only fields that do not apply are omitted.

```json
{
  "protocol_version": "2026-12-19",
  "class": "world",
  "video": {
    "tier": "512p30",
    "width": 1024,
    "height": 512,
    "fps": 30,
    "output_formats": ["video/vp8", "image/jpeg"],
    "reset": true,
    "pause": true,
    "text_prompt": false,
    "image_prompt": true,
    "action_schema": {
      "type": "object",
      "properties": {
        "keys":          { "type": "array", "items": { "type": "string" }, "description": "held keys, replaces the held set" },
        "mouse_buttons": { "type": "array", "items": { "type": "integer", "minimum": 0, "maximum": 4 } },
        "mouse_dx":      { "type": "number", "description": "pixels since the previous action; accumulates until the next generated chunk" },
        "mouse_dy":      { "type": "number" },
        "scroll":        { "type": "integer" }
      },
      "additionalProperties": false
    }
  },
  "max_session_seconds": 3600,
  "idle_timeout_seconds": 60,
  "first_event_timeout_seconds": 10
}
```

| Field | Values |
|---|---|
| `class` | `world`, `avatar` (speech revisions omit it, meaning speech). |
| `video.tier` | The resolution tier name `<height>p<fps>`, e.g. `512p30`, `720p30`, `512p25`. One revision serves exactly one tier. |
| `video.width`, `height`, `fps` | The stream the revision emits; equal to the app's `session.video_out` (ADR-154 §8). Never changed mid-session. |
| `video.action_schema` | World only: JSON Schema of `world.action.value`. The baseline schema is held keys plus mouse buttons and mouse deltas, as above; a model may narrow it (fewer keys) or extend it, and must publish the exact schema. Unknown fields → `unsupported_parameter`. |
| `video.reset`, `pause`, `text_prompt`, `image_prompt` | World only: as the SDK's `WorldCapabilities`. |
| `avatar` | Avatar only (instead of `action_schema`): `input_formats` (§5), `reference_image` (`required`, `max_bytes`, `formats`), `lip_sync_offset_ms` (the measured A/V offset published from the benchmark). |

## 5. Avatar input and output

- **Audio in:** `audio/pcm`, 16-bit little-endian mono, at **16 kHz or 24 kHz** (24 kHz is the
  default, matching ADR-151's speech output so a TTS or speech-to-speech session can feed an avatar
  without resampling). Sent with `input_audio_buffer.append` on WebSocket or the data channel, or
  as an Opus audio track on WebRTC. The adapter resamples to what the model needs.
  `audio/pcmu`/`pcma` are not accepted for avatars at preview.
- **Reference image:** one face image in `session.update` as `avatar.reference_image` (base64 JPEG
  or PNG, at most the revision's `max_bytes`, 4 MiB unless stated), before the first audio frame.
  Changing it later → `unsupported_parameter` unless the capability says otherwise. A
  `client_secrets` preset cannot carry an image (the 16 KiB claims limit, ADR-151 §9.1); a preset
  may lock that the browser cannot change it after the first one is set. The image is used for the
  session only, never stored beyond it, and never used to train.
- **Output:** the video stream (§4) plus the input audio played back **aligned to the frames**
  (Opus on WebRTC; `response.output_audio.delta` with `pts_ms` on WebSocket), so the client plays
  one synchronised stream. Each frame carries `audio_pts_ms` (ADR-154 §5).
- **Real-time pace:** audio faster than real time is buffered up to 2 s, then
  `input_audio_buffer` overflow → `error` (`code: "input_rate_exceeded"`). Silence produces idle
  frames (the face at rest), billed like any connected second.

## 6. One catalog revision per tier

A revision serves exactly one resolution tier, because capacity (sessions per GPU), encode cost
(ADR-154 §8), egress and therefore price all change with resolution and frame rate.

- **A tier is its own catalog model**: the model name ends in the tier, `owner/name-<tier>`, e.g.
  `overworld/waypoint-1.5-1b-512p30` and later `overworld/waypoint-1.5-1b-720p30`. Each has its own
  dated revisions, alias, price record and app (ADR-152 §2: one app per revision). This keeps
  ADR-152's id grammar (`^[a-z0-9][a-z0-9.-]{0,63}$`, at most one revision per model per day)
  unchanged.
- The model page groups tiers of one base model; `GET /v1/models` lists each tier as an entry with
  its own `capabilities.video` and `price`.
- The catalog `category` gains `avatar` beside the existing `world_model` (Plan 40 A6, catalog
  session).

## 7. Heartbeat and idle (A4)

ADR-151 §8.1's idle rule counts client → server frames only. A world session with an active player
sends actions continuously; a viewer watching, or an avatar fed by a server, may send nothing for a
while. And a session left open in a hidden browser tab can hold a whole GPU for up to 60 minutes.

- **`session.heartbeat`** is a client → server event with no fields beyond `type` and `event_id`.
  The Semafore JS SDK and playground send it **every 15 s while the stream is visible**
  (`document.visibilityState === "visible"` and the video element on screen) and stop when it is
  not. Server SDKs send it while their consumer reads frames. The adapter ignores it beyond
  counting.
- **Idle for whole-GPU classes is 60 s.** A revision whose measured `sessions_per_replica ÷
  gpus_per_replica` is **≤ 1** (each session holds at least one whole GPU) gets
  `idle_timeout_seconds: 60`; other video revisions keep ADR-151's 120 s. The value comes from the
  revision record into the grant's limits and claims, never from a payload.
- **WebSocket**: the gateway's existing client-direction idle timer enforces it. A heartbeat is just
  a client → server frame, so this needs **no payload parsing** and no new gateway code beyond the
  per-revision value.
- **WebRTC (`/calls`)**: the gateway cannot see the data channel. The adapter enforces the same rule
  on data-channel events and media, and ends the session by closing the signaling socket with
  `idle_timeout` (ADR-151 §9.3); the gateway records the reason. ICE failure (tab closed) ends the
  session as today. This is weaker than gateway enforcement (a broken adapter could keep billing a
  hidden tab up to the 60-minute maximum, which the gateway still enforces); the conformance suite
  tests it.
- Dedicated (app-ref) sessions keep their app spec's `idle_timeout_s` (5–3600).
- The playground's free-credit limits (Plan 39 §9a: 60 s idle) already match.

## 8. Errors and end reasons

ADR-151 §7 and §8.3 apply. New codes, all `invalid_request_error` events (never HTTP):

| Code | When |
|---|---|
| `invalid_action` | `world.action.value` fails the action schema, or `action_seq` does not increase |
| `reference_image_required` | Avatar audio before a reference image |
| `invalid_reference_image` | Unreadable image, no face found, or over `max_bytes` |
| `input_rate_exceeded` | Avatar audio more than 2 s ahead of real time |

An episode the model cannot continue reports `world.status` `failed`; the session stays open for a
`reset` (the SDK's rule). A model failure that ends the session uses ADR-151's `model_error`.

## 9. Consequences

- A video model costs an adapter configuration, a conformance run and a benchmark, not gateway code.
  The gateway gains only a per-revision idle value.
- Tiers multiply catalog entries (one model per tier); in exchange each tier's price and capacity
  are honest and independently measured.
- Stock OpenAI clients cannot use video classes; the Semafore SDK is required. This is the honest
  position: OpenAI Realtime has no video output.
- Avatars chained behind a speech model bill two sessions; a fused speech-plus-avatar session is a
  later option, not a preview feature.

## 10. What the builders test

| Piece | Must show |
|---|---|
| Adapter (engines, Plan 40 E1–E4) | `session.created` first; `capabilities.class` and `video` equal the revision record; `reset` fences older frames and keyframes the first new one; invalid actions refused with `invalid_action`; avatar refuses audio before an image; heartbeat accepted; WebRTC idle enforced at 60 s for whole-GPU revisions. |
| SDK (Plan 40 A2) | VP8 track decodes in Chrome through the gateway; JPEG frames on WebSocket carry `action_seq` and `pts_ms`; heartbeats stop when the tab is hidden. |
| Gateway (R3 follow-up) | Per-revision idle limit in claims and timers; no frame parsed. |
| Catalog (Plan 40 A6) | Tier-suffixed model ids; `avatar` category; `capabilities.video` served from the revision. |
