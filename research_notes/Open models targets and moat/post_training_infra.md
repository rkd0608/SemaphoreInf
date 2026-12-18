# Post-training, RL and customization infrastructure sold beside inference (as of 2026-12-17)

Scope note: research done 2026-12-17 with web search and page fetches. Many 2026 figures reach me only through
search-engine summaries of secondary sites (aggregators such as sacra, arr.club, apirank, usagepricing, enterprisedna).
Those are marked "(secondary/unverified)". Primary pages I fetched directly are marked "(fetched)".
Several primary pages refused fetches (403/404): Tinker pricing page, aimagazine, axios, OpenAI RFT guide.

## 1. What is the product surface (SDK, managed jobs, environments, graders, evals)?

### Takeaway
By late 2026 the market has converged on one shape: a low-level, "you write the loop, we run the GPUs" training API (Tinker-style: forward_backward / sample / optim_step, LoRA-first, RL losses built in), with the vendor's inference hot-loading the trained adapters, plus hosted evals and an environment/rubric layer. Managed "upload a JSONL and press go" RFT is being retired (Fireworks managed RFT deprecated; OpenAI winding down self-serve fine-tuning). Applied Compute is the high-touch outlier: a forward-deployed team building customer-specific environments, rewards and harnesses, then serving and continuously RL-ing the result.

### Cited Findings

**Applied Compute**
- Product pillars on its site: Training ("Optimize your models towards your evals", customer's own harness and graders), Intelligent Inference (private beta, "Serve in the harness you trained in"), Improve (mining training data and reward signals from production traces; online RL that updates deployments as user feedback arrives), Routing (custom routers); serverless or VPC deployment; "Data never leaves your perimeter"; builds datasets, environments, harnesses and calibrates rewards to "your product KPIs" (fetched) — [Applied Compute](https://www.appliedcompute.com/)
- Press description: asynchronous RL (data generation and weight updates run concurrently), a self-distillation method without separate teacher models, an assistant that summarizes new skills a model learned, autoscaling inference, an online-RL feature that periodically fine-tunes on incoming prompts, Shift-1 model router, and in-house ML researchers who help customers build evals — [aVenture/SiliconANGLE republish](https://aventure.vc/news/2026-11-04-ai-cloud-startup-applied-compute-raises-350m-after-reaching-key-revenue-milestone)
- Palo Alto Networks describes it as "a leading platform for post-training and inference of open-weight AI models", to be offered to PANW security customers in public cloud or sovereign environments — [SecurityWeek](https://securityweek.com/palo-alto-networks-to-buy-ai-startup-applied-compute-for-4-5-billion); [Network World](https://www.networkworld.com/article/4250684/palo-alto-networks-bets-4-5b-on-enterprise-ai-with-applied-compute-acquisition-2.html); [PANW 8-K exhibit](https://www.sec.gov/Archives/edgar/data/0001327567/000132756726000030/ex992pressrelease_november.htm)

**Thinking Machines – Tinker**
- Cloud training API: "Write training loops locally — Tinker handles the GPUs"; SDK clients ServiceClient, TrainingClient, SamplingClient, RestClient, AdminClient; primitives forward-backward, optimizer step, sample, compute logprobs, save/load weights; losses: cross-entropy, importance sampling, PPO, CISPO, DRO, GSPO, StableReinforce (alpha), custom (fetched) — [Tinker docs](https://tinker-docs.thinkingmachines.ai/)
- LoRA on dense and MoE, text and vision, 1B to 1T+ params, "28+" models; SFT, RL (GRPO, PPO), DPO, distillation; tinker-cookbook with 15+ recipes (math RL, code RL, tool use/Search-R1, multi-agent RL, distillation, SDFT, verifiers RL, Harbor RL) and an Inkling section covering renderers, thinking effort, audio, images; separate "Tinker Serving" with OpenAI- and Anthropic-compatible APIs (fetched) — [Tinker docs](https://tinker-docs.thinkingmachines.ai/)
- Timeline: private beta 2025-10-01, GA 2025-12-12 (waitlist removed, OpenAI-compatible sampling, Kimi K2 Thinking, vision input) — [SiliconANGLE](https://siliconangle.com/2025/12/12/thinking-machines-makes-tinker-ai-fine-tuning-service-generally-available/)
- Inkling, TML's open-weight multimodal model (reported 975B total/41B active MoE, text+image+audio input), launched 2026-07-15 and is fine-tunable on Tinker (secondary; architecture numbers unverified) — [Axios](https://axios.com/2026/07/15/mira-murati-thinking-machines-open-weight-model-inkling); [Decrypt](https://decrypt.co/373671/mira-murati-inkling-ai-model-openai-open-source)

**Fireworks**
- Training API and "Fireworks Labs" GA on 2026-08-31: customer writes the Python training loop anywhere; Fireworks manages distributed trainer and rollout infra; customer controls loss/reward, data, environment; async RL with bounded weight staleness; LoRA and full-parameter; Managed Training offers SFT, RFT, DPO; rollout deployment hot-loads updated weights during training; checkpoints deploy to production via UI/API; multi-LoRA serving (fetched) — [Fireworks blog](https://fireworks.ai/blog/training-api-general-availability)
- Managed RFT deprecated: "Managed reinforcement fine-tuning is deprecated. Reinforcement learning has moved to the Training API." Docs also reference a "Price vs Tinker" comparison — [Fireworks RFT cost estimator docs](https://docs.fireworks.ai/fine-tuning/rft-cost-estimator)

**Together AI**
- Post-training product: one Python loop for SFT and RL (RL adds sampling and weight-sync), GRPO/PPO/custom losses, multi-LoRA or full-weight, compare adapters side by side on one multi-LoRA endpoint, cookbook and "Tinker compatibility" (fetched) — [Together Post-Training](https://www.together.ai/post-training)
- Together Evaluations: LLM-as-a-judge via UI or API, can evaluate Together fine-tunes directly — [Together Evaluations v2 blog](https://www.together.ai/blog/together-evaluations-v2); [together.ai/evaluations](https://together.ai/evaluations)
- Classic fine-tuning API (SFT, DPO; LoRA or full) still exists — [Together fine-tuning pricing docs](https://docs.together.ai/docs/fine-tuning/pricing)

**OpenAI RFT**
- RFT supported on o-series reasoning models, currently only o4-mini; graders include model graders billed separately — [OpenAI billing guide for RFT](https://help.openai.com/en/articles/11323177-billing-guide-for-the-reinforcement-fine-tuning-api); [Azure RFT docs](https://learn.microsoft.com/en-us/azure/ai-services/openai/how-to/reinforcement-fine-tuning) (Azure lists o4-mini RFT GA, gpt-5 RFT private preview)
- OpenAI is winding down the self-serve fine-tuning platform: no longer accessible to new users; staged cutoff (new orgs first, then orgs with no fine-tuned inference in 60 days, all new job creation ending by ~January 2027). End dates conflict: eWeek says self-serve ends 2026-12-15; a community post cites 2027-01-06 as last day to create jobs — [OpenAI community thread](https://community.openai.com/t/openai-is-winding-down-the-fine-tuning-api-and-platform-discussion-thread/1380522); [tessl.io](https://tessl.io/blog/openai-shutting-fine-tuning-signals-for-enterprise-ai); [eWeek](https://www.eweek.com/news/openai-fine-tuning-api-december-2026-shutdown/); [OpenAI deprecations](https://developers.openai.com/api/docs/deprecations/index.html)

**Prime Intellect**
- Lab GA 2026-05-07: Hosted Training, Hosted Evaluations, Environments Hub, Adapter Deployments, Prime Inference, Prime Sandboxes (fetched) — [Prime Intellect "Lab is open"](https://primeintellect.ai/blog/lab-is-open)
- Hosted training spins up a dedicated orchestrator, drives rollouts through your environment, scores with your rubric, trains a LoRA with open-source prime-rl — [Prime Intellect Lab blog](https://primeintellect.ai/blog/lab)
- Environments Hub is an open registry of RL environments (built on their `verifiers` library) — [Prime Intellect environments blog](https://primeintellect.ai/blog/environments); [HF community explainer](https://huggingface.co/blog/anakin87/environments-hub)

**OpenPipe (now CoreWeave)**
- ART (Agent Reinforcement Trainer): open-source multi-turn agent RL using GRPO; RULER: LLM judges rank trajectories relative to each other and the scores become GRPO rewards (no hand-written reward function) — [Latent Space wiki](https://latent.space/wiki/openpipe-cf55dcb1/); [CoreWeave PR](https://coreweave.com/news/coreweave-to-acquire-openpipe-leader-in-reinforcement-learning)

**Predibase / Rubrik**
- Predibase: platform to train/fine-tune and serve open models (LoRAX multi-LoRA serving); Rubrik announced acquisition June 2025, to run as separate unit — [TechCrunch](https://techcrunch.com/2025/06/25/rubrik-acquires-predibase-to-accelerate-adoption-of-ai-agents/?rand=23331); [CyberScoop](https://cyberscoop.com/rubrik-predibase-acquisition-agentic-ai/)

**Baseten**
- Baseten Training: run your own code/containers on multi-node H100/H200, persistent storage, checkpoint pipeline into Baseten inference and evals, `truss train push` CLI, cookbook for GRPO/SFT/LoRA/full FT (fetched) — [Baseten Q&A blog](https://www.baseten.co/blog/a-q-a-from-inference-to-training-the-inside-story-of-baseten-s-newest-product/); [Baseten Training docs](https://docs.baseten.co/training/getting-started)
- "Baseten Loops": a per-token "training SDK for frontier RL" (SFT + RL), reported GA 2026-11-06 (secondary) — [Unite.AI](https://www.unite.ai/?p=506908); [PricingSaaS](https://pricingsaas.com/news/article/baseten-launched-serverless-loops-training)

**Modal**
- No packaged post-training product found; sells per-second serverless GPUs used for training and RL; blog "From training to inference: scaling RL systems on Modal" — [Modal blog](https://modal.com/blog/nvidia-h100-price-article); [Modal pricing](https://modal.com/pricing)

**RL-environment vendors**
- Mechanize builds RL environments and sells them to leading AI labs — [mechanize.work](https://mechanize.work/); [TechCrunch on the environment boom](https://techcrunch.com/2025/09/21/silicon-valley-bets-big-on-environments-to-train-ai-agents/)
- Voice-specific environment/eval vendors: simulated-caller test platforms (Hamming, Coval, Cekura, Bluejay, Roark, LangWatch) — [LangWatch roundup](https://langwatch.ai/blog/best-voice-agent-testing-platforms); FutureAGI added "Simulate your LiveKit voice agents in an Environment" (2026 wk42) — [FutureAGI changelog](https://futureagi.com/changelog/2026-w42/); YC F2026 "The Agentic Data Company" builds data and RL environments for speech models (secondary) — [YC conversational AI list](https://www.ycombinator.com/companies/industry/conversational-ai); Perit sells speech data collection/annotation and an "RL Environments" offering, arguing recordings should calibrate a simulator rather than be the training set (fetched, 2026-09-30) — [Perit blog](https://perit.ai/blogs/rl-environments-voice-agents/)

**Open tools**
- TRL v1.0 released 2026-03-31; GRPO trainer and `trl grpo` CLI — [HF TRL v1 blog](https://huggingface.co/blog/trl-v1); [TRL GRPO docs](https://huggingface.co/docs/trl/grpo_trainer)
- Axolotl: config-driven fine-tuning, GRPO since v0.7.0, multimodal incl. audio models such as Voxtral, NVFP4 MoE LoRA (2026/07) — [Axolotl docs](https://docs.axolotl.ai/); [Axolotl v0.7.0 GRPO](https://axolotlai.substack.com/p/axolotl-update-v070-with-grpo); [Axolotl README](https://raw.githubusercontent.com/axolotl-ai-cloud/axolotl/main/README.md)
- Unsloth: TTS fine-tuning for Sesame CSM-1B, Orpheus-3B, Spark, CrisperWhisper etc., claimed 1.5x faster / 50% less memory, LoRA 16-bit or full FT on audio+transcript pairs — [Unsloth TTS docs](https://unsloth.ai/docs/basics/text-to-speech-tts-fine-tuning)
- NVIDIA NeMo RL: GRPO on audio (Qwen2.5-Omni, Qwen3-Omni-30B-A3B) — [NeMo RL audio guide](https://docs.nvidia.com/nemo/rl/latest/guides/grpo-audio.html)

### Inferences
- The Tinker API is becoming a de facto interface standard (Together advertises "Tinker compatibility"; Fireworks publishes "Price vs Tinker"). A new entrant should expose a Tinker-compatible surface rather than invent one.
- The low-level loop API is commoditizing; differentiation is moving to (a) environments/rewards specific to a domain and (b) the closed loop from production traces back into training (Applied Compute "Improve", online RL).
- No general vendor has a speech-to-speech or world-model post-training surface; all are text/vision LLM centric (Together page lists no audio models; Tinker's Inkling audio is the closest).

### Gaps
- Whether Applied Compute's environments are generic or built per-customer by its staff could not be confirmed beyond marketing copy and press.
- Hugging Face AutoTrain status in 2026 (maintained or deprecated) not found.
- Modal: no evidence of a first-party fine-tuning/RL product beyond GPUs and examples.

## 2. What data does the customer bring?

### Takeaway
LLM vendors expect prompts plus a reward function/grader (RL), JSONL conversations (SFT), preference pairs (DPO), or production traces; the differentiated vendors (Applied Compute) take raw product traces and KPIs and build the environment themselves. Voice vendors ask for 30-60+ minutes of clean, single-speaker audio for a professional clone, or vocabulary lists for STT.

### Cited Findings
- Applied Compute uses the customer's harness, graders, evals and production traces, calibrating rewards to product KPIs (fetched) — [Applied Compute](https://www.appliedcompute.com/)
- Fireworks: customer supplies loss/reward, data and environment; sample Python reward function shown (fetched) — [Fireworks blog](https://fireworks.ai/blog/training-api-general-availability)
- Prime Lab: customer supplies an environment and rubric — [Prime Intellect Lab](https://primeintellect.ai/blog/lab)
- Together RL: "your own code scores the rollouts" — [Together Post-Training](https://www.together.ai/post-training)
- OpenPipe RULER removes the need for a hand-written reward by LLM-judge relative ranking — [Latent Space wiki](https://latent.space/wiki/openpipe-cf55dcb1/)
- ElevenLabs PVC: own voice only, verified via a voice captcha; guides cite 30+ minutes of studio-quality audio (official minimum not confirmed) — [ElevenLabs PVC docs](https://elevenlabs.io/docs/product/voices/voice-lab/professional-voice-cloning); [ElevenLabs voice cloning help](https://elevenlabs.io/docs/help-center/product/voice-customization/voice-cloning)
- Rime custom clone: 30-60 minutes of clean, consistent recordings, trained on Coda or Mist (not Arcana per docs) — [Rime voice cloning docs](https://docs.rime.ai/platform/voice-cloning)
- Deepgram Nova-3 keyterm prompting: up to 100 terms, no retraining; custom model training is an Enterprise-tier service — [Deepgram Nova-3 launch](https://deepgram.com/blog/introducing-nova-3-speech-to-text-api); [Deepgram pricing](https://deepgram.com/pricing)
- Unsloth TTS: audio clips paired with transcripts — [Unsloth TTS docs](https://unsloth.ai/docs/basics/text-to-speech-tts-fine-tuning)

### Inferences
- For realtime S2S, the natural customer asset is call recordings plus outcome labels (resolved/escalated, CSAT). Perit's framing suggests using those to calibrate a caller simulator rather than as direct SFT data — [Perit blog](https://perit.ai/blogs/rl-environments-voice-agents/).

### Gaps
- Cartesia's exact data requirement for Pro Voice Clone fine-tunes was not retrieved from primary docs.

## 3. What is the pricing?

### Takeaway
Two models dominate: per-token training (Tinker, Prime Lab, Fireworks serverless, Baseten Loops; LoRA on shared hardware) and per-GPU-time dedicated training (Fireworks dedicated, Together post-training per GPU-minute, Baseten Training, Modal per second). OpenAI charged $100/hour of training wall-clock for o4-mini RFT. Applied Compute does not publish pricing (enterprise contracts). Voice customization is priced as a plan gate plus per-character usage.

### Cited Findings
- Tinker: per-token prefill/sample/train plus $0.10/GB-month storage; reported ranges prefill $0.03-$2.00, sampling $0.09-$10, training $0.09-$12 per 1M tokens (secondary/unverified; official pricing page 404'd for me) — [subconscious.dev](https://www.subconscious.dev/providers/thinking-machines); [apirank](https://apirank.vip/tutorials/thinking-machines-inkling-tinker-api-review-2026/)
- Fireworks: serverless training per token (LoRA only, shared infra); dedicated per GPU-hour, full-parameter, requires Labs consultation (fetched) — [Fireworks blog](https://fireworks.ai/blog/training-api-general-availability); estimator config lists $2.90 A100, $4.00 H100, $6.00 H200, $9.00 B200 per hour (from page script, verify) — [Fireworks RFT cost estimator](https://docs.fireworks.ai/fine-tuning/rft-cost-estimator); "Serve fine-tuned models for the same price as base models" vs docs saying on-demand dedicated deployment is the only supported serving method (conflict) — [Fireworks RFT solution](https://fireworks.ai/solutions/reinforcement-fine-tuning)
- Together post-training: per GPU-minute only while resource is ready; queueing/startup/shutdown free; stops after 1h idle; multi-LoRA experiments on one reservation at no extra hourly cost (fetched) — [Together Post-Training](https://www.together.ai/post-training); classic fine-tuning per token by model size/method, $4.00 minimum job; Sept 2026 move to a per-model price table (secondary) — [Together FT pricing docs](https://docs.together.ai/docs/fine-tuning/pricing); [PricingSaaS diff](https://pricingsaas.com/companies/together/diffs/2026D255)
- OpenAI o4-mini RFT: $100 per hour of wall-clock in the core training loop, prorated per second; model-grader tokens billed at inference rates — [OpenAI billing guide](https://help.openai.com/en/articles/11323177-billing-guide-for-the-reinforcement-fine-tuning-api)
- Prime Lab: per-token, shared hardware across runs; example rates Qwen3.5 0.8B $0.06/1M training, Qwen3.5 397B-A17B $4.00/1M training (secondary/unverified); `prime train models` lists live prices — [Prime Lab blog](https://primeintellect.ai/blog/lab); [apis.io](https://apis.io/plans/prime-intellect/prime-intellect-plans-pricing/)
- Baseten Training: per-minute GPU billing; Loops per-token with 20% intro discount (secondary) — [Baseten docs](https://docs.baseten.co/training/getting-started.md); [PricingSaaS](https://pricingsaas.com/news/article/baseten-launched-serverless-loops-training)
- Modal: H100 about $0.001097/s (~$3.95/h), Starter $0 with $30/mo credit, Team $250/mo (secondary, verify) — [Dupple](https://dupple.com/learn/modal-pricing); [Dodo Payments](https://dodopayments.com/blogs/modal-billing-model/)
- ElevenLabs PVC: Creator plan $22/mo and up; 1 PVC slot on Creator/Pro (secondary for price) — [ElevenLabs PVC slots help](https://elevenlabs.io/docs/help-center/product/voice-customization/voice-cloning/how-many-professional-voice-clones-pv-cs-can-i-have); [bigvu](https://bigvu.tv/blog/elevenlabs-pricing-2026-plans-credits-commercial-rights-api-costs/)
- Cartesia: Pro Voice Clone fine-tune reported at 1,000,000 credits via `/fine-tunes/create`, PVC speech ~1.5 credits/char; Cartesia blog said training free at 1 credit/char (conflict, unverified); Scale $299/mo with 8M credits; Enterprise custom with on-prem/VPC, OEM licensing, custom voices — [Cartesia pricing](https://cartesia.ai/pricing); [Cartesia PVC blog](https://www.cartesia.ai/blog/pro-voice-cloning); [Cartesia Sonic](https://cartesia.ai/sonic)
- Rime: custom clones only on Growth/Enterprise plans; Arcana ~$0.04/1K chars (secondary) — [Rime docs](https://docs.rime.ai/platform/voice-cloning); [rywalker](https://rywalker.com/research/rime)
- Deepgram: keyterm prompting free; custom model training in Enterprise tier, sales-led — [Deepgram pricing](https://deepgram.com/pricing)
- Decart world model API $0.02/s, enterprise custom pricing (no fine-tuning offering found) — [TechCrunch Oasis 3](https://techcrunch.com/2026/06/10/decarts-new-world-model-can-simulate-hours-of-photorealistic-driving-with-some-caveats/)

### Inferences
- Pricing training per token requires shared multi-tenant LoRA hardware; pricing per GPU-minute is what an inference-first GPU platform can offer immediately. The money is in the serving that follows (training is often priced near cost or discounted).

### Gaps
- Applied Compute contract sizes/pricing: not public.
- Official current Tinker rate card not retrieved.

## 4. What traction is publicly reported (funding, revenue, customers)?

### Takeaway
Post-training is now a proven revenue line: Applied Compute reached a reported $100M ARR in ~18 months and is being bought by Palo Alto Networks for $4.5B; Tinker reportedly passed $100M run rate. Consolidation is heavy: OpenPipe to CoreWeave, Predibase to Rubrik, Applied Compute to PANW, Mechanize talent to Google. OpenAI is exiting self-serve fine-tuning, leaving open-weight post-training to these vendors.

### Cited Findings
- Applied Compute: $80M at $1.3B (Apr 2026, Kleiner); $350M at $3.25B led by Elad Gil with Nvidia, Shopify Ventures, HubSpot Ventures (Nov 2026); >$100M annualized revenue <18 months after launch; customers Microsoft, DoorDash — [aVenture/SiliconANGLE](https://aventure.vc/news/2026-11-04-ai-cloud-startup-applied-compute-raises-350m-after-reaching-key-revenue-milestone); site logos: DoorDash, Cognition, NVIDIA, Handshake, Clay, Mercor, Harvey, Decagon, Semgrep, Manifold Bio, Latch Bio (fetched) — [Applied Compute](https://www.appliedcompute.com/)
- PANW to acquire Applied Compute for $4.5B all-stock, close expected fiscal Q3 2027; CEO Yash Patil to become Co-Chief AI Officer — [SecurityWeek](https://securityweek.com/palo-alto-networks-to-buy-ai-startup-applied-compute-for-4-5-billion); [ITPro](https://itpro.com/business/acquisition/palo-alto-networks-acquires-applied-compute-in-hybrid-ai-push); [PANW 8-K](https://www.sec.gov/Archives/edgar/data/0001327567/000132756726000030/ex992pressrelease_november.htm)
- Thinking Machines: $2B seed at $12B (2025); reported Tinker run rate >$100M (single source, unconfirmed); talks at $40B+ unconfirmed — [aimagazine](https://aimagazine.com/news/thinking-machines-lab-hits-a-us-100m-run-rate-on-tinker); [Wikipedia](https://en.wikipedia.org/wiki/Thinking_Machines_Lab); [Enterprise DNA](https://enterprisedna.co/resources/news/thinking-machines-lab-1b-40b-valuation-accel-september-2026)
- Fireworks Training API customers: Harvey (Kimi K3), Vercel (v0 auto-fixer), Heidi Health (clinical scribe), Factory, Figma (fetched) — [Fireworks blog](https://fireworks.ai/blog/training-api-general-availability)
- Baseten Training customers: OpenEvidence (distilled model, "23x improvement in end-to-end inference speed"), Oxen; customers train Orpheus and Whisper (fetched) — [Baseten Q&A](https://www.baseten.co/blog/a-q-a-from-inference-to-training-the-inside-story-of-baseten-s-newest-product/)
- OpenPipe acquired by CoreWeave (announced 2025-09-03, ~10 employees, terms undisclosed) — [TechCrunch](https://techcrunch.com/2025/09/03/coreweave-acquires-agent-training-startup-openpipe/); [GeekWire](https://geekwire.com/2025/coreweave-to-acquire-openpipe-a-seattle-area-reinforcement-learning-startup/)
- Predibase to Rubrik (June 2025; reported $100M-$500M); closing not confirmed in my results — [TechTarget](https://www.techtarget.com/searchdatabackup/news/366626870/Rubrik-pivots-to-generative-AI-with-Predibase-acquisition); [Futurum](https://futurumgroup.com/press-release/would-rubriks-predibase-buy-blur-backups-boundaries/)
- Prime Lab: "hundreds of researchers, startups, and frontier teams" in beta, no named customers (fetched) — [Prime Intellect](https://primeintellect.ai/blog/lab-is-open)
- Mechanize: $9.1M reportedly at $500M valuation (Apr 2026); Google DeepMind hired a co-founder and a dozen-plus staff in a reported $1.5B talent deal (secondary) — [rl-list](https://www.rl-list.com/vendors/mechanize); [Fortune via search](https://fortune.com/2026/03/19/andreessen-horowitz-ai-startups-deeptune-series-a/)
- Applied Compute ~$20M-$80M earlier seed figures conflict across sources (unverified) — [aiwiki](https://aiwiki.ai/wiki/applied_compute)

### Inferences
- Buyers (security, data protection, GPU clouds) are paying for post-training as a way to hold enterprise workloads; this is consistent with post-training being a moat-building add-on to infrastructure.

### Gaps
- No public revenue figures for Fireworks/Together/Baseten training lines specifically.
- Mechanize Fortune details only seen in search summary.

## 5. Does it keep customers on the vendor's inference (weights locked or exportable)?

### Takeaway
Weights are mostly exportable for open-model vendors (Tinker, Together explicitly; Prime/Fireworks unclear). Lock-in comes from the workflow, not weight custody: hot-loaded multi-LoRA serving at base-model prices, environments/graders hosted with the vendor, production-trace capture feeding online RL, and (for Applied Compute) a forward-deployed research team. Closed vendors (OpenAI, ElevenLabs, Cartesia, Rime, Deepgram) fully lock: the custom model/voice only runs on their API or a licensed on-prem build.

### Cited Findings
- Tinker: download, build_hf_model, build_lora_adapter, publish_to_hf_hub; cookbook guides to merge to HF format (fetched) — [Tinker docs](https://tinker-docs.thinkingmachines.ai/)
- Together: download adapter or merged weights "and run them anywhere", or serve on Together dedicated (fetched) — [Together Post-Training](https://www.together.ai/post-training); [Together download API](https://docs.together.ai/reference/get-finetune-download.md)
- Fireworks: deploy checkpoints to Fireworks inference; export not stated in GA post or RFT docs (gap) — [Fireworks blog](https://fireworks.ai/blog/training-api-general-availability)
- Prime: deploy adapter via `prime deployments create <adapter-id>` on Prime Inference; download not mentioned (fetched) — [Prime Intellect](https://primeintellect.ai/blog/lab-is-open)
- Applied Compute: "Serve in the harness you trained in"; online RL updates deployments from live feedback (fetched) — [Applied Compute](https://www.appliedcompute.com/)
- OpenAI: fine-tuned models usable only via OpenAI API; inference on fine-tunes continues until base model deprecation (e.g., gpt-4.1 fine-tunes stop 2027-01-14) — [OpenAI deprecations](https://developers.openai.com/api/docs/deprecations/index.html); [eWeek](https://www.eweek.com/news/openai-fine-tuning-api-december-2026-shutdown/)
- ElevenLabs PVC and Cartesia/Rime clones live as voice IDs in the vendor's platform; Cartesia Enterprise offers on-prem/VPC and OEM licensing — [Cartesia Sonic](https://cartesia.ai/sonic); [Rime docs](https://docs.rime.ai/platform/voice-cloning)
- Baseten: checkpoint pipeline moves trained models directly into Baseten inference; sales starts from inference needs (TTFT, throughput) (fetched) — [Baseten Q&A](https://www.baseten.co/blog/a-q-a-from-inference-to-training-the-inside-story-of-baseten-s-newest-product/)

### Inferences
- For an open-model realtime platform, promising export is table stakes (customers chose open models to avoid lock-in); the defensible part is the environment + trace-to-reward data loop and serving-time co-optimization (adapter hot-swap at no latency cost), which is hard to replicate elsewhere.

### Gaps
- Fireworks and Prime weight-download policy not confirmed from primary docs.

## 6. What applies to realtime speech-to-speech and world models specifically?

### Takeaway
No major post-training vendor offers S2S-specific tuning (turn-taking, barge-in, latency-aware distillation) as a product; the field sits in research papers, open tools for TTS fine-tuning, closed voice-cloning SKUs, and a crowded simulated-caller testing market that is just starting to frame itself as "RL environments". World-model vendors (Decart, Odyssey) sell API access; no customer fine-tuning service was found. This is the open niche.

### Cited Findings
- RL from interaction signals for full-duplex models: "Multi-Faceted Interactivity Alignment" (Jun 2026) post-trains with RL across pause handling, turn-taking, backchanneling and interruption, gains transfer to Full-Duplex-Bench v2 — [arXiv 2606.11167](https://arxiv.org/html/2606.11167)
- SALMONN-omni uses SFT then DPO for barge-in and backchannel handling; BayLing-Duplex fine-tunes GLM-4-Voice on 400K full-duplex samples plus light DPO, reporting 92% turn-taking and 100% interruption success on InstructS2S-Eval (preprint, unverified) — [arXiv 2606.11167](https://arxiv.org/html/2606.11167); [arXiv 2603.17837](https://arxiv.org/html/2603.17837v5)
- Simulated-caller environments: VAmoS Bench runs each call in an isolated container with a seeded database and a caller with goal, private knowledge, accent and speaking style; guards against stalling — [arXiv 2607.27453](https://arxiv.org/pdf/2607.27453); interactive user-simulation toolkit VISTA — [arXiv 2606.11079](https://arxiv.org/pdf/2606.11079)
- Perit argues for voice RL environments: agent gets audio and tool results, caller intent hidden in simulator, real recordings calibrate pauses/fillers/restarts/tool latency; proposed metrics include felt latency, false interruptions, customer repetition, repair, task completion; example decision after a mid-sentence pause: wait, backchannel, speak, interrupt or clarify (fetched) — [Perit blog](https://perit.ai/blogs/rl-environments-voice-agents/)
- Simulated-caller test vendors (Hamming, Coval, Cekura, Bluejay, Roark, LangWatch) use TTS callers with accents, noise, phone lines and interruptions — [LangWatch](https://langwatch.ai/blog/best-voice-agent-testing-platforms); [Bluejay](https://getbluejay.ai/resources/how-to-simulate-real-world-calls-to-test-voice-agents)
- Persona/voice fine-tuning: ElevenLabs PVC (now fine-tunable on Eleven v4 per a Nov 2026 changelog, secondary) — [ElevenLabs pricing](https://www.elevenlabs.io/pricing); Cartesia PVC fine-tunes — [Cartesia PVC blog](https://www.cartesia.ai/blog/pro-voice-cloning); Rime clones — [Rime docs](https://docs.rime.ai/platform/voice-cloning); open: Unsloth fine-tunes Sesame CSM and Orpheus — [Unsloth](https://unsloth.ai/docs/basics/text-to-speech-tts-fine-tuning); audio GRPO in NeMo RL for Qwen-Omni — [NeMo RL](https://docs.nvidia.com/nemo/rl/latest/guides/grpo-audio.html)
- Latency-aware distillation precedent (text): OpenEvidence distilled to a smaller model on Baseten for a reported 23x end-to-end speedup — [Baseten Q&A](https://www.baseten.co/blog/a-q-a-from-inference-to-training-the-inside-story-of-baseten-s-newest-product/); Applied Compute self-distillation — [aVenture/SiliconANGLE](https://aventure.vc/news/2026-11-04-ai-cloud-startup-applied-compute-raises-350m-after-reaching-key-revenue-milestone)
- Tinker cookbook includes an Inkling audio section; Inkling takes audio input (one source mentions an audio output flow head, unverified) — [Tinker docs](https://tinker-docs.thinkingmachines.ai/); [Decrypt](https://decrypt.co/373671/mira-murati-inkling-ai-model-openai-open-source)
- World models: Decart Oasis 3 API $0.02/s, enterprise pricing on request, no fine-tuning product found — [TechCrunch](https://techcrunch.com/2026/06/10/decarts-new-world-model-can-simulate-hours-of-photorealistic-driving-with-some-caveats/); [W&B Decart case](https://wandb.ai/site/customers/decart/); Odyssey-2 Pro "fine-tune custom behaviors" claim only on a third-party listing — [SourceForge](https://sourceforge.net/software/product/GWM-1/)

### Inferences
- A Semafore analog of Applied Compute for realtime models would be: (1) Tinker-compatible LoRA training API for open S2S/TTS/world models, (2) a caller-simulator environment hub seeded from customer call recordings (Perit/VAmoS pattern), (3) rewards on turn-taking timing, false barge-ins, felt latency and task outcome, (4) distillation to smaller/faster variants with latency measured on the same serving stack, (5) adapters hot-loaded on the realtime serving fleet with export allowed. Items 2-4 have no packaged competitor found.
- Closed voice vendors lock voices to their API; open-model customers who want a custom persona voice and do not want vendor custody are underserved.

### Gaps
- No vendor found selling turn-taking/barge-in tuning or latency-aware distillation for S2S as a product.
- No world-model customer fine-tuning service confirmed.
- Kyutai Moshi / Sesame fine-tuning services: not researched within budget.
