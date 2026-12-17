# How hosted open-model platforms expose realtime / streaming models (state as of 2026-12-17)

Scope: fal.ai, Together AI, Fireworks AI, Baseten, Modal, Replicate, DeepInfra, Groq, Reactor (reactor.inc). OpenAI's Realtime API is included only as the reference protocol others copy.
Method note: findings come from official docs and pages fetched on 2026-12-17, plus search-result summaries where a page could not be fetched (marked "search summary"). Several doc URLs returned 404 (fal PersonaPlex model page, Fireworks streaming-transcription reference, Fireworks voice-agents preview, Groq llms.txt), so a few claims rest on search summaries only.

## 1. Who offers realtime speech-to-speech or bidirectional streaming, and what the endpoint looks like (URL shape, model selection)

### Takeaway
Only fal (PersonaPlex, Grok Voice via fal) and Baseten (Realtime Voice, private preview, cascade) offer hosted speech-to-speech; Fireworks has a demo-grade voice-agent socket. Together and DeepInfra offer realtime STT only, with OpenAI-style `wss://.../v1/realtime?model=<id>` endpoints. Reactor is realtime-native for video, world and avatar models, not speech. Groq, Replicate and Modal have no hosted realtime model API. Model selection splits two ways. Catalog or shared APIs put the model id in a path or query (`fal.run/<model-id>/realtime`, `?model=`). Dedicated or BYO deployments use a per-deployment host (`model-{id}.api.baseten.co`, `*.modal.direct`).

### Cited Findings
**Reference (OpenAI):** `wss://api.openai.com/v1/realtime?model=gpt-realtime-2.1`. The model is chosen by query parameter. Browsers and mobile are told to use WebRTC, and servers use WebSocket. — [OpenAI realtime-websocket guide](https://developers.openai.com/api/docs/guides/realtime-websocket)

**fal.ai**
- Realtime models connect at `wss://fal.run/<model-id>`, and the SDK appends `/realtime`. For example, `fal-ai/flux-2/klein` becomes `wss://fal.run/fal-ai/flux-2/klein/realtime`. A custom `path` is allowed. Standard queue-based models "do not have a realtime endpoint". — [fal real-time docs](https://fal.ai/docs/model-apis/real-time)
- Realtime modes:
  - WebSocket (most models). Inputs bypass the queue and go straight to a runner.
  - WebRTC video (Lucy 2.x). The WebSocket carries signaling only.
  - "Realtime sessions" (Krea 3, Lingbot World 2, Abot World 0).
  - Speech-to-speech: Grok Voice, a speech-to-speech voice agent, and Kotoba (realtime speech translation and STT). — [fal real-time docs](https://fal.ai/docs/model-apis/real-time)
- `fal-ai/personaplex/realtime` is a full-duplex speech-to-speech model (NVIDIA PersonaPlex) served over WebSocket. — search summary of [fal PersonaPlex realtime page](https://fal.ai/models/fal-ai/personaplex/realtime) and [llms.txt](https://fal.ai/models/fal-ai/personaplex/llms.txt)
- Other realtime endpoints on fal follow the same `<owner>/<model>/<variant>/realtime` shape:
  - [`kotoba-technologies/kotoba-streaming-stt/v1/realtime`](https://fal.ai/models/kotoba-technologies/kotoba-streaming-stt/v1/realtime/api)
  - [`decart/lucy2-realtime/realtime`](https://fal.ai/models/decart/lucy2-realtime/realtime/api)
  - [`xai/grok-voice/realtime`](https://fal.ai/models/xai/grok-voice/realtime/llms.txt)

**Together AI**
- Realtime STT WebSocket: `wss://api.together.ai/v1/realtime?model=openai/whisper-large-v3&input_audio_format=pcm_s16le_16000`. Both query params are required, and an invalid model returns `model_not_available` (400). — [Together realtime transcription reference](https://docs.together.ai/reference/audio-transcriptions-realtime.md)
- TTS WebSocket: `wss://api.together.ai/v1/audio/speech/websocket`. Model, voice and sample rate go in query params. The WebSocket API is raw-only, and the docs say SDK support is "coming soon". — search summary of [Together TTS websocket](https://docs.together.ai/docs/inference/text-to-speech/websocket)
- There is no speech-to-speech endpoint. Per the docs, a voice agent needs two separate calls, one for STT and one for TTS. — search summary of [Together TTS WebRTC](https://docs.together.ai/docs/inference/text-to-speech/webrtc); [Together streaming STT](https://docs.together.ai/docs/inference/transcription/streaming)

**Fireworks AI**
- Streaming ASR over WebSocket:
  - v1: `wss://audio-streaming.us-virginia-1.direct.fireworks.ai/v1/audio/transcriptions/streaming`
  - v2 preview: `wss://audio-streaming-v2.api.fireworks.ai/v1/audio/transcriptions/streaming`
  - The model is chosen by host/endpoint version, not by a model param. — search summary of [Fireworks streaming transcription API](https://docs.fireworks.ai/api-reference/audio-streaming-transcriptions) (page 404 on fetch)
- Voice agent (beta): `wss://audio-agent.link.fireworks.ai/v1/audio/agent`. It is a co-located STT + LLM + TTS cascade, and "any LLM on the Fireworks platform, including fine-tuned models" can power it. It is free and rate limited, for demos, and users "may be given a personalized endpoint". — search summary of [Fireworks voice agents preview](https://docs.fireworks.ai/guides/voice-agents-preview) (page 404 on fetch); [Fireworks voice agents blog](https://www.fireworks.ai/blog/voice-agents)

**Baseten**
- Generic bidirectional WebSocket for any Truss model. The model is selected by the subdomain, and the environment or deployment by the path:
  - `wss://model-{MODEL_ID}.api.baseten.co/environments/{ENV}/websocket`
  - `wss://model-{MODEL_ID}.api.baseten.co/deployment/{DEPLOYMENT_ID}/websocket`
  - Regional variants: `wss://model-{MODEL_ID}-{ENV}.api.baseten.co/websocket`
  - Chains use `chain-{ID}`. — [Baseten websockets docs](https://docs.baseten.co/development/model/websockets)
- Baseten Realtime Voice, launched 2026-11-16 in private preview with a waitlist:
  - It is a cascade: Qwen3-ASR (1x RTX-6000), Gemma-4-31B (1x B200), Qwen3-TTS (1x RTX-6000), a GLM-5.3 Fast delegate on Model APIs, and a Pipecat-based orchestrator.
  - It runs on Baseten Dedicated Inference. — [Baseten blog: Voice Agent Stack](https://www.baseten.co/blog/introducing-the-baseten-voice-agent-stack/)
  - Models are selected inside `session.update` via `x_llm`, `x_stt`, `audio.output.voice` and `x_delegation`. — [Baseten realtime voice recipes](https://docs.baseten.co/examples/voice/recipes.md)

**DeepInfra**
- Realtime STT: `wss://api.deepinfra.com/v1/realtime?model=nvidia/Nemo3-ASR-Streaming`.
- Only that model is served realtime. Other models are refused with `model_not_realtime` (close code 1008).
- There is no speech-to-speech endpoint. TTS and STT are otherwise REST (OpenAI-compatible `/v1/audio/speech`, transcriptions). — [DeepInfra realtime transcription](https://docs.deepinfra.com/apis/realtime-transcription.md); [DeepInfra docs index](https://docs.deepinfra.com/llms.txt)

**Groq**
- STT is REST only: `https://api.groq.com/openai/v1/audio/transcriptions` and `/translations`. The page does not mention streaming, realtime or WebSocket. — [Groq speech-to-text](https://console.groq.com/docs/speech-to-text)
- TTS is REST: `https://api.groq.com/openai/v1/audio/speech` (Orpheus voices). — search summary of [Groq TTS](https://console.groq.com/docs/text-to-speech)
- No Groq realtime API was found. A community thread could not find one either. — [Groq community](https://community.groq.com/t/realtime-telephony/450)

**Replicate**
- Streaming is server-sent events (SSE), mainly for language models and "only available for some models". A prediction's `urls.stream` is present when supported.
- No WebSocket or realtime API was found. — search summary of [Replicate streaming docs](https://replicate.com/docs/topics/streaming)
- Deployments give "private, dedicated API endpoints" with min/max instances. The page does not mention WebSocket or streaming. — [Replicate deployments](https://replicate.com/docs/topics/deployments)

**Modal**
- Modal has no hosted realtime model API.
- Its dedicated Endpoints (`modal endpoint create --model Qwen/Qwen3.5-4B`, host like `https://my-endpoint.us-west.modal.direct`) expose only `/v1/chat/completions`, `/v1/completions`, `/v1/responses`, `/v1/embeddings`, `/v1/models` and `/v1/messages`. Audio, realtime and WebSocket are not mentioned. — [Modal endpoints guide](https://modal.com/docs/guide/endpoints.md)
- WebSockets are supported in user code (`@asgi_app`, `@web_server`, `@wsgi_app`), with one function call per connection. Modal "doesn't have a first class way to add authentication to web endpoints yet". — search summary of [Modal web endpoints](https://www.modal.com/docs/guide/webhooks), [Modal websocket launch blog](https://modal.com/blog/websocket-launch)

**Reactor**
- Realtime-native catalog of world models, video, video-to-video, avatar and robotics policies:
  - `reactor/lingbot-world-2`, `reactor/helios`, `reactor/ltx2` (avatar), `reactor/vidu-s2-avatar` (voice or text conversation avatar), `xmax/x2`, and others.
  - No speech-only model.
  - Model is selected by an `owner/name` slug passed as `modelName` to the SDK. — [Reactor docs index](https://docs.reactor.inc/llms.txt); [Reactor authentication](https://docs.reactor.inc/authentication.md)
- Connecting creates a session on a GPU (SDK does `POST /sessions`). States are `disconnected` → `connecting` → `waiting` (GPU being assigned, "typically takes a few seconds") → `ready`.
- Sessions are "streamed" (default) or "stepped". — [Reactor sessions](https://docs.reactor.inc/concepts/sessions.md)

### Inferences
- Path/query model selection (`?model=`, `/<model-id>/realtime`) is the norm for shared catalogs. A per-deployment hostname is the norm for dedicated or BYO. A new platform can support both by accepting `?model=` on a shared host and resolving deployment aliases to the same socket.
- Speech-to-speech on open models is still rare. The two production-ish offerings are fal (native full-duplex PersonaPlex per-model sockets) and Baseten (an OpenAI-Realtime-shaped cascade, private preview). The space for a native open speech-to-speech hosted API with OpenAI Realtime shape looks thin.
- "Realtime endpoint exists only for models that opt in" (fal, DeepInfra `model_not_realtime`) is a common gating pattern. Realtime is a per-model capability, not universal.

### Gaps
- Exact Fireworks streaming endpoint behaviour and any model param could not be fetched (404).
- fal Grok Voice and PersonaPlex message schemas were not read in full (model page 404).
- Baseten's Realtime Voice WebSocket URL is not stated publicly. The API reference is at `docs.baseten.co/reference/inference-api/predict-endpoints/realtime-voice-api.md` (not fetched).

## 2. Transport, client SDKs and browser auth (ephemeral tokens)

### Takeaway
WebSocket dominates for speech. WebRTC appears where browser media matters: OpenAI's recommendation, Together's `/v1/realtime/calls`, Reactor (all sessions), and fal Lucy video. Browser auth is converging on server-minted, short-lived, model-scoped tokens:
- fal: `POST rest.fal.ai/tokens/realtime`
- Reactor: `POST api.reactor.inc/tokens`, JWT
- Together: `/v1/realtime/client_secrets`, 65 s
- DeepInfra: `POST /v1/scoped-jwt`
Browser WebSocket auth commonly rides in the subprotocol header.

### Cited Findings
**fal**
- Default wire format is binary msgpack. Grok Voice and Kotoba use JSON events instead.
- JS SDK: `fal.realtime.connect(app, {onResult, onError})` and `connection.send(input)`. Python SDK: `fal_client.realtime(app)` / `realtime_async`.
- Browser auth is either a proxy URL or a `tokenProvider`:
  - The backend calls `POST https://rest.fal.ai/tokens/realtime` with `Authorization: Key ...` and body `{allowed_apps, duration}` (example 120 s), and gets back a `token`.
  - The client refreshes at 90% of `tokenExpirationSeconds`.
  - Example `throttleInterval: 128` ms, with advice to send only the latest input.
- Queue features (retries, webhooks, priority) don't apply to realtime. — [fal real-time docs](https://fal.ai/docs/model-apis/real-time); search summary of [fal JS realtime client](https://fal.ai/docs/api-reference/client-libraries/javascript/realtime)
- Raw server-side access can pass the key as a `fal-api-key.<key>` WebSocket subprotocol. — search summary of [Cloudflare AI Gateway fal provider](https://developers.cloudflare.com/ai-gateway/usage/providers/fal/)

**Reactor**
- The server exchanges an `rk_...` key at `POST https://api.reactor.inc/tokens` (header `Reactor-API-Key`). The request body includes:
  - `authorization_details` with `type: "session"` and `resources.models.match` (list of `owner/name`)
  - `constraints.max_sessions` (1-500, default 5, lifetime count)
  - `constraints.max_session_duration_seconds` (≤86,400)
  - optional `resources.sessions.bind`
  - `expires_after` (default 1 h, ceiling 6 h, silently clamped)
- The response is `{jwt, expires_at}`. Omitting `authorization_details` yields a token for any model the key can access.
- SDKs: JS/React (`<ReactorProvider modelName jwtToken>`), Python (auto-mints a model-scoped token on `connect()`), C++, Swift, Java. — [Reactor authentication](https://docs.reactor.inc/authentication.md)
- Transport is WebRTC. Several WebRTC connections can attach to one session. A recoverable disconnect keeps the session alive 30 s. — [Reactor sessions](https://docs.reactor.inc/concepts/sessions.md)

**Together**
- WebRTC STT: the browser POSTs its SDP offer to `https://api.together.ai/v1/realtime/calls` with the `X-Together-Model` header.
- The server mints a client secret at `https://api.together.ai/v1/realtime/client_secrets`. `session.model` is required, and the secret expires after 65 s.
- WebRTC is recommended for browser and mobile audio (echo cancellation, packet loss, Opus). WebSocket is recommended for server, file and telephony audio. — [Together WebRTC transcription](https://docs.together.ai/docs/inference/transcription/webrtc)
- WebSocket auth is a Bearer header (TTS also accepts `api_key` as a query param). The Python SDK uses `pip install "together[realtime]"` (beta). — [Together realtime ref](https://docs.together.ai/reference/audio-transcriptions-realtime.md); search summary of [Together streaming](https://docs.together.ai/docs/inference/transcription/streaming)

**DeepInfra**
- Server auth is `Authorization: Bearer`.
- Browsers pass the subprotocol `openai-insecure-api-key.<key>`. The recommended path is a model-limited token from `POST /v1/scoped-jwt`, sent as subprotocol `jwt.<token>`. — [DeepInfra realtime transcription](https://docs.deepinfra.com/apis/realtime-transcription.md)

**OpenAI (reference)**
- Browser WebSocket uses subprotocols `"realtime"` and `"openai-insecure-api-key." + EPHEMERAL_KEY`, with the token minted by the app server. — [OpenAI realtime-websocket guide](https://developers.openai.com/api/docs/guides/realtime-websocket)

**Baseten**
- Auth is `Authorization: Bearer` (or `Api-Key`) on the WebSocket upgrade. Baseten accepts the socket for you.
- Messages are capped at 100 MiB. An open connection is pinned to one replica and counts toward concurrency even when idle. Existing connections stay on the old deployment after promotion. — [Baseten websockets](https://docs.baseten.co/development/model/websockets)
- No browser token mechanism was documented in the pages read.

**Fireworks**
- Auth is the API key in a header. No browser token is documented. — search summary of [Fireworks streaming API](https://docs.fireworks.ai/api-reference/audio-streaming-transcriptions)

### Inferences
- The minimum viable browser story is a server-side mint endpoint returning a short-lived JWT scoped to a model list, max sessions and max duration (Reactor is the richest example). It is passed via WebSocket subprotocol or as a WebRTC SDP bearer.
- Platforms recommend WebRTC for browser mic capture and WebSocket for server and telephony. A hosted speech-to-speech API likely needs both eventually. WebSocket-first matches what Together, DeepInfra, fal and Baseten actually ship for speech.
- Connection pinning to a replica, with idle time counting toward concurrency (Baseten), is an important capacity-planning fact for realtime sessions.

### Gaps
- fal token endpoint response schema beyond `token` was not documented.
- No information was found on per-session concurrency limits for fal realtime.

## 3. Protocol: OpenAI-compatible APIs and OpenAI Realtime claims

### Takeaway
OpenAI REST compatibility (chat completions, `/audio/speech`, `/audio/transcriptions`) is near-universal: Together, DeepInfra, Groq, Baseten, Modal and Fireworks (chat). OpenAI Realtime compatibility is explicitly claimed only by:
- DeepInfra, for the transcription subset ("OpenAI SDKs work with it")
- Baseten Realtime Voice ("speaks the OpenAI Realtime protocol")
Together reuses OpenAI event names without claiming compatibility. fal and Reactor use their own protocols (msgpack or JSON per model, and a typed command/message SDK respectively).

### Cited Findings
**DeepInfra**
- "The protocol is compatible with OpenAI's Realtime transcription API, so the OpenAI SDKs work with it."
- SDK config: `base_url https://api.deepinfra.com/v1/openai`, `websocket_base_url wss://api.deepinfra.com/v1/openai`.
- Client events: `session.update`, `input_audio_buffer.append`, and `session.close` (a DeepInfra extension).
- Server events: `session.created`, `session.updated`, `conversation.item.input_audio_transcription.delta`/`.completed`, `session.going_away`, `session.end`, `error`. — [DeepInfra realtime transcription](https://docs.deepinfra.com/apis/realtime-transcription.md)

**Together**
- Client events: `input_audio_buffer.append`, `input_audio_buffer.commit`, `transcription_session.updated`.
- Server events: `session.created`, `transcription_session.updated`, `conversation.item.input_audio_transcription.delta`/`.completed`/`.failed`.
- The page does not claim OpenAI compatibility, and it uses `transcription_session.updated` rather than `session.update`. — [Together realtime transcription ref](https://docs.together.ai/reference/audio-transcriptions-realtime.md)

**Baseten Realtime Voice**
- "speaks the OpenAI Realtime protocol, so existing agents can move over with minimal changes". — [Baseten blog](https://www.baseten.co/blog/introducing-the-baseten-voice-agent-stack/)
- Events: `session.update`, `response.create`, `conversation.item.create`, `input_audio_buffer.append`. Recipes send `"type": "realtime"` so OpenAI Agents SDK schema checks pass.
- Vendor extensions use an `x_` prefix (`x_llm`, `x_stt`, `x_delegation`, `session.x_providers`). — [Baseten realtime voice recipes](https://docs.baseten.co/examples/voice/recipes.md)
- A third-party report says the OpenAI Python SDK cannot connect directly, because it appends `/realtime` to the base URL, a path Baseten does not serve. — search summary of [Unite.ai](https://unite.ai/baseten-opens-voice-agent-stack-and-realtime-voice-in-private-preview) (secondary, unverified)
- Baseten Model APIs: "compatible with OpenAI and Anthropic SDKs… change three things: the base URL, your API key, and the model slug". — [Baseten Model APIs](https://www.baseten.co/products/model-apis/)

**Groq**
- STT endpoints are described as "OpenAI-compatible" under `/openai/v1/audio/...`. — [Groq STT](https://console.groq.com/docs/speech-to-text)

**Modal**
- Dedicated Endpoints offer OpenAI-compatible chat, completions, responses and embeddings, plus Anthropic-compatible `/v1/messages`. Audio and realtime are not mentioned. — [Modal endpoints](https://modal.com/docs/guide/endpoints.md)

**Fireworks**
- OpenAI-compatible surface is chat completions (LiveKit uses it via the OpenAI plugin). No Realtime-compatible API was found. — search summary of [LiveKit Fireworks](https://docs.livekit.io/agents/integrations/llm/fireworks/)

**fal**
- Default msgpack. JSON events for Grok Voice and Kotoba. Each model has its own input/output schema. — [fal real-time](https://fal.ai/docs/model-apis/real-time)

**Reactor**
- Uses a "shared wire protocol" with per-model typed SDKs, commands and messages, and named video/audio tracks. It is not OpenAI-shaped. — [Reactor docs index](https://docs.reactor.inc/llms.txt)

**Others outside scope**
- Routers expose OpenAI Realtime too: OpenRouter has a realtime WebSocket, and LiteLLM proxy serves `/v1/realtime`. vLLM-Omni documents a "realtime OpenAI duplex API". — search summary of [OpenRouter realtime](https://openrouter.ai/docs/guides/overview/multimodal/realtime), [vLLM-Omni](https://docs.vllm.ai/projects/vllm-omni/en/latest/serving/realtime_openai_duplex_api/)

### Inferences
- For speech, the market is converging on OpenAI Realtime event names, with vendor `x_`-prefixed extensions and partial subsets: DeepInfra covers transcription only, and Baseten has no `/realtime` path suffix.
- "OpenAI Realtime subset + documented deviations" is the established pattern, not a novel choice.
- The OpenAI SDK's URL construction (appending `/realtime` to the base) is a concrete compatibility trap. Serving `wss://<host>/v1/realtime?model=<id>` avoids it, and Together, DeepInfra and OpenAI all use this shape.
- For non-speech realtime media (world models, video), nobody uses OpenAI Realtime. fal and Reactor use per-model schemas over msgpack/WebSocket or WebRTC with commands. A modality-agnostic platform probably needs a generic session protocol beside an OpenAI-Realtime-compatible speech façade.

### Gaps
- Whether Together's WebRTC STT works with OpenAI's WebRTC client libraries is not stated.
- Baseten's full list of supported or unsupported OpenAI Realtime events is unknown (private preview).

## 4. Model pages, playgrounds, benchmarks, pricing display, "deploy dedicated" flows, model IDs and versioning, day-zero practices

### Takeaway
- Model IDs are `owner/model[/variant]` slugs (fal `fal-ai/personaplex/realtime`, Reactor `reactor/helios`, Together `openai/whisper-large-v3`, DeepInfra `nvidia/Nemo3-ASR-Streaming`). Dedicated endpoints get their own name used as `model`: Together `<project_slug>/<endpoint_name>`, Modal `--name`.
- fal exposes a machine-readable per-model price at `fal.ai/models/<endpoint-id>/llms.txt`.
- Day-zero support is a headline marketing claim for Fireworks, Together and Baseten, so far for LLMs, not speech.
- Published latency numbers are vendor self-reported.

### Cited Findings
**fal**
- Current price for any model is at `https://fal.ai/models/<endpoint-id>/llms.txt`. Pricing is per output, in units chosen per model. — [fal pricing](https://fal.ai/pricing)
- Realtime endpoint ids carry a `/realtime` suffix, separate from the queue endpoint for the same model (`fal-ai/personaplex` vs `fal-ai/personaplex/realtime`), and they are priced differently. — search summary of [fal PersonaPlex llms.txt](https://fal.ai/models/fal-ai/personaplex/llms.txt)

**Reactor**
- The catalog lists a connect slug per model. Some models use one slug per experience (e.g. `reactor/happy-oyster-adventure` / `-director`).
- There is a model deprecations page with retirement dates and replacements, and `npx create-reactor-app my-app --model=<slug>` scaffolds an app. — [Reactor docs index](https://docs.reactor.inc/llms.txt); [Reactor deploy overview](https://docs.reactor.inc/deploy/overview.md)
- Beta status: "APIs and pricing may change" (2026-05-18 changelog). — search summary of [Reactor changelog](https://docs.reactor.inc/changelog/overview)

**Together**
- Dedicated endpoints: `tg endpoints deploy <model> --endpoint <name>`. Requests then use `<project_slug>/<endpoint_name>` as `model`.
- "Dedicated model inference uses the same inference APIs as serverless models". — [Together dedicated endpoints](https://docs.together.ai/docs/dedicated-endpoints)
- Together presented itself as a day-zero launch partner for Meta Muse Spark Open (live 2026-10-15). — [blockchain.news write-up](https://blockchain.news/news/meta-muse-spark-open-goes-live-on-together-ai) (secondary)

**Fireworks**
- Markets "day-zero support with model-specific optimizations". The blog lists day-zero launches such as GLM 5.2 (2026-06-16) and Nemotron 3 Ultra (2026-06-04). — search summary of [Fireworks inference product page](https://fireworks.ai/product/inference), [Fireworks blog](https://www.fireworks.ai/blog)
- Streaming ASR model page: [fireworks/streaming-speech](https://fireworks.ai/models/fireworks/streaming-speech). The launch claimed 300 ms end-to-end for 16 kHz mono PCM. — search summary of [Fireworks streaming launch blog](https://fireworks.ai/blog/streaming-audio-launch)

**Baseten**
- "Serve frontier open models the day they drop" and "partner with leading labs on every major model drop… production-ready models on day zero". — [Baseten Model APIs](https://www.baseten.co/products/model-apis/)
- Published Realtime Voice benchmarks:
  - Median time to first audio was 0.94 s at 1 concurrent call and 1.14 s at 56.
  - Median turn latency was about 1 s flat from 1 to 56 sessions (≤16K context). — [Baseten blog](https://www.baseten.co/blog/introducing-the-baseten-voice-agent-stack/)
- Baseten has a library page for PersonaPlex. — search result [baseten.co/library/personaplex](https://www.baseten.co/library/personaplex/) (not fetched)

**Groq**
- Its STT docs show a quality/speed table per model. Example: whisper-large-v3-turbo has a speed factor of 216 and 12% WER. whisper-large-v3 has a speed factor of 189 and 10.3% WER. — [Groq STT](https://console.groq.com/docs/speech-to-text)

**Modal**
- Self-serve dedicated deploy is one command (`modal endpoint create --model Qwen/Qwen3.5-4B`). — [Modal endpoints](https://modal.com/docs/guide/endpoints.md)
- A third-party timeline dates "Auto Endpoints" to 2026-06-23. — search summary (secondary)

### Inferences
- The `/realtime` suffix as a separate endpoint id (fal) lets a platform price and gate the realtime variant independently of batch for the same model. It is a clean pattern for preview launches.
- Machine-readable per-model pages (fal `llms.txt`, Reactor `llms.txt`) are becoming standard for agent and developer discovery.
- Day-zero claims are LLM-centric. No platform makes a day-zero claim for open speech-to-speech models, which is a potential differentiator.
- Latency benchmarks shown publicly are vendor-run, and some come with concurrency curves (Baseten). Groq shows per-model WER and speed tables in docs. None found shows independent or reproducible realtime benchmarks on the model page.

### Gaps
- Whether fal model pages show a "deploy dedicated" button could not be verified. fal pricing only says custom deployments go through sales ([fal pricing](https://fal.ai/pricing)).
- Playground presence for realtime speech models on fal, Together and DeepInfra was not confirmed directly (pages 404 or not fetched).
- No platform's model-versioning or pinning scheme for realtime models (e.g. `@version`) was documented in the pages read. Replicate's version ids apply to REST predictions only.

## 5. Billing units for realtime/streaming models and dedicated pricing

### Takeaway
- Realtime is billed by time, not tokens:
  - Reactor: per second of GPU hold while `ready`
  - DeepInfra: per second connected
  - fal PersonaPlex realtime: per compute second
  - Together, Fireworks and Groq streaming or REST STT: per audio minute or hour
- Dedicated is per GPU-hour, billed per second or minute:
  - H100: about $4.50 (fal list), $5.49 (Together), $8.00 (Fireworks)
- Baseten claims about $0.01 per audio minute for its cascade speech-to-speech.

### Cited Findings
**Reactor**
- "the meter runs for every second the GPU is held for you". Billing starts at `ready` and stops on termination, not on disconnect. `connecting` and `waiting` are free.
- Example rate: `reactor/helios` `amount_per_sec_usd: 0.0017` (about $0.10/min). Public rates are at `https://api.reactor.inc/pricing`.
- Free starting balance expires after 90 days, and purchased funds after 365 days. There is no minimum spend. Programmatic usage API is "in development". — [Reactor billing](https://docs.reactor.inc/resources/billing.md)

**DeepInfra**
- Realtime STT is "billed per second the session is connected". Rotated-in sessions also bill pre-roll audio. No price was listed. — [DeepInfra realtime transcription](https://docs.deepinfra.com/apis/realtime-transcription.md)

**fal**
- `fal-ai/personaplex/realtime` costs $0.001 per compute second. The non-realtime `fal-ai/personaplex` costs $0.001 per audio second (different unit). — search summary of [fal PersonaPlex realtime](https://fal.ai/models/fal-ai/personaplex/realtime) and [llms.txt](https://fal.ai/models/fal-ai/personaplex/llms.txt)
- Example per-model units: Chatterbox speech-to-speech $0.015/min, Kokoro TTS $0.02/1000 characters. — [fal pricing](https://fal.ai/pricing)
- Serverless GPU list prices, per hour, billed per second:

  | GPU | List | As low as |
  |---|---|---|
  | H100 | $4.50 | $2.49 |
  | H200 | $6.00 | — |
  | B200 | $7.99 | — |
  | B300 | $12.99 | — |
  | RTX PRO 6000 | $4.00 | — |

  — [fal pricing](https://fal.ai/pricing)
- Runners are billed in SETUP, IDLE (incl. keep_alive), RUNNING, DRAINING and TERMINATING. They are not billed in PENDING or DOCKER_PULL, and 5xx requests are not charged. Multi-GPU is billed at count × duration. — [fal pricing](https://fal.ai/pricing)

**Together**
- STT per audio minute:
  - Whisper Large v3: $0.0015
  - Whisper Large v3 (Streaming): $0.0035
  - Parakeet TDT 0.6B v3: $0.0015
  - Parakeet v3 Realtime: $0.0035
- Realtime and streaming carry roughly a 2.3x premium over batch.
- TTS per 1M characters: Kokoro-82M $4, Qwen3 TTS 1.7B $20, Cartesia Sonic-3 $65.
- Dedicated per GPU-hour, on-demand: H100 $5.49, H200 $5.99, B200 $9.29, B300 $11.49, GB300 NVL72 $15.79. — [Together pricing](https://www.together.ai/pricing)
- Dedicated bills "per minute by hardware" while running, per replica. — [Together dedicated endpoints](https://docs.together.ai/docs/dedicated-endpoints)

**Fireworks**
- On-demand GPU per hour: H100 or H200 $8.00, B200 $13.00, B300 $15.00, GB300 $20.00.
- "On Demand bills per GPU-second". There is "No charge for On Demand start-up time". Idle deployments "scale to zero after one hour by default". Region-restricted deployments cost 1.5x. — [Fireworks pricing](https://fireworks.ai/pricing)
- Streaming ASR per audio minute: $0.0032 (v1 launch) and $0.0035 (v2). These are blog figures, not the current price sheet. — search summary of [Fireworks streaming launch](https://fireworks.ai/blog/streaming-audio-launch), [Fireworks audio September release](https://fireworks.ai/blog/audio-september-release)
- A dedicated streaming endpoint is available "by contacting Fireworks". — search summary of [Fireworks streaming API](https://docs.fireworks.ai/api-reference/audio-streaming-transcriptions)

**Groq**
- Per hour of audio: $0.04 (whisper-large-v3-turbo) and $0.111 (whisper-large-v3). Minimum billed length is 10 s. — [Groq STT](https://console.groq.com/docs/speech-to-text)

**Baseten Realtime Voice**
- Claims "~$0.01 per audio minute", and $0.012/min at 32 concurrent sessions (excluding delegation).
- Estimates $0.008 per call-minute at 56 sessions (including delegation), based on Baseten's own utilization assumptions. — [Baseten blog](https://www.baseten.co/blog/introducing-the-baseten-voice-agent-stack/)
- There is no public price list. — search summary (secondary)

**Modal**
- Shared Model APIs bill per token. Dedicated Endpoints "bill for the GPU, CPU, memory… at standard Modal compute rates", and scale-to-zero costs nothing. — [Modal endpoints](https://modal.com/docs/guide/endpoints.md)

### Inferences
- For session-oriented realtime models, per-second-of-session billing that starts when the GPU is attached (Reactor, DeepInfra) is the clearest precedent. Reactor's "connecting/waiting free, ready billed" rule is a customer-friendly pattern for cold starts.
- Back-of-envelope: fal's PersonaPlex at $0.001/s ($0.06/min) vs an H100 at $4.50/h ($0.075/min) implies fal needs at least about 1.25 concurrent sessions per H100 to cover list GPU cost. This is my arithmetic from the cited prices, not a fal statement.
- Baseten's ~$0.01/min cascade price depends on 32-56 concurrent sessions per stack. Realtime margins hinge on sessions-per-GPU.
- A cost-plus model maps naturally to: realtime price per session-minute = (GPU $/h ÷ 60) ÷ measured sustainable concurrency × markup.

### Gaps
- Fireworks' current streaming ASR price is not on its pricing page.
- Together and Fireworks voice-agent or speech-to-speech pricing does not exist publicly.
- fal's billing of idle open realtime sockets is undocumented.
- Reactor's catalog rate table rendered empty except Helios.

## 6. Shared serverless vs dedicated deployments: same API shape? How a customer switches

### Takeaway
The dominant pattern is the same API with a different `model` string (Together, Modal, Baseten Model APIs vs dedicated) or a different URL path or host (Baseten environments, deployments; Replicate deployments; Fireworks dedicated streaming host). For realtime specifically:
- Reactor and Baseten treat every realtime session as dedicated GPU time.
- fal routes realtime inputs directly to a runner, bypassing the queue.
- Fireworks and Together offer dedicated realtime only via sales or unstated.

### Cited Findings
**Together**
- "Dedicated model inference uses the same inference APIs as serverless models". Switching means changing `model` to `<project_slug>/<endpoint_name>`. Examples use `/v1/chat/completions`.
- Audio and realtime support on dedicated is not stated. — [Together dedicated endpoints](https://docs.together.ai/docs/dedicated-endpoints)
- The streaming STT docs show a failover example with endpoint-style names (`openai/whisper-large-v3-endpoint1`), described as "Independent deployments of the same model". — [Together streaming STT](https://docs.together.ai/docs/inference/transcription/streaming)

**Modal**
- Dedicated Endpoints use the OpenAI-compatible API on a per-endpoint host (`*.modal.direct`), with `model` set to the dashboard value or `--name`.
- Shared Model APIs are pay-per-token on Modal-managed capacity. The docs page does not state whether the shapes are identical. — [Modal endpoints](https://modal.com/docs/guide/endpoints.md)

**Baseten**
- Shared Model APIs are OpenAI SDK compatible (change base URL, key, model slug). Dedicated Inference is a separate product. — [Baseten Model APIs](https://www.baseten.co/products/model-apis/)
- For dedicated WebSocket models, the URL encodes model id + environment/deployment. Promotion moves new connections to the new deployment while existing ones drain. — [Baseten websockets](https://docs.baseten.co/development/model/websockets)

**Fireworks**
- Serverless streaming ASR is on a shared host. Dedicated streaming endpoints are available by request for "fixed throughput and predictable SLAs". — search summary of [Fireworks streaming API](https://docs.fireworks.ai/api-reference/audio-streaming-transcriptions)
- The voice agent mentions "personalized endpoint". — search summary of [Fireworks voice agents preview](https://docs.fireworks.ai/guides/voice-agents-preview)

**Replicate**
- Deployments are "private, dedicated API endpoints" with min/max instances for warm capacity. — [Replicate deployments](https://replicate.com/docs/topics/deployments)

**DeepInfra**
- Dedicated "Custom LLMs" offer dedicated GPUs, autoscaling and an OpenAI-compatible endpoint, with a deploy API (`deploy-create-llm`, start/stop). These are LLM-only per the index. — [DeepInfra docs index](https://docs.deepinfra.com/llms.txt)

**Reactor**
- Catalog sessions already hold a GPU per session ("dedicated to your session").
- BYO models deploy via Reactor Serve (`reactor init`, `reactor deploy production`, `reactor scale`, `reactor rollback`). Environments choose GPU, instance count and regions. It is invitation-only.
- Deployed models are addressed by account-qualified `modelName` and use the same SDK as catalog models. — [Reactor deploy overview](https://docs.reactor.inc/deploy/overview.md); [Reactor billing](https://docs.reactor.inc/resources/billing.md)

**fal**
- Realtime inputs "bypass the queue and go directly to a runner". Custom or dedicated deployments go through sales. — [fal real-time](https://fal.ai/docs/model-apis/real-time); [fal pricing](https://fal.ai/pricing)

### Inferences
- Precedent strongly favours one protocol for shared and dedicated, with the switch expressed as a model alias (`<org>/<endpoint>`) on the same `wss://.../v1/realtime?model=` URL. Optionally there is a per-deployment host for isolation and regional pinning (Baseten, Modal, Fireworks).
- Realtime sessions are inherently capacity-reserving (one socket pinned to one replica, per Baseten and Reactor), so "shared" realtime means a shared pool with per-session GPU slots rather than request multiplexing. Dedicated then means a reserved pool, billed per GPU-hour or minute.
- Reactor (catalog plus BYO via the same SDK and slug scheme) is the closest analogue to a "catalog of open realtime models + deploy your own" platform. Its token scoping, session states and billing rules are a directly reusable design reference.

### Gaps
- No platform documents moving an active realtime speech workload from shared to dedicated with zero client change. Together's statement covers inference APIs generally, and audio and realtime are unconfirmed.
- Groq has no dedicated self-serve offering in the pages read.
