# Open realtime speech-to-speech servers: protocols and transports (as of 2026-12-17)

Scope: the customer-facing protocol and transport for a platform hosting many open realtime speech models. That covers turn-based omni models such as Qwen3-Omni and full-duplex models such as Moshi and NVIDIA PersonaPlex. All pages were fetched on 2026-12-17. Several vLLM-Omni pages are "latest" docs that change quickly, so pin versions before building.

## 1. vLLM-Omni realtime endpoints (/v1/realtime and the duplex variant)

### Takeaway
vLLM-Omni now has two WebSocket handlers.
- **Turn-based handler (`/v1/realtime`).** It implements a subset of the OpenAI Realtime GA API: PCM16 at 24 kHz, `server_vad`/`semantic_vad` or manual commit, with Qwen3-Omni as the only named model.
- **Full-duplex handler (`/v1/realtime?duplex=1`, alias `/v1/duplex`).** It keeps OpenAI Realtime event names as the normative base and adds tiered extensions: `session.capabilities`, `playback.ack`, `overlap.decision`, `response.listen`, `session.resume`, `barge_in` and `turn.signal`. It serves PersonaPlex, MiniCPM-o 4.5, Nemotron VoiceChat, Qwen3-Omni and others.

This is the closest existing open precedent for an "OpenAI Realtime plus capability extensions" design that spans both turn-based and full-duplex models.

### Cited Findings

**Turn-based `/v1/realtime` handler**
- The endpoint is `ws://host:8000/v1/realtime`. The optional `model` query parameter must match the served model, and Qwen3-Omni is the only named supported model. Selecting it with `duplex=0` on a duplex server also gives this turn-based handler. — [vLLM-Omni realtime_openai_duplex_api doc](https://docs.vllm.ai/projects/vllm-omni/en/latest/serving/realtime_openai_duplex_api/)
- The handler implements "a subset of the OpenAI Realtime GA API".
  - Client events: `session.update` (a partial deep merge), `input_audio_buffer.append`, `input_audio_buffer.commit`, `conversation.item.create`, `response.create`. `response.create` can override voice, speed, modalities and reasoning per response.
  - Server events: `session.created`, `session.updated`, `response.created`, `response.output_text.delta`, `response.output_audio_transcript.delta`, `conversation.item.input_audio_transcription.delta`, `response.output_audio.delta`, `response.output_audio.done`, `response.done`, `error`.
  - The doc mentions `response.cancel` and `conversation.item.truncate` for interruption but does not define them there. — [same](https://docs.vllm.ai/projects/vllm-omni/en/latest/serving/realtime_openai_duplex_api/)
- Audio is mono PCM16 at 24 kHz, base64-encoded in JSON events, in both directions. Other formats return `unsupported_audio_format`. — [same](https://docs.vllm.ai/projects/vllm-omni/en/latest/serving/realtime_openai_duplex_api/)
- `audio.input.turn_detection` accepts `server_vad` or `semantic_vad`; `semantic_vad` requires `interrupt_response: true`. Setting it to `null` gives manual commit. — [same](https://docs.vllm.ai/projects/vllm-omni/en/latest/serving/realtime_openai_duplex_api/)
- This handler lacks duplex session resume, playback acknowledgement, overlap policy and barge-in controls; the client must drive them. — [same](https://docs.vllm.ai/projects/vllm-omni/en/latest/serving/realtime_openai_duplex_api/)
- Its other limits:
  - Out-of-band responses (`conversation: "none"`) are not supported.
  - Remote MCP tools are rejected.
  - Function tools need `--enable-auto-tool-choice` plus a parser. Audio already sent before a detected function call cannot be retracted.
  - Noise reduction is accepted but not implemented.
  - Reasoning effort is ignored for audio output.
  - `speed` (0.25 to 1.5) time-stretches each delta independently, which can cause clicks. — [same](https://docs.vllm.ai/projects/vllm-omni/en/latest/serving/realtime_openai_duplex_api/)
- Reasoning effort is ignored when audio output is on, because disabling thinking corrupts Qwen3-Omni audio. — [vLLM-Omni Qwen3-Omni online serving example](https://docs.vllm.ai/projects/vllm-omni/en/latest/user_guide/examples/online_serving/qwen3_omni/) (via search snippet)

**Full-duplex handler (`/v1/realtime?duplex=1`, alias `/v1/duplex`)**
- The doc calls it "same protocol, same handler" for both paths. A deploy config with `session_mode: duplex` enables it.
  - Models: MiniCPM-o 4.5, Realtime-Venus Omni (default), Qwen3-Omni (`qwen3_omni_duplex.yaml`), Nemotron VoiceChat and PersonaPlex (`personaplex.yaml`, CUDA only). JoyAI also uses it.
  - Moshi is not listed.
  - On a non-duplex deployment, `?duplex=1` silently falls back to the turn-based handler. Clients should check for `session.created.session.capabilities`. — [vLLM-Omni full_duplex_api doc](https://docs.vllm.ai/projects/vllm-omni/en/latest/serving/full_duplex_api/)
- The protocol is described as "OpenAI Realtime-style events (the normative contract)". Input can keep arriving during a response. `overlap.decision` reports whether overlapping input was deferred, treated as a short acknowledgement (a backchannel) or used to interrupt. — [same](https://docs.vllm.ai/projects/vllm-omni/en/latest/serving/full_duplex_api/)
- Events fall into three tiers: tier 1 is identical to OpenAI, tier 2 uses OpenAI names with extensions that stock clients ignore, and tier 3 is vLLM-Omni-only. Event names seen:
  - Client: `session.update`, `session.close`, `session.resume`, `input_audio_buffer.append/commit/clear`, `response.create`, `response.cancel`, `output_audio_buffer.clear`, `conversation.item.create/truncate/delete`, `playback.ack`, `input.text.append`, `input.cancel`, `barge_in`, `turn.signal`, `function_call.cancel`.
  - Server: `session.created/closed/resumed/replaced/expired`, `input_audio_buffer.cleared/processed`, `output_audio_buffer.cleared`, `response.created/done`, `response.output_text.delta`, `response.function_call_arguments.done`, `overlap.decision`, `error`, `duplex.function_call.settled`, `duplex.function_call.suppressed`.
  - (The fetch of this doc was truncated at 100k of 127k characters, so the catalogue is partial.) — [vLLM-Omni realtime_duplex_api.md](https://github.com/vllm-project/vllm-omni/blob/main/docs/serving/realtime_duplex_api.md)
- `session.capabilities` advertises per-model features:
  - `implementation_level`, `chunk_period_ms`, `supports_session_resume`, `supports_barge_in`, `supports_audio_truncate`, `supports_action_capture`, `supports_client_commit`
  - `supported_output_modalities` and `default_output_modalities`
  - `tool_mode` (`none`, `declared` or `delegate_only`), `function_call_output_continuation`, `max_tools`, and more. — [same](https://github.com/vllm-project/vllm-omni/blob/main/docs/serving/realtime_duplex_api.md)
- In native duplex the model decides per input unit whether to listen or speak. A "listen" decision shows up as an already-finished response handle with `decision: "listen"`. — [same](https://github.com/vllm-project/vllm-omni/blob/main/docs/serving/realtime_duplex_api.md)
- Playback and truncation:
  - `playback.ack` carries the cumulative milliseconds played. Under `ack_only`, the assistant turn enters history only as far as playback has been acknowledged.
  - `conversation.item.truncate` works on MiniCPM-o 4.5 but **not on PersonaPlex or Nemotron VoiceChat**. — [same](https://github.com/vllm-project/vllm-omni/blob/main/docs/serving/realtime_duplex_api.md)
- Session resume uses `session.resume` with the last acknowledged `server_event_seq`. The server holds a detached session for `disconnect_grace_s` (default 30 s), after which resume fails with `session_resume_expired`. — [same](https://github.com/vllm-project/vllm-omni/blob/main/docs/serving/realtime_duplex_api.md)
- Audio formats vary by model preset:
  - MiniCPM-o: 16 kHz pcm16 in, 24 kHz pcm16 out.
  - **PersonaPlex: 24 kHz `pcm_f32le` in, 24 kHz pcm16 out.**
  - Nemotron VoiceChat: 16 kHz float32 in, 22.05 kHz pcm16 out, 80 ms frames. — [realtime_duplex_api.md](https://github.com/vllm-project/vllm-omni/blob/main/docs/serving/realtime_duplex_api.md); [full_duplex_api](https://docs.vllm.ai/projects/vllm-omni/en/latest/serving/full_duplex_api/)
- Video frames travel as base64 JPEG/PNG on `input_audio_buffer.append`. MiniCPM-o uses them; PersonaPlex and Nemotron ignore them. — [realtime_duplex_api.md](https://github.com/vllm-project/vllm-omni/blob/main/docs/serving/realtime_duplex_api.md)
- Barge-in and overlap by model:
  - MiniCPM-o 4.5 supports barge-in. It acknowledges short remarks, defers meaningful overlap and cancels output when barge-in applies.
  - PersonaPlex has `supports_barge_in = false`; so does Nemotron. — [same](https://github.com/vllm-project/vllm-omni/blob/main/docs/serving/realtime_duplex_api.md)
- Error codes include `input_capacity_exceeded`, `unsupported_operation`, `unsupported_parameter`, `context_length_exceeded`, `resource_exhausted`, `session_resume_expired`, `output_backpressure`, `tools_unsupported` and `playback_item_not_found`. — [same](https://github.com/vllm-project/vllm-omni/blob/main/docs/serving/realtime_duplex_api.md)
- Other limits:
  - Tool calls are never executed by the runtime; the client must supply each result.
  - Exceeding the output buffer fails the response and closes the session, which then cannot be resumed.
  - Multi-frontend deployments do not migrate sessions between frontends. — [same](https://github.com/vllm-project/vllm-omni/blob/main/docs/serving/realtime_duplex_api.md)
- Blog post, 2026-11-26:
  - It describes "native duplex" (MiniCPM-o 4.5) versus "turn-based duplex" (Qwen3-Omni with Server VAD).
  - Transport is WebSocket only; WebRTC is not mentioned.
  - Quickstarts use the **v0.34.0** checkout. PersonaPlex Model Runner V2, Haru 122B and AURA v2 landed after v0.34.0.
  - Haru and PersonaPlex need a new session after a disconnect. Slow clients that exceed the bounded output buffer are cut off.
  - The Qwen3-Omni quickstart uses 2 GPUs; MiniCPM-o uses one 80 GB H100.
  - Example figures: MiniCPM-o time to first audio at 8 concurrent fell from 4.14 s to 324 ms. A Qwen3-Omni-style Talker at 16 frames per step (L20X, 32 requests) had p95 first audio of 2,253 ms falling to 790 ms. — [vLLM blog](https://vllm.ai/blog/2026-11-26-vllm-omni-unified-duplex)
- PersonaPlex reportedly sustains 96 real-time requests on an RTX Pro 6000 using vLLM-Omni. — [NVIDIA/personaplex README](https://github.com/NVIDIA/personaplex)
- **NVIDIA Dynamo** (dev docs) wraps vLLM-Omni (`dynamo.vllm.omni --endpoint-types realtime`) and exposes `/v1/realtime` with `session.type="realtime"`. Its subset is narrower:
  - Supported: `session.update`, `input_audio_buffer.commit/clear`, audio/text/transcript delta streams.
  - **Ignored:** `turn_detection` (server VAD), `response.create`, `response.cancel`, `conversation.item.*`.
  - Tools are an error. Audio defaults to PCM16 at 16 kHz.
  - There is one session slot per default profile, so additional connections get `resource_exhausted`. There is no multi-turn history and no recovery after worker failure.
  - Committing pure silence can stall the connection on vLLM-Omni 0.34.0. — [NVIDIA Dynamo speech-to-speech](https://docs.nvidia.com/dynamo/dev/speech/speech-to-speech.md)

### Inferences
- "OpenAI Realtime subset" is already the de facto open-source convention for turn-based omni models. Each implementation picks a different subset, though: vLLM-Omni supports VAD and partial tools; Dynamo supports manual commit only. A platform therefore needs its own published conformance profile instead of claiming "OpenAI compatible".
- vLLM-Omni's 3-tier design is a ready-made model for how to extend OpenAI Realtime for full duplex without breaking stock clients. The tiers are: identical events, extended-but-ignorable events, and vendor-only events, plus a `session.capabilities` handshake.
- Audio formats differ per model: 16, 22.05 and 24 kHz; PCM16 and f32. The gateway should normalize to one customer-facing format (for example PCM16 at 24 kHz, as OpenAI does) and resample internally.
- Truncation and barge-in are unavailable on PersonaPlex. Interruption semantics therefore cannot be promised uniformly across models and must be capability-flagged.
- vLLM-Omni's runtime enforces one session per frontend, has no cross-frontend migration and a 30 s resume grace period. The gateway should own session stickiness and reconnection.

### Gaps
- The exact vLLM-Omni release that first shipped turn-based `/v1/realtime` was not confirmed. The `/latest/serving/realtime_api/` URL returned 404, apparently renamed.
- The duplex doc fetch was truncated, so the tier assignment for each event is not captured.
- Moshi (Kyutai) is not listed as a vLLM-Omni duplex model in any page read.

## 2. Other open servers claiming OpenAI Realtime compatibility

### Takeaway
Most "OpenAI Realtime compatible" open servers are **cascaded STT→LLM→TTS pipelines** with partial event coverage. Examples are Speaches, LocalAI and Kyutai Unmute. Interruption and truncation are the most commonly missing pieces. LocalAI is notable for also accepting WebRTC (SDP offer at the same path). No open server found offers complete parity.

### Cited Findings
- **Speaches**
  - Transport: an "OpenAI-compatible WebSocket interface" at `/v1/realtime`, WebSocket only. Auth by Bearer, `X-API-Key` or the `api_key` query parameter.
  - Events: `input_audio_buffer.speech_started/stopped/committed`, `conversation.item.created`, `conversation.item.input_audio_transcription.completed`, `response.created` and more, plus `session.update`.
  - Architecture: STT → LLM → TTS.
  - **`response.cancel` and `conversation.item.truncate` are not supported** and interruption handling is unfinished. `conversation.item.create` with `input_audio` is unsupported. It warns of feedback loops without a dedicated microphone, i.e. no echo cancellation. — [Speaches realtime docs](https://speaches.ai/usage/realtime-api/)
- **LocalAI**
  - Implements `/v1/realtime` over **both WebSocket and WebRTC**. WebSocket carries raw PCM. WebRTC works by POSTing an SDP offer to the same path and requires the opus backend.
  - The pipeline is a chained VAD → STT → LLM → TTS loop, with optional speaker verification.
  - A third-party write-up says the feature arrived in v3.12.0; this was not confirmed against official release notes. — [LocalAI Realtime API docs](https://localai.io/features/openai-realtime/); [popularai write-up](https://www.popularai.org/p/localai-3120-brings-real-time-multimodal)
- **Kyutai Unmute**
  - The browser↔backend protocol is "based on the OpenAI Realtime API" with extra messages and simplified parameters. Deviations are listed in `unmute/openai_realtime_api_events.py`. The README admits it is "not fully compatible yet".
  - Transport: browser↔backend WebSocket and backend↔STT WebSocket. The LLM is any OpenAI-compatible server (vLLM v0.11.0 / Gemma 3 1B locally, GPT OSS 120B in production).
  - Turn end is detected by the STT model. — [kyutai-labs/unmute](https://github.com/kyutai-labs/unmute)
- **SGLang-Omni**: official docs show REST endpoints such as `POST /v1/audio/speech`. A third-party aggregator claims a `/v1/realtime` WebSocket demo for live STT and omni input. No official speech-to-speech realtime spec was confirmed. — [sglang-omni repo](https://github.com/sgl-project/sglang-omni); [aggregator listing](https://landscape.jimmysong.io/projects/sglang-omni/)
- **Ecosystem consumers**: Open WebUI says any OpenAI Realtime-compatible server works, local speech-to-speech engines included. LiteLLM proxies realtime over WebRTC. — [Open WebUI realtime voice](https://docs.openwebui.com/features/voice/realtime-voice); [LiteLLM realtime WebRTC](https://docs.litellm.ai/docs/proxy/realtime_webrtc)
- **Commercial look-alikes**: Microsoft Voice Live uses the same pattern of JSON events over WebSocket, with versioned endpoints such as 2026-04-10. Inworld also exposes a Realtime-style WebSocket API. — [Azure Voice Live API reference](https://learn.microsoft.com/azure/ai-services/speech-service/voice-live-api-reference); [Inworld realtime websocket](https://docs.inworld.ai/api-reference/realtimeAPI/realtime/realtime-websocket.md)

### Inferences
- Choosing the OpenAI Realtime event model buys client and tooling reuse: OpenAI SDKs, LiveKit and Pipecat OpenAI-Realtime plugins, Open WebUI and LiteLLM. Every server still implements a subset, so a clear "supported / ignored / rejected with `unsupported_operation`" table per model is the norm, not the exception.

### Gaps
- Ultravox's open-source realtime protocol was not researched in this session; no source was read.
- SGLang realtime is unconfirmed.

## 3. Full-duplex protocols: Moshi, PersonaPlex, Unmute, and the fit with the OpenAI event model

### Takeaway
Full-duplex models are natively exposed as **always-on bidirectional audio streams** with no turn events. Moshi does this with a minimal binary WebSocket framing carrying Ogg/Opus at 24 kHz. PersonaPlex reuses the Moshi server.

The OpenAI Realtime event model assumes turns and responses, so it fits full duplex only with extensions:
- listen/speak decisions
- overlap and backchannel decisions
- playback acknowledgement
- capability flags

vLLM-Omni's duplex protocol is the existing worked example of those extensions.

### Cited Findings
- **Moshi WebSocket protocol** (`rust/protocol.md`): every binary message starts with a 1-byte type tag and is little-endian.

  | Tag | Kind | Payload |
  |---|---|---|
  | 0 | Handshake | two u32: protocol version (0) and model version |
  | 1 | Audio | Ogg pages of **Opus, 24 kHz mono** |
  | 2 | Text | UTF-8 |
  | 3 | Control | 1 byte: Start=0, EndTurn=1, Pause=2, Restart=3; **"not used in full streaming mode"** |
  | 4 | MetaData | JSON |
  | 5 | Error | UTF-8 |
  | 6 | Ping | unused |

  Unknown types are discarded. — [kyutai-labs/moshi protocol.md](https://github.com/kyutai-labs/moshi/blob/main/rust/protocol.md)
- **PersonaPlex**
  - Served with `python -m moshi.server --ssl ...`. It is "based on the Moshi architecture and weights", with a Web UI on port 8998, and needs libopus.
  - Personas: 18 prepackaged voice embeddings plus a text role prompt, prefilled and pinned for the session. Memory is a sliding window of about 2.5 minutes within a 2048-frame context.
  - Licence: code MIT, weights NVIDIA Open Model License (gated on Hugging Face). Paper: arXiv 2602.06053. — [NVIDIA/personaplex](https://github.com/NVIDIA/personaplex)
- **PersonaPlex under vLLM-Omni**: f32 at 24 kHz in, pcm16 out; `supports_barge_in=false`; no truncation; no resume. — [realtime_duplex_api.md](https://github.com/vllm-project/vllm-omni/blob/main/docs/serving/realtime_duplex_api.md); [vLLM blog](https://vllm.ai/blog/2026-11-26-vllm-omni-unified-duplex)
- **Unmute** takes the opposite approach. It is cascaded and turn-based (STT end-of-turn detection triggers the LLM) and exposes an OpenAI-Realtime-like JSON protocol. — [kyutai-labs/unmute](https://github.com/kyutai-labs/unmute)
- **vLLM-Omni's extensions** for duplex:
  - `response.listen` / `decision: "listen"`
  - `overlap.decision` (defer, acknowledge or interrupt)
  - `playback.ack` with an `ack_only` history policy
  - `barge_in`, `turn.signal`
  - `session.capabilities.supports_barge_in / supports_audio_truncate / chunk_period_ms` — [realtime_duplex_api.md](https://github.com/vllm-project/vllm-omni/blob/main/docs/serving/realtime_duplex_api.md)
- MiniCPM-o's `response.listen` does not clear buffered playback; stopping queued audio is a client job. — [vLLM blog](https://vllm.ai/blog/2026-11-26-vllm-omni-unified-duplex)

### Inferences
- What does not fit cleanly in OpenAI Realtime for full duplex:
  1. Commit, VAD and `response.create` are meaningless for a model that produces an output frame on every input frame, including silence.
  2. Backchannels ("mm-hm") overlap user speech and are not "responses".
  3. Barge-in is the model's own decision, not a server-VAD rule.
  4. Moshi-family models emit audio continuously, so "response.done" boundaries are synthetic.
- **What fits:** `input_audio_buffer.append`, `response.output_audio.delta`, transcript deltas, `session.update` (voice and persona prompt) and `error`.
- A pragmatic design is a single OpenAI-Realtime-based envelope with a capabilities handshake, similar to vLLM-Omni's. Duplex models could also be offered a raw "native stream" mode, such as a Moshi-style binary Opus framing, for lowest overhead.
- Moshi's Opus-in-Ogg framing is about 10x more bandwidth-efficient than base64 PCM16 in JSON. This matters for WebSocket clients on mobile. (Inference: PCM16 at 24 kHz is 384 kbps raw, about 512 kbps as base64; Opus voice is typically tens of kbps.)

### Gaps
- No source was found on how Kyutai's newer servers (moshi-server Rust, used by Unmute STT/TTS) frame their WebSocket messages beyond `protocol.md`.
- The exact PersonaPlex WebSocket path and handshake were not documented in the README.

## 4. LiveKit, Pipecat/Daily, RTVI, and the media-server role

### Takeaway
The industry pattern is a WebRTC "last mile" between the user device and a media server (SFU), with an agent process that bridges room audio to the model over a server-to-server WebSocket. LiveKit Agents does this with its OpenAI Realtime plugin; ChatGPT voice is built this way on LiveKit. Pipecat does the same, with RTVI as an open JSON control and event protocol between client and bot.

### Cited Findings
- **ChatGPT Advanced Voice on LiveKit**:
  - A LiveKit client SDK captures speech, which streams over LiveKit Cloud to OpenAI's voice agent. The agent talks to GPT-4o over the Realtime API WebSocket, and audio returns over LiveKit Cloud.
  - Rationale: "WebSocket isn't the best choice for this because of how it handles packet loss". Most loss is between server and device on WiFi or cellular. WebRTC adapts bitrate and has built-in codec support.
  - The media server handles nearby-agent dispatch, health, failover and reconnection. — [LiveKit blog](https://livekit.com/blog/openai-livekit-partnership-advanced-voice-realtime-api/)
- **LiveKit Agents OpenAI Realtime plugin**:
  - `openai.realtime.RealtimeModel(voice="marin")` inside an `AgentSession`. Default model `gpt-realtime`.
  - Turn detection: semantic VAD by default (eagerness `auto`, `low`, `medium` or `high`) or server VAD (`threshold`, `prefix_padding_ms`, `silence_duration_ms`), with `create_response` and `interrupt_response` flags.
  - Video at 1 fps while the user speaks.
  - Hybrid mode: `modalities=["text"]` plus a separate TTS.
  - LiveKit Inference also proxies realtime models. — [LiveKit OpenAI realtime plugin docs](https://docs.livekit.io/agents/models/realtime/plugins/openai/)
- **RTVI ("Real-Time Voice Interface")**:
  - Described as "the open protocol connecting Pipecat clients and servers".
  - Message format: JSON `{id, label:"rtvi-ai", type, data}`.
  - Types include `client-ready`/`bot-ready` (version handshake), `bot-started-speaking`, `bot-interrupted`, `vad-user-*-speaking`, `user-input`, `send-file`, `dtmf`, `stt-raw-text`, `llm-raw-text`, `tts-raw-text`, `bot-output` and `error`.
  - Current version **2.4.0** (Pipecat 1.17.0); the spec is generated from AsyncAPI documents.
  - Governance is not described; in practice it is Pipecat/Daily-maintained. — [Pipecat RTVI standard](https://docs.pipecat.ai/client/rtvi-standard)
- **Daily's guidance**: "Don't use web sockets for audio or video transport (if you can avoid them)". WebSockets "generally work fine for audio streaming when network conditions are ideal". WebRTC is built on UDP and selectively resends packets likely to arrive in time. — [Daily blog](https://www.daily.co/blog/how-to-talk-to-an-llm-with-your-voice/)

### Inferences
- A hosting platform does not need to build an SFU to serve developers. LiveKit and Pipecat users will bring their own media layer and connect to the platform's model endpoint over server-to-server WebSocket. That makes a robust WebSocket API the must-have, plus plugins for LiveKit Agents and Pipecat, possibly simply the OpenAI Realtime plugin with a custom base URL.
- A media server (LiveKit or self-hosted) becomes necessary only when the platform itself terminates browser or mobile audio, as in the playground, at scale or on lossy networks. A lighter option for the playground is direct WebRTC to a gateway, as LocalAI and OpenAI do.

### Gaps
- Not verified in a source read this session: whether LiveKit's OpenAI plugin accepts a custom `base_url` for OpenAI-compatible open servers. Pipecat's transport list (Daily WebRTC, SmallWebRTC, FastAPI WebSocket, telephony serializers) was also not fetched, so it is not cited.
- Pipecat's model service list was not fetched either (for example whether it has Moshi, PersonaPlex or vLLM-Omni services).

## 5. WebSocket vs WebRTC for realtime audio; what vendors recommend

### Takeaway
There is vendor consensus: **WebRTC for browser and mobile clients, WebSocket for server-to-server**. OpenAI now goes further and recommends WebRTC even for server applications in its newer GPT-Live product. The reason is TCP's behaviour under packet loss on last-mile networks, plus WebRTC's built-in Opus, adaptive bitrate and media stack.

### Cited Findings
- **OpenAI**:
  - "The session connects over WebRTC in the browser or WebSocket on the server". WebRTC sessions go through `/v1/realtime/calls`.
  - Ephemeral credentials come from `POST /v1/realtime/client_secrets` for browser and mobile.
  - "Server-side controls" keep tool execution and session control on the developer server.
  - Current model in examples: `gpt-realtime-2.1`. — [OpenAI Realtime guide](https://developers.openai.com/api/docs/guides/realtime)
- **OpenAI WebRTC guide**:
  - "we recommend using WebRTC rather than WebSockets for more consistent performance". For GPT-Live: "We recommend WebRTC ... in browser, mobile, and server applications."
  - The audio format is negotiated via SDP (omit `audio.format`). A data channel carries the JSON events.
  - WARP (WebRTC Abridged Roundtrip Protocol) reduces session start time.
  - The unified SDP flow "puts your application server in the critical path for session initialization". — [OpenAI Realtime WebRTC guide](https://developers.openai.com/api/docs/guides/realtime-webrtc)
- **OpenAI WebSocket**: endpoint `wss://api.openai.com/v1/realtime?model=` with a Bearer header, recommended for server-to-server. — [OpenAI realtime websocket guide](https://developers.openai.com/api/docs/guides/realtime-websocket) (via search summary)
- **LiveKit**: WebSocket is fine server-to-server with low loss; on the client last mile, loss causes "higher latency and choppy or garbled audio". — [LiveKit blog](https://livekit.com/blog/openai-livekit-partnership-advanced-voice-realtime-api/)
- **Daily**: WebSockets are built on TCP, reliability-first. WebRTC/UDP with selective retransmission is preferred. — [Daily blog](https://www.daily.co/blog/how-to-talk-to-an-llm-with-your-voice/)
- **Open-source servers**:
  - LocalAI supports WebRTC (SDP POST to `/v1/realtime`, Opus).
  - vLLM-Omni, Speaches and Dynamo are WebSocket only.
  - vLLM-Omni notes that browsers need localhost or HTTPS for microphone access. — [LocalAI](https://localai.io/features/openai-realtime/); [vLLM blog](https://vllm.ai/blog/2026-11-26-vllm-omni-unified-duplex)

### Inferences
These points are general WebRTC engineering knowledge; no fetched source in this session states them explicitly.
- **Head-of-line blocking.** WebSocket runs over TCP, so one lost segment stalls all later audio until it is retransmitted (around 1 RTT or more). WebRTC's RTP over UDP lets the jitter buffer conceal the loss with Opus packet-loss concealment and FEC.
- **Jitter buffer.** It is built into WebRTC receivers. WebSocket clients must implement their own playout buffering.
- **Echo cancellation.** Browser AEC, noise suppression and AGC come from `getUserMedia` constraints and work with either transport. But AEC is most reliable when playback goes through the WebRTC audio path, so a WebSocket client playing through WebAudio may get weaker AEC. Speaches' feedback-loop warning illustrates the risk.
- **NAT and TURN.** WebRTC needs ICE, STUN and TURN infrastructure (TURN over TCP/TLS 443 for restrictive networks). WebSocket just needs HTTPS/443.
- **Codec.** Opus (WebRTC and Moshi) versus base64 PCM16 in JSON (OpenAI and vLLM-Omni WebSocket). PCM costs far more bandwidth but avoids codec latency and model-side decode.

Implication for platform design:
- Offer **WebSocket (OpenAI Realtime-style) as the primary developer API**: server-to-server, and what LiveKit and Pipecat agents consume.
- Add **WebRTC (SDP POST + data channel, OpenAI-style) for the browser and mobile playground and direct client use**, using ephemeral client secrets. Alternatively, use LiveKit as the edge media layer.

### Gaps
- No quantitative latency or packet-loss benchmark comparing WebSocket and WebRTC for voice AI was found; Daily's 90 ms vs 55 ms figures compare architectures, not transports.

## 6. Standardization of realtime voice APIs

### Takeaway
No ratified open standard for realtime speech-to-speech model APIs exists as of December 2026. OpenAI's Realtime event model is the de facto standard, copied with variations by Azure Voice Live, Inworld, vLLM-Omni, LocalAI, Speaches, Unmute and Dynamo. RTVI (Pipecat) is an "open protocol" for client↔bot orchestration, not model serving. The LF AI & Data Open Voice Interoperability Initiative (Open Floor Protocol) targets agent-to-agent interoperability, not audio streaming.

### Cited Findings
- **Open Voice Interoperability Initiative** (LF AI & Data): specifications for an open API letting agentic voice and chat systems collaborate. Its three specs are collectively the Open Floor Protocol. Status appears to be incubation. — [LF AI & Data](https://lfaidata.foundation/?p=5176); [arXiv 2407.19438](https://arxiv.org/html/2407.19438v1)
- **RTVI 2.4.0**: "the open protocol connecting Pipecat clients and servers", AsyncAPI-generated, versioned handshake. — [Pipecat RTVI](https://docs.pipecat.ai/client/rtvi-standard)
- **Azure Voice Live**: JSON events over WebSocket with dated API versions (2025-10-01, 2026-01-01-preview, 2026-04-10). — [Azure Voice Live reference](https://learn.microsoft.com/azure/ai-services/speech-service/voice-live-api-reference-2026-04-10)
- **vLLM-Omni**: treats OpenAI Realtime-style events as "the normative contract" and adds tiered extensions. — [vLLM-Omni full_duplex_api](https://docs.vllm.ai/projects/vllm-omni/en/latest/serving/full_duplex_api/)

### Inferences
- The safest strategy is to track the OpenAI Realtime GA event names as the base, version the platform's own extensions explicitly (as Azure does with dated versions), and align extension names with vLLM-Omni's where possible. vLLM-Omni is likely to be the serving engine, and its extensions are the only existing full-duplex vocabulary.

### Gaps
- No W3C or IETF work specific to AI voice APIs was found. The search was a single query, so absence is not proven.
