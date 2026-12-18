# Developer sandboxes and test modes (as of 2026-12-17)

Scope: how platforms let developers try things safely and in isolation, and what maps onto Semafore (realtime GPU apps, prepaid credits, API keys). All facts below were read from the cited pages on 2026-12-17 unless marked otherwise.

## What isolation do they provide (data, billing, rate limits, network)?

### Takeaway
There are three different isolation models: (1) a parallel "test universe" with its own keys and data where nothing real happens (Stripe sandboxes, Twilio test credentials); (2) scoped partitions of the real account with their own limits and budgets (OpenAI projects, Anthropic workspaces, Gemini projects, Modal environments, Vercel/Railway environments); (3) per-session isolated compute (Modal Sandboxes, E2B, Daytona). Only (3) and the real-account partitions run real compute; the test universes simulate outcomes.

### Cited Findings
**Stripe (test universe, full data + settings isolation)**
- A sandbox is "an isolated test environment"; payments in it are not processed by card networks or payment providers — [Stripe Sandboxes](https://docs.stripe.com/sandboxes)
- Objects in a sandbox and in live mode are not accessible to each other (a test Product cannot be part of a live payment); sandbox and live use separate API keys — [Stripe API keys](https://docs.stripe.com/keys)
- General sandboxes (up to 5 per account; the legacy test-mode sandbox does not count) isolate settings completely, copying settings from live mode at creation time. The legacy test-mode sandbox shares settings with live mode, so Dashboard changes there can affect live — [Stripe testing use cases](https://docs.stripe.com/testing-use-cases)
- Stripe recommends separate sandboxes for local development and CI so automated tests don't affect each other's settings or data — [Stripe Sandboxes](https://docs.stripe.com/sandboxes)
- Rate limits are "consistent" between sandboxes and the legacy sandbox (no special higher/lower test limit stated) — [Stripe testing use cases](https://docs.stripe.com/testing-use-cases)
- Access control is per sandbox: Private (admins only), Developer, or All team members; external users (agencies) can be invited to a sandbox without live-mode access — [Stripe testing use cases](https://docs.stripe.com/testing-use-cases); [Stripe Sandboxes](https://docs.stripe.com/sandboxes)
- Stripe does not email customers from sandboxes by default (no receipt emails) — [Stripe testing use cases](https://docs.stripe.com/testing-use-cases)
- The Stripe CLI can provision an anonymous sandbox with working API keys without account registration (`stripe sandbox create`) — [Stripe Sandboxes](https://docs.stripe.com/sandboxes)

**Twilio test credentials (test universe, nothing real happens)**
- Test-credential requests incur no charges, don't change account state, and are not connected to real phone numbers; they cannot use live resources (e.g. a live number as `From`) — [Twilio test credentials](https://www.twilio.com/docs/iam/test-credentials)
- No call is placed, so the voice `Url` is never fetched and no TwiML runs; status callbacks are not triggered — [Twilio test credentials](https://www.twilio.com/docs/iam/test-credentials)

**Twilio trial accounts (real account, restricted)**
- Trial: product-specific free units (e.g. 100 SMS, 100 WhatsApp, 3,000 emails, 75 voice minutes), expires 30 days after sign-up; send/receive only with verified numbers (max 5); SMS/voice restricted to sign-up country; Twilio-provided templates only, no custom bodies — [Twilio free trial guide](https://www.twilio.com/docs/messaging/guides/how-to-use-your-free-trial-account)

**Model API vendors (real account, partitioned limits)**
- OpenAI: rate limits apply to organizations and projects; spend limits can be set per organization or per project, and a project hard spend limit returns 429 — [OpenAI rate limits](https://developers.openai.com/api/docs/guides/rate-limits)
- Anthropic: limits enforced at organization level; admins can set lower spend and rate limits per workspace, and org-wide limits always apply. Response header `anthropic-workspace-id` reports which workspace a key resolved to — [Claude API rate limits](https://platform.claude.com/docs/en/api/rate-limits)
- Anthropic caveat: a spend limit on the default workspace may not stop Console playground usage; the org limit does — [Claude API rate limits](https://platform.claude.com/docs/en/api/rate-limits)
- Gemini: "Rate limits are applied per project, not per API key"; more keys in one project don't add quota — [Gemini rate limits](https://aistudio.google.com/docs/rate-limits)

**Modal environments (real account, partitioned)**
- Environments subdivide a workspace so the same App can run as separate `dev`/`prod` instances with no code change; Apps, Secrets, and object lookups (Dicts, Volumes) are scoped per environment; cross-environment lookups need explicit `environment_name` and are blocked for Restricted environments; up to 1,500 environments per workspace; each environment has a web URL suffix — [Modal environments](https://modal.com/docs/guide/environments)

**Per-session compute sandboxes**
- Modal Sandboxes: isolated environments for untrusted code, as gVisor containers or hardware-virtualized microVMs — [Modal Sandboxes guide](https://modal.com/docs/guide/sandboxes)
- E2B: sandboxes are "isolated Linux VMs" — [E2B sandbox docs](https://docs.e2b.dev/sandbox) (Firecracker not confirmed on the pages read)
- Daytona: each sandbox has its own kernel, filesystem, network stack and allocated vCPU/RAM/disk; Linux containers by default, with VM, Windows, macOS and GPU options — [Daytona sandbox management](https://www.daytona.io/docs/en/sandbox-management)

**Preview/ephemeral app environments**
- Vercel Preview deployments use Preview-scoped env vars (not Production ones), per-branch overrides possible; previews are protected by Vercel Authentication by default and get `X-Robots-Tag: noindex` — [Vercel environments](https://vercel.com/docs/deployments/environments)
- Vercel warns a "staged production deployment" uses production env vars, so tests can hit production data; use a custom environment or preview branch with staging credentials for separation — [Vercel environments](https://vercel.com/docs/deployments/environments)
- Railway PR environments are isolated instances of your services, created per PR — [Railway environments](https://docs.railway.com/guides/environments)

### Inferences
- For Semafore, "sandbox" can't be a pure Stripe-style simulation for the core product: the thing being tried is GPU inference, which is only meaningful when it actually runs. Simulation fits the control plane (billing, webhooks, key handling, error paths), not the model output.
- The Anthropic/OpenAI/Gemini pattern (partition the real account into projects/workspaces with their own spend and rate caps) is the closest fit for "try your app before production" on Semafore, because it reuses real compute and real metering but bounds blast radius.
- Data separation matters: Stripe's legacy test mode leaking settings into live is a cautionary example; Semafore environments should not share mutable config with production.

### Gaps
- Network isolation details (egress controls) for Modal/E2B/Daytona were not on the pages read.
- Whether Stripe sandboxes have separate rate limit numbers from live (page only says "consistent").

## How are sandbox/test keys distinguished, and what can't you do in a sandbox?

### Takeaway
The strongest pattern is key prefixes that encode mode (`sk_test_` vs `sk_live_`) plus a Dashboard mode switch/banner; scoped-partition vendors instead rely on project/workspace IDs and response headers. Test universes block or fake anything with real-world side effects.

### Cited Findings
- Stripe sandbox keys start `pk_test_` / `sk_test_`; live keys `pk_live_` and `sk_live_`/`rk_live_` (`rk_` = restricted permissions); organization keys `sk_org_test_` / `sk_org_live_` — [Stripe API keys](https://docs.stripe.com/keys)
- Stripe: sandbox secret keys can always be revealed again; live secret keys are shown once only — [Stripe API keys](https://docs.stripe.com/keys)
- Stripe Dashboard: pages show a notification and disable live settings when in the legacy test-mode sandbox; "If a page doesn't display the notification, assume that your changes also affect live mode unless you see a test data banner" — [Stripe testing use cases](https://docs.stripe.com/testing-use-cases)
- Stripe sandbox limits: no IC+ pricing tests; no connections between a Connect platform's sandbox and connected-account sandboxes; Identity performs no verification checks; can't accept real payment methods — [Stripe Sandboxes](https://docs.stripe.com/sandboxes); [Stripe testing use cases](https://docs.stripe.com/testing-use-cases)
- Stripe test cards are valid only in sandboxes; specific card numbers/CVCs simulate failures; test helpers simulate payouts, disputes and fraud warnings; Billing "simulations" move time forward so subscriptions change state and fire webhooks (test clocks) — [Stripe testing use cases](https://docs.stripe.com/testing-use-cases)
- Twilio test credentials are a separate credential pair under API keys & tokens; can't be used to sign in to the Twilio CLI; only 4 endpoints work (buy number, send SMS, make call, Lookup), everything else returns 403 — [Twilio test credentials](https://www.twilio.com/docs/iam/test-credentials)
- Twilio magic numbers deterministically trigger outcomes, e.g. `+15005550006` valid, `+15005550001` invalid, `+15005550004` blocked, `+15005550009` can't receive SMS; magic inputs work only with test credentials; `MessagingServiceSid` not supported — [Twilio test credentials](https://www.twilio.com/docs/iam/test-credentials)
- Twilio trial upgrade is via a "Trial" banner / "Upgrade your account" in Console — [Twilio free trial guide](https://www.twilio.com/docs/messaging/guides/how-to-use-your-free-trial-account)
- Anthropic: `anthropic-workspace-id` response header identifies the workspace of the key used — [Claude API rate limits](https://platform.claude.com/docs/en/api/rate-limits)

### Inferences
- Semafore should encode environment in its API key prefix (e.g. `sema_test_…` / `sema_live_…` or per-environment prefix) and echo the environment in a response header, and show a persistent banner in the console for non-production environments. This makes misuse obvious in logs and secret scanners.
- A Twilio-style "magic input" set is valuable for realtime clients: deterministic session outcomes (accepted, no capacity/503, credit exhausted, auth failure, mid-session drop) that test SDK error handling without a GPU.

### Gaps
- The "Sent from your Twilio trial account" SMS prefix and voice preface: widely known historically but not mentioned on the current trial guide — unverified as of Dec 2026.
- Visual details of Stripe's sandbox banner (colour/text) not captured.

## Are sandboxes free, metered, or capped? Lifetimes and auto-cleanup

### Takeaway
Simulated test modes are free and unmetered; real-compute sandboxes are metered per second with one-time starter credits, concurrency caps, and short default lifetimes (Modal 5 min default, E2B 1 h on free plan) with explicit extension and auto-cleanup.

### Cited Findings
**Free/simulated**
- Twilio test credentials: no charges — [Twilio test credentials](https://www.twilio.com/docs/iam/test-credentials)
- Stripe sandboxes: no real money movement; test data can be bulk-deleted from Developers > Overview (Meters must be deleted manually); sandboxes are temporarily unusable during deletion — [Stripe testing use cases](https://docs.stripe.com/testing-use-cases)

**Free tiers / trial credits on real usage**
- OpenAI tiers: Free (allowed geography, $100/month usage limit), Build ($5 purchased, $500/mo), Launch ($100, $5,000/mo), Grow ($500, $200,000/mo); tiers upgrade automatically with total credit purchases — [OpenAI rate limits](https://developers.openai.com/api/docs/guides/rate-limits)
- Anthropic: new orgs may start in an "Evaluation" tier with below-standard limits; Start/Build/Scale monthly spend caps $500/$1,000/$200,000; at cap, API returns 429 `enforced_spend_limit_reached` until the 1st of next month; user-set limits below cap return 400 — [Claude API rate limits](https://platform.claude.com/docs/en/api/rate-limits)
- Gemini: Free tier needs an active project or free trial; Tier 1 needs $5 prepaid; Tier 2 $100; Tier 3 $1,000 (postpay also has 3/30 day waiting periods) — [Gemini rate limits](https://aistudio.google.com/docs/rate-limits)
- Twilio trial: free units, 30-day expiry — [Twilio free trial guide](https://www.twilio.com/docs/messaging/guides/how-to-use-your-free-trial-account)
- LiveKit Cloud Build plan ($0/mo): 1,000 agent session minutes, 5 concurrent agent sessions, 5,000 WebRTC minutes, $2.50 inference credits, 1 agent deployment, 0 non-production deployments, 1 free US number; Ship $50/mo (20 concurrent sessions), Scale $500/mo (up to 600) — [LiveKit pricing](https://livekit.com/pricing)
- LiveKit agent sessions billed per second with a 10-second minimum, metered from agent connect to room end/agent disconnect — [LiveKit billing](https://docs.livekit.io/home/cloud/billing/)
- Vapi: sources conflict — current pricing page advertises $5 free credits; older docs/community cite $10. One free US number (inbound only, no outbound campaigns) per current free-telephony guide; other sources say 5 or 10 — [Vapi free telephony](https://docs.vapi.ai/free-telephony); [Vapi pricing](https://vapi.ai/pricing?aff=sign-up-now); [Vapi support thread](https://support.vapi.ai/t/23184461/free-credits-upon-registration). Vapi offers "Simulations" to test agents before customers call — [Vapi intro](https://docs.vapi.ai/quickstart/introduction)

**Compute sandboxes**
- Modal Sandbox: `timeout` default 300 s, up to 24 h; `idle_timeout` optional (default None); `gpu` parameter reserves a GPU; billed at the greater of requested or actual resources — [Modal Sandbox SDK](https://modal.com/docs/sdk/py/latest/Sandbox); [Modal Sandboxes guide](https://modal.com/docs/guide/sandboxes)
- Modal exec output retained 10 minutes; ~150-200 concurrent execs/s per Sandbox — [Modal sandbox spawn](https://modal.com/docs/guide/sandbox-spawn)
- E2B: Hobby $0 with one-time $100 credits (some accounts must verify with a $5 card payment); per-second billing $0.000014/vCPU-s, $0.0000045/GiB-s; max session 1 h (Hobby) / 24 h (Pro); 10 concurrent (Hobby), 100 (Pro, expandable to 1,100) — [E2B pricing](https://e2b.dev/pricing)
- E2B lifecycle: timeout set at create, extended with `setTimeout` (resets from call time); can auto-pause on timeout preserving full state; `kill` anytime — [E2B sandbox docs](https://docs.e2b.dev/sandbox)
- Daytona: $200 free compute, no card; per-second billing; vCPU $0.0504/h, memory $0.0162/GiB/h; preemptible GPUs e.g. H100 $2.47/h, L40S $1.14/h — [Daytona pricing](https://www.daytona.io/pricing)
- Daytona defaults 1 vCPU/1 GB/3 GiB; GPU sandboxes are ephemeral (`auto_delete_interval=0`); spot GPU sandboxes can be evicted without notice (`spotEvictedAt`), retrievable 24 h; lifecycle supports auto-stop/pause/archive/delete and wall-clock TTL — [Daytona sandbox management](https://www.daytona.io/docs/en/sandbox-management)

**Ephemeral app environments**
- Modal ephemeral Apps (`modal run`) stop automatically when the calling program exits or the client disconnects; `modal serve` live-updates on file change and runs until Ctrl-C, with a temporary public URL — [Modal apps](https://modal.com/docs/guide/apps); [Modal web endpoints](https://modal.com/docs/guide/webhooks)
- Railway PR environments are deleted when the PR merges or closes; "focused" mode deploys only services touched by the PR — [Railway environments](https://docs.railway.com/guides/environments)
- Vercel custom environments: Pro 1 included per project, Enterprise 12, extra packs of 5 for $50/mo — [Vercel environments](https://vercel.com/docs/deployments/environments)

### Inferences
- Everyone who offers real GPU/compute "trial" bounds it three ways: a one-time credit grant, a concurrency cap (often 5-10), and a short session lifetime with auto-cleanup. Semafore's prepaid-credit model already has the ledger for the first; it needs per-environment concurrency caps and a hard max session length for trial/dev sessions.
- LiveKit's "0 non-production deployments" on free plan shows a realtime vendor gating dev/prod split behind paid plans; Semafore could instead give one dev environment free but with low concurrency and short idle timeouts, since idle GPU is the real cost.
- Modal's 300 s default sandbox lifetime and E2B's 1 h Hobby cap are useful reference points for a trial realtime session cap (e.g. minutes, not hours).

### Gaps
- Daytona's default auto-stop interval was not shown on the page read.
- Modal free monthly credit amount not fetched this round.
- Daily dev rooms, Retell AI test calls, Netlify Deploy Previews and Fly.io review apps were not researched (budget); no claims made.

## How do developers promote from sandbox to production?

### Takeaway
The dominant pattern is "same code, swap the key / environment variable": Stripe switches `sk_test_` to a live key, Modal/Vercel deploy the same code into a different named environment, Twilio upgrades the same account in place. Vercel additionally lets you promote an already-built deployment.

### Cited Findings
- Stripe: to go live, exit the sandbox, use live keys; replace `pk_test_` with `pk_live_` client-side; create a least-privilege live secret key; supply keys from a secrets vault/env var; re-create webhook endpoints and copy new signing secrets; follow go-live checklist — [Stripe API keys](https://docs.stripe.com/keys); [Stripe testing use cases](https://docs.stripe.com/testing-use-cases)
- Stripe: "Being in a sandbox in the Dashboard doesn't affect your integration code. Your test and live mode API keys affect the behavior of your code." — [Stripe testing use cases](https://docs.stripe.com/testing-use-cases)
- Stripe recommends using sandbox request logs per key to determine the minimal permissions for the live key — [Stripe API keys](https://docs.stripe.com/keys)
- Modal: same App deployed to `dev` and `prod` environments without code changes; select via `--env`, `modal config set-environment`, or `MODAL_ENVIRONMENT` — [Modal environments](https://modal.com/docs/guide/environments)
- Vercel: preview deployment can be "Promoted to Production" (rebuilds with production env vars), or a staged production build can be promoted without rebuilding — [Vercel environments](https://vercel.com/docs/deployments/environments)
- Twilio: upgrade in place (profile, address, starting balance, payment details); removes verified-recipient restriction — [Twilio free trial guide](https://www.twilio.com/docs/messaging/guides/how-to-use-your-free-trial-account)
- OpenAI/Gemini/Anthropic: no separate test universe; production readiness is tier promotion driven by cumulative credit purchases/usage history — [OpenAI rate limits](https://developers.openai.com/api/docs/guides/rate-limits); [Gemini rate limits](https://aistudio.google.com/docs/rate-limits); [Claude API rate limits](https://platform.claude.com/docs/en/api/rate-limits)

### Inferences
- Semafore should make "promote" a first-class action: an app version validated in a dev/preview environment is promoted (same image, same weights digest) to production, mirroring Vercel's no-rebuild promotion, while client code only swaps the key.
- Tier promotion by credit purchases (OpenAI/Gemini) maps cleanly onto Semafore's prepaid credit ledger as an anti-abuse ramp for concurrency.

### Gaps
- Stripe test clocks API specifics (limits per clock, advance granularity) were not fetched; only "simulations move time forward" was confirmed.

## Which patterns map onto a GPU realtime platform where real GPU time costs money?

### Takeaway
Split the problem: simulate the control plane for free (test keys, deterministic magic inputs, fake billing/time), but give the data plane (actual model inference) a real, metered, capped environment. Free trial = small one-time credit plus low concurrency and short session caps, not unmetered GPU.

### Cited Findings (evidence base for the mapping)
- Simulated-outcome pattern with zero cost: Twilio test credentials never place calls or run TwiML — [Twilio test credentials](https://www.twilio.com/docs/iam/test-credentials); Stripe sandboxes never hit card networks — [Stripe Sandboxes](https://docs.stripe.com/sandboxes)
- Deterministic failure injection: Stripe failure cards, Twilio magic numbers — [Stripe testing use cases](https://docs.stripe.com/testing-use-cases); [Twilio test credentials](https://www.twilio.com/docs/iam/test-credentials)
- Time simulation for billing state machines (Stripe Billing simulations) — [Stripe testing use cases](https://docs.stripe.com/testing-use-cases)
- Real GPU sandbox with short default lifetime and per-second metering: Modal (`gpu`, 300 s default, 24 h max) — [Modal Sandbox SDK](https://modal.com/docs/sdk/py/latest/Sandbox); Daytona GPU sandboxes ephemeral, preemptible pricing — [Daytona sandbox management](https://www.daytona.io/docs/en/sandbox-management); [Daytona pricing](https://www.daytona.io/pricing)
- Realtime vendor free plan = included minutes + low concurrency: LiveKit Build 1,000 agent minutes, 5 concurrent sessions — [LiveKit pricing](https://livekit.com/pricing)
- Spend/rate caps per partition returning 429: OpenAI project spend limit; Anthropic workspace limits — [OpenAI rate limits](https://developers.openai.com/api/docs/guides/rate-limits); [Claude API rate limits](https://platform.claude.com/docs/en/api/rate-limits)
- Ephemeral dev serving with hot reload until Ctrl-C (`modal serve`) — [Modal web endpoints](https://modal.com/docs/guide/webhooks)
- Per-PR ephemeral environments auto-deleted on merge (Railway) — [Railway environments](https://docs.railway.com/guides/environments)

### Inferences (proposed mapping for Semafore; not sourced facts)
- **Can be simulated (free, no GPU):** API key auth and scopes; session admission responses (accept, capacity 503, credit-exhausted, rate-limited); webhook/event delivery; billing ledger, grace/suspension state machine (with a "clock advance" helper like Stripe simulations); SDK reconnect/drop handling via magic session parameters; a stub "echo/loopback" realtime model on CPU so clients can test WebRTC/WS plumbing.
- **Must be real (costs GPU):** model quality, latency/TTFT, voice quality, the customer's own app image and weights loading, cold start. Offer these through (a) a hosted playground on Semafore's shared catalog models (already pooled/warm, cheap per user), and (b) a per-org `dev` environment where customer apps run on real GPUs, metered against the same prepaid credits, with low concurrency (1-2 replicas), short idle timeout, max session length, and auto-teardown — the Modal `serve`/Railway-PR pattern.
- **Keys:** separate key prefixes per environment (`test` simulated vs `live`), plus an environment response header and console banner (Stripe/Anthropic pattern). Test keys must never be able to allocate GPU.
- **Free tier:** one-time starter credit (E2B $100, Daytona $200, Vapi $5-10, LiveKit included minutes) drawn from the existing prepaid ledger rather than a separate "free" path; card/identity verification before credit (E2B's $5 verification) to limit GPU abuse.
- **Promotion:** promote the exact validated app version (image + weights digest) from dev to prod without rebuild (Vercel staged promotion); client code only changes key.
- **Isolation for customer code:** if Semafore ever runs untrusted customer code in shared trial capacity, Modal (gVisor/microVM), E2B (VMs) and Daytona (own kernel) show the bar is VM-grade or gVisor isolation, not plain containers.

### Gaps
- No source found on how realtime vendors (LiveKit, Vapi) separate test vs live API keys; LiveKit uses projects but the billing page did not describe dev/prod project conventions.
- Daily (dev rooms), Retell (test calls), Netlify, Fly.io not covered this round.
