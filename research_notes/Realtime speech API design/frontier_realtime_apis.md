# Frontier realtime speech-to-speech API design (OpenAI, Google Gemini Live, Azure, Amazon Nova Sonic), as of December 2026

Method note: all pages below were fetched live on 2026-12-17 from official docs. Several URLs now redirect (platform.openai.com/docs -> developers.openai.com/api/docs; ai.google.dev/gemini-api/docs -> aistudio.google.com/docs). Quotes were extracted by a summarising fetch tool, so short quoted strings are reliable but paraphrase may be slightly loose. Model names seen in the docs (gpt-realtime-2.1, gpt-live-1.1, gemini-live-1, gemini-4-live, gemini-live-duplex-1, amazon.nova-2-sonic-v1:0) are newer than my training data. Treat them as what the vendors document today, not as names I checked against other sources.

Big structural finding up front: OpenAI and Google each now run **two generations of realtime API side by side**:
- **OpenAI.** The turn-based **Realtime API** (`/v1/realtime`, token-billed) runs next to a newer full-duplex **GPT-Live API** (`/v1/live/sessions`, billed per minute).
- **Google.** The older **`BidiGenerateContent`** WebSocket API runs next to the newer **Live Interactions API** (`/v1beta/interactions/live`, with WebRTC), which carries the full-duplex `gemini-live-duplex-1` model billed per minute.

## 1. Endpoint shape: URLs, model selection, versioning

### Takeaway
OpenAI, Azure OpenAI, Azure Voice Live and xAI all pick the model with a `?model=` query parameter on a `.../realtime` WebSocket path. The de facto URL pattern is `wss://<host>/v1/realtime?model=<id>`. Azure OpenAI GA dropped `api-version` and passes the deployment name as `model`. Google sets the model inside a setup or interaction-create payload. AWS passes the model ID to an SDK operation over HTTP/2.

### Cited Findings
**OpenAI Realtime (GA)**
- WebSocket URL is `wss://api.openai.com/v1/realtime?model=gpt-realtime-2.1`, so the model is a query parameter. — [OpenAI WebSocket guide](https://developers.openai.com/api/docs/guides/realtime-websocket)
- WebRTC sessions use `https://api.openai.com/v1/realtime/calls`. Ephemeral credentials come from `POST /v1/realtime/client_secrets`. — [OpenAI Realtime guide](https://developers.openai.com/api/docs/guides/realtime); [OpenAI WebRTC guide](https://developers.openai.com/api/docs/guides/realtime-webrtc)
- Moving from beta to GA meant three changes:
  - remove the `OpenAI-Beta: realtime=v1` header
  - set `session.type`
  - move output audio config under `session.audio.output`
  
  GA renamed the events to `response.output_text.delta`, `response.output_audio.delta` and `response.output_audio_transcript.delta`. — [OpenAI Realtime guide](https://developers.openai.com/api/docs/guides/realtime)
- There is an optional `OpenAI-Safety-Identifier` header (128 characters or fewer) for an end-user ID. For ephemeral flows it goes on the server request that mints the client secret. — [OpenAI Realtime guide](https://developers.openai.com/api/docs/guides/realtime)

**OpenAI GPT-Live (newer full-duplex API)**
- WebSocket URL is `wss://api.openai.com/v1/live/sessions` with no query parameters. The model, initial instructions, audio format, voice and delegation mode are "fixed at startup". — [OpenAI WebSocket guide](https://developers.openai.com/api/docs/guides/realtime-websocket)
- WebRTC uses `POST /v1/live/sessions`. — [OpenAI WebRTC guide](https://developers.openai.com/api/docs/guides/realtime-webrtc)

**Google Gemini Live**
- Live Interactions WebSocket is `wss://generativelanguage.googleapis.com/v1beta/interactions/live`. Live Interactions WebRTC is `/v1beta/interactions/{id}:webrtc` with an `"events"` DataChannel. — [Gemini Live API overview](https://aistudio.google.com/docs/live-api)
- In Live Interactions, the model is set when the interaction is created (`model="gemini-live-1"` or `"gemini-live-duplex-1"`). — [Live Interactions guide](https://aistudio.google.com/docs/live-api/live-interactions)
- `BidiGenerateContent` is WebSocket-only. A `BidiGenerateContentConstrained` variant exists for ephemeral-token use. The fetched pages did not give its URL. — [Gemini Live API overview](https://aistudio.google.com/docs/live-api)
- `v1beta` is the version named, and ephemeral tokens work "only with the `v1beta` version of the API." — [Ephemeral tokens](https://aistudio.google.com/docs/live-api/ephemeral-tokens)
- Current Live models:

  | Model | Status |
  | --- | --- |
  | `gemini-live-1` | GA |
  | `gemini-4-live` | GA |
  | `gemini-4-live-translate` | GA |
  | `gemini-transcribe-live-1` | GA |
  | `gemini-live-duplex-1` | v1beta |

  — [Gemini Live API overview](https://aistudio.google.com/docs/live-api)

**Azure OpenAI (Foundry) Realtime GA**
- URL is `wss://<resource>.openai.azure.com/openai/v1/realtime?model=<deployment-name>`. The docs say "Don't include an `api-version` parameter." The `model` value is your **deployment name**. — [Azure Realtime via WebSockets](https://learn.microsoft.com/en-us/azure/ai-foundry/openai/how-to/realtime-audio-websockets)
- WebRTC: client secret from `<endpoint>/openai/v1/realtime/client_secrets`, SDP exchange at `<endpoint>/openai/v1/realtime/calls`. This mirrors OpenAI exactly. — [Azure Realtime via WebRTC](https://learn.microsoft.com/en-us/azure/ai-foundry/openai/how-to/realtime-audio-webrtc)

**Azure AI Voice Live**
- URL is `wss://<foundry-resource>.services.ai.azure.com/voice-live/realtime?api-version=2026-04-10&model=gpt-realtime`. `model` is required. Agent mode uses `agent_id` and `project_id` instead. Voice Live keeps date-based API versions (`2026-04-10`, `2026-07-15`, `2026-01-01-preview`). — [Voice Live how-to](https://learn.microsoft.com/en-us/azure/ai-services/speech-service/voice-live-how-to)

**Amazon Nova Sonic**
- API is the Bedrock Runtime operation `InvokeModelWithBidirectionalStream` on `https://bedrock-runtime.{region}.amazonaws.com`. Model ID is `amazon.nova-2-sonic-v1:0`. Converse, Invoke, Chat Completions and Responses are not supported for this model. — [Nova 2 Sonic model card](https://docs.aws.amazon.com/bedrock/latest/userguide/model-card-amazon-nova-2-sonic.html)

### Inferences
- `wss://<host>/v1/realtime?model=<id>` is the strongest compatibility target. OpenAI, Azure OpenAI GA, Azure Voice Live (plus `api-version`), xAI (see section 7) and Hugging Face's open-source server all use it.
- Azure passing a deployment name in `model=` is a useful precedent. A hosted platform could accept either a catalog model ID or a customer's dedicated-deployment name in the same parameter.
- Both vendors that split out a full-duplex product (OpenAI GPT-Live, Gemini Duplex) gave it a **new endpoint and event schema** rather than extending the turn-based protocol. That suggests the Realtime event model fits full-duplex models poorly. This matters for full-duplex open models such as Moshi-class models.

### Gaps
- The exact `BidiGenerateContent` WebSocket URL was not shown on the fetched pages. Historically it was `wss://generativelanguage.googleapis.com/ws/google.ai.generativelanguage.v1beta.GenerativeService.BidiGenerateContent`, but that is from memory and not re-checked.
- The legacy Azure preview URL format (`/openai/realtime?api-version=...&deployment=...`) was not confirmed on the fetched page.

## 2. Transports: WebSocket, WebRTC, SIP; browser vs server

### Takeaway
All three OpenAI-lineage providers (OpenAI, Azure OpenAI, Azure Voice Live) recommend WebRTC for browsers and mobile, and WebSocket for server-to-server. Google says the same for Live Interactions. OpenAI and Azure also offer SIP. AWS offers neither WebRTC nor SIP natively, only HTTP/2 bidirectional streaming through the SDK.

### Cited Findings
- **OpenAI Realtime** recommends "WebSocket for server-to-server. WebRTC for browser and mobile clients." — [OpenAI WebSocket guide](https://developers.openai.com/api/docs/guides/realtime-websocket)
- **GPT-Live** recommends WebRTC even for server-to-server. WebSockets are also supported. — [OpenAI WebSocket guide](https://developers.openai.com/api/docs/guides/realtime-websocket)
- **OpenAI WebRTC flows:**
  - (a) Direct: the browser POSTs its SDP (`Content-Type: application/sdp`) to `/v1/realtime/calls` with `Authorization: Bearer <ephemeral key>`.
  - (b) "Unified interface": the browser sends its SDP to your server, which "combines that SDP with its session configuration in a multipart form" and posts it with a standard key.
  - The data channel label is `oai-events`.
  
  — [OpenAI WebRTC guide](https://developers.openai.com/api/docs/guides/realtime-webrtc)
- **OpenAI SIP:**
  - Dial `sip:$PROJECT_ID@sip.api.openai.com;transport=tls`. A `realtime.call.incoming` webhook fires (GPT-Live uses `live.transport.incoming`).
  - Control endpoints: `/v1/realtime/calls/$CALL_ID/accept`, `/reject`, `/refer`, `/hangup`.
  - A server can monitor or control the call over `wss://api.openai.com/v1/realtime?call_id={call_id}`.
  - GPT-Live requires SRTP.
  
  — [OpenAI SIP guide](https://developers.openai.com/api/docs/guides/realtime-sip)
- **Azure OpenAI** prefers WebRTC for "real-time audio streaming directly to the user" for four reasons:
  - low latency
  - built-in codecs
  - packet-loss and jitter handling
  - media flows "directly between Azure and the user", so the backend only does setup, auth and an optional sideband
  
  Use WebSockets for server-to-server, for input "faster than realtime", or to modify audio before forwarding it. — [Azure Realtime via WebRTC](https://learn.microsoft.com/en-us/azure/ai-foundry/openai/how-to/realtime-audio-webrtc)
- **Azure WebRTC backend patterns:**
  - "Ephemeral token backend": the backend mints a token and the browser does the SDP exchange itself.
  - "Session proxy backend": the backend receives the SDP offer, creates the session and returns the SDP answer. Media still flows browser to Azure.
  
  — [Azure Realtime via WebRTC](https://learn.microsoft.com/en-us/azure/ai-foundry/openai/how-to/realtime-audio-webrtc)
- **Azure `webrtcfilter` query parameter** (`off`/`on`/`v2`/`v3`) on `/calls` limits which events pass through the browser data channel:
  - `v3` also blocks client `session.update` and `response.create`.
  - The sideband server WebSocket (`wss://.../openai/v1/realtime?call_id=<id>`, with the ID taken from the `/calls` response `Location` header) sees all events except audio.
  
  — [Azure Realtime via WebRTC](https://learn.microsoft.com/en-us/azure/ai-foundry/openai/how-to/realtime-audio-webrtc)
- **Azure Voice Live** recommends "Voice Live API with WebRTC" for client-side apps and WebSocket for server-to-server. Its avatar video uses its own SDP exchange over the WebSocket: `session.avatar.connect` with `client_sdp`, answered by `session.avatar.connecting` with `server_sdp`. — [Voice Live how-to](https://learn.microsoft.com/en-us/azure/ai-services/speech-service/voice-live-how-to)
- **Google transports:**
  - WebRTC exists only on Live Interactions. It is required for `gemini-live-duplex-1` and recommended for browser and mobile.
  - `BidiGenerateContent` is WebSocket-only.
  - The docs recommend client-to-server connections with short-lived tokens for browsers. Server-to-server uses the API key.
  
  — [Gemini Live API overview](https://aistudio.google.com/docs/live-api)
- **Amazon Nova Sonic** uses a "persistent bidirectional connection" through `InvokeModelWithBidirectionalStream`, an SDK-level event stream. The model card lists no WebSocket, WebRTC or SIP endpoint. — [Nova Sonic user guide](https://docs.aws.amazon.com/nova/latest/userguide/speech.html); [Nova 2 Sonic model card](https://docs.aws.amazon.com/bedrock/latest/userguide/model-card-amazon-nova-2-sonic.html)

### Inferences
- What the market expects is a three-part transport set:
  - WebSocket for servers
  - WebRTC with a data channel carrying the same JSON events, for browsers
  - optional SIP for telephony
  
  A server-side "sideband" WebSocket attached by `call_id` is an important enterprise feature, because it keeps tools and secrets on the server while media goes straight to the client.
- AWS's lack of browser transports pushes developers toward framework middleware (Pipecat, LiveKit). A new platform should not copy that.

### Gaps
- The fetched pages did not list OpenAI's supported SIP codecs.
- The Voice Live WebRTC page (`voice-live-webrtc`) was not fetched, so its exact endpoint is unconfirmed.

## 3. Browser/client auth: ephemeral credentials

### Takeaway
Every provider mints short-lived, server-issued tokens. What differs is the TTL and how firmly the token locks the config.

| | Default TTL | Max TTL | Config lock |
| --- | --- | --- | --- |
| OpenAI client secret | 10 min | 2 h | Preset; client can override |
| Google (BidiGenerateContent) | 1 min to start, 30 min total | not stated | Can lock |
| Google (Live Interactions) | 30 min | 20 h | Scoped to one interaction, revocable |
| Azure | Same flow as OpenAI | | |
| AWS | None (SigV4 or Bedrock API keys) | | |

The credential reaches the server in one of three ways: a Bearer header, a WebSocket subprotocol, or a query parameter.

### Cited Findings
- **OpenAI client secret (`POST https://api.openai.com/v1/realtime/client_secrets`):**
  - `expires_after: {anchor: "created_at", seconds}`, where seconds defaults to **600** and ranges from **10 to 7200**.
  - Optional `session` holds a realtime or transcription session config.
  - The response returns `value`, `expires_at` and `session`.
  - The session config is attached to the secret, but the options "can also be overridden by the client connection". It is not a hard lock.
  
  — [OpenAI client_secrets API reference](https://developers.openai.com/api/reference/resources/realtime/subresources/client_secrets/methods/create)
- **How the secret reaches OpenAI:**
  - Browser WebSocket: as a subprotocol, `["realtime", "openai-insecure-api-key." + KEY]`. — [OpenAI WebSocket guide](https://developers.openai.com/api/docs/guides/realtime-websocket)
  - WebRTC: as `Authorization: Bearer` on the SDP POST. — [OpenAI WebRTC guide](https://developers.openai.com/api/docs/guides/realtime-webrtc)
- **Google ephemeral tokens (BidiGenerateContent):**
  - Minted with `POST https://generativelanguage.googleapis.com/v1beta/auth_tokens` (SDK `client.auth_tokens.create`).
  - `uses: 1`, meaning one session per token.
  - `new_session_expire_time` defaults to **1 minute** (the window to start). `expire_time` defaults to **30 minutes**.
  - `live_connect_constraints` (REST `bidiGenerateContentSetup`) plus `lock_additional_fields` can lock the model and config.
  - The token is passed as an `access_token` query parameter or as `Authorization: Token <t>`.
  - It can be reused to resume the same session within `expire_time`.
  
  — [Gemini ephemeral tokens](https://aistudio.google.com/docs/live-api/ephemeral-tokens)
- **Google Live Interactions tokens:**
  - Format `auth_tokens/<64-hex>`, minted with `POST /v1beta/interactions/{id}/auth_tokens`, so each token is scoped to one interaction.
  - "Default TTL is 30 minutes, with a maximum of 20 hours".
  - Revoked with `DELETE /v1beta/interactions/{id}/auth_tokens/{token}`.
  
  — [Live Interactions guide](https://aistudio.google.com/docs/live-api/live-interactions)
- **Azure OpenAI:**
  - The backend uses an Entra ID token (scope `https://ai.azure.com/.default`) to call `/openai/v1/realtime/client_secrets` with `{session:{type:"realtime", model}}`. The browser then uses the returned `value` as a Bearer token on `/calls`. — [Azure Realtime via WebRTC](https://learn.microsoft.com/en-us/azure/ai-foundry/openai/how-to/realtime-audio-webrtc)
  - On WebSocket, auth is Entra Bearer (recommended), an `api-key` header (not usable from browsers) or an `api-key` query parameter. — [Azure Realtime via WebSockets](https://learn.microsoft.com/en-us/azure/ai-foundry/openai/how-to/realtime-audio-websockets)
- **Azure Voice Live** accepts Entra Bearer, an `api-key` header or an `api-key` query parameter. — [Voice Live how-to](https://learn.microsoft.com/en-us/azure/ai-services/speech-service/voice-live-how-to)
- **xAI** passes browser tokens in the WebSocket protocol list with an `xai-client-secret.` prefix, because "browsers can't send WebSocket headers". — [Grok voice agent guide](https://docs.grok.com/docs/guides/voice/agent)
- **AWS** uses standard AWS auth. The model card also shows Bedrock long-term API keys passed as `AWS_BEARER_TOKEN_BEDROCK`. No ephemeral browser-token flow is documented on the fetched pages. — [Nova 2 Sonic model card](https://docs.aws.amazon.com/bedrock/latest/userguide/model-card-amazon-nova-2-sonic.html)

### Inferences
- Recommended design for a new API:
  - `POST /v1/realtime/client_secrets` that is wire-compatible with OpenAI.
  - Default 10-minute TTL with a configurable maximum.
  - An optional hard lock on model, max session length and tools, in Google's style. OpenAI's overridable config is a known weakness for metered or free-credit tenants.
  - Accept the token through the subprotocol (`<vendor>-insecure-api-key.`), a Bearer header, and a query parameter only as a fallback.
- Google's per-interaction, revocable tokens are a good model for per-session billing caps, for example free-credit users.

### Gaps
- None material for OpenAI and Google. Whether AWS has a browser-side token pattern (for example Cognito plus SigV4) was not researched.

## 4. Wire protocol: events, audio formats, turn detection, interruption, tools, transcripts

### Takeaway
OpenAI's GA event vocabulary is copied nearly verbatim by Azure OpenAI, Azure Voice Live and xAI:
- client events: `session.update`, `input_audio_buffer.*`, `conversation.item.*`, `response.create`/`response.cancel`
- server events: `response.output_audio.delta`, `response.done`, and so on

Google and AWS use their own schemas. AWS's is the most verbose: nested `promptName`/`contentName` blocks with `contentStart`/`contentEnd` brackets. Native audio is 16-bit mono PCM everywhere, with 24 kHz the common default and G.711 for telephony.

### Cited Findings
**OpenAI Realtime GA events**
- `session.created`, then `session.update`, then `session.updated`. — [OpenAI Realtime conversations](https://developers.openai.com/api/docs/guides/realtime-conversations)
- **Audio input:**
  - `input_audio_buffer.append` carries base64 chunks.
  - `input_audio_buffer.commit` finalises and `input_audio_buffer.clear` discards.
  - The server emits `input_audio_buffer.speech_started`, `speech_stopped` and `committed`.
  
  — [OpenAI Realtime conversations](https://developers.openai.com/api/docs/guides/realtime-conversations)
- **Items:** `conversation.item.create` leads to `conversation.item.added` and then `conversation.item.done`. `conversation.item.truncate` removes unplayed audio. — [OpenAI Realtime conversations](https://developers.openai.com/api/docs/guides/realtime-conversations)
- **Responses:**
  - The client sends `response.create` and `response.cancel`.
  - The server streams `response.output_audio.delta`, then `response.output_audio.done`, plus `response.output_audio_transcript.delta`, and finishes with `response.done` (which carries a status such as cancelled).
  - Setting `"conversation": "none"` on `response.create` makes an out-of-band response that stays out of the conversation. Metadata can be attached.
  
  — [OpenAI Realtime conversations](https://developers.openai.com/api/docs/guides/realtime-conversations)
- **Function calling:**
  - Tools are defined in `session.update` or `response.create`.
  - The server streams `response.function_call_arguments.delta` and then `.done`.
  - The client replies with `conversation.item.create` of type `function_call_output` with the matching `call_id`, then sends `response.create`.
  
  — [OpenAI Realtime conversations](https://developers.openai.com/api/docs/guides/realtime-conversations)
- **Interruption.** On WebSocket, the client handles barge-in itself:
  1. On `speech_started`, stop local playback.
  2. Send `conversation.item.truncate` with the item ID, content index and the milliseconds actually played.
  
  WebRTC handles this automatically. Truncation drops the unplayed transcript. — [OpenAI Realtime conversations](https://developers.openai.com/api/docs/guides/realtime-conversations)
- **Audio format:** PCM input is `audio/pcm` at 24 kHz mono. `audio/pcmu` is shown for output. — [OpenAI Realtime conversations](https://developers.openai.com/api/docs/guides/realtime-conversations)
- **GPT-Live formats:**
  - `audio/pcm` at 24 kHz (default) or 16 kHz, signed 16-bit little-endian mono
  - `audio/pcmu` (G.711 µ-law, 8 kHz)
  - `audio/pcma` (G.711 A-law, 8 kHz)
  
  — [OpenAI WebSocket guide](https://developers.openai.com/api/docs/guides/realtime-websocket)
- **Voices:** alloy, ash, ballad, coral, echo, sage, shimmer, verse, marin, cedar. The voice cannot change after the model has emitted audio. — [OpenAI Realtime conversations](https://developers.openai.com/api/docs/guides/realtime-conversations)
- **Turn detection:**
  - `server_vad`: `threshold` 0 to 1, `prefix_padding_ms`, `silence_duration_ms`.
  - `semantic_vad`: `eagerness` of `low`, `medium`, `high` or `auto` (`auto` equals `medium`).
  - `null` for manual turns: the client sends `input_audio_buffer.commit`.
  - `create_response` and `interrupt_response` flags apply to speech-to-speech only.
  
  — [OpenAI VAD guide](https://developers.openai.com/api/docs/guides/realtime-vad)

**GPT-Live events (different schema)**
- Client events: `session.start`, `session.input_audio.append`, `session.input_audio.mute`/`unmute`, `session.update`, `session.instructions.append`, `session.close`, `response.create`.
- Server events: `session.started`, `session.updated`, `session.output_audio.delta`, `session.input_transcript.delta`, `session.output_transcript.delta`, `response.event`, `session.closed`, `error`.

— [OpenAI WebSocket guide](https://developers.openai.com/api/docs/guides/realtime-websocket)

**Azure Voice Live: OpenAI events plus additive extensions**
- "Unless otherwise noted, the Voice Live API uses the same events as the Azure OpenAI Realtime API". — [Voice Live how-to](https://learn.microsoft.com/en-us/azure/ai-services/speech-service/voice-live-how-to)
- **Added `turn_detection` types:** `azure_semantic_vad` and `azure_semantic_vad_multilingual`, which work with all models. Extra fields:
  - `remove_filler_words`, to reduce false barge-ins
  - `speech_duration_ms`
  - `languages`
  - `interrupt_response`
  - `auto_truncate`
- **Audio processing:** `input_audio_noise_reduction` (`azure_deep_noise_suppression`, plus headset and personal variants), `input_audio_echo_cancellation` (`server_echo_cancellation`, with client-supplied playback reference over 2-channel PCM), and `input_audio_sampling_rate` of 16000 or 24000.
- **Output extras:** `response.audio_timestamp.delta` (word timestamps) and `response.animation_viseme.delta`. Azure TTS voices use `voice: {type:"azure-standard", name, temperature, rate}`.

— [Voice Live how-to](https://learn.microsoft.com/en-us/azure/ai-services/speech-service/voice-live-how-to)

**Google Live Interactions events (different schema)**
- Interruption arrives as `output.interrupted` (gemini-live-1).
- Tools use `function_call`, answered with `function_result`.
- End of turn is `interaction.status_update` with `status: "idle"`.
- Transcripts use `output.transcript.start`, `.delta` and `.stop`.
- A server drain notice is `interaction.requires_reconnection`.
- **VAD:**
  - `vad_mode: "auto"` is the default. Tunables live in `generation_config.audio_config`: `start_of_speech_sensitivity`, `end_of_speech_sensitivity`, `prefix_padding_ms`, `silence_duration_ms`, `activity_handling`.
  - `vad_mode: "manual"` (WebSocket only) brackets speech with `input.audio.activity_start` and `input.audio.activity_end`.

— [Live Interactions guide](https://aistudio.google.com/docs/live-api/live-interactions)

**Google formats**
- Live Interactions input: WebRTC Opus, or 16 kHz 16-bit PCM. Output: Opus or 24 kHz PCM.
- `BidiGenerateContent` input: raw 16-bit little-endian PCM at 16 kHz, with 8 kHz telephony supported. Output: 24 kHz PCM.
- Video: 1 FPS JPEG.
- Duplex 1 adds "smooth barge-in, plus backchannels".

— [Gemini Live API overview](https://aistudio.google.com/docs/live-api)

**Amazon Nova Sonic events**
- **Input order:** `sessionStart` (`inferenceConfiguration`, `turnDetectionConfiguration.endpointingSensitivity` of HIGH, MEDIUM or LOW), then `promptStart` (with `promptName`, `audioOutputConfiguration` and `toolConfiguration`). Then, for each block: `contentStart` (type TEXT, AUDIO or TOOL; role SYSTEM, USER, ASSISTANT, TOOL or SYSTEM_SPEECH; plus `contentName`), then `textInput`, `audioInput` or `toolResult`, then `contentEnd`. The session closes with `promptEnd` and then `sessionEnd`. — [Nova 2 Sonic input events](https://docs.aws.amazon.com/nova/latest/nova2-userguide/sonic-input-events.html)
- **Audio:** `audio/lpcm`, 16-bit mono, base64, at 8000, 16000 or 24000 Hz in both directions. Frames are about 32 ms. — [Nova 2 Sonic input events](https://docs.aws.amazon.com/nova/latest/nova2-userguide/sonic-input-events.html)
- **History and text input:** conversation history can be injected once, before audio starts. `interactive: true` text blocks allow typed input during a voice session. — [Nova 2 Sonic input events](https://docs.aws.amazon.com/nova/latest/nova2-userguide/sonic-input-events.html)
- **Output:**
  - The sequence runs `completionStart`, then `contentStart`/`textOutput`/`contentEnd`, `toolUse`, and `audioOutput`, then `completionEnd`.
  - Text blocks are tagged with `generationStage` SPECULATIVE (the planned speech) or FINAL (the actual spoken transcript, and the user's ASR).
  - `contentEnd.stopReason` is `PARTIAL_TURN`, `END_TURN`, `INTERRUPTED` or `TOOL_USE`.
  - `usageEvent` streams delta and total speech/text token counts.
  - On barge-in the model stops, and the client must flush its queued audio.
  
  — [Nova 2 Sonic output events](https://docs.aws.amazon.com/nova/latest/nova2-userguide/sonic-output-events.html)
- **Nova 2 features:** async tool handling (the model keeps talking while tools run) and polyglot voices. — [Nova 2 Sonic guide](https://docs.aws.amazon.com/nova/latest/nova2-userguide/using-conversational-speech.html)

### Inferences
- **Minimum viable OpenAI-compatible subset** for an open-model host:
  - client: `session.update`, `input_audio_buffer.append`/`commit`/`clear`, `conversation.item.create`/`truncate`, `response.create`/`cancel`
  - server: `session.created`/`updated`, `input_audio_buffer.speech_started`/`stopped`/`committed`, `conversation.item.added`/`done`, `response.created`, `response.output_audio.delta`/`done`, `response.output_audio_transcript.delta`/`done`, `response.function_call_arguments.delta`/`done`, `response.done`, `error`
  - audio: `audio/pcm` at 24 kHz plus `audio/pcmu`/`audio/pcma`
  - turn detection: `server_vad` and `null`
- **Azure is the template for extending without breaking.** Voice Live adds vendor-prefixed enum values (`azure_semantic_vad`) and extra optional fields while keeping event names. A new platform can do the same: vendor-prefixed VAD types, and model-specific knobs under a namespaced field.
- **Usage reporting:** AWS's `usageEvent` stream and OpenAI's `response.done` usage are the two patterns. Per-response usage in `response.done` is the compatible choice.
- **Nova's SPECULATIVE/FINAL split** is a good pattern for open models whose text and audio streams diverge: emit planned text, then the actually-spoken transcript.

### Gaps
- Not fully enumerated from the fetched pages:
  - `conversation.item.delete`
  - `conversation.item.input_audio_transcription.completed` (it does appear in Azure's filter list, which confirms it exists)
  - `output_audio_buffer.clear`
  - `idle_timeout_ms`
- The legacy `BidiGenerateContent` message names (`setup`, `realtimeInput`, `serverContent`, `toolCall`) were not on the fetched pages.

## 5. Session semantics: duration, reconnection/resumption, concurrency, rate limits

### Takeaway

| Provider | Max session / connection | Recovery |
| --- | --- | --- |
| OpenAI Realtime | 60 min | Not covered on fetched pages |
| Google BidiGenerateContent (gemini-live-1, gemini-4-live) | ~60 min connection; 15 min audio-only session (2 min audio+video) unless context compression is on | `GoAway` with `timeLeft`, resumption handles |
| Google Live Interactions | Legs drained up to 60 min; no 15-min or 2-min cutoff | Resume on `interaction.id`; state kept up to 24 h; context compaction automatic |
| AWS Nova 2 Sonic | 8-min connection cap | Client-side "session continuation" pattern in code samples |
| xAI | Not stated | History dropped after 30 min idle |

AWS caps Nova 2 Sonic at 20 concurrent streams per account per region, and that cap is not adjustable.

### Cited Findings
- **OpenAI:** "Sessions are capped at 60 minutes." — [OpenAI Realtime conversations](https://developers.openai.com/api/docs/guides/realtime-conversations)
- **OpenAI context management:**
  - `token_limits.post_instructions` caps input tokens per response.
  - `retention_ratio` (for example 0.8) controls how much context survives truncation. The default is 1.0.
  - Truncation can be disabled, in which case an over-long conversation errors.
  
  — [OpenAI Realtime costs](https://developers.openai.com/api/docs/guides/realtime-costs)
- **Gemini BidiGenerateContent:**
  - Audio-only sessions are "limited to 15 minutes" and audio+video to 2 minutes without compression.
  - A connection lasts "around 60 minutes on `gemini-live-1` and `gemini-4-live`" (about 10 minutes on earlier models).
  - `contextWindowCompression: {slidingWindow: {}}` lifts the session cap.
  - Resumption: `sessionResumption` returns handles, passed back as `SessionResumptionConfig.handle`. Handles last 2 hours after the session ends on gemini-4-live and earlier. On gemini-live-1, state lasts up to 24 hours but is evicted after 1 hour with no client.
  - `GoAway.timeLeft` warns before disconnect. `generationComplete` marks the end of generation.
  
  — [Gemini session management](https://aistudio.google.com/docs/live-api/session-management)
- **GoAway timing:** on gemini-live-1 and gemini-4-live, `GoAway` arrives around 57 minutes into a ~60-minute connection. — [Gemini ephemeral tokens](https://aistudio.google.com/docs/live-api/ephemeral-tokens)
- **Live Interactions:**
  - "no 15-minute audio or 2-minute audio-video cutoff".
  - Legs are drained up to 60 minutes each.
  - You resume on the same `interaction.id`; there is "no separate `sessionResumption` handle".
  - State lasts up to 24 hours. Detached state is held for 1 hour.
  - Compaction is automatic on the server.
  
  — [Live Interactions guide](https://aistudio.google.com/docs/live-api/live-interactions)
- **Gemini Duplex 1:** concurrent-session caps are tiered at 1, 10, 25 and 50. It is "not intended for always-on applications." — [Gemini Live API overview](https://aistudio.google.com/docs/live-api)
- **Gemini Duplex idle timeout:** idle sessions end after a 60-second `session_idle_timeout`. — [Gemini pricing](https://aistudio.google.com/docs/pricing)
- **Nova 2 Sonic:** "Connection limit of 8 minutes, with connection renewal and session continuation pattern available in code samples." — [Nova 2 Sonic guide](https://docs.aws.amazon.com/nova/latest/nova2-userguide/using-conversational-speech.html)
- **Nova 2 Sonic quota:**
  - "20 concurrent `InvokeModelWithBidirectionalStream` sessions per AWS account in each supported Region. This quota is not adjustable."
  - Context window is 1M tokens, max output 64K.
  - In-Region only: us-east-1, us-west-2, eu-north-1, ap-northeast-1.
  
  — [Nova 2 Sonic model card](https://docs.aws.amazon.com/bedrock/latest/userguide/model-card-amazon-nova-2-sonic.html)
- **Nova Sonic history:** history can be injected once, at session start. That is the mechanism the continuation pattern relies on. — [Nova 2 Sonic input events](https://docs.aws.amazon.com/nova/latest/nova2-userguide/sonic-input-events.html)
- **xAI:** "History is dropped after 30 minutes of inactivity". `turn_detection.idle_timeout_ms` defaults to `null`. — [Grok voice agent guide](https://docs.grok.com/docs/guides/voice/agent)

### Inferences
- **A GoAway-style drain plus resumption is the standard.** It lets the platform rotate GPU workers, deploy or rebalance without dropping calls:
  - Google: `GoAway`/`requires_reconnection` plus a handle or interaction ID.
  - AWS: client-side history replay.
  
  For a GPU host, server-held session state keyed by a resumable session ID (Google's Live Interactions model) is the most robust design. History replay (AWS) is the cheapest to build first.
- **Caps are effectively capacity-planning numbers.** Hard concurrency caps per account (AWS 20, Gemini Duplex 1 to 50) and idle timeouts (Gemini Duplex 60 s) mean each open session holds GPU capacity. An open-model host should publish per-tier concurrent-session caps and an idle timeout from day one.

### Gaps
- OpenAI per-tier concurrency and rate limits for Realtime were not fetched. The rate-limits pages were not read.
- Gemini rate-limit tables (`/docs/rate-limits`) were not read beyond the Duplex caps.
- Azure Realtime and Voice Live max session duration were not stated on the fetched pages.

## 6. Billing: units, long-session charging, caching

### Takeaway
There are two billing regimes:
- **Token billing** (OpenAI Realtime, Gemini Live 1 and 4, Nova Sonic, Azure Voice Live). The whole conversation is re-billed as input on every response, which makes cache discounts critical.
- **Session-time billing, per second** (OpenAI GPT-Live, Gemini Live Duplex). This is the newer model, introduced alongside the full-duplex products.

### Cited Findings
**OpenAI Realtime**
- Billing is per response in tokens: "The entire conversation is sent to the model for each Response". User audio is "1 token per 100 ms". Assistant audio is "1 token per 50ms". Input transcription is billed separately. Changing instructions or tools mid-session lowers the cache hit rate. — [OpenAI Realtime costs](https://developers.openai.com/api/docs/guides/realtime-costs)
- Per-1M-token prices:

  | Model | Audio in | Audio out | Cached audio in | Text in | Text out |
  | --- | --- | --- | --- | --- | --- |
  | gpt-realtime-2.1 | $32 | $64 | $0.40 | $4 | $24 |
  | gpt-realtime-2.1-mini | $10 | $20 | $0.30 | $0.60 | $2.40 |
  | gpt-realtime | $32 | $64 | $0.40 | $4 | $16 |

  — [OpenAI pricing](https://developers.openai.com/api/docs/pricing)

**OpenAI GPT-Live and translation**
- `gpt-live-1` and `gpt-live-1.1` cost **$0.05 per minute active and $0.02 per minute standby**, billed per second. Backend model and tool charges are billed separately. — [OpenAI pricing](https://developers.openai.com/api/docs/pricing)
- `gpt-realtime-translate` is about $0.034 per minute. — [OpenAI pricing](https://developers.openai.com/api/docs/pricing)

**Gemini Live (paid tier, per 1M tokens)**
- `gemini-live-1`:
  - input: text $0.75; audio $3.00 (about $0.005/min)
  - output: text $4.50; audio $12.00 (about $0.018/min)
  - cached audio input: $0.15 ("Implicit caching only (95% discount)")
- `gemini-4-live`: same input and output rates.
- Free tier is free of charge.

— [Gemini pricing](https://aistudio.google.com/docs/pricing)

**Gemini Live Duplex 1**
- Session time is **$0.09 per minute for audio**, billed per second; audio+video is $0.105 per minute; standby at $0.02 per minute is "coming soon".
- Thinking tokens: $1.50 per 1M in, $7.50 per 1M out.
- Session time runs from connect to disconnect, includes silence, and rounds down to whole seconds.
- Failed setups cost $0.
- WebRTC has a 15-second minimum. WebSocket has no minimum.
- Audio already processed is not re-billed as tokens.

— [Gemini pricing](https://aistudio.google.com/docs/pricing)

**Amazon Nova Sonic**
- Billed on input and output speech and text tokens. The official price table was not retrieved.
- A secondary source reports Nova 2 Sonic speech at $3.00 per 1M input and $12.00 per 1M output tokens, and text at $0.33 in and $2.75 out.

— [AWS Nova pricing](https://aws.amazon.com/nova/pricing); [Developer's Digest (secondary)](https://www.developersdigest.tech/voice-agents/amazon-nova-sonic). Unverified against AWS's own table.

**Azure Voice Live**
- Billing has three tiers (Pro, Standard, Lite), set by the model chosen.
- Estimated tokens per second: about 10 input and 20 output for Azure OpenAI models; about 12.5 input and 20 output for Microsoft Realtime Flash and Phi.
- "You're also charged for cached audio and text inputs, including the prompt and the context of the conversations."
- Custom voice and avatar are billed separately.

— [Voice Live overview](https://learn.microsoft.com/en-us/azure/ai-services/speech-service/voice-live)

### Inferences
- **Converting OpenAI token prices to per-minute rates** (my own arithmetic):
  - Input: 600 tokens per user-minute, so about $0.019/min on gpt-realtime-2.1.
  - Output: 1,200 tokens per assistant-minute, so about $0.077/min.
  - These are before the context re-billing on every turn, which makes long sessions grow roughly quadratically without caching.
  - Gemini Live is about $0.005/min in and $0.018/min out: roughly 4x cheaper.
- **Per-second session-time billing suits GPU hosting.** Both newest products (GPT-Live $0.05/min, Gemini Duplex $0.09/min) bill by connected time including silence. That matches how a GPU-resident session actually consumes capacity, and it suits a cost-plus pricing strategy for hosted open models.
  - Gemini's billing details are directly reusable as policy: failed setups free, short minimum on WebRTC, idle timeout, no re-billing of already-processed audio.
  - A standby rate (OpenAI $0.02/min) is an emerging way to price long-lived idle connections.
- **Token-based compatibility still needs usage fields.** If the platform exposes an OpenAI-compatible API, `response.done.usage` should still carry audio and text token counts, even if billing is per second, so existing client tooling works.

### Gaps
- The official AWS Nova 2 Sonic price table was not retrieved.
- Azure Voice Live per-tier dollar rates were not retrieved (they are on Azure's pricing page).
- OpenAI cached-text pricing for gpt-realtime-mini and its transcription add-on prices were not separately verified.

## 7. Adoption of the OpenAI Realtime protocol as a de facto standard

### Takeaway
The OpenAI Realtime GA event schema and URL shape are the closest thing to a standard:
- **Microsoft** implements it natively (Azure OpenAI) and as a superset for non-OpenAI models (Voice Live, including Phi and Microsoft's own realtime models).
- **xAI** claims compatibility outright.
- **Open-source servers** (Hugging Face speech-to-speech) expose it.

Google and AWS do not. OpenAI itself has moved its newest full-duplex product to a different schema (GPT-Live), so the standard is the turn-based Realtime API specifically.

### Cited Findings
- Azure Voice Live "is designed for compatibility with the Azure OpenAI Realtime API. The supported real-time events mostly match". Voice Live-only features "are optional and additive". The protocol serves non-OpenAI models too: `phi4-mm-realtime`, `microsoft-realtime-flash-1`, `azure-realtime`, and text LLMs with Azure speech-to-text and TTS. — [Voice Live overview](https://learn.microsoft.com/en-us/azure/ai-services/speech-service/voice-live)
- Azure OpenAI GA uses the same `/v1/realtime`, `/client_secrets` and `/calls` shapes and the `oai-events` data channel. The official OpenAI Python SDK works against it by setting `websocket_base_url`. — [Azure Realtime via WebSockets](https://learn.microsoft.com/en-us/azure/ai-foundry/openai/how-to/realtime-audio-websockets); [Azure Realtime via WebRTC](https://learn.microsoft.com/en-us/azure/ai-foundry/openai/how-to/realtime-audio-webrtc)
- **xAI:**
  - "The Grok Speech to Speech API is compatible with the OpenAI Realtime API". Migration needs a base URL change, an API key swap and a model choice.
  - URL: `wss://api.grok.com/v1/realtime?model=grok-voice-latest`.
  - Supports `audio/pcm` (8 to 48 kHz, default 24 kHz), `audio/pcmu`, `audio/pcma` and `audio/opus`.
  
  — [Grok voice agent guide](https://docs.grok.com/docs/guides/voice/agent)
- **Hugging Face speech-to-speech** (open source) exposes a VAD, STT, LLM, TTS pipeline through an OpenAI Realtime-compatible WebSocket at `ws://localhost:8765/v1/realtime`. Its LLM slot can point to vLLM or llama.cpp. — [HF speech-to-speech README](https://raw.githubusercontent.com/huggingface/speech-to-speech/main/README.md) (as summarised by search; README not fetched directly)
- **Pipecat** is a vendor-neutral framework with OpenAI Realtime integration, not a drop-in endpoint. — via [web search summary](https://getstream.io/blog/speech-apis/); low-confidence secondary
- **Google and AWS** each keep proprietary schemas: Gemini Live Interactions/BidiGenerateContent, and Nova's `sessionStart`/`promptStart`/`contentStart`. — [Live Interactions guide](https://aistudio.google.com/docs/live-api/live-interactions); [Nova 2 Sonic input events](https://docs.aws.amazon.com/nova/latest/nova2-userguide/sonic-input-events.html)

### Inferences
- Wire compatibility with the OpenAI Realtime GA subset gives an open-model host immediate reach into the OpenAI SDKs and the Agents SDK `RealtimeSession`, plus Pipecat/LiveKit plugins, by changing only the base URL. Microsoft and xAI made the same bet.
- Microsoft shows that the protocol can front non-OpenAI and cascaded (STT + LLM + TTS) models, and can be extended with vendor-prefixed options.
- The protocol is turn-based, built around commit, response and truncate. For true full-duplex open models (Moshi-style, Qwen-Omni duplex), both OpenAI and Google introduced separate schemas. A platform should plan:
  - a compatibility surface (`/v1/realtime`)
  - plus a native full-duplex surface later, rather than stretching Realtime events

### Gaps
- No primary-source confirmation was gathered for vLLM or other open inference servers natively serving `/v1/realtime`. The only open-source claim found (Hugging Face) comes from a search summary.
- No formal standards-body effort (for example an IETF or W3C realtime-AI protocol) was found or researched.
- The claimed release dates of gpt-realtime-2.1 (July 2026) and gpt-realtime-2 (May 2026) come from secondary search summaries and conflict with each other. They are not verified.
