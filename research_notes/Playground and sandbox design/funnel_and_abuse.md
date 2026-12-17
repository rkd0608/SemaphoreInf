# Developer funnel (free try-out to paid) and abuse controls for AI API / GPU platforms

Research date: 2026-12-17. Primary (vendor) sources are marked [vendor]; third-party aggregators, forums and blogs are marked [3p] and should be checked again before being quoted externally. Several aggregator figures conflict; conflicts are noted inline.

## 1. Free credit amounts and conditions at signup (late 2026)

### Takeaway
The trend from 2025 to 2026 is away from unconditional signup cash. OpenAI, Together and (per a Dec 2026 tracker) Anthropic now give new API accounts no free credit, or require a $5 minimum purchase. Free access survives in three other forms instead: (a) small recurring quotas measured in time or requests (HF ZeroGPU minutes, Modal $30/month, Groq per-model request caps, ElevenLabs 10k credits/month); (b) a curated list of "try for free" models (Replicate); (c) a small one-time credit sized to about an hour of usage (Vapi and Retell, about $10 or roughly 60 minutes). Vendors call these tiers "best effort" and cut them when GPUs are scarce.

### Cited Findings
- **Hugging Face ZeroGPU [vendor]:** the daily GPU quota is 2 min for unauthenticated users, 5 min for a free account, 40 min for PRO and Team members and 60 min for Enterprise members. Queue priority is Low, Medium, Highest and Highest respectively. The quota resets 24 h after first use, and the docs state that "remaining quota directly impacts priority in ZeroGPU queues." PRO/Team/Enterprise users can go beyond the quota on prepaid credits at $1 per 10 GPU-minutes. The hardware is half of an RTX Pro 6000 Blackwell (48 GB) by default; the full card (`xlarge`) costs 2x quota. The default per-call GPU duration is 60 s and is configurable, and "Specifying shorter durations for quicker functions will improve queue priority." — [HF ZeroGPU docs](https://huggingface.co/docs/hub/spaces-zerogpu)
- HF ZeroGPU hosting gate [vendor]: a free account can host 2 ZeroGPU Spaces only if it is "in good standing (verified email, account older than 30 days)". PRO can host 10 and Team/Enterprise 50. — [HF ZeroGPU docs](https://huggingface.co/docs/hub/spaces-zerogpu)
- Older ZeroGPU figures (3.5 min free and 25 min PRO, described as "x7") still circulate [3p, outdated]. An HF staff forum reply from April 2026 reportedly mentions an extra request-count limit of 3 runs per day for free users (not verified in the docs). — [HF forum](https://discuss.huggingface.co/t/what-is-the-free-zerogpu-quota-for-1-space/178610), [HF forum](https://discuss.huggingface.co/t/what-is-the-daily-quota-for-zerogpu-for-pro-users/133470)
- **Modal [vendor]:** the Starter plan is $0 plus compute and includes $30 of compute per month. Model API tokens are not covered by that credit. Starter limits are 10 concurrent GPUs, 250 containers, 3 seats, 200 deployed apps, 5 crons, 1-day log retention and 1 TiB/month of egress. The pricing page does not say whether a card is required. — [Modal pricing](https://modal.com/pricing). Third-party sources say the credit needs no card and does not roll over. An older listing described $5 without a card and $30 with one [3p, possibly outdated]. — [aicreditmart](https://aicreditmart.com/ai-credits-providers/modal-free-tier-how-to-get-30-month-in-compute-credits-2026/)
- **Together AI [vendor]:** "does not currently offer free trials". Access requires buying at least $5 of credit, billing is prepaid with optional auto-recharge, and there is no negative balance or postpaid use. — [Together support](https://support.together.ai/articles/1862638756-changes-to-free-tier-and-billing-july-2025). This contradicts third-party claims of a $25 signup credit [3p], which are likely outdated. — [getaiperks](https://www.getaiperks.com/en/ai/together-ai-free-credits-2026)
- **Fireworks [vendor]:** the pricing page shows no signup-credit amount. Usage draws down prepaid credit. On-demand GPUs are billed per GPU-second at H100 $8.00/h, H200 $8.00/h and B200 $13.00/h, with no charge for start-up time; idle deployments scale to zero after 1 h, and region-restricted deployments cost 1.5x. — [Fireworks pricing](https://fireworks.ai/pricing). Third-party sources cite a one-time credit of $1 (some say $1-5) [3p]. — [apidog](https://apidog.com/blog/together-fireworks-groq-free-tiers/)
- **Groq:** the docs show Developer-plan base limits, for example `openai/gpt-oss-120b` at 10 RPM, 100 RPD, 8K TPM and 200K TPD, and Whisper at 7.2K audio-seconds/day. Free-plan values sit in a separate tab or account page that I could not extract [vendor]. — [Groq rate limits](https://console.groq.com/docs/rate-limits). Third-party sources say the free tier needs no card and cite llama-3.1-8b at 30 RPM, 14,400 RPD and 500K TPD [3p]. — [apidog](https://apidog.com/blog/together-fireworks-groq-free-tiers/)
- **Google Gemini API / AI Studio:** free-tier quotas were cut sharply in Dec 2025 (users reported about a 92% drop, e.g. Flash going from about 250 to 20 RPD). Logan Kilpatrick (Google) wrote on 2025-12-07: "We did turn down the free tier for some models in order to free up compute" for Gemini 3 Pro and Nano Banana Pro demand. He called the free tier "highly unstable and not likely to persist" and did not cite abuse. — [Google AI dev forum](https://discuss.ai.google.dev/t/do-they-really-think-we-wouldnt-notice-a-92-free-tier-quota/111262). A New Stack piece, which I could not verify, reports that paid-tier limits were later tripled while free-tier limits stayed the same. — [The New Stack](https://thenewstack.io/gemini-decisions-limit-triples/)
- **OpenAI:** new API accounts no longer get free trial credits. Forum posts attribute this to people creating multiple accounts. Phone verification is still needed for the first API key, and one number can be used for verification at most 3 times [3p forum, quoting the help centre]. — [OpenAI community](https://community.openai.com/t/didn-t-receive-any-free-trial-credits/693150). Checkmarx disclosed a bypass of the phone check that allowed unlimited free credit, and OpenAI fixed it so reused emails and phone numbers no longer earn the credit. — [SecurityWeek](https://www.securityweek.com/vulnerability-could-have-been-exploited-for-unlimited-free-credit-on-openai-accounts/)
- **Anthropic:** the free credit for new API accounts (historically about $5, tied to phone verification) was reportedly removed from the pricing page between 2026-11-30 and 2026-12-07, and a $5 minimum purchase is now required [3p tracker, not confirmed on the live Anthropic page]. — [usagepricing tracker](https://www.usagepricing.com/blueprint/activity/anthropic-2026-12-07-api-free-credits-removed); older policy: [Anthropic support](https://support.anthropic.com/en/articles/8994925-how-do-i-claim-my-free-credits)
- **Replicate [vendor]:** the "Try for Free" models can be run "without purchasing credit" after you create an account, with "no credit card", but only "for a limited number of runs" (count not stated). The list is curated: Imagen 4, FLUX variants, Ideogram v3 turbo, minimax video-01, and Topaz upscalers. Otherwise Replicate requires prepaid credit. — [Replicate try-for-free](https://replicate.com/collections/try-for-free), [Replicate prepaid credit](https://replicate.com/docs/topics/billing/prepaid-credit). Third-party sources report 1 req/s and 6 req/min without billing [3p]. — [free-llm.com](https://free-llm.com/api/replicate)
- **fal:** third-party sources quote signup credits of about $10-20, and the figures conflict. I found no primary source. — [tryagi](https://tryagi.github.io/docs/generative-media), [perkstack](https://perkstack.co/blog/free-ai-api-credits)
- **RunPod:** no self-serve free credit. A randomized bonus of $5-500 reportedly unlocks after the first $10 spend, and a payment method is needed before deploying GPUs [3p]. The official startup and research credit programs are by application. — [aicreditmart](https://aicreditmart.com/ai-credits-providers/how-to-get-5-500-in-runpod-free-credits-for-new-users-2026/), [RunPod startup program](https://runpod.io/startup-program)
- **ElevenLabs [vendor]:** the Free plan gives 10,000 credits/month. The Commercial License is listed as a Starter feature, which implies Free is non-commercial. Enterprise is "contact sales" (custom DPA/SLA, BAA, SSO). — [ElevenLabs pricing](https://elevenlabs.io/pricing). A third-party source says Agents get about 15 min/month on Free [3p]. — [devtoollab](https://devtoollab.com/blog/best-ai-voice-agent-platforms)
- **Vapi:** Vapi support says every new account gets $10 of free credit; one listing equates this to about 60 min. Other sources cite $5 (conflict). — [Vapi support](https://support.vapi.ai/t/23184461/free-credits-upon-registration)
- **Retell:** $10 of free credit (about 60 min) and 20 free concurrent calls. A payment method is needed after the trial [3p, Retell's own comparison blog]. — [Retell blog](https://www.retellai.com/blog/vapi-vs-elevenlabs), [Retell community](https://community.retellai.com/t/getting-out-of-free-trial/324)

### Inferences
- For a GPU-heavy realtime product, the sustainable pattern is the HF/Modal one: a small recurring allowance measured in GPU time, with queue priority tied to tier and remaining quota. A large one-time cash credit is the pattern that got abused and then withdrawn (OpenAI, Together, Anthropic).
- About $10, or roughly 60 minutes, is the going rate for voice-agent try-outs (Vapi, Retell). Free voice minutes are typically far below 1 GPU-hour per user.
- Marking the free tier as "best effort / may change" (Google) keeps the option to cut it under load, but cutting it without notice drew a heavy developer backlash.

### Gaps
- Groq free-plan numbers and OpenAI's current policy could not be confirmed from primary pages. fal's credit amount is unverified. Anthropic's removal is confirmed only by a third-party tracker.
- Card-required status is unstated on most official pricing pages (Modal, ElevenLabs, Groq).

## 2. Abuse controls and published incidents

### Takeaway
The controls that recur are: identity friction (phone verification with a cap of 3 uses per number at OpenAI, verified email plus a 30-day account age at HF, prepaid minimums at Together, Anthropic and Replicate); tiered daily quotas with lower queue priority for anonymous and free users (HF); per-call duration caps (HF's 60 s default); bans on non-interactive use (Colab); and, for voice and telephony, per-IP and per-destination rate limits, reCAPTCHA, and country allow-lists (Retell, Twilio). Vendors deliberately keep their detection methods vague (Colab).

### Cited Findings
- **Google Colab [vendor]:** free runtimes without compute units "may be terminated at any time without warning" for SSH or remote desktop, for driving a web UI instead of the notebook, and for running distributed workers. All runtimes ban crypto mining, proxies, torrenting, password cracking, "using multiple accounts to get around restrictions" and "using containerization to evade anti-abuse policies." Colab will not detail its abuse detection because bad actors exploit the subsidy. Limits are dynamic and unpublished, with a maximum runtime of 12 h, and "interactive compute" gets priority. — [Colab FAQ](https://research.google.com/colaboratory/faq.html)
- Colab's lead described the free tier as among the largest GPU subsidies and restricted non-interactive web-UI use (Stable Diffusion UIs) for that reason. Separately, Colab banned deepfake training in 2022. — [Decrypt](https://decrypt.co/197428/google-colab-stable-diffusion-web-ui-ban?amp=1), [Slashdot](https://tech.slashdot.org/story/22/05/30/2123216/google-quietly-bans-deepfake-training-projects-on-colab)
- **Free-tier crypto mining (older, 2021-2023):** mining gangs abused free tiers of CI and cloud platforms at scale. — [The Record](https://therecord.media/crypto-mining-gangs-are-running-amok-on-free-cloud-computing-platforms/). Sysdig documented "freejacking" of Google Vertex AI notebooks to mine on GPUs. — [Sysdig](https://sysdig.com/blog/googles-vertex-ai-platform-freejacked)
- **Voice demo traffic pumping (2026-08-15) [vendor blog, Twilio]:** a public voice-AI demo exposed an unauthenticated `/api/call` endpoint. In about 4 h, 1,008 requests created 921 calls, of which 903 completed, almost all to Israeli +972229 numbers across 156 destinations, for about 30 h of connected time. Cost was $971.50 on Twilio plus $10.58 on Gemini, $982.08 in total. Signature validation alone would not have stopped it. The recommended mitigations are:
  - require auth on endpoints that place calls, and keep outbound calling off by default;
  - cap call duration both at the carrier and with a server timer;
  - rate-limit per number, per IP and per user, with global concurrency, global daily-call and daily-cost caps (per-number limits alone failed because the attacker rotated destinations);
  - restrict destination countries;
  - set usage triggers that automatically disable calling;
  - run each demo in its own subaccount;
  - log trusted IPs and hashed destinations.
  
  — [Twilio blog](https://www.twilio.com/en-us/blog/developers/best-practices/secure-voice-agent-demos)
- **Retell [vendor]:** fraud protection on public keys rate-limits by caller IP combined with destination number for web-initiated calls and SMS, and reCAPTCHA is recommended alongside it. Inbound and outbound country allow-lists are available. Sanctioned countries (CU, IR, KP, SY, RU, BY, VE) are always blocked. No numeric limits are published. — [Retell fraud protection](https://docs.retellai.com/reliability/fraud-protection)
- **Telnyx [vendor]:** unverified accounts can dial out only to their own verified number, and machine-generated speech carries an abuse-report notice. — [Telnyx L1 restrictions](https://developers.telnyx.com/docs/voice/programmable-voice/l1-accounts-restirctions)
- **ElevenLabs [vendor]:** its terms allow reclaiming phone numbers when a trial ends or when a fraud or abuse measure requires it. — [ElevenLabs Reception terms](https://elevenlabs.io/reception-by-elevenagents-terms)
- **Card-free trials with risk scoring:** Persona's case study says Dust used phone-risk scoring (allow, flag or block) to keep a free trial without requiring a card [vendor case study]. — [Persona/Dust](https://withpersona.com/customers/dust)
- **Automated flags:** a Gemini user reported that an automated anti-abuse system set their free quota to zero (single anecdote). — [Google AI dev forum](https://discuss.ai.google.dev/t/urgent-long-time-gemini-pro-subscriber-blocked-from-free-api-tier-due-to-ai-assistants-error-during-development-learning/109317)
- **Load shedding:** Google cut free quotas to free compute for new launches (see section 1), and Sesame's demo showed "trying to scale to capacity" messages at launch [3p]. — [Google forum](https://discuss.ai.google.dev/t/do-they-really-think-we-wouldnt-notice-a-92-free-tier-quota/111262), [aisotools](https://aisotools.com/blog/sesame-ai-review-2026)

### Inferences
- For Semafore's realtime and voice playground:
  - Never let the playground place PSTN calls, or limit it to the user's own verified number (the Telnyx pattern).
  - Keep the playground on WebRTC in the browser.
  - Cap session length, set a global daily cost cap with an automatic kill switch, and limit concurrency per IP and per account.
  - Put free and anonymous traffic in a low-priority queue that is shed first.
- Recurring GPU-minute quotas plus a prepaid minimum to go beyond them appear to keep abuse bounded: there is no cash balance to farm, and multi-account farming yields only minutes per day.

### Gaps
- I found no published 2025-2026 postmortems of crypto mining on AI GPU platforms (HF, Modal, RunPod). The mining incidents found date from 2021-2023.
- Device fingerprinting and Turnstile use by AI vendors is not publicly documented. Only Retell's reCAPTCHA recommendation is on record.

## 3. Anonymous try-outs (no sign-in)

### Takeaway
Anonymous use of expensive models exists but is tightly rationed. HF ZeroGPU gives unauthenticated users 2 GPU-min/day at low queue priority. Showcase voice demos (Sesame) need no account but are capacity-limited and carry no commercial licence. Most API vendors require sign-in even for the playground.

### Cited Findings
- HF ZeroGPU: unauthenticated users get 2 min/day at Low priority, versus 5 min at Medium for free accounts. — [HF ZeroGPU docs](https://huggingface.co/docs/hub/spaces-zerogpu)
- Sesame's browser demo needed no account in most cases, is "a showcase, not a free commercial licence", and has hit capacity limits. The later Research Preview app has a 30 min/day talk cap on Free [3p]. — [aisotools](https://aisotools.com/blog/sesame-ai-review-2026), [lilachbullock](https://www.lilachbullock.com/is-sesame-ai-free/)
- Replicate's free runs require an account but no card. — [Replicate](https://replicate.com/collections/try-for-free)

### Inferences
- A sensible ladder is: anonymous (one short session, about 1-2 min, low priority, capped clip length) → signed-in with verified email (a few minutes per day) → card or prepaid (quota extension). The HF ladder shows the pattern.

### Gaps
- I found no sources on watermarking or demo-clip-length policies for anonymous use. ElevenLabs' and Hume's anonymous demo limits were not found.

## 4. Funnel design: playground, code, keys and activation metrics

### Takeaway
The public evidence is mostly vendor marketing. Time-to-first-call (TTFC) is the activation metric cited most often. Postman reports that a pre-built runnable request makes the first call 1.7-56x faster.

### Cited Findings
- Postman: developers made a successful call 1.7 to 56 times faster when using a forked collection, because familiar, ready-made requests reduce cognitive load [vendor]. — [Postman blog](https://blog.postman.com/improve-your-time-to-first-api-call-by-20x/). PayPal reports TTFC fell from hours to 1 min, and Paddle reports a 50% reduction [vendor case studies]. — [Postman/PayPal](https://www.postman.com/customer-stories/paypal/), [Postman/Paddle](https://www.postman.com/case-studies/paddle/)
- TTFC (also called TTHW or TTFAC) is defined as the time from registration to the first successful request. Practitioners advise tracking the median and the drop-off at each step [3p]. — [Nordic APIs](https://nordicapis.com/why-time-to-first-call-is-a-vital-api-metric/), [AWS Builder Center](https://builder.aws.com/content/3LV053R11HacT3TcHCuX9vmGTuv/measure-activation-by-time-to-first-successful-call-not-by-signups)
- Google's own framing is that the free tier exists so developers can "quickly test the model and then switch over to the paid API" (Kilpatrick, Dec 2025). — [Google AI dev forum](https://discuss.ai.google.dev/t/do-they-really-think-we-wouldnt-notice-a-92-free-tier-quota/111262)

### Inferences
- Put "Get code" (curl, Python, JS, prefilled with the exact playground parameters) and "Create API key" inside the playground, so a playground session turns into the first API call. Measure TTFC from first playground use to first authenticated API call.

### Gaps
- I found no AI vendor that publicly cites playground-to-API conversion rates or activation numbers. Analyst PLG benchmarks (OpenView, a16z, Sacra) were not reached within this research budget.

## 5. Upsell to dedicated / enterprise

### Takeaway
Vendors put self-serve dedicated deployment next to "talk to us" options for sovereign or enterprise tiers. The pricing page explains when to move to dedicated (sustained traffic, consistent latency, isolation).

### Cited Findings
- Fireworks suggests dedicated deployments when "sustained traffic makes GPU billing more economical", when consistent latency or isolated GPUs are needed, or when a model is unsupported on serverless. Sovereign, Dedicated Training and Nexus Enterprise are "Talk to us" with custom pricing. Per-second GPU prices are on the same page. — [Fireworks pricing](https://fireworks.ai/pricing)
- ElevenLabs Enterprise is contact-sales for DPA/SLA, BAA, SSO and more than 11 seats. — [ElevenLabs pricing](https://elevenlabs.io/pricing)
- HF converts heavy users through a paid quota extension: PRO, 8x the quota, highest priority, then $1 per 10 min. — [HF ZeroGPU docs](https://huggingface.co/docs/hub/spaces-zerogpu)

### Inferences
- A playground that shows queue wait and priority makes the paid tier's value visible ("skip the queue"), as HF does.
- Placing per-second dedicated prices next to the serverless prices lets a user do the break-even calculation themselves.

### Gaps
- I found no public data on how often model-page or playground visitors pick contact-sales versus self-serve dedicated.

## 6. Sharing and viral loops

### Takeaway
The evidence here is thin. HF Spaces is the clearest example: hosted public demos that anyone can use, running on ZeroGPU, with the visitor's quota paying for the compute rather than the host's.

### Cited Findings
- On HF, any user can use ZeroGPU Spaces, and usage counts against the *visitor's* daily quota, with priority set by the visitor's tier. HF encourages building "viral AI apps" on ZeroGPU. — [HF ZeroGPU docs](https://huggingface.co/docs/hub/spaces-zerogpu), [HF blog](https://huggingface.co/blog/victor/building-zerogpu-spaces-autonomously)
- Replicate has a "share a prediction" feature (docs page not reviewed). — [Replicate prepaid credit docs index](https://replicate.com/docs/topics/billing/prepaid-credit)
- A Sesame-powered startup (Vogent, YC) shows that showcase demos lead to developer interest even without a self-serve API [3p]. — [YC launch](https://www.ycombinator.com/launches/NEm-vogent-insanely-realistic-voice-agents-powered-by-sesame)

### Inferences
- Billing shared demos to the visitor's quota, not the creator's, makes virality safe for GPU spend. Shared links and embeds should inherit the anonymous-tier caps.

### Gaps
- Embeddable widget policies (ElevenLabs agent widget, Vapi web widget) and public gallery conversion data were not researched within the tool budget.
