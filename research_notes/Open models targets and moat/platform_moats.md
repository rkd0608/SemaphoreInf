# How AI inference and GPU platforms build defensibility beyond commodity serving (as of 2026-12-17)

Source-quality legend used throughout:
- **[D]** disclosed by the company (blog, press release, SEC filing, founder on record)
- **[R]** credible press reporting (CNBC, TechCrunch/WSJ, Tom's Hardware, Fortune)
- **[E]** analyst / tracker estimate (Sacra, aggregators). Many aggregator pages (valueaddvc, getlatka, tryspecter, clinkbill, siliconvalleyinvestclub) disagree with each other; treat as directional only.
- **[U]** unverified or conflicting; do not rely on without a primary source.

Research scope note: about 18 search/fetch calls. SemiAnalysis, The Information and a16z pieces were not reached (paywalled or not surfaced); see Gaps.

---

## Q1. What second products have platforms built beyond serving?

### Takeaway
The leaders have all moved from "serve open models cheaply" to "help the customer own a specialized model": post-training/fine-tuning loops (Fireworks, Baseten, Together), multi-cloud capacity aggregation (Baseten, Modal, Fireworks), agent/sandbox compute (Modal), vertical full-stack agent products with forward-deployed engineers (ElevenLabs, Deepgram, Cartesia), and deployment-location options (VPC/on-prem). Custom-silicon players (Groq, Cerebras, SambaNova) have largely been absorbed or are financing-driven; Groq's technology went to Nvidia.

### Cited Findings

**Fireworks AI**
- [D] July 15 2026 Series D: $1.505B at $17.5B valuation; passed $1B annualized revenue run rate; >40 trillion tokens/day; "more than 95%" of tokens come from models specialized on customers' proprietary data. Positioning is turning general open models into customer-specialized ones — [Fireworks blog](https://fireworks.ai/blog/series-d-announcement)
- [R] Revenue about 5x year over year; ~half of revenue came from Cursor "as of last year", CEO Lin Qiao says it is now "much more diversified"; compute sourced from 20+ suppliers incl. Microsoft; is beginning to offer GPUs for training (resembling neoclouds); Microsoft partnership (March 2026) lets Microsoft customers access models via Fireworks; headcount ~200 targeting 600; hired ex-Salesforce exec George Hu as president to build sales — [CNBC, 2026-07-16](https://www.cnbc.com/2026/07/16/fireworks-nvidia-cloud-ai-startup-value.html)
- [R] Qiao frames moat as "specialized intelligence" built on customers' proprietary data vs. labs' "generalized intelligence"; claims 5-10x cheaper than equivalent-quality closed models — [CNBC](https://www.cnbc.com/2026/07/16/fireworks-nvidia-cloud-ai-startup-value.html)
- [R] Fireworks VP pitches multi-model routing and pushes customers away from on-prem on economics — [The Register, 2026-11-07](https://www.theregister.com/ai-and-ml/2026/11/07/fireworks-says-youre-wasting-money-on-ai-unless-youre-using-all-the-models/5308277)
- [U] A December 2026 round at ~$32B reported "near closing"; also talks at $30-40B in October — only aggregator sources — [search summary via newmarketpitch](https://newmarketpitch.com/blogs/news/ai-infrastructure-inference-startup), [getleadwave](https://getleadwave.io/dossier/fireworks-ai)

**Baseten**
- [D] June 22 2026: $1.5B Series F (Altimeter, Conviction, Spark) at $11-13B across two tranches; fourth raise in 18 months; revenue up 20x and inference volume up 40x over the prior year; says leading AI app companies direct 30-50% of model spend to customized/post-trained models; plans to triple headcount — [Baseten on X](https://x.com/baseten/status/2069097489794527537), [citybiz](https://www.citybiz.co/article/863525/baseten-raises-1-5-billion-series-f-at-up-to-13-billion-valuation/)
- [D, founder interview] Tuhin Srivastava (Generalist, Nov 2026): sells a post-training product called **Loops**; helps customers train routers across models; runs on **20 clouds / 90 regions** stitched into "one virtual cluster" (failover, data residency, latency); describes buying capacity via multi-month commitments (example of a $10B, 5-year deal with 30% prepay); says it does not train its own large models; dedicated deployments let customers tune throughput vs latency per traffic class, while multi-tenant Model APIs make SLAs hard; named customers Abridge, Cursor, OpenEvidence, Sierra, Coinbase, AT&T — [The Generalist](https://www.generalist.com/p/why-inference-is-harder-than-you)
- [E] ~$600M annualized revenue end of Q1 2026 (from $30M March 2025); talks at $26B reported citing Bloomberg — [valueaddvc](https://valueaddvc.com/blog/baseten-ai-inference-infrastructure-company-deep-dive); conflicts with Specter's $29-143M estimate — [tryspecter](https://www.tryspecter.com/revenue-valuation/baseten)

**Together AI**
- [E] Sacra: ~$1B annualized revenue Feb 2026 (from ~$618M end-2025); gross margin ~45%; margin depends on spread between per-token price and third-party GPU cost — [Sacra](https://sacra.com/c/together-ai/), [Sacra PDF 2026-07-02](https://sacra-pdfs.s3.us-east-2.amazonaws.com/together-ai.pdf)
- [E/U] Revenue mix conflicting: one source says API is 30-40% of revenue; another says 60-70% comes from GPU cluster rentals for training/fine-tuning; company reports bookings (>$1.15B annual bookings), not revenue — [Sacra](https://sacra.com/c/together-ai/), [quantlogix](https://quantlogix.ai/quantlogix-ipo-brief-together-ai-2026-11-28)
- [E] Raised $800M at $8.3B (July 2026) — [convergences substack](https://convergences.substack.com/p/the-invisible-furnace-thats-powering) (secondary)

**Modal**
- [E] Sacra: ~$90M ARR June 2025 -> ~$160M end-2025 -> ~$330M May 2026 -> ~$1B Oct 2026; **Sandboxes** (agent code execution) at $300M run rate by Oct 2026, ~30% of revenue; ~3B cumulative sandboxes; modules include Inference, Batch, Training, Notebooks, clusters; Series C $355M at $4.65B (May 2026), Series D $750M at $15.75B (Oct 14 2026, Accel); customers Cognition, Ramp, Runway, Physical Intelligence, 1X, DoorDash, Meta CWM team; multi-cloud sourcing across AWS/GCP/OCI; differentiation via custom Rust container runtime, sub-second cold starts, Python-native SDK — [Sacra](https://sacra.com/c/modal-labs/)
- [R] Round at $15.75B led by Accel reported — [Yahoo Finance](https://finance.yahoo.com/technology/ai/articles/source-inference-provider-modal-labs-212918583.html)
- [U] Conflict: another tracker puts Modal at ~$300M annualized (not $1B) — [siliconvalleyinvestclub](https://siliconvalleyinvestclub.com/companies/modal-labs/)

**fal**
- [E] Sacra: ~$25M ARR end-2024 -> ~$285M end-2025 -> ~$400M Feb 2026 -> ~$800M Sept 2026; Series E $350M at $8B (Apr 2026); Series F $1.3B at ~$16B (announced Nov 3 2026, Bessemer); 600+ generative media models via serverless API, proprietary inference engine (company claims 2-3x over standard), dedicated clusters, fine-tuning, workflow orchestration, training, private VPC/audit logging; customers Adobe, Canva, Shopify, Perplexity, Quora; Sacra frames moat as a two-sided model-creator/app-developer marketplace — [Sacra](https://sacra.com/c/fal-ai/)

**Replicate**
- [D] Cloudflare agreed to acquire Replicate (Nov 17 2025), bringing 50,000+ models to Workers AI; terms undisclosed — [Cloudflare press release](https://www.cloudflare.com/en-gb/press/press-releases/2025/cloudflare-to-acquire-replicate-to-build-the-most-seamless-ai-cloud-for-developers/), [SiliconANGLE](https://siliconangle.com/2025/11/17/cloudflare-acquires-ai-deployment-startup-replicate/)

**Hugging Face**
- [E] ~$150M ARR Aug 2026 (from ~$81M end-2025); revenue from Team/Enterprise Hub subscriptions, pay-as-you-go compute (Inference Endpoints, Spaces GPUs), PRO, enterprise/cloud marketplace contracts — [Sacra](https://sacra.com/c/hugging-face/)
- [U] Nvidia agreed to acquire Hugging Face for ~$12.93B (Sept 2026), unclosed and under DOJ review as of early Dec 2026 — aggregator only, needs primary confirmation — [valueaddvc](https://valueaddvc.com/blog/hugging-face-open-source-ai-hub-company-deep-dive)

**Custom silicon (Groq, Cerebras, SambaNova)**
- [R] Nvidia ~$20B deal for Groq technology (Dec 24 2025), structured as non-exclusive license plus hiring of founder/CEO Jonathan Ross, president Sunny Madra and other leaders; Nvidia's largest deal ever — [CNBC](https://www.cnbc.com/2025/12/24/nvidia-buying-ai-chip-startup-groq-for-about-20-billion-biggest-deal.html), [Tom's Hardware](https://www.tomshardware.com/tech-industry/semiconductors/nvidia-confirms-20-billion-groq-deal-to-bolster-ai-inference-dominance)
- [R] Fortune: deal put other AI chip startups "in play" — [Fortune, 2026-01-05](https://fortune.com/2026/01/05/nvidia-groq-deal-ai-chip-startups-in-play/)
- [U] Cerebras: withdrew IPO filing Oct 2025 after raising >$1B; later reported listing on Nasdaq (CBRS) May 14 2026 — only blog source — [udit.co](https://udit.co/blog/cerebras-ipo-23-billion-ai-chipmaker-nvidia-challenger)
- [U] SambaNova: conflicting — Intel $1.6B buyout reportedly fell apart; reportedly raised $350M (Vista) Feb 2026 and later $1B Series F at $11B — [valueaddvc](https://valueaddvc.com/blog/sambanova-valuation-2026-11b-series-f-and-the-1-6b-intel-buyout-that-fell-apart)

**Neoclouds (CoreWeave, Lambda, RunPod)**
- [D] CoreWeave Q3 2026: revenue $3.66B (+168% YoY); backlog ~$132.5B at Sept 30 2026; FY2026 guide $13.0-13.3B, exit run rate $20-21B — [CoreWeave 8-K press release](https://www.sec.gov/Archives/edgar/data/1769628/000176962826000461/coreweave3q26earningspress.htm)
- [E] Only ~26% (~$34B) of backlog expected to convert within 24 months; Q3 net loss ~$709M after ~$846M interest expense; ~$46.9B debt — [sec-api analysis](https://sec-api.io/insights/coreweave-crwv-q3-2026-earnings-132-5bn-backlog-4-6-gw-contracted-power-and-46-9bn-of-debt-sec-filing-analysis), [decodingthefuture](https://decodingthefutureresearch.substack.com/p/coreweave-q3-2026-results-revenue)
- [R via secondary] Lambda IPO pushed to 2027 (TechCrunch citing WSJ, Oct 6 2026); reportedly raising up to $4B at $14.5B pre-money — [SmartAsset](https://smartasset.com/investing/lambda-ipo-timeline-valuation-and-investment-options), [Sacra](https://sacra.com/research/lambda-ipo/)
- RunPod: no reliable revenue figure found (see Gaps).

**Voice specialists**
- [D] ElevenLabs (Sept 30 2026): $22B valuation via $300M employee tender (doubling Feb 2026 Series D); enterprise = **55% of revenue**; ElevenAgents is the fastest-growing product (ARR >3x since Feb 2026); 15M+ agent conversations/week; vertical agent solutions (financial services, healthcare, government, retail, telecom); Scribe v2 Medical; uses **forward-deployed engineers** to tailor models/agents per client; claims integrated research+product+deployment as structural advantage — [ElevenLabs blog](https://elevenlabs.io/blog/tender-22bn)
- [E/R] ElevenLabs ~$600M ARR per CEO to TechCrunch (Sept 2026); Sacra estimates ~$700M Nov 2026 — [Sacra](https://sacra.com/c/elevenlabs/)
- [D] Deepgram Voice Agent API runs in Deepgram cloud, customer VPC, or on-prem (Docker/Kubernetes); self-hosted STT/TTS/turn detection with customer's own LLM endpoint — [Deepgram](https://deepgram.com/product/voice-agents), [Deepgram blog](https://deepgram.com/learn/voice-agents-deepgram-nvidia-nemotron)
- [E] Deepgram $130M Series C at $1.3B (Jan 2026) — [startupfundraising.com](https://startupfundraising.com/voice-ai-fundraising) (secondary)
- [E] Cartesia: ~$191M raised through Oct 2025 incl. $100M Series B (Kleiner Perkins); owns its non-transformer (state space) Sonic models; Line agent platform (Aug 2025) at $0.06/min; no ARR disclosed — [Contrary Research](https://research.contrary.com/company/cartesia), [Fullduplex](https://www.fullduplex.ai/blog/v03-cartesia)

### Inferences
- Every large independent serving platform now sells "customization + serving" rather than serving alone; Fireworks' 95% customized-token figure is the strongest disclosed evidence that specialized-model traffic, not generic open-model tokens, is where revenue sits.
- Multi-cloud capacity brokering (Baseten 20 clouds, Fireworks 20+ suppliers, Modal AWS/GCP/OCI) is table stakes for scale, not a moat by itself, but it supports SLAs and data residency that customers pay for.
- Voice specialists defend by owning weights plus a vertical agent product plus deployment flexibility (on-prem/VPC), not by serving other people's models.

### Gaps
- No disclosed serverless vs dedicated revenue split for any platform; Together mix figures conflict.
- DeepInfra: no 2026 funding, revenue or product data found.
- RunPod: no reliable 2026 revenue figure found.
- Cerebras IPO status, SambaNova ownership and the Hugging Face/Nvidia deal need primary-source confirmation.

---

## Q2. What do analysts and founders say creates switching costs?

### Takeaway
The consistent answer is that the endpoint itself is near-zero switching cost; stickiness comes from (1) customer-owned post-trained models and the data/eval/post-training loop around them, (2) being on the critical path with SLA and capacity guarantees, (3) workflow/SDK integration (Modal), and (4) for vertical voice players, owned models plus deeply integrated agent deployments. Proprietary kernels are cited as necessary but rarely as the moat itself.

### Cited Findings
- [Opinion, Morningstar] Switching a model endpoint is near zero, but switching an enterprise AI deployment is not, because prompts, evals and fine-tunes are tuned to a specific model; bear case on model moats rests on capability convergence, falling token prices and low switching costs; cites ~97% price decline for comparable capability in under two years — [Morningstar](https://www.morningstar.com/business/insights/research/moats-and-monetization-ai)
- [Founder, Baseten] "Owned intelligence" loop (production data -> feedback -> post-training -> redeploy) is the durable advantage; value-added layers make Baseten "stickier"; being on the critical path (outage stops customer business); daily business reviews, staff act as extensions of customer teams; inference is "the stickier part of the stack" and neoclouds will move into it; hyperscalers slow because commitment cycles are slow and inference spans several internal teams — [The Generalist](https://www.generalist.com/p/why-inference-is-harder-than-you)
- [Founder, Fireworks] Moat = customers' proprietary data used to refine open models into specialized ones — [CNBC](https://www.cnbc.com/2026/07/16/fireworks-nvidia-cloud-ai-startup-value.html)
- [Analyst opinion] Baseten's moat is routing across 20 providers to cheapest available capacity — [AT Pulse](https://www.at-pulse.com/stories/8384/) (secondary summary)
- [Analyst, Sacra] fal: two-sided marketplace network effects plus integration switching costs; risks are model commoditization and labs bypassing infra — [Sacra](https://sacra.com/c/fal-ai/)
- [Analyst, Sacra] Modal: stickiness from Python-native workflow and multi-module expansion, but not quantified; risks include commoditization eroding cold-start/DX advantages — [Sacra](https://sacra.com/c/modal-labs/)
- [Investor, ElevenLabs] T. Rowe Price: combination of research, product and deployment is "an important structural advantage" — [ElevenLabs blog](https://elevenlabs.io/blog/tender-22bn)
- [Opinion, consultancy] Pricing power sits at the platform layer (catalog breadth, enterprise integration, data tooling) where switching costs accumulate — [Deluair](https://deluair.com/consultancy/insights/ai-inference-economics-2026)
- [Opinion] Companies switch models roughly every 90 days, weakening model-level lock-in — [readsignal](https://www.readsignal.io/article/ai-inference-migration-model-switching)

### Inferences
- Owned/post-trained weights create switching cost only if the platform owns the loop that keeps improving them (eval, data capture, retraining, redeploy). Weights alone are portable.
- Kernels/engine speed are entry tickets that win the first deal (Baseten's breakout came from its engine), but commodity engines (vLLM, SGLang) keep narrowing that gap per Sacra's Modal risk note and Srivastava's own history.

### Gaps
- No a16z, SemiAnalysis or The Information analysis retrieved in this pass; no quantified retention (NRR, churn) data from any inference platform.

---

## Q3. What do revenue, margin and growth disclosures show?

### Takeaway
Growth is extreme across the independents (Fireworks ~5x, Baseten ~20x YoY, fal ~3x in 2026, Modal ~6x in a year by estimate), but disclosed margins are scarce. The one widely cited estimate (Together ~45% gross margin) is well below software margins, and the neocloud model (CoreWeave) shows big backlog financed by heavy debt and losses. Revenue concentrated in a few AI-native app customers (Cursor ~50% of Fireworks earlier) is the main fragility.

### Cited Findings
- [D] Fireworks >$1B run rate (July 2026), ~5x YoY; earlier ~50% revenue from Cursor — [CNBC](https://www.cnbc.com/2026/07/16/fireworks-nvidia-cloud-ai-startup-value.html)
- [D] Baseten revenue 20x, inference volume 40x YoY (June 2026) — [Baseten on X](https://x.com/baseten/status/2069097489794527537)
- [E] Together ~45% gross margin; ~$1B annualized Feb 2026 — [Sacra](https://sacra.com/c/together-ai/)
- [Opinion] Together would need software layer to lift blended margin toward 55-60%+; BMaaS gross margins 55-65% before depreciation — [quantlogix](https://quantlogix.ai/quantlogix-ipo-brief-together-ai-2026-11-28)
- [E] Modal ~$1B annualized Oct 2026 with ~30% from Sandboxes (agent workload, not model serving) — [Sacra](https://sacra.com/c/modal-labs/)
- [E] fal ~$800M annualized Sept 2026, usage-based per call or per GPU-second plus enterprise volume commitments — [Sacra](https://sacra.com/c/fal-ai/)
- [D] CoreWeave Q3 2026 revenue $3.66B, backlog ~$132.5B — [CoreWeave 8-K](https://www.sec.gov/Archives/edgar/data/1769628/000176962826000461/coreweave3q26earningspress.htm); [E] Q3 net loss ~$709M with ~$846M interest — [sec-api](https://sec-api.io/insights/coreweave-crwv-q3-2026-earnings-132-5bn-backlog-4-6-gw-contracted-power-and-46-9bn-of-debt-sec-filing-analysis)
- [D] ElevenLabs enterprise 55% of revenue; agent product fastest growing — [ElevenLabs blog](https://elevenlabs.io/blog/tender-22bn)
- [Founder estimate] Srivastava: app-layer gross margins of 50-60% imply ~$2T inference spend by 2030 — [The Generalist](https://www.generalist.com/p/why-inference-is-harder-than-you)
- [E] Open-weight models carried 56% of tokens but 14% of spend on Vercel AI Gateway — [readsignal](https://www.readsignal.io/article/ai-inference-price-war-token-economics-2026) (secondary; not verified against Vercel)

### Inferences
- Value is flowing to platforms tied to a specialized workload (customized LLMs, media generation, agent sandboxes, voice agents) rather than to generic per-token serving.
- Voice: the highest-valued specialist (ElevenLabs) monetizes the agent application and enterprise deployment, not raw TTS minutes.

### Gaps
- No disclosed gross margin from Fireworks, Baseten, Modal, fal or ElevenLabs.
- No disclosed serverless vs dedicated mix.

---

## Q4. Failure and commoditization stories

### Takeaway
Generic open-model token serving is a price war; standalone developer catalogs (Replicate) and alternative-silicon players (Groq) ended in acquisition or licensing to larger platforms. Neoclouds carry capacity and debt risk.

### Cited Findings
- [E] Average open-model token price fell ~3.3x to ~$0.13/M tokens; closed blended down 24% to ~$0.70 (Menlo-based summary, not quality-adjusted) — [readsignal](https://www.readsignal.io/article/ai-inference-price-war-token-economics-2026)
- [Opinion] ~97% price decline for comparable capability in under two years — [Morningstar](https://www.morningstar.com/business/insights/research/moats-and-monetization-ai)
- [D] Replicate sold to Cloudflare (Nov 2025, terms undisclosed) to become part of Workers AI — [Cloudflare](https://www.cloudflare.com/en-gb/press/press-releases/2025/cloudflare-to-acquire-replicate-to-build-the-most-seamless-ai-cloud-for-developers/)
- [R] Groq's technology licensed and leadership hired by Nvidia (~$20B), leaving Groq as a remaining shell under new CEO — [CNBC](https://www.cnbc.com/2025/12/24/nvidia-buying-ai-chip-startup-groq-for-about-20-billion-biggest-deal.html), [Tom's Hardware](https://www.tomshardware.com/tech-industry/semiconductors/nvidia-confirms-20-billion-groq-deal-to-bolster-ai-inference-dominance)
- [U] SambaNova's Intel buyout talks collapsed — [valueaddvc](https://valueaddvc.com/blog/sambanova-valuation-2026-11b-series-f-and-the-1-6b-intel-buyout-that-fell-apart)
- [Founder] Baseten initially gave away its inference engine assuming it was a commodity; discarded three years of other product work to focus on it — [The Generalist](https://www.generalist.com/p/why-inference-is-harder-than-you)
- [R] Lambda IPO delayed to 2027 — [SmartAsset citing TechCrunch/WSJ](https://smartasset.com/investing/lambda-ipo-timeline-valuation-and-investment-options)
- [E] CoreWeave: most backlog converts beyond 24 months; heavy interest burden — [sec-api](https://sec-api.io/insights/coreweave-crwv-q3-2026-earnings-132-5bn-backlog-4-6-gw-contracted-power-and-46-9bn-of-debt-sec-filing-analysis)
- [U] Hugging Face being acquired by Nvidia — [valueaddvc](https://valueaddvc.com/blog/hugging-face-open-source-ai-hub-company-deep-dive)

### Inferences
- Exits went to strategics that wanted distribution (Cloudflare) or technology/talent (Nvidia). Catalogs and silicon alone did not sustain independent scale against hyperscalers and Nvidia.
- Customer concentration (Cursor at Fireworks; Cursor's reported acquisition by SpaceX per CNBC) shows AI-native anchor customers can move or be acquired, so a moat must survive losing one anchor.

### Gaps
- No direct data on DeepInfra's pricing strategy or results; no documented pivot/shutdown of a small inference startup retrieved in this pass.

---

## Q5. Realistic moats for a small realtime team (Semafore: realtime engine optimization + black-box GPU app hosting, open voice and world models)

### Takeaway
Inference only from the evidence above (not a cited recommendation): the patterns that appear defensible at small scale are a workload-specialized platform (like fal for media, Modal for sandboxes) with a customization loop and deployment flexibility, not generic tokens or raw GPUs.

### Cited Findings (evidence the inferences rest on)
- Workload specialization at scale: fal (generative media) ~$800M estimated ARR; Modal Sandboxes $300M run rate — [Sacra fal](https://sacra.com/c/fal-ai/), [Sacra Modal](https://sacra.com/c/modal-labs/)
- Customization loop as moat: Fireworks 95% specialized tokens; Baseten Loops and the "owned intelligence" claim — [Fireworks](https://fireworks.ai/blog/series-d-announcement), [The Generalist](https://www.generalist.com/p/why-inference-is-harder-than-you)
- Realtime SLA / critical path: Baseten says multi-tenant APIs can't guarantee SLAs; dedicated deployments tuned per traffic class — [The Generalist](https://www.generalist.com/p/why-inference-is-harder-than-you)
- Voice enterprise deployment value: ElevenLabs FDEs, vertical agents, 55% enterprise; Deepgram VPC/on-prem — [ElevenLabs](https://elevenlabs.io/blog/tender-22bn), [Deepgram](https://deepgram.com/product/voice-agents)
- Engine speed as entry ticket: fal claims 2-3x over standard; Modal sub-second cold starts; Baseten breakout from its engine — [Sacra fal](https://sacra.com/c/fal-ai/), [Sacra Modal](https://sacra.com/c/modal-labs/), [The Generalist](https://www.generalist.com/p/why-inference-is-harder-than-you)

### Inferences
- **Most realistic:** become the default runtime for a workload class (realtime streaming voice and interactive world models) where latency, session state, streaming transport and per-second billing are hard and general LLM platforms are token-oriented. This mirrors how fal and Modal grew inside a workload niche.
- **Add a customization loop** for open voice/world models (voice cloning/fine-tune, eval, redeploy) so customers' tuned weights and evals live on the platform; this is the switching-cost mechanism Fireworks and Baseten cite.
- **Deployment flexibility** (customer VPC/on-prem, "bring your GPUs") follows Deepgram's enterprise pattern and is cheap for a team already doing black-box app hosting.
- **Kernels/engine speed** win first deals but should be treated as a depreciating advantage, not the moat.
- **Unrealistic for a small team:** capacity/backlog contracts (CoreWeave-style debt financing), custom silicon, and a broad open-model token catalog competing on price.
- Risk: owning a vertical voice-agent app would compete with customers (ElevenLabs, Cartesia Line) — a choice to make deliberately.

### Gaps
- No retrieved evidence specific to world-model serving economics or demand size.
- No small-team (under 50 people) inference platform case study with disclosed outcomes was found.
