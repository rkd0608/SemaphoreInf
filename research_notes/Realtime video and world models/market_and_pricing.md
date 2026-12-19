# Market and pricing: hosted realtime video generation, live video-to-video, realtime avatars and interactive world models (as of 2026-12-18)

All prices were fetched on 2026-12-18 unless a different date is given. "Secondary" means a third-party aggregator or blog, not the vendor's own page. Per-minute normalisation is mine: $/sec × 60. Resolution and FPS are given only where the source states them.

## 1. Which providers host open realtime/streaming video or world models, and how are they priced?

### Takeaway
fal and Reactor are the two real hosts of *realtime session* video and world models, open or not. fal has a short list of WebSocket, WebRTC and "session" endpoints, priced per second. Reactor bills per wall-clock session minute while a GPU is held, which is the same unit Semafore uses, and lists about 30 models. Replicate, Together, Baseten, RunPod public endpoints, WaveSpeed and similar hosts sell open video models (LTX, Wan and others) mainly as batch per-clip or per-second-of-output APIs. I found no public realtime streaming endpoint on any of them. Daydream (Livepeer), once the realtime StreamDiffusion host, now markets itself as a music and sound-effects generator.

### Cited Findings
**fal.ai (realtime surface)**
- fal's realtime docs list three kinds of realtime endpoint. (1) WebSocket models at `wss://fal.run/<model-id>`: FLUX.2 [klein] Realtime (image edit), Bria VRMBG 3.0 Realtime (live video background removal), Grok Voice, and two Kotoba speech models. (2) WebRTC video models, where the WebSocket only does signalling and video then flows over WebRTC "between the browser and the model provider": Decart Lucy 2.6, Lucy 2.5 and Lucy 2.1 VTON. (3) "Realtime session models": Krea 3 Realtime, MiniMax H3 Max Reference Director, Lingbot World 2 and Abot World 0. Only models with an explicit realtime endpoint work with the realtime client — [fal docs: Real-Time Inference](https://fal.ai/docs/documentation/model-apis/inference/real-time)
- The same docs say the first realtime connection "can still have a cold start if no runner is available", and that the runner stays warm for the rest of the connection. Developers can serve their own realtime models through fal "Realtime Endpoints" (WebSocket) or "fal WMA" (WebRTC) — [fal docs](https://fal.ai/docs/documentation/model-apis/inference/real-time)
- Lingbot World 2 (open, Robbyant/Ant) on fal: "Sessions cost $0.00125 per second of video generated", which is **$0.075/min**. The page offers movement and camera controls — [fal model page](https://fal.ai/models/robbyant/lingbot-world-2)
- Abot World 0 (Alibaba) on fal is also **$0.00125/s ($0.075/min)** — [fal model page](https://fal.ai/models/alibaba/abot-world-0)
- Decart Lucy 2.5 on fal: fal's landing page says "$0.04 per second of video on fal" — [fal.ai/lucy-2.5](https://fal.ai/lucy-2.5). Search snippets from fal's Lucy Realtime 2 page say "$0.02 per second with no minimums" — [fal.ai/lucy-2](https://fal.ai/lucy-2). **Conflict, probably realtime ($0.02/s = $1.20/min) versus async ($0.04/s = $2.40/min)**, which matches Decart's own split (see section 2). Unverified on the fal page itself.
- fal's Krea 3 Realtime model URL now redirects to the Krea 3 image-editing landing page. Krea 3 is priced at $0.025 per megapixel and makes still images only ("Krea 3 makes still images"), so I found no current per-second price for a Krea realtime *video* endpoint — [fal Krea 3](https://fal.ai/krea-3)
- LTX ships open-weight LTX-2.5 on fal on day 0 as clip APIs (for example `lightricks/ltx-2.5/text-to-video/fast`), under the LTX-2.x Community License — [LTX blog](https://ltx.io/blog/ltx-2-5-fal-api)

**Reactor (reactor.inc), the closest analogue to Semafore**
- Billing is pay-as-you-go and metered "per second of wall-clock time while it holds a GPU, even when you send no commands and receive no media". The meter starts at state `ready`, not during `connecting` or `waiting`, and recoverable disconnects keep billing. There is no subscription, minimum or seat fee. Prepaid balance: purchases from $1 to $1,000, purchased funds expire after 365 days, the free balance after 90 days — [Reactor billing docs](https://docs.reactor.inc/resources/billing)
- Reactor per-minute prices (USD/min) for open or open-ish models: LingBot World 2 $0.420; LingBot $0.300; ABot World Halo $0.300; EdenLive $0.102; Helios $0.102; LongLive 2 $0.102; SANA-Streaming (realtime video editing) $0.102; X2 / XMAX X2.1 (realtime video-to-video) $0.102; LTX-Avatar (`reactor/ltx2`) $1.800; Cosmos3 Nano Sim $0.102; robotics policies (DROID/YAM) $0.030–$0.204 — [Reactor billing docs](https://docs.reactor.inc/resources/billing)
- Reactor per-minute prices for proprietary or partner models: **Genie 4 $6.000/min**; MiniMax FastH3 $2.100; MiniMax FastH3 Omni $1.500; H3 Reference Turbo Realtime $2.100; PixVerse R2 Director and R2 Persona $2.142; Happy Oyster $1.668; Visko Orbis-Dynamic $1.254 and Orbis-Stable $0.582; Pika H3 Flex $0.540; Vidu S2-Editing and S2-Avatar $0.420 — [Reactor billing docs](https://docs.reactor.inc/resources/billing)
- Reactor partnered with LTX to host LTX's "newest open world video model — realtime, high-resolution, with native synchronized audio" on day zero (search snippet from reactor.inc; not opened) — [reactor.inc](https://www.reactor.inc/)

**Daydream / Livepeer**
- daydream.live now sells music and sound-effect generation ("5¢ a song"; a video soundtrack costs $0.30–$0.35). Its docs path `/scope/introduction` now shows a "Music Generation API" — [daydream.live pricing](https://daydream.live/pricing), [Daydream docs](https://docs.daydream.live/scope/introduction). I found no current realtime video-to-video API price from Daydream.

**Replicate / Together / Baseten / Modal / RunPod / WaveSpeed / Hugging Face**
- Replicate publishes per-second hardware prices (H100 $5.49/h, H200 $5.49/h, L40S $3.51/h, A100-80GB $5.04/h) for running models — [Replicate pricing](https://replicate.com/pricing) (via Firecrawl provider data, 2026-12-18). I found no Replicate realtime or streaming video endpoint.
- WaveSpeed hosts open models such as LTX-2 Fast image-to-video and text-to-video and InfiniteTalk as per-request APIs — [WaveSpeed docs](https://wavespeed.ai/docs/docs-api/wavespeed-ai/infinitetalk-multi)
- Modal publishes a WebRTC real-time streaming example (YOLO object detection), not a hosted realtime video product — [Modal docs](https://modal.com/docs/examples/webrtc_yolo)
- RunPod lists "Model APIs (public endpoints)" as a product line on its pricing page — [RunPod pricing](https://www.runpod.io/pricing). I did not find a realtime video model among them (not checked endpoint by endpoint).
- Baseten has a blog post titled "Real-time video generation inference on Baseten" about a video runtime for Wan 2.2, and Together says video generation is "new to Together AI… models that create 4-30 second videos". Both come from search snippets only; the original URLs were not resolved. **Unverified.**

### Inferences
- The fal "fal Worlds" price ($0.075/min) is roughly the raw rental cost of one community-cloud H100 for a minute ($2.69/h ≈ $0.045/min; see section 4). Either several sessions share a GPU, the model runs on smaller GPUs, or the price is promotional. Reactor charges $0.30–$0.42/min for the same Lingbot/ABot family, so there is a 4–5× price spread for near-identical open world models.
- Reactor already sells Semafore's proposed product shape: per-second metering of a held GPU, idle time billed, a catalog of open and partner models, and robotics policies. It is the most direct competitor.
- fal's WebRTC realtime video is a relay to the model provider (Decart), so fal is not running those models itself.

### Gaps
- I found no published realtime price for Self-Forcing, Matrix-Game (Skywork) or StreamDiffusion on any host. These appear to have no hosted realtime API (absence not exhaustively proven).
- The fal H3 Max Reference Director session price and Krea realtime video price were not found.
- Hugging Face Inference Providers was not checked for realtime video. DeepInfra was not checked.

## 2. Proprietary realtime players and prices

### Takeaway
Listed per-minute prices for proprietary realtime video sit in tiers:
- Avatar and world "lite" models: roughly $0.01–$0.40/min.
- Decart's live video-to-video and world model: $0.60–$2.40/min.
- Premium partner models on Reactor: $1.50–$2.14/min.
- Genie 4 on Reactor: $6/min.

Google still exposes Genie to consumers only through Project Genie for AI Ultra subscribers. The one third-party API route found is Reactor. Odyssey has a public developer API but publishes no price.

### Cited Findings
**Decart**
- Decart API realtime prices, billed per second of active generation at 720p: Lucy 2.6 / Lucy 2.5 / Lucy VTON 3.6 / VTON 3.5 cost **$0.02/s ($1.20/min)**, or $0.04/s ($2.40/min) in "fast mode", which gives lower latency at the same quality. Lucy Restyle 2 is **$0.01/s ($0.60/min)**. **Oasis 3 Preview** (realtime world model / driving simulator) is **$0.02/s ($1.20/min)**, with enterprise pricing available. Async video costs $0.04/s at 720p. $1 = 100 credits — [Decart pricing docs](https://docs.platform.decart.ai/getting-started/pricing)
- Decart also distributes Lucy 2.5, 2.6 and VTON through fal's WebRTC realtime endpoints — [fal docs](https://fal.ai/docs/documentation/model-apis/inference/real-time)

**Odyssey (odyssey.systems / odyssey.ml)**
- The Odyssey API and Odyssey-2 Pro launched on 23 January 2026. Odyssey-2 Pro streams **720p at 22 FPS**. There are three endpoints: interactive streams, viewable streams (one stream shown to many users), and simulations (batch). JS and Python SDKs exist. The API is "available to any developer" via developer.odyssey.ml — [Odyssey blog](https://odyssey.systems/the-gpt-2-moment-for-world-models)
- The API docs now cover Odyssey-3 alongside "Odyssey-2 Max" — [Odyssey API docs](https://documentation.api.odyssey.ml/)
- No public per-minute rate: "Odyssey does not publish a standard consumer subscription or per-second API rate. API fees are set through the applicable order" (secondary) — [The Rundown](https://www.therundown.ai/tools/odyssey-2)
- Odyssey earlier said its Odyssey-1 infrastructure cost "$1-$2 per user-hour" ($0.017–$0.033/min), depending on video quality (2025, stale) — [Odyssey-1 post](https://odyssey.systems/introducing-odyssey-1)
- Odyssey raised a $310M Series B at a $1.45B post-money valuation, with Amazon participating (secondary) — [Dealroom](https://app.dealroom.co/news/note/amazon-backs-odyssey-ml-s-310m-round-for-ai-world-models)
- Caution: odyssey.stream is an unrelated UE5 pixel-streaming company ("1 credit = 1 hour of stream time", plans from $0 to $799/mo). Do not confuse it with Odyssey the world-model lab — [odyssey.stream pricing](https://www.odyssey.stream/pricing)

**Runway**
- Runway API real-time pricing: `gwm1_avatars` real-time sessions cost "2 credits upfront, then 2 credits per 6 seconds". At $0.01/credit that is **$0.20/min plus $0.02 per session**. GWM-1 avatar videos cost 1 credit per 3 s — [Runway API pricing](https://docs.dev.runwayml.com/guides/pricing/)
- GWM-1 is described as a real-time world model at 24 fps (secondary) — [AI Model Timeline](https://ai-model-timeline.org/models/runway-gwm-1). The only real-time SKU on Runway's API pricing page is avatars; I found no public price for GWM-1 Worlds on the API.

**Google Genie**
- Project Genie opened to Google AI Ultra subscribers in the U.S. (18+) on 29 January 2026 — [Google blog](https://blog.google/innovation-and-ai/models-and-research/google-deepmind/project-genie/)
- labs.google now says Project Genie is "Powered by Google DeepMind's latest world model Genie 4" — [Project Genie](https://labs.google/projectgenie)
- Reactor lists **Genie 4 at $6.00/min** ("Explorable worlds with sound, movement keys, and live instructions") — [Reactor billing](https://docs.reactor.inc/resources/billing). I found no Google Cloud / Vertex Genie API.

**Overworld**
- Overworld released Waypoint-1.5, an open real-time diffusion world model "built to bring interactive generative worlds to the hardware people actually own" (consumer GPUs) — [Hugging Face blog](https://huggingface.co/blog/waypoint-1-5). A video snippet claims 60 FPS, 720p and under 20 ms latency (unverified). I found no hosted paid API; the focus is local and on-device.

**Hedra**
- Hedra now positions itself as "Production inference and recursive self-improvement", with products for Inference (managed APIs), Model training, GPU Sandboxes and a **"World Model Runtime — an inference engine for image, video and world models"**, plus sovereign deployment — [hedra.com](https://www.hedra.com/). This makes it a direct infrastructure competitor rather than a pure avatar app. No public prices.

**Realtime avatars (vendor pages first, then secondary)**
- Tavus pricing page: streamed CVI overage is $0.37/min and $0.32/min on the paid tiers, with 25, 100 and 1,250 included minutes. A Starter tier costs $20/mo. Usage is rounded to 6 s — [Tavus pricing](https://www.tavus.io/pricing). A secondary source dated 4 Nov 2026 lists Builder at $59 (175 min, $0.35/min overage), Growth at $397 ($0.31), Business at $975 ($0.26), a 30 s minimum per conversation, and concurrency caps of 3, 10 and 15 — [Spatius](https://www.spatius.ai/blog/tavus-pricing-2026/). **Conflicting tier figures; the vendor page may be cached or stale.**
- Secondary comparison (Aug 2026): effective per-minute prices are Simli $0.009; bitHuman about $0.04 cloud and about $0.01 self-hosted; Beyond Presence €0.087–0.175 (speech-to-video) and €0.175–0.35 (agent); HeyGen LiveAvatar $0.095 (Lite) to $0.25 (Full); Anam $0.18–0.24; LemonSlice about $0.21; Tavus $0.32–0.59; D-ID about $0.35. "Two-thirds of this category clusters between $0.08 and $0.35 per minute" — [meetcody.ai](https://meetcody.ai/blog/real-time-ai-avatar-models-compared/)
- Same source, on transport: Tavus, Simli and LemonSlice use WebRTC via Daily. HeyGen, Beyond Presence and bitHuman use WebRTC on LiveKit. D-ID uses Janus WebRTC. Anam uses Pion WebRTC. Ojin uses WebSocket. Published latencies: Tavus under 600 ms, Simli under 300 ms, Beyond Presence under 100 ms inference and 250 ms or less global, Ojin under 200 ms, Anam about 150–180 ms server-side. Concurrency caps are a hidden constraint (for example 15 concurrent on a $395 Tavus plan, 5 on an Anam ~$299 plan) — [meetcody.ai](https://meetcody.ai/blog/real-time-ai-avatar-models-compared/)
- Anam's Cara-4 (July 2026) generates a single-photo avatar at 25 fps, 1152×768 — [meetcody.ai](https://meetcody.ai/blog/real-time-ai-avatar-models-compared/)
- Reactor-hosted avatar models: LTX-Avatar $1.80/min, Vidu S2-Avatar $0.42/min, PixVerse R2 Persona (live call with a character) $2.142/min — [Reactor billing](https://docs.reactor.inc/resources/billing)
- LiveKit Agents documents "virtual avatar" integrations with several providers (search snippet) — [LiveKit docs (avatar overview)](https://docs.livekit.io/agents/models/avatar/) (URL inferred from the snippet title; not opened).

**Pika / Luma**
- Pika's realtime presence found here is "Pika H3 Flex" on Reactor at $0.54/min (video clips with synchronized audio) — [Reactor billing](https://docs.reactor.inc/resources/billing). For Luma I found only per-request video API pricing (search snippet of the Luma pricing page) and no realtime product.

### Inferences
- Decart's $1.20/min is the reference price for live video-to-video. Reactor's open video-to-video models (X2, SANA-Streaming) at $0.10/min undercut it about 12×, which suggests open models are pushing this category toward GPU cost plus margin.
- Avatar pricing is far below world-model pricing (Simli at $0.009/min up to about $0.35/min). Avatars are a low-margin, high-volume segment unless the vendor bundles the LLM, TTS and perception.
- Genie 4 at $6/min shows that premium world models carry a much higher price than everything else in this market.

### Gaps
- No public Odyssey API rate, no public Runway GWM-1 Worlds API rate, and no Dynamics Lab hosted API or pricing found (not searched in depth).
- I did not fetch the vendor pricing pages of HeyGen LiveAvatar, Simli, Anam, bitHuman or D-ID directly. Their figures come from secondary sources dated Aug–Nov 2026 and should be treated as possibly stale.

## 3. Prices normalised to $ per minute of generated realtime video

### Takeaway
Normalised session prices span about 700×, from $0.009/min (Simli avatar layer) to $6/min (Genie 4 on Reactor). The densest band is $0.10–$0.42/min for open world and video-to-video models and lite avatars, and $1.20–$2.40/min for premium proprietary video.

### Cited Findings
| Model / SKU | Host | $/min | Res / FPS (if stated) | Source |
|---|---|---|---|---|
| Lingbot World 2, Abot World 0 | fal | 0.075 | n/s | [fal](https://fal.ai/models/robbyant/lingbot-world-2), [fal](https://fal.ai/models/alibaba/abot-world-0) |
| X2, SANA-Streaming, Helios, LongLive 2, EdenLive | Reactor | 0.102 | n/s | [Reactor](https://docs.reactor.inc/resources/billing) |
| ABot World Halo, LingBot | Reactor | 0.30 | n/s | [Reactor](https://docs.reactor.inc/resources/billing) |
| LingBot World 2, Vidu S2 | Reactor | 0.42 | n/s | [Reactor](https://docs.reactor.inc/resources/billing) |
| Runway GWM-1 Avatars (realtime) | Runway | 0.20 + $0.02/session | n/s | [Runway](https://docs.dev.runwayml.com/guides/pricing/) |
| Decart Lucy Restyle 2 | Decart | 0.60 | 720p | [Decart](https://docs.platform.decart.ai/getting-started/pricing) |
| Decart Lucy 2.6 / VTON / Oasis 3 Preview | Decart | 1.20 (fast mode 2.40) | 720p | [Decart](https://docs.platform.decart.ai/getting-started/pricing) |
| MiniMax FastH3 Omni / FastH3 | Reactor | 1.50 / 2.10 | n/s | [Reactor](https://docs.reactor.inc/resources/billing) |
| LTX-Avatar | Reactor | 1.80 | n/s | [Reactor](https://docs.reactor.inc/resources/billing) |
| PixVerse R2 Director / Persona | Reactor | 2.142 | n/s | [Reactor](https://docs.reactor.inc/resources/billing) |
| Genie 4 | Reactor | 6.00 | n/s | [Reactor](https://docs.reactor.inc/resources/billing) |
| Tavus CVI overage | Tavus | 0.26–0.37 (incl. LLM/TTS) | n/s | [Tavus](https://www.tavus.io/pricing), [Spatius](https://www.spatius.ai/blog/tavus-pricing-2026/) |
| Simli / bitHuman / HeyGen / Anam / D-ID | various | 0.009 / ~0.04 / 0.095–0.25 / 0.18–0.24 / ~0.35 | Anam 1152×768 @25fps | [meetcody (secondary)](https://meetcody.ai/blog/real-time-ai-avatar-models-compared/) |
| Odyssey-2 Pro | Odyssey | not published | 720p @22fps | [Odyssey](https://odyssey.systems/the-gpt-2-moment-for-world-models) |

### Inferences
- Reactor bills the held GPU, including idle time. Decart bills "active generation" seconds. Tavus rounds to 6 s with a 30 s minimum (per Spatius). The units are not identical, so effective cost per useful minute differs.

### Gaps
- Most hosts do not state resolution or FPS for their world models. A $/pixel-second comparison is therefore not possible from public data.

## 4. GPU-hour prices (for cost-per-session-minute estimates)

### Takeaway
On-demand H100 costs $2.69–$4.89/h ($0.045–$0.08 per GPU-minute). B200 costs $5.98–$8.99/h ($0.10–$0.15 per GPU-minute). RTX 4090 and 5090 cost $0.34–$1.39/h on RunPod. A one-H100-per-session world model therefore has a raw GPU cost near $0.05–$0.08 per session-minute, against market prices of $0.10–$6/min.

### Cited Findings
| GPU | RunPod Secure (Community) | Nebius on-demand (preemptible) | Lambda on-demand | Modal serverless | Replicate |
|---|---|---|---|---|---|
| H100 SXM | $4.39 ($2.69) | $4.50 (from $0.79) | $4.59–$4.89 (1–8× node); PCIe $3.79 | $4.29 | $5.49 |
| H200 | $5.29 ($3.59) | $5.40 (from $0.79; spot avg $2.29 over 7 days) | not listed | $4.99 | $5.49 |
| B200 | $8.99 ($5.98) | $8.50 (from $0.99; spot avg $4.47) | $7.69–$7.99 | $7.49 | n/a |
| B300 | $9.29 ($6.94) | $9.50 | $9.50 | $8.99 | n/a |
| L40S | $1.09 ($0.79) | from $1.55 (Intel) / $1.82 (AMD) | not listed | $1.99 | $3.51 |
| RTX PRO 6000 | $2.69 ($1.69) | $1.80 | n/a | $3.39 | n/a |
| RTX 4090 | $0.89 ($0.34) | n/a | n/a | n/a | n/a |
| RTX 5090 | $1.39 ($0.69) | n/a | n/a | n/a | n/a |

- RunPod prices: [RunPod pricing page](https://www.runpod.io/pricing) (page states "Updated December 15, 2026"; H100 SXM $4.39, H200 $5.29, B200 $8.99 Secure Cloud). Community, 4090, 5090 and L40S figures come from RunPod's GPU pricing API via Firecrawl provider data (2026-12-18). RunPod sells no spot instances and bills per second.
- Nebius on-demand and preemptible prices, plus 7-day spot averages (B200 avg $4.47, H200 avg $2.29, B300 avg $6.41): [Nebius prices](https://nebius.com/prices). Egress and ingress traffic are free.
- Lambda instance prices; Lambda 1-Click Clusters cost H100 $5.54–$6.16 and B200 $8.87–$9.86 per GPU-hour: [Lambda pricing](https://lambda.ai/pricing)
- Modal per-second serverless prices, shown as per hour: [Modal pricing](https://modal.com/pricing) (via Firecrawl provider data, 2026-12-18)
- Replicate hardware prices: [Replicate pricing](https://replicate.com/pricing) (via Firecrawl provider data, 2026-12-18)
- An outside reference point: Odyssey said Odyssey-1 streamed at up to 30 FPS from H100 clusters at an infrastructure cost of $1–2 per user-hour (2025) — [Odyssey-1 post](https://odyssey.systems/introducing-odyssey-1)

### Inferences
- Per session-minute GPU cost, one GPU per session: H100 $0.045 (RunPod Community) to $0.077 (Lambda); B200 $0.10–$0.15; RTX 5090 $0.012–$0.023; RTX 4090 $0.006–$0.015.
- If a model fits a 4090 or 5090 (Overworld targets consumer GPUs; some avatar models are light), cost per session-minute is a cent or two. Then even $0.10/min (Reactor's floor) leaves a margin above 80%.
- An H100-class world model priced at $0.30–$0.42/min (Reactor Lingbot/ABot) implies roughly 75–85% gross margin before overhead at full utilisation. fal's $0.075/min for the same model family implies near-zero margin unless sessions are batched.
- Semafore's pricing-margin rule (dedicated 50%, catalog 70%+) is achievable at Reactor-like prices on H100. It is not achievable at fal "Worlds" prices without several sessions per GPU.

### Gaps
- Lambda does not list H200, L40S or consumer GPUs on its instance page. Modal does not offer 4090 or 5090. I did not collect reserved or commit pricing.

## 5. Hosting gaps

### Takeaway
The clearest gaps are:
- Open realtime models with no hosted realtime API at all: Self-Forcing, Matrix-Game, StreamDiffusion-class v2v now that Daydream has pivoted, and Overworld Waypoint as a cloud service.
- Open video models (LTX, Wan) hosted only as batch per-clip APIs on fal, Replicate, WaveSpeed and Together.
- WebRTC delivery offered by very few hosts: fal relays it for Decart, Reactor offers it, and avatar vendors use Daily or LiveKit.
- Almost no published latency SLOs. Concurrency caps are low.

Per-session-minute, WebRTC-native hosting of open world, video-to-video and avatar models has one credible open-catalog competitor (Reactor) plus fal's small list.

### Cited Findings
- fal's realtime list covers only a few video and world models: 3 Decart WebRTC models, Bria background removal, and 4 session models. Everything else on fal is queue-based, and "Standard queue-based models do not have a realtime endpoint" — [fal docs](https://fal.ai/docs/documentation/model-apis/inference/real-time)
- fal warns that the first realtime connection can cold-start. That is a statement against a latency SLO — [fal docs](https://fal.ai/docs/documentation/model-apis/inference/real-time)
- Reactor does not bill during `connecting` or `waiting` (GPU allocation), but does bill idle time and recoverable disconnects. Its docs show no published latency SLO (none seen on the billing page) — [Reactor billing](https://docs.reactor.inc/resources/billing)
- Open-weight LTX-2.5 ships on fal as text-to-video and image-to-video clip endpoints. Reactor separately offers a realtime LTX model — [LTX blog](https://ltx.io/blog/ltx-2-5-fal-api), [reactor.inc](https://www.reactor.inc/)
- Avatar vendors publish latency figures that "almost none of them measure the same thing". Nobody publishes time-to-first-frame on session join. Concurrency caps are low (Tavus 15, Anam 5, HeyGen 20 on the cited plans) — [meetcody.ai](https://meetcody.ai/blog/real-time-ai-avatar-models-compared/)
- Tavus enforces per-conversation caps (10 min on Starter, 15 on Builder, 60 on Growth and Business) — [Spatius (secondary)](https://www.spatius.ai/blog/tavus-pricing-2026/)
- bitHuman is described as "the only mainstream provider offering local deployment", for offline and air-gapped use — [meetcody.ai](https://meetcody.ai/blog/real-time-ai-avatar-models-compared/)
- Google Genie has no public developer API from Google (only Project Genie for AI Ultra US subscribers), yet Reactor resells Genie 4 — [Google blog](https://blog.google/innovation-and-ai/models-and-research/google-deepmind/project-genie/), [Reactor](https://docs.reactor.inc/resources/billing)
- Dedicated or enterprise options: Decart offers enterprise and volume pricing on request — [Decart](https://docs.platform.decart.ai/getting-started/pricing). Hedra offers sovereign and dedicated deployment of a "World Model Runtime" — [hedra.com](https://www.hedra.com/). Reactor runs a startup programme with credits — [reactor.inc/startups](https://www.reactor.inc/startups)

### Inferences
- Openings for Semafore:
  - (a) A realtime WebRTC/WebSocket hosted endpoint for open models that only have batch or local deployment today (Self-Forcing family, Matrix-Game, Waypoint, LTX realtime variants, StreamDiffusion v2v).
  - (b) Published latency and join-time SLOs (TTFF, p95 frame interval), which no one in this set publishes.
  - (c) Higher concurrency without plan caps.
  - (d) Dedicated GPU-set instances for teams that have outgrown Reactor's shared catalog.
  - (e) Billing that excludes idle or allocation time, where Reactor is weaker.
- Competitive threats: Reactor already has the per-minute session product and about 30 models; Hedra is moving into world-model runtime infrastructure; fal has the developer reach and a cheap "Worlds" price.

### Gaps
- I did not exhaustively check Hugging Face Inference Providers, DeepInfra, Together's or RunPod's public endpoint catalogs for realtime video. "No realtime API" for Self-Forcing and Matrix-Game is based on not finding one, not on proof.
- Dynamics Lab: no hosted API or pricing found (not searched in depth).
- No vendor in this set publishes a formal latency SLA. That is inferred from the pages read, not exhaustively verified.
