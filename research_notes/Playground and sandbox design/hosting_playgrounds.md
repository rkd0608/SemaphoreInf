# How hosting and inference platforms present "try this model" playgrounds and model pages (as of 2026-12-17)

Scope: fal.ai, Replicate, Hugging Face (Spaces/ZeroGPU, Inference Providers widgets), Together AI, Fireworks, Baseten, Modal, Reactor, plus "test my own deployed endpoint" consoles (Runpod, Baseten). All claims cite fetched pages; where a fetch could not confirm a UI detail it is listed under Gaps. Pages were read through a summarising fetcher, so exact button labels are as reported by that fetch.

## 1. Access model: anonymous vs signed-in, free runs, quotas, queueing and cold-start messaging

### Takeaway
The leading pattern is a small anonymous free allowance (fal Sandbox: 6 free generations/day; HF ZeroGPU: 2 GPU-minutes/day unauthenticated), then sign-in for more, then prepaid credits. Per-model pages generally require sign-in to run (fal "Sign in to run"; Replicate Playground "sign in before you can begin"). Cold-start is explained in docs more than in the UI, except in dashboard testers (Runpod notes first run is slow).

### Cited Findings
- fal model page run button reads "Sign in to run", with a secondary link to try similar models free in Sandbox — [fal flux/dev](https://fal.ai/models/fal-ai/flux/dev)
- fal Sandbox offers "6 free generations today" without an account; shows per-run cost and total cost — [fal Sandbox](https://fal.ai/sandbox)
- HF ZeroGPU daily GPU quota tiers: unauthenticated 2 min (low priority), free account 5 min (medium), PRO 40 min (highest, extensible), Team 40 min, Enterprise 60 min; quota resets 24h after first use; remaining quota affects queue priority — [HF ZeroGPU docs](https://huggingface.co/docs/hub/en/spaces-zerogpu)
- ZeroGPU: beyond quota, PRO/Team/Enterprise pay prepaid credits at $1 per 10 minutes GPU time; `xlarge` GPU consumes 2x quota and "usually means higher queuing probability"; shorter declared `duration` improves queue priority for visitors — [HF ZeroGPU docs](https://huggingface.co/docs/hub/en/spaces-zerogpu)
- ZeroGPU hosting limits: free accounts (verified email, >30 days old) up to 2 ZeroGPU Spaces, PRO 10, orgs 50; hardware is RTX Pro 6000 Blackwell (half = 48GB default, full = 96GB) — [HF ZeroGPU docs](https://huggingface.co/docs/hub/en/spaces-zerogpu)
- HF Inference Providers (powering model-card widgets and the HF Playground): free users get no monthly credits and must buy credits; PRO gets $2/month; Team/Enterprise $2/seat; widget usage counts toward credits; HF passes through provider prices with no markup — [HF Inference Providers pricing](https://huggingface.co/docs/inference-providers/en/pricing); [Hub integration](https://huggingface.co/docs/inference-providers/en/hub-integration)
- Replicate Playground says you must sign in before you can begin — [replicate.com/playground](https://replicate.com/playground) (via search summary)
- Replicate docs explain warm vs cold models: cold large models can take several minutes; popular models are rarely cold; billing only counts time the prediction actually runs — [Replicate: run a model](https://replicate.com/docs/topics/models/run-a-model)
- Runpod endpoint tester warns that on first execution workers need to initialise, which may take a moment — [Runpod serverless quickstart](https://docs.runpod.io/serverless/quickstart) (via search summary)
- fal realtime: persistent connection keeps the runner warm after first connect, but first connection can still cold-start; realtime bypasses the queue — [fal real-time docs](https://fal.ai/docs/model-apis/real-time)

### Inferences
- A tiered allowance (anonymous small daily cap -> signed-in larger cap -> paid credits) is the de-facto norm; tying queue priority to tier (HF) is a cheap way to protect paying users on shared GPUs.
- For Semafore realtime models a "GPU-seconds per day" quota (like ZeroGPU) maps better than "N generations", since sessions are time-based.

### Gaps
- Could not confirm whether Replicate gives any free runs today, or the exact cold-boot UI text on a Replicate model page.
- Could not confirm whether HF model-card widgets work anonymously (docs imply credits, i.e. sign-in).
- No source found for fal's per-account rate limits in the playground.

## 2. Model page structure: inputs, outputs, examples, README, licence, pricing, latency, preview/beta labels

### Takeaway
fal and Replicate converge on a tabbed model page: Playground | API | Examples | README (fal adds MCP and a Schema/AsyncAPI link). Labels near the title carry commercial-use/research-only and capability badges. fal shows exact pricing text inline; Replicate's page did not show price in the fetch. HF widgets add Providers and Metrics (price/speed/uptime) tabs.

### Cited Findings
- fal flux/dev: tabs Playground, API, Examples, MCP, plus Schema link and "Open in Sandbox"; badges "Inference", "Commercial use", "Streaming"; pricing text "Your request will cost $0.025 per megapixel" and rounding note; prompt pre-filled with an example; Result panel with Preview/JSON views; related models grid — [fal flux/dev](https://fal.ai/models/fal-ai/flux/dev)
- fal realtime world model page (lingbot-world-2/start-session): tabs Playground, API, MCP with Schema and AsyncAPI links; "Research only" badge; no pricing shown; API doc sections: calling the API (install, server proxy, realtime via WebRTC), Authentication, Schema (media, client messages, server messages) — [fal lingbot-world-2 API](https://fal.ai/models/fal-ai/lingbot-world-2/start-session/api)
- Replicate flux-schnell: tabs Playground, API, Examples, README; README states licence (apache-2.0, commercial use OK); no run count, price or hardware seen in the fetch — [Replicate flux-schnell](https://replicate.com/black-forest-labs/flux-schnell)
- Replicate: every model has a playground page generated as a web form from the model's inputs — [Replicate: run a model](https://replicate.com/docs/topics/models/run-a-model)
- HF model-page widget: chat with the model, compare providers serving it in a Providers tab, see best price, speed and uptime in a Metrics tab — [HF Hub integration](https://huggingface.co/docs/inference-providers/en/hub-integration)
- HF model search can filter by inference provider (e.g. `?inference_provider=fireworks-ai`) — [HF Hub integration](https://huggingface.co/docs/inference-providers/en/hub-integration)
- Baseten Model Library: search, category filters (Model APIs, Partner Model, LLM, Transcription, TTS, Embedding) and ~50 publisher filters; cards carry "Model API" / "Partner Model" type labels, category tag, publisher; only action "View model"; no prices on the list — [Baseten library](https://www.baseten.co/library/)
- Together model library lets users compare two models on price, context length, benchmarks and features — [together.ai/compare](https://www.together.ai/compare) (via search summary)

### Inferences
- A machine-readable schema drives both the auto-generated form (Replicate, Gradio) and the API docs; fal adds AsyncAPI for message-based realtime models. Semafore should publish one schema per model (HTTP: OpenAPI; realtime: AsyncAPI-style message catalogue) and generate form, docs and snippets from it.
- Licence badges ("Commercial use" vs "Research only") are first-class on fal, which matches Semafore's need to mark NC-licence models as playground-only.

### Gaps
- No platform page found showing per-model latency/benchmark numbers in the playground itself (HF Metrics tab shows speed/uptime per provider; Together compare shows benchmarks).
- Did not confirm a "preview"/"beta" label convention on model pages; Replicate labelled its Playground product "beta" ([changelog](https://replicate.com/changelog/2024-10-10-playground-beta)).

## 3. Code export: snippets mirroring playground settings, API-key handoff

### Takeaway
Every platform pairs the try-out with an API tab of snippets; the strongest pattern is generating code from the current inputs (Replicate Playground "get code", Gradio "API Recorder"). Key handoff is "Sign in to create an API key" inline on the page (fal).

### Cited Findings
- Gradio/Spaces "Use via API" page is auto-generated from function signatures, with Python and JS client snippets including example inputs; the "API Recorder" records UI interactions and generates code that reproduces them; also lists MCP tools — [Gradio: view API page](https://www.gradio.app/guides/view-api-page)
- Replicate Playground beta: get code for generating images with Replicate; compare models/prompts/settings side by side; image grids; scrapbook and bulk export — [Replicate changelog 2024-10-10](https://replicate.com/changelog/2024-10-10-playground-beta) (dated 2024; current scope unverified)
- fal realtime page shows install commands for npm/yarn/pnpm/bun, JS examples, a Next.js proxy route, and a "Sign in to create an API key" link — [fal lingbot-world-2 API](https://fal.ai/models/fal-ai/lingbot-world-2/start-session/api)
- fal flux/dev README shows npm and pip install plus `fal.subscribe` / `fal.stream` JS examples; each model also has an MCP tab — [fal flux/dev](https://fal.ai/models/fal-ai/flux/dev)
- Together: create key on the project API keys page; keys shown only once — [Together quickstart](https://docs.together.ai/docs/quickstart.md) (via search summary)
- Baseten Model APIs are called with OpenAI/Anthropic SDKs, cURL or `baseten model-api predict` — [Baseten Model APIs](https://docs.baseten.co/development/model-apis/overview)

### Inferences
- "Copy code for this exact run" (with the key placeholder or a freshly minted key) is the standard bridge from try-out to API. MCP tabs are now a third export target next to curl/Python/JS.

### Gaps
- Could not confirm whether fal's/Replicate's per-model API tab snippets update live from the playground form state.

## 4. Run history, sharing, permalinks, embedding

### Takeaway
Replicate predictions are private by default with a Share button to make them public; fal Sandbox shows a list of past runs with request IDs, timings and costs. Embedding is native only for HF Spaces (Gradio).

### Cited Findings
- Replicate: "only you can see the predictions that you create"; Share button makes a prediction public — [Replicate: share a prediction](https://replicate.com/docs/topics/predictions/share-a-prediction)
- fal Sandbox lists earlier runs with request IDs, timings, and costs — [fal Sandbox](https://fal.ai/sandbox)
- fal: WebSocket endpoints are monitored through the Logs page in the dashboard — [fal WebSockets docs](https://fal.ai/docs/documentation/model-apis/inference/websockets) (via search summary)
- Modal CLI: `modal function calls` shows recent inputs; `modal function logs` streams logs; `modal dashboard` opens the web dashboard — [Modal CLI function](https://modal.com/docs/cli/latest/function); [Modal observability](https://modal.com/docs/guide/programmatic-observability)

### Gaps
- Replicate dashboard run-history page structure and permalink format not confirmed by a fetched page.
- No source confirmed iframe/embed support on fal or Replicate.

## 5. Side-by-side comparison

### Cited Findings
- fal Sandbox: pick multiple models (e.g. 3), same prompt, outputs as tiles with model name, generation time and cost — [fal Sandbox](https://fal.ai/sandbox)
- Replicate Playground: compare models, prompts and settings side by side with image grids — [Replicate changelog](https://replicate.com/changelog/2024-10-10-playground-beta)
- HF widget Providers tab compares providers serving the same model — [HF Hub integration](https://huggingface.co/docs/inference-providers/en/hub-integration)
- Fireworks: model playground lets you compare how outputs change with different parameters — [Fireworks onboarding](https://docs.fireworks.ai/getting-started/onboarding) (via search summary; direct fetch did not show playground text)
- Together: catalogue comparison of two models (price, context, benchmarks) — [together.ai/compare](https://www.together.ai/compare)

### Inferences
- Comparison with visible time and cost per tile (fal) is a strong pattern for showing Semafore's tuned-engine latency advantage next to a baseline.

### Gaps
- No platform found offering side-by-side comparison for realtime/streaming sessions.

## 6. Path from playground to dedicated deployment / fine-tune / private endpoint

### Takeaway
Two shapes: (a) catalogue model -> "deploy" to your workspace (Baseten library, Together/Fireworks dedicated), then test in a built-in playground on the deployment; (b) per-token/serverless API with the same `model` parameter, switching to dedicated by changing the model ID (Together). Billing switches from per-use to per GPU-minute/second.

### Cited Findings
- Baseten: library models deploy "in a couple of clicks" directly to instances in your workspace, with sample inputs you can call right away from the model overview page — [Baseten library docs](https://docs.baseten.co/deploy/library); [Baseten changelog](https://www.baseten.co/resources/changelog/deploy-foundation-models-in-two-clicks-with-restocked-model-library/) (via search summary)
- Baseten Model APIs vs dedicated: choose dedicated for models not in Model APIs, dedicated GPUs, or control over hardware/scaling — [Baseten Model APIs](https://docs.baseten.co/development/model-apis/overview)
- Together: uploaded/fine-tuned model detail page -> "Create dedicated endpoint" -> pick hardware and scaling -> once STARTED, call from playground or API; v2 creates endpoints from an Endpoints page; console, API or CLI; billed per minute by hardware while running — [Together dedicated quickstart](https://docs.together.ai/docs/dedicated-endpoints/quickstart); [Together fine-tune deployment](https://docs.together.ai/docs/fine-tuning/deployment.md) (via search summary)
- Together: three modes (serverless per token, provisioned throughput with SLA, dedicated per minute); switching modes means changing only the `model` parameter — [Together inference overview](https://docs.together.ai/docs/inference-web-interface)
- Fireworks: serverless billed per token; on-demand deployments are dedicated GPUs billed per GPU-second including idle replicas; created via `firectl create deployment`, SDK, or the dashboard deployment page; states READY/UPDATING/FAILED and a derived "Inactive" label — [Fireworks on-demand deployments](https://docs.fireworks.ai/guides/ondemand-deployments) (via search summary)

### Inferences
- Keeping one API shape across shared and dedicated (Together's "only the model ID changes") minimises friction; Semafore's model page should have a "Deploy dedicated" action that produces an endpoint callable with the same snippet.

### Gaps
- Could not confirm a one-click "Deploy" button on public model pages for Together v2 or Fireworks.

## 7. Realtime/streaming models in the UI

### Takeaway
fal is the only general host found that documents realtime model pages with a playground plus a message-schema API tab; but its generic WebSocket endpoints are not testable in the playground. Reactor exposes per-model browser demos (e.g. reactor.inc/lingbot-world-2 with WASD controls) and an SDK with server-minted short-lived tokens.

### Cited Findings
- fal: each supported realtime model has a playground and full input schema on its model page; WebRTC video models use WebSocket only for signalling — [fal real-time docs](https://fal.ai/docs/model-apis/real-time)
- fal: "WebSocket endpoints are not currently testable on the fal Playground" (monitor via Logs) — [fal WebSockets docs](https://fal.ai/docs/documentation/model-apis/inference/websockets) (via search summary)
- fal browser auth: proxy URL or token provider minting short-lived tokens restricted to specific apps, auto-refresh via `tokenExpirationSeconds` — [fal real-time docs](https://fal.ai/docs/model-apis/real-time)
- fal realtime page guidance: wait for first video frame before controls; wait for acks (configured, reset_applied, prompt_applied); session ends on stream_exhausted; message types include configure, keys, prompt, reset, stop, ping — [fal lingbot-world-2 API](https://fal.ai/models/fal-ai/lingbot-world-2/start-session/api)
- Reactor: browser demo "Try it here" at reactor.inc/lingbot-world-2 with WASD controls — [Digg post](https://digg.com/tech/vcttm5e1) (secondary source; unverified directly)
- Reactor: server exchanges `rk_...` API key for a JWT at `api.reactor.inc/tokens`; key never in client code; SDKs for JS, React, Python, C++, Swift, Java, Android; "Reactor Serve" to deploy your own model with local Docker testing — [Reactor docs overview](https://docs.reactor.inc/overview)
- Reactor JS SDK loads a model by name (`modelName: "helios"`) and attaches track `main_video` to a video element — [TanStack AI Reactor adapter](https://tanstack.com/ai/latest/docs/adapters/reactor) (via search summary)
- Reactor homepage claims <50ms network latency, 0 to 10,000 sessions with no warm-up, 99.99% SLA, startup credits — [reactor.inc](https://reactor.inc)

### Inferences
- A realtime playground needs: a session start button with visible state (connecting/warming/live), live media pane, control panel generated from the message schema, ack/event log, a session timer and cost meter, and a server-minted short-lived token so the browser never sees the key.

### Gaps
- No source on how fal or Reactor show per-second cost or session time limits in the realtime playground UI.
- Reactor's own playground/demo pages were not fetched directly.

## 8. Trying a user's own deployed app/endpoint

### Takeaway
Built-in testers exist on Runpod (Requests tab with default payload, Run/Runsync, Streaming checkbox) and Baseten (Playground, formerly "Call Model", with logs and metrics alongside). HF Spaces get an auto API page with an API recorder. Modal removed its Playground and relies on CLI/dashboard logs; fal cannot test WebSocket endpoints in its playground.

### Cited Findings
- Runpod: Serverless -> endpoint -> Requests tab; default test request preloaded on the left (JSON with `input`); edit and click Run; dropdown offers Run/Runsync; Streaming checkbox — [Runpod quickstart](https://docs.runpod.io/serverless/quickstart); [Runpod hello world blog](https://www.runpod.io/blog/runpod-serverless-hello-world) (via search summary)
- Baseten Playground (2024-08-20): rebranded "Call Model" dialog, opened from within a model, interact with deployments while viewing logs and metrics — [Baseten changelog](https://baseten.co/changelog/model-playground)
- Gradio API page + API Recorder for any Space — [Gradio guide](https://www.gradio.app/guides/view-api-page)
- Modal removed the Modal Playground; points to guide and examples — [Modal blog](https://modal.com/blog/playground) (via search summary)
- fal: WebSocket endpoints not testable in playground — [fal WebSockets docs](https://fal.ai/docs/documentation/model-apis/inference/websockets)

### Inferences
- A realtime-capable tester for users' own apps (WebSocket/WebRTC) appears to be an unfilled gap among general hosts; Semafore could differentiate by reusing its model playground for customer apps when they declare a schema.

### Gaps
- Modal dashboard's current app page (any in-browser invoke) not confirmed from official docs.
- Fireworks and Together "test my deployment" UI beyond "call from playground" not detailed.
