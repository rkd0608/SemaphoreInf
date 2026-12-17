# Voice and realtime AI playgrounds: UX and mechanics (as of 2026-12-17)

Scope: in-browser playgrounds and test surfaces for speech-to-speech and voice-agent products: OpenAI Realtime, Google AI Studio Live, ElevenLabs Agents, Hume EVI, Vapi, Retell, Ultravox, Deepgram, Cartesia, LiveKit, Pipecat.
Method: official docs, product pages, changelogs and open-source READMEs, read through WebFetch and WebSearch on 2026-12-17. Signed-in dashboards (platform.openai.com/playground/realtime, aistudio.google.com Stream, app.hume.ai, dashboard.vapi.ai) were not opened, so UI labels for those consoles come from docs only. Every unverified item is marked.

## 1. Access: anonymous, signed-in, API key or credits? Free allowance and limits

### Takeaway
None of these products offer a fully anonymous speech-to-speech playground. All require a signed-in account. Two patterns recur:
- The playground is free or unmetered while the API is paid. Ultravox does this explicitly.
- Playground use bills the same as production. Retell does this explicitly.

Free allowances are small and minute-based, for example 30 minutes, and come with a hard concurrency cap such as 5 calls. The only anonymous demos are short TTS previews (Cartesia) and public embedded agents (ElevenLabs widget).

### Cited Findings
- **Ultravox**
  - New accounts get 30 free minutes of call time after signing up at app.ultravox.ai — [Ultravox docs (via search)](https://docs.ultravox.ai/gettingstarted/quickstart/apikeys)
  - Pricing: "First 30 minutes free, $0.05/min after that." Pay-as-you-go has a hard cap of 5 concurrent calls; Pro ($100/mo) has "No hard caps on concurrency" — [Ultravox pricing](https://ultravox.ai/pricing)
  - The call object has a billing status meaning the call "was free because it was initiated on https://app.ultravox.ai", so playground calls are not billed — [Ultravox API reference (via search)](https://docs.ultravox.ai/api-reference/calls/calls-post)
  - A changelog entry calls the console "your web playground and place to manage your account" — [Ultravox changelog (via search)](https://docs.ultravox.ai/changelog/news)
  - A search snippet said the pricing page mentions an Inworld acquisition. My direct fetch of the pricing page did not show that text, so it is UNVERIFIED — [Ultravox pricing](https://ultravox.ai/pricing)
- **Retell**
  - Audio tests in the dashboard "are real calls for billing and limits": they bill per minute, use a concurrency slot, and won't start if there's a payment problem — [Retell: test web](https://docs.retellai.com/test/test-web.md)
  - Per a user forum thread, the trial ends when free credits run out, and a payment method is then required (third-party/community) — [Retell community](https://community.retellai.com/t/getting-out-of-free-trial/324)
- **OpenAI Realtime**
  - The playground sits inside the signed-in platform console. Both open-source demos need the developer's own OpenAI API key in `.env` and run on localhost — [openai-realtime-console](https://github.com/openai/openai-realtime-console)
  - No free-minute allowance was found for the Realtime playground (gap).
- **Google Gemini Live**
  - All Live models (gemini-live-1, gemini-live-duplex-1, gemini-4-live, translate and transcribe variants) are listed as available on "Free and Paid tiers" — [AI Studio Live API docs](https://aistudio.google.com/docs/live-api)
  - Duplex 1 has tiered concurrency caps of 1/10/25/50 and is "not for always-on apps" — [AI Studio Live API docs](https://aistudio.google.com/docs/live-api)
  - The docs link directly into AI Studio's live page with a `model` query parameter for each model — [AI Studio Live API docs](https://aistudio.google.com/docs/live-api)
- **Cartesia**
  - Free plan: $0/month with 20K credits and $1 of prepaid agent usage. Standard TTS costs about 1 credit per character, or roughly 750 to 800 credits per minute of audio — [Cartesia pricing (via search)](https://cartesia.ai/pricing)
  - Anonymous voice-generator demo, limited to 500 characters per preview — [Cartesia voice generator (via search)](https://www.cartesia.ai/voice-generator)
  - Conflict: a third-party Speechify comparison (July 2026) says custom text hits a sign-in wall — [Speechify alternatives](https://speechify.ai/alternatives/cartesia)
- **ElevenLabs**
  - The embeddable widget needs a public agent: "Widgets currently require public agents with authentication disabled." Owners can restrict which hosts may embed it with an allowlist. The end user of the widget is anonymous, and the agent owner pays — [ElevenLabs widget docs](https://elevenlabs.io/docs/agents-platform/customization/widget)
  - The Reception AI product (not the Agents platform) has a 14-day trial with 30 credits, worth about 30 phone minutes or 60 web minutes, and no card needed. This shows that web minutes are priced below phone minutes — [ElevenLabs Reception AI pricing (via search)](https://elevenlabs.io/docs/reception-ai/billing/plans-and-pricing/llms.txt)
- **Deepgram**
  - The playground is at playground.deepgram.com/?endpoint=agent, and the docs promote it for trying the Voice Agent API interactively — [Deepgram Voice Agent docs (via search)](https://developers.deepgram.com/docs/voice-agent.md)
  - The GA announcement (June 2025) lists a "self-serve API Playground for rapid iteration" — [Deepgram blog](https://deepgram.com/learn/voice-agent-api-generally-available)

### Inferences
- The best documented pattern for a host of open models is Ultravox's: the playground is free (or debits a small grant), a call-level `billing_status` field says why a session was free, and there is a small concurrency cap. Retell's choice to bill tests like production adds friction but is simple to account for.
- Pairing a minute grant with a concurrency cap (30 min and 5 concurrent) is the de-facto standard for GPU-backed realtime.
- Web minutes cost less than phone minutes (ElevenLabs Reception AI prices them 2:1), so playground minutes can carry a separate, lower rate.

### Gaps
- I could not verify current free allowances for OpenAI Realtime playground use, Hume EVI, Vapi or the ElevenLabs Agents platform. A search for Vapi and Hume trial terms returned nothing authoritative.
- I found no evidence of any vendor offering anonymous, no-signup speech-to-speech.

## 2. Controls exposed (voice, instructions, turn detection/VAD, temperature, tools, audio formats, interruptions)

### Takeaway
The common control set is:
- **Persistent configuration:** model, voice, system prompt or instructions, and tools.
- **Turn detection:** a mode switch (server VAD, semantic VAD or none/push-to-talk) plus numeric knobs.

The more advanced products separate a saved, versioned config (OpenAI prompts, Hume configs) from per-session overrides. Agent platforms add test-time variables and tool mocks.

### Cited Findings
- **OpenAI Realtime**
  - Saved prompts and versions:
    - Prompts are created, iterated and versioned in the realtime playground.
    - Clients reference a prompt by `prompt.id`, and can pin `version` and pass `variables`.
    - Prompts can carry session settings, including turn detection.
    - "The session configuration takes precedence" over the prompt — [OpenAI developer notes on Realtime](https://developers.openai.com/blog/realtime-api)
  - Voices: "Use the `marin` or `cedar` voices for best assistant voice quality" — [OpenAI developer notes](https://developers.openai.com/blog/realtime-api)
  - Turn detection:
    - `server_vad` (default for speech-to-speech) has the knobs `threshold`, `prefix_padding_ms` and `silence_duration_ms`.
    - `semantic_vad` has `eagerness` set to auto, low or high.
    - `create_response` and `interrupt_response` apply to speech-to-speech only — [OpenAI VAD guide](https://developers.openai.com/api/docs/guides/realtime-vad.md)
  - Defaults are threshold 0.5, prefix padding 300 ms and silence 500 ms, per secondary references — [OpenAI VAD guide (via search)](https://developers.openai.com/api/docs/guides/realtime-vad)
  - `idle_timeout_ms` on `server_vad` — [OpenAI developer notes](https://developers.openai.com/blog/realtime-api)
  - Configuration is applied through the `session.update` event at `session.audio.input.turn_detection` — [OpenAI VAD guide](https://developers.openai.com/api/docs/guides/realtime-vad)
  - The openai-realtime-agents demo UI has:
    - a Scenario dropdown and an Agent dropdown
    - a toggle between "automated voice-activity detection or PTT"
    - controls to mute audio playback and toggle logs
    - a disconnect button — [openai-realtime-agents](https://github.com/openai/openai-realtime-agents)
  - The realtime-console demo shows how to "configure client-side function calling" — [openai-realtime-console](https://github.com/openai/openai-realtime-console)
- **Google Gemini Live**
  - Gemini Live 1 supports "auto or manual VAD" plus barge-in — [AI Studio Live API docs](https://aistudio.google.com/docs/live-api)
  - API-level toggles:
    - affective dialog: `enable_affective_dialog`, v1beta
    - proactive audio: `proactivity.proactive_audio`, lets the model stay silent when input is irrelevant — [Live API capabilities guide (via search)](https://ai.google.dev/gemini-api/docs/live-api/capabilities)
  - Older docs say to "select Stream" in AI Studio to use the Live API — [Live API capabilities (via search)](https://ai.google.dev/gemini-api/docs/live-guide)
- **Hume EVI**
  - Configs are "persistent and version-controlled", while session settings are temporary — [Hume configuration docs (via search)](https://dev.hume.ai/docs/speech-to-speech-evi/configuration)
  - The config wizard walks through template, voice, LLM and system prompt, EVI version, tools and name, then ends in a test step — [Hume configuration docs (via search)](https://dev.hume.ai/docs/speech-to-speech-evi/configuration)
  - In the EVI Playground, a right-hand config panel lets you pick a saved config, change its voice (from saved voices or the Voice Library) and save — [Hume docs (via search)](https://dev.hume.ai/docs/speech-to-speech-evi/configuration/evi-version)
  - Supported versions are EVI 3 and EVI 4-mini. EVI 1 and 2 reached end of support on 2025-08-30 — [Hume EVI version docs (via search)](https://dev.hume.ai/docs/speech-to-speech-evi/configuration/evi-version)
  - Text-to-speech can be tested by starting a call in the playground and sending an "Assistant Message" — [Hume docs (via search)](https://dev.hume.ai/docs/speech-to-speech-evi/configuration)
- **Retell test panel**
  - Audio (web call) and Chat (typed) modes.
  - You choose a starting node, and there is a Current state/node selector to jump between branches.
  - You can set dynamic variables and function mocks. Functions default to `Live` and can be switched to `Mock`; transfer and SMS mocks can be set to Succeeds or Fails.
  - Mock values are "saved in your browser for this agent, not on the agent."
  - Chat tests support:
    - Edit a caller message, which truncates the conversation after it
    - Regenerate with 1 or 10 responses to check consistency
    - Rerun against the current config
    - Debug, which opens the Conductor assistant
  - Source for all Retell items: [Retell test web](https://docs.retellai.com/test/test-web.md)
- **Vapi**
  - Suggested test checklist for a Talk session: give several details in one turn, interrupt mid-speech, ask the agent to slow down, say goodbye to confirm the call ends — [Vapi GPT-Live quickstart](https://docs.vapi.ai/gpt-live/quickstart.md)
- **Deepgram**
  - Prefilled, editable config templates for TTS and Voice Agent.
  - All LLMs from the agent models endpoint are listed in the voice agent playground (changelog 2025-07-22) — [Deepgram changelog](https://developers.deepgram.com/changelog/2025/7/22)
  - Third party: a preset "Member Service Representative" agent — [SaaSFrame](https://www.saasframe.io/examples/deepgram-voice-agent-playground)
- **ElevenLabs widget**
  - Interface modes: Voice only (default), Voice + text, and Chat Mode — [ElevenLabs widget docs](https://elevenlabs.io/docs/agents-platform/customization/widget)
- **LiveKit agents-playground**
  - "A configurable settings panel"; can send video, audio or text to the agent — [LiveKit agents-playground](https://github.com/livekit/agents-playground)

### Inferences
- For a host of open speech-to-speech models, the minimum viable control panel is:
  - model and version
  - voice or speaker prompt
  - system prompt
  - turn detection mode, with threshold, prefix and silence sliders
  - an interruptions toggle
  - push-to-talk vs hands-free
  - temperature, where the model supports it
- A save-as-versioned-config step that the API can reference by ID (OpenAI `prompt.id`, Hume config ID) is the cleanest bridge from playground to production.
- Tool mocks, starting state and variables are agent-platform features (Retell, ElevenLabs). They matter only if Semafore hosts agents, not raw models.

### Gaps
- I could not confirm the exact current control labels in the OpenAI Realtime playground or AI Studio's live page: noise-reduction toggle, transcription model picker, temperature, max tokens, audio format selector. These need a signed-in visual check.
- Audio-format selectors: the realtime-agents README excerpt did not mention a codec selector.

## 3. Live metrics and session artifacts (latency, TTFA, tokens, cost; transcript, event log, recording, download)

### Takeaway
Every product shows a live transcript, and developer-oriented ones also show a raw JSON client/server event log. Latency appears either as a post-call per-component breakdown (Retell) or as a debugging timeline (LiveKit Agent Console). Live cost meters were not found in any official doc. Recordings and transcripts land in call logs/history after the call.

### Cited Findings
- **OpenAI**
  - realtime-console lets you "view the JSON payloads for client and server events using the logging panel in the UI" — [openai-realtime-console](https://github.com/openai/openai-realtime-console)
  - realtime-agents shows the transcript on the left "including tool calls, tool call responses, and agent changes", and on the right an event log "showing both client and server events" — [openai-realtime-agents](https://github.com/openai/openai-realtime-agents)
  - "The Realtime API logs traces to the developer console", recording key events in a session — [OpenAI developer notes](https://developers.openai.com/blog/realtime-api)
- **Retell**
  - The audio test's live transcript shows tool calls, tool results, node transitions and keypad presses. The canvas highlights the current node.
  - Chat tests show "Message details" with the knowledge-base chunks retrieved — [Retell test web](https://docs.retellai.com/test/test-web.md)
  - Latency is measured from when the caller stops speaking to when the agent starts responding. Per call it shows in Call History, and the Get Call API returns a latency object with per-component metrics — [Retell check actual latency (via search)](https://docs.retellai.com/reliability/check-actual-latency)
  - The agent page has an "Estimated Latency" section before launch — [Retell estimated latency (via search)](https://docs.retellai.com/reliability/check-estimated-latency)
  - Community users question whether the estimate matches real calls, for example 3,570–3,750 ms estimates that did not move after switching models — [Retell community (via search)](https://community.retellai.com/t/call-latency-increase/846)
- **Vapi**
  - Call Logs show "The transcript of both sides of the conversation", the recording "if recording is enabled", tool-call messages such as `endCall`, and the ended reason — [Vapi GPT-Live quickstart](https://docs.vapi.ai/gpt-live/quickstart.md)
- **LiveKit Agent Console**
  - A "browser-based realtime debugging tool" to "monitor events and tool execution, analyze timing and performance of models, and interact with participants and agents" — [LiveKit Agent Console (via search)](https://docs.livekit.io/testing/agent-console/)
  - "Observe in Console" joins a live production session as a hidden participant — [LiveKit Agent Console (via search)](https://docs.livekit.io/testing/agent-console/)
  - Launch blog post: [LiveKit blog](https://livekit.com/blog/agent-console-debugging-dashboard)
- **ElevenLabs**
  - Optional feedback modes in the widget: none, during, or after the conversation — [ElevenLabs widget docs](https://elevenlabs.io/docs/agents-platform/customization/widget)
  - "Create test from this conversation" in call history turns a real conversation into a regression test — [ElevenLabs agent testing](https://elevenlabs.io/docs/agents-platform/customization/agent-testing)
- **Retell, transcript reuse**
  - "View in Test Playground" loads a past call, chat or simulation transcript into a chat test so you can continue from there — [Retell test web](https://docs.retellai.com/test/test-web.md)
- **Pipecat**
  - The voice-ui-kit console is a "Flexible, modular console UI to test and benchmark your Pipecat apps" — [pipecat-ai/voice-ui-kit](https://github.com/pipecat-ai/voice-ui-kit)

### Inferences
- Worth copying for Semafore:
  - a two-pane layout with transcript (including tool calls) and a raw event log
  - per-turn latency measured as end-of-user-speech to first agent audio, split by stage where possible
  - post-session artifacts: transcript, recording if enabled, ended reason
  - a "turn this session into a test" button
- Semafore's per-second GPU metering could power a live cost counter. None of the reviewed products documents one, so it would be a differentiator. This is my inference; I found no vendor evidence either way.

### Gaps
- No official doc found showing time-to-first-audio or token/cost counters live inside the OpenAI or Google playgrounds.
- Recording download formats were not documented in the pages read.

## 4. "View code", SDK export and handoff to the API

### Takeaway
The strongest handoff patterns are:
- a saved, versioned config referenced by ID from code (OpenAI prompt IDs, Hume configs, Retell/Vapi/ElevenLabs agent IDs)
- open-source reference apps that mirror the playground (OpenAI's console and agents repos, LiveKit agents-playground, Pipecat voice-ui-kit)
- deep links from docs into the playground with the model preselected (Google)

All of them steer browser clients to short-lived tokens minted by a backend.

### Cited Findings
- **OpenAI**
  - Prompt created in the playground and referenced in code as `prompt: { id, version, variables }` — [OpenAI developer notes](https://developers.openai.com/blog/realtime-api)
  - The agents demo has a Next.js route `/api/session` that requests a session and "Returns ephemeral token (JSON)". The browser then does an SDP offer/answer and opens a DataChannel named "oai-events" — [openai-realtime-agents](https://github.com/openai/openai-realtime-agents)
  - Agents are defined with `RealtimeAgent` from `@openai/agents/realtime`. Handoffs trigger `session.update` with new instructions and tools — [openai-realtime-agents](https://github.com/openai/openai-realtime-agents)
- **Google**
  - Recommends client-to-server connections using "short-lived ephemeral tokens minted by your backend"; docs link into AI Studio's live page with a `model` query param — [AI Studio Live API docs](https://aistudio.google.com/docs/live-api)
- **Ultravox**
  - Calls are created by POST /calls "from a server to prevent accidentally leaking your API key on the client" — [Ultravox docs (via search)](https://docs.ultravox.ai/gettingstarted/quickstart/apikeys)
- **Deepgram**
  - Production uses one WebSocket, `wss://agent.deepgram.com/v1/agent/converse`, authenticated with an API key — [Deepgram voice agent docs (via search)](https://developers.deepgram.com/docs/voice-agent.md)
- **LiveKit**
  - The development token server lets you "generate development tokens for frontend apps without running a backend", for development and testing only, and is enabled in project Settings — [LiveKit Sandbox page](https://docs.livekit.io/deploy/admin/sandbox.md)
  - Recommended start: `lk agent init my-agent --template agent-starter-python` — [LiveKit docs (via search)](https://docs.livekit.io/deploy/admin/sandbox/)

### Inferences
- Semafore's playground should:
  - save a named, versioned "session preset" that the API accepts by ID
  - show a copy-able snippet (curl, JS, Python) that mints a short-lived client token server-side and connects
  - link to an open-source starter repo that reproduces the playground UI

### Gaps
- I could not verify whether the OpenAI Realtime playground or AI Studio Stream currently has a literal "View code / Get code" button. Search results did not confirm it for OpenAI. AI Studio's "Get code" exists for text prompts in my training knowledge, but this is UNVERIFIED for Live.

## 5. Sharing links, embedding widgets, phone-number test calls, mobile

### Takeaway
Agent platforms (ElevenLabs, Vapi, Retell) treat sharing and embedding as first-class. Model playgrounds (OpenAI, Google, Deepgram) generally do not offer shareable sessions. Phone tests are separate from browser tests because some features, such as transfers and SMS, only work over telephony. Open-source playgrounds are weak on mobile.

### Cited Findings
- **ElevenLabs**
  - Embedding: the `<elevenlabs-convai agent-id=...>` element plus the `@elevenlabs/convai-widget-embed` script. A `signed-url` attribute is the authenticated alternative.
  - The shareable link is a public landing page that can be customised with a description.
  - Avatar: an orb with two gradient colours, or a custom image.
  - Terms consent: terms are shown in a modal before the call, and a localStorage key (e.g. "terms_accepted") stops returning users from being asked again.
  - Source for all ElevenLabs items: [ElevenLabs widget docs](https://elevenlabs.io/docs/agents-platform/customization/widget)
- **Retell**
  - Phone-only features: transfers to a phone number fail in audio tests ("Call transfers are not supported during an Audio test"), and SMS fails. Voicemail and IVR detection can be tested by playing a recording into the mic — [Retell test web](https://docs.retellai.com/test/test-web.md)
- **Vapi**
  - Talk starts "a web call without a phone number" — [Vapi docs (via search)](https://docs.vapi.ai/quickstart/dashboard)
  - Reliability complaints in support threads: Talk calls ending immediately with no audio — [Vapi support](https://support.vapi.ai/t/33821788/web-call-from-the-dashboard-talk-button-connects-but-ends-im)
- **LiveKit**
  - The agents-playground README lists known issues: "layout can break on smaller screens" and mobile sizes are not supported — [LiveKit agents-playground](https://github.com/livekit/agents-playground)
  - A URL-hash feature for sharing settings, not sessions (third-party index; UNVERIFIED) — [Algolia docsearch](https://docsearch.algolia.com/mcp/docs/repo/livekit/agents-playground)
  - Agent Console "share agent debugging links" — [LiveKit Sandbox page](https://docs.livekit.io/deploy/admin/sandbox.md)
  - LiveKit Sandbox (hosted starter apps) "is no longer available in LiveKit Cloud" — [LiveKit Sandbox page](https://docs.livekit.io/deploy/admin/sandbox.md)

### Inferences
- A public share link for a saved preset, with a consent modal and per-share minute caps charged to the owner, follows the ElevenLabs model and suits marketing demos of hosted models.
- LiveKit retiring Sandbox suggests hosted per-user mini-apps are costly to maintain. A shared, unified console has proven more durable.

### Gaps
- No evidence that the OpenAI, Google, Hume or Deepgram playgrounds offer share links or phone-number test calls (not documented in pages read).
- The mobile behaviour of the commercial consoles is undocumented.

## 6. Side-by-side comparison of models or voices

### Takeaway
I found no documented side-by-side, simultaneous speech-to-speech comparison in any of these playgrounds. Comparison happens sequentially: switching model or voice from a dropdown, rerunning a chat test, or regenerating N responses.

### Cited Findings
- Retell's "Regenerate" with 1 or 10 responses checks consistency, and "Rerun" replays the same messages against the current config — [Retell test web](https://docs.retellai.com/test/test-web.md)
- Deepgram lists all supported LLMs in the voice agent playground for switching — [Deepgram changelog](https://developers.deepgram.com/changelog/2025/7/22)
- Hume lets you swap the voice or EVI version on a config and save — [Hume docs (via search)](https://dev.hume.ai/docs/speech-to-speech-evi/configuration/evi-version)
- Cartesia's marketing cites "Ranked #1 in Speech Arena" from Artificial Analysis. Blind A/B comparison lives in third-party arenas, not in vendor playgrounds — [Cartesia voice generator (via search)](https://www.cartesia.ai/voice-generator)

### Inferences
- Comparing open models is a natural feature for a multi-model host, and nobody in this set offers it. Two realistic approaches:
  - **A/B on the same recorded input:** replay one user utterance through two models and play both responses.
  - **Quick switching:** start a second session with the same preset on another model, and compare per-turn latency.
- Live duplex with two models at once is impractical because of echo and turn-taking.

### Gaps
- I could not confirm whether the OpenAI or Google playgrounds offer any compare mode today.

## 7. Labelling of beta or preview models

### Takeaway
Labelling is mostly done through the model name and docs tables ("preview" in the ID, "v1beta", "Stable (GA)"). Explicit caveats go into the docs, such as concurrency caps and "not for always-on apps". Deprecated versions get end-of-support dates.

### Cited Findings
- **Google**
  - Model table states status per model: `gemini-live-1` "Stable (GA)"; `gemini-live-duplex-1` "Released on `v1beta`" with 1/10/25/50 concurrency caps and "not for always-on apps" — [AI Studio Live API docs](https://aistudio.google.com/docs/live-api)
  - Affective dialog and proactive audio are flagged as "requires v1beta" — [Live API capabilities (via search)](https://ai.google.dev/gemini-api/docs/live-api/capabilities)
- **OpenAI**
  - `gpt-realtime` is on the GA interface, and `gpt-4o-realtime-preview-2025-06-03` is called a beta model.
  - The beta interface "will eventually be deprecated", so users are told to migrate — [OpenAI developer notes](https://developers.openai.com/blog/realtime-api)
- **Hume**
  - EVI 1 and 2 reached end of support on 2025-08-30 — [Hume EVI version (via search)](https://dev.hume.ai/docs/speech-to-speech-evi/configuration/evi-version)
- **LiveKit**
  - The playground README itself says "currently work in progress" and that some features are "under tested" — [LiveKit agents-playground](https://github.com/livekit/agents-playground)

### Inferences
- Semafore could show a status badge on each model card and in the playground model picker (Preview, GA, Deprecated with a date), plus that tier's concurrency caps and licence limits. This matches the internal decision that NC-licensed models are playground-only.

### Gaps
- I did not see how preview badges render inside the OpenAI or AI Studio UIs (docs only).

## 8. Browser transport, mic and permissions UX, echo cancellation, push-to-talk vs hands-free

### Takeaway
WebRTC is the dominant browser transport:
- OpenAI recommends it, and calls WebSocket "not recommended in browsers".
- LiveKit, Pipecat (Daily or SmallWebRTC) and Google's newer Live Interactions API use it.

WebSocket is used by Deepgram and by Google's older `BidiGenerateContent`. Mic UX is the browser's own permission prompt on pressing Talk or Run. Push-to-talk vs VAD is offered as a toggle in developer demos. Echo cancellation was not documented in any source read.

### Cited Findings
- **OpenAI**
  - realtime-console uses WebRTC and sends events "over the WebRTC data channel". The earlier WebSocket version is linked, with a note that it was "not recommended in browsers" — [openai-realtime-console](https://github.com/openai/openai-realtime-console)
  - Clients can connect "directly to the API server via WebRTC or SIP", with a server-side "sideband control channel" for tools and business logic — [OpenAI developer notes](https://developers.openai.com/blog/realtime-api)
  - The agents demo toggles between automated VAD and PTT — [openai-realtime-agents](https://github.com/openai/openai-realtime-agents)
  - When turn detection is null, the client commits audio turns manually with `input_audio_buffer.commit` — [OpenAI VAD guide](https://developers.openai.com/api/docs/guides/realtime-vad.md)
- **Google**
  - Live Interactions API: WebRTC and WebSocket, with WebRTC recommended for Duplex 1. Legacy `BidiGenerateContent`: WebSocket only — [AI Studio Live API docs](https://aistudio.google.com/docs/live-api)
- **Deepgram**
  - A single WebSocket, `wss://agent.deepgram.com/v1/agent/converse` — [Deepgram voice agent (via search)](https://developers.deepgram.com/docs/voice-agent.md)
- **LiveKit**
  - The playground works over "LiveKit WebRTC sessions" with audio, video and data — [LiveKit agents-playground](https://github.com/livekit/agents-playground)
- **Pipecat**
  - Transport packages are `@pipecat-ai/daily-transport` and `@pipecat-ai/small-webrtc-transport`; the console example sets `transportType="smallwebrtc"` — [pipecat voice-ui-kit](https://github.com/pipecat-ai/voice-ui-kit)
- **Mic permissions**
  - Vapi: "Allow microphone access" when pressing Talk — [Vapi GPT-Live quickstart](https://docs.vapi.ai/gpt-live/quickstart.md)
  - Retell: allow mic access after Run test — [Retell test web (via search)](https://docs.retellai.com/test/test-web)
- **Interruption testing**
  - Vapi's checklist includes interrupting mid-speech — [Vapi GPT-Live quickstart](https://docs.vapi.ai/gpt-live/quickstart.md)
  - Retell's audio test is described as letting you "hear the real voice, latency, and interruptions" — [Retell test web](https://docs.retellai.com/test/test-web.md)

### Inferences
- For Semafore's playground:
  - **Transport:** WebRTC by default, using a short-lived token from the console backend. A WebSocket fallback is for API parity only.
  - **Turn-taking:** hands-free VAD by default, with a push-to-talk toggle for noisy rooms and for debugging turn detection.
  - **Audio:** browser `echoCancellation`, `noiseSuppression` and `autoGainControl` on by default, with a headphones hint. This is standard WebRTC practice, not sourced from these vendors.

### Gaps
- None of the pages read documented echo-cancellation settings, device pickers, or what happens when mic permission is denied, in any vendor's playground.
- I did not verify whether the OpenAI Realtime playground itself uses WebRTC or WebSocket internally (its demos use WebRTC).
