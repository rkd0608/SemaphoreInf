# Plan 39 — Open model releases as hosted realtime endpoints

Status — **adopted by the user 2026-12-17 ET** (decisions in §1 made the same day; R0 started in
a separate session). Nothing else is
built. No paid run, prod change or warm replica is authorized by this plan.** Each paid step names
its own approval.

Goal (user's words): **"Make open models production-ready and commercially accessible."**

The picture: a research lab releases a speech-to-speech model on Hugging Face. Soon after (no fixed
deadline; the user removed the 24-hour target), Semafore has a hosted endpoint, a playground,
published performance and cost benchmarks, and a button that deploys a dedicated copy for a company.
A tuned Semafore engine ([Plan 33](33-realtime-engines.md)) later replaces the stock engine behind
the same name, and that is where the margin comes from.

Research behind the API design: [`reports/Realtime speech API design.md`](../../reports/Realtime%20speech%20API%20design.md)
and its notes in `research_notes/Realtime speech API design/` (both untracked as of writing).

## 1. Decisions (user, 2026-12-17)

| Topic | Decision |
|---|---|
| Speed | No fixed onboarding deadline; aim for fast and repeatable |
| Serving tier | New releases list as **preview** on the lab's reference code or a stock open engine; a tuned engine replaces it later behind the same catalog entry |
| First interface | **Realtime speech-to-speech** end to end. TTS Model APIs stay as they are |
| Licences | **Four licence classes (amended 2026-12-17)**: `commercial` (Apache/MIT/BSD), `commercial_conditions` (CC-BY-4.0, NVIDIA Open Model License and similar: listed with attribution and pass-through restrictions after a one-time family review), `needs_agreement` (get a hosting agreement from the lab), `non_commercial` (playground and benchmarks only unless the lab grants a licence). Decided from a dated licence record, not the presence of a Hugging Face LICENSE file (ADR-152 §5) |
| Release sources | **Both** a Hugging Face watch and launch-day lab partnerships |
| Pilots | **Qwen3-Omni first** (Apache 2.0, turn-based), **then PersonaPlex-7B** (full duplex) |
| Preview price | **Cost-plus**, from our own measured sessions per GPU at a stated latency bar, not vendor figures |
| Playground | **Signed-in users with free credits** |
| Benchmarks | **Ours vs open engines we run ourselves**, with method and raw data |
| Wrappers | **A coding agent drafts, conformance tests gate, an engineer reviews**; a partner lab may supply one |
| Protocol | An **OpenAI Realtime subset**, with published per-model conformance |
| Warm capacity | **Warm replicas only for pilots**; other previews scale to zero |
| Catalog | **PostgreSQL with an operator API** (the JSON catalog becomes a seed) |
| Credited benchmarks | Run by **sema-bench in semafore-engines**; SemaphoreInf imports its `report.json` |
| Where catalog models run | As ordinary apps in a **Semafore-owned org** on prod; we are a tenant of our own platform |
| Catalog model ids | `owner/name` (e.g. `qwen/qwen3-omni`), an alias that moves on engine swap, plus dated pins `owner/name@YYYY-MM-DD` |
| Dedicated deployments | Addressed by **the app's existing global name** in `model=` (e.g. `support-voice`). Org slugs rejected. A Modal-style `support-voice.<host>` hostname comes later |
| Full duplex | **Same `/v1/realtime` endpoint**; the model decides the mode. vLLM-Omni duplex event names **unprefixed**; platform events under `semafore.` |
| Billing | **Per connected second** from `session.created`; **silence at full rate** at launch |
| Session limits | **60-minute** maximum, **120 s** idle, **10 s** to first client event |
| Browser alias | **Accept** the `openai-insecure-api-key.` subprotocol (it only ever carries our browser grant) |
| SIP | **Not at launch**; telephony customers bridge with G.711 over WebSocket |
| Opus over WebSocket | **Phase 2** |
| PersonaPlex | `commercial_conditions` (NVIDIA Open Model License): playground and benchmarks now; API after the one-time NVIDIA licence-family review records its conditions |

## 2. What a customer sees

1. **Catalog page** per model: status (preview or tuned), licence class, price per minute, the
   conformance table (what works and what doesn't), audio formats, latency and capacity from our
   benchmark, and the date of the revision being served.
2. **Playground** in the console: talk to the model over WebRTC, charged to free credits.
3. **API**: `wss://api.semafore.app/v1/realtime?model=qwen/qwen3-omni`. The stock OpenAI SDK works
   with base URL `wss://api.semafore.app/v1` and an API key.
4. **Benchmarks page**: our method, raw `report.json`, and the same model on open engines we ran.
5. **Deploy dedicated**: copies the catalog model into the customer's org as an app with a name
   they pick; they then call `model=<their-app-name>` and pay per replica-second.

## 3. Realtime API design

Summary of the research report's recommended design with the decisions applied. The report has
the sources and the alternatives considered.

**Principle.** `/v1/realtime` is a thin front door. The gateway resolves the model, checks the
credential, admits, pins, meters time and closes the session, and never reads payloads (ADR-056).
Everything that speaks OpenAI events runs inside the app container as a shared **protocol adapter**.
The existing `/v1/apps/{app}/sessions` and `/webrtc-sessions` routes stay as the native,
modality-agnostic surface underneath.

### 3.1 Endpoints

| Purpose | Endpoint | Credential |
|---|---|---|
| Server WebSocket | `wss://<api>/v1/realtime?model=<ref>` | `Authorization: Bearer <api key>` |
| Browser WebSocket (fallback) | same URL | subprotocol `sema-grant.<grant>`, also `openai-insecure-api-key.<grant>` |
| Browser/mobile WebRTC | `POST /v1/realtime/calls?model=<ref>` (SDP offer in, answer out; events on data channel `oai-events`) | `Bearer <grant>` |
| Mint browser credential | `POST /v1/realtime/client_secrets` (OpenAI-shaped body and response, plus `x_semafore`) | API key with `sessions:mint` |
| Model list and detail | `GET /v1/models` (existing, extended), `GET /v1/models/{owner}/{name}` | public |
| Server sideband for a WebRTC call | `wss://<api>/v1/realtime?call_id=<id>` | phase 2 |

### 3.2 Model references

- Contains `/` → catalog model: `owner/name` (floating alias) or `owner/name@YYYY-MM-DD` (pinned).
  A revision names the model weights **and** the engine build together. When a tuned engine
  replaces the stock one, the alias moves; the old dated revision keeps serving until its published
  retirement date.
- No `/` → an app name (`[a-z0-9-]`, global since migration 0005), resolved **only** for keys and
  grants of the org that owns it. Anything else gets `model_not_found`, so app names don't leak.
- Catalog owner slugs (`qwen`, `nvidia`, …) live in the catalog's own namespace; app names can never
  contain `/`, so the two cannot collide.
- A non-commercial model resolves only for playground grants; API keys get
  `model_not_licensed_for_api`.
- Today's TTS ids (`[a-z0-9.-]`, no `/`) live on `/v1/audio/speech` only. Moving them to
  `owner/name` is deferred (§10).

### 3.3 Browser tokens

`client_secrets` mints a row in `app_session_grants` (migrations 0017, 0097) through the same path
as `issueSessionGrant` (`pkg/appapi/organizations.go`). New: the grant names a resolved model
revision or app, carries `max_spend_credits` (becomes a credit hold at admission), optional
`end_user_id`, and **locked fields** (model, session length, spend cap, tool allowlist). A
`session.update` that changes a locked field is refused with `locked_by_credential`; since the
gateway is payload-blind, the adapter enforces this from grant claims the gateway passes in at
attach. Grants are single-use, 60 s to connect by default, revocable before use.

Gap: today a minting key must name exactly one app and hold only `sessions:mint`
(`pkg/appapi/organizations.go`), and that app belongs to the key's own org. Catalog models run in
the Semafore org, so `client_secrets` needs a mint scope over catalog model refs (caller's org pays)
as well as over the org's own apps.

### 3.4 Protocol

| Tier | Rule | Examples |
|---|---|---|
| 1 | Identical to OpenAI Realtime GA | `session.update`, `input_audio_buffer.*`, `conversation.item.*`, `response.*`, `error` |
| 2 | OpenAI name, extra fields stock clients ignore | `session.created.session.capabilities`, `response.done.usage.x_semafore.audio_seconds`, `turn_detection.type: "semafore_model"` |
| 3 | vLLM-Omni duplex names, unprefixed | `response.listen`, `overlap.decision`, `playback.ack`, `session.resume` |
| 4 | Platform events, `semafore.` prefix | `semafore.session.going_away`, `semafore.latency`, `semafore.credits.low`, `semafore.warning` |

Rules: unsupported operation → `unsupported_operation`; unsupported field → `unsupported_parameter`;
`session.updated` always shows effective values. Audio: PCM16 24 kHz plus `audio/pcmu` and
`audio/pcma`, resampled in the adapter. `capabilities` (mode, barge-in, truncate, resume, tool
mode, formats, limits) is the same object `GET /v1/models/{ref}` returns.

Full-duplex models announce `mode: "duplex"`, wrap continuous output in synthetic
`response.created`/`done` pairs so stock clients render something, and refuse turn controls they
can't honour. Our JS SDK and the playground handle the duplex events. A separate `/v1/live` stays
an option if OpenAI's full-duplex schema becomes the norm.

### 3.5 Session lifecycle

- Limits: 60 min max (lower per grant; dedicated may raise), 120 s idle (audio frames, silence
  included, count as activity), 10 s to first client event.
- Per-org concurrency over the cap → **429** with `Retry-After`. Capacity refusals keep today's
  503 + `Retry-After` (ADR-090), so the two cases stay distinguishable.
- Planned drain: the platform signals the container on its control channel, and the adapter emits
  `semafore.session.going_away` with time left.
- Typed end reasons in the close code and the session record: `client_closed`, `max_duration`,
  `idle_timeout`, `insufficient_credits`, `drain`, `model_error`, `unjoined`.
- Resume only where `supports_session_resume` is true (existing resume routes and their window,
  same replica); otherwise a new session with history replayed via `conversation.item.create`.

### 3.6 Billing

- Unit: connected second, priced per model and shown per minute. The clock starts at
  `session.created` (replica attached and ready). Queueing, warm-up and failed setup are free.
  Round down, no minimum. Silence at full rate.
- Admission places a credit hold for the lesser of the grant's spend cap and the session cap
  (ledger from migration 0096). `semafore.credits.low` at ~80% of the hold; close with
  `insufficient_credits` at 100%. Settle at close.
- The bill comes from the gateway's clock, never from the container.
- **Caller pays, owner runs**: a catalog session is admitted against the Semafore org's app but
  charged to the caller's org. GPU cost stays attributed to the Semafore org (cost attribution,
  migration 0065), so margin per model is readable.
- Dedicated deployments: per replica-second of GPU time (GPU count × seconds, which cost
  attribution already computes), no per-minute charge on their sessions.
- Playground sessions draw on free credits under the same rules.

## 4. What exists and what is new

Checked in source 2026-12-17.

| Area | Exists | New |
|---|---|---|
| Gateway routes | `parseAppRoute` (`pkg/gateway/app_webrtc.go`): sessions, WebRTC create/signaling/resume, resident resume, stream | `/v1/realtime`, `/v1/realtime/calls` resolving to those routes; model resolver |
| Admission | `admitSession` (`pkg/gateway/app_proxy.go`): API key → `Authority.Acquire(tenant, app)` for the **owner's** org; grants via `AcquireGrant` | Caller-pays admission for catalog apps (consumer org ≠ owner org); per-org 429 caps; idle and first-event timeouts; typed end reasons |
| Grants | `app_session_grants`, `issueSessionGrant`, `sessions:mint` (one own-org app per key), `sema-grant.` subprotocol | OpenAI-shaped `client_secrets`; minting for catalog refs; `openai-insecure-api-key.` alias; spend cap; locked fields; revocation |
| Model list | `GET /v1/models` returns the TTS catalog (`pkg/appapi/model_apis.go`) | Realtime entries with status, licence class, capabilities, conformance, price per second, revisions; detail route |
| Catalog | JSON file `SEMA_MODEL_CATALOG` (`pkg/modelapi/catalog.go`), hand-typed upstream URL | PostgreSQL tables for models, revisions, aliases, licence class, release records; operator API; JSON as seed |
| Billing | Prepaid ledger with holds, Stripe top-ups (never run, gate Q05), per-character pricing | Per-second pricing; session holds; low-credit and cut-off; per-replica-second dedicated billing; free playground credits |
| Protocol | Native session protocol and conformance fixtures (`sdk/protocol/conformance`); an OpenAI Realtime **client** in `semafore-models` | Server-side protocol adapter in each app container; per-model conformance suite in sema-bench |
| Weights | Pinned HF import (ADR-122), API-prepared weights (ADR-141), parallel download (ADR-142) | Weights over 48 GiB (Qwen3-Omni is 70.5 GB) |
| Benchmarks | sema-bench S2S lane (built 2026-12-12, unit-tested only; O2 run built, not run) | Conformance lane; capacity-at-SLO report import into the catalog |
| Legacy name clash | `/v1/realtime/{session}` in `cmd/sema-gateway` and `cmd/sema-cp` (Plan 02 terminus; not mounted by `sema-app`) | Retire those routes or document that they are not part of the public API before `/v1/realtime` ships |

### 4.1 The protocol adapter

One shared library, imported by each model's wrapper, that turns OpenAI events into calls on a
small internal interface (open session, push audio, cancel, events out) and back. It owns
resampling, capability announcement, locked-field enforcement, `semafore.*` events and drain.

- For engines that already speak a Realtime dialect (vLLM-Omni serves Qwen3-Omni, PersonaPlex and
  MiniCPM-o at `/v1/realtime`), the wrapper is a thin client to the engine's own endpoint and the
  adapter normalises it to our subset.
- For lab reference code, the agent-drafted wrapper implements the internal interface directly.
- **Language: Python first** (lab code and vLLM-Omni are Python) in semafore-engines, with a
  budget: adapter adds ≤ 5 ms p95 to first audio and ≤ 2% CPU per session at pilot concurrency.
  If it misses the budget in R7, port the hot path to Rust using the SDK's `semafore-media`.
- The engine is pinned per revision. Every engine bump re-runs conformance (vLLM-Omni moves fast;
  PersonaPlex Model Runner V2 landed after v0.34.0).

## 5. The release pipeline

| Stage | What happens | Output |
|---|---|---|
| 1. Intake | A HF watcher or a partner lab creates a **release record**: repo, revision, licence, size, modality, popularity (likes, 30-day downloads) | Release record with licence class (commercial, non-commercial, needs review) |
| 2. Package | A coding agent drafts the wrapper and app spec on a pinned engine or reference code; conformance tests gate; an engineer reviews | Image digest + app spec + draft conformance table |
| 3. Operate | Deployed as an app in the Semafore org; preview scales to zero unless it is a pilot | Running revision |
| 4. Qualify | sema-bench: conformance, latency, capacity at SLO, open-engine comparison | `report.json` imported; cost per minute |
| 5. Publish | Operator sets price (cost-plus), status, licence gate; alias points at the revision | Catalog page, playground, API, benchmarks |
| 6. Tune | A Semafore engine passes the same suite, beats the preview's numbers, and takes over the alias | New dated revision; lower price or higher margin |

Stage 4 needs a paid run for every new model. That conflicts with the standing rule that paid GPU
runs happen only when a Semafore engine build can be measured. **Each qualification run needs
fresh approval** until the user changes that rule (§8).

## 6. Prerequisites (blockers found 2026-12-17)

| # | Blocker | Evidence | Needed for |
|---|---|---|---|
| B1 | Usage metering under-records about 60× | `docs/verification/2026-12-17-prod-customer-run-review.md` item 5 | Any per-second billing |
| B2 | 45 of 60 prod replica starts failed on CUDA 13 libraries vs a CUDA 12.9 driver | same review | Running any catalog model |
| B3 | Engine catalog of driver-proven images (ADR-149) is on unmerged branch `claude/engine-images-driver-917cd4` | `git branch` | B2's fix for stock engines |
| B4 | One weight revision is capped at 48 GiB; Qwen3-Omni is 70.5 GB BF16 | ADR-141; engines `s2s-qwen3-omni-plan.md` | Qwen3-Omni |
| B5 | Only 1 GPU per replica is qualified; Qwen3-Omni needs 2 GPUs (O2 layout 2×H200, 112.6 GB peak) | Plan 38 M6 not run | Qwen3-Omni |
| B6 | Cold start measured at about 20 minutes; ADR-150 (accepted today) targets minutes, not yet measured on prod | ADR-150 | Scale-to-zero previews |
| B7 | Stripe has never run, even in test mode | gate Q05, `docs/model-apis.md` | Paid credits |
| B8 | No customer billing per replica-second | §4 | Dedicated deploys |

PersonaPlex (7B) fits one GPU, so B4 and B5 block only Qwen3-Omni. If they hold up R7, the order of
pilots can swap for playground and benchmarks only (PersonaPlex stays out of the API until its
licence review).

## 7. Milestones, in order

Local milestones are free and can start when this plan is adopted. R7 and R8 are paid or touch prod
and each needs its own approval with an exact cost.

| # | Milestone | Deliverable | Pass |
|---|---|---|---|
| R0 | **Prerequisites** (local, then verify) | B1 metering fix; B3 merged; B4 weight cap raised or made per-model; B8 design; B7 Stripe test-mode lifecycle (user supplies test keys) | Metering tests reproduce the 60× case and pass; Q05 test-mode receipts |
| | *R0 status 2026-12-17* ([results](../verification/2026-12-17-plan39-r0.md)) | **B1 fixed locally** (usage now starts at dispatch to the replica, not the first response byte; tests reproduce and pass); **B3 merged** (`3e36305`, deploy-script conflicts resolved, tests pass; not released); **B4 fixed locally** (API host verifies by streaming hash, ceiling 128 GiB, [ADR-141 amendment](../adr/0141-api-prepares-weights.md) proposed; ten-minute grant window open); **B8 designed** ([design](39-b8-dedicated-billing.md), five questions); **B7 listed** (needs `sk_test_`/`whsec_` keys in the process environment) | Prod metering check and Q05 receipts not run (need approval and keys) |
| R1 | **Contract** (docs) | ADR-151 Realtime API (§3); ADR-152 catalog, revisions and licence classes, amending ADR-136 and the Model APIs entry rule; public API docs for `/v1/realtime` | User reviews both ADRs |
| | *R1 status 2026-12-17* | **Accepted by the user 2026-12-17** after answering all 11 review questions (recorded in ADR-151 §14 and ADR-152 §11): [ADR-151](../adr/0151-realtime-speech-api.md) (endpoints, ref grammar, `client_secrets`, grant claims and control channel, event tiers, errors, limits, end reasons, billing clock and holds); [ADR-152](../adr/0152-model-catalog-revisions-licences.md) (catalog tables, release records, dated revisions, aliases, licence classes, `serving_tier`, cost-plus price rule, operator API; amends ADR-136 and the Model APIs entry rule, notes added to both); public page [`model-apis/realtime`](../../docs-site/src/pages/model-apis/realtime.mdx) marked preview/coming soon. Corrections to this plan found in source: minting needs `models:invoke` not app-bound `sessions:mint`; `max_spend_credits` → `max_spend_micros`; 429 for org/app caps already exists (only payer-org caps are new); most end reasons exist (`closed`/`client_disconnected`, not `client_closed`; `insufficient_credit` singular); today's `status: preview` already means "listed, refused", so the engine kind becomes `serving_tier`; the gateway can't see `session.created`, so billing starts at the first upstream frame, which the adapter must make `session.created`; `settleHold` is all-or-nothing and expired holds are released free; there is no written "tuned vs best open engine" entry rule, only `docs/model-apis.md`'s exact-Semafore-engine requirement. User answers applied: host `api.semafore.app`; new `realtime:mint` scope; TURN credentials in `client_secrets`; routine drains never cut calls (urgent only, 120 s); **no holds for paying orgs** (−$25 floor, 60 s accrual as the balance view, low credit at ~5 min of burn, auto-recharge designed), strict holds for free-credit-only orgs; 20 sessions per paying org, 1 per playground user, $5 per verified account; `status: preview` folded into `coming_soon`; preview margin 50%/40% floor, utilisation 50%/40%, loss cap $300 per model and $2,000 total a month with start-on-request and a 30-day review; 90-day retirement and 30-day price notice; no SLA for previews; four licences commercial without review, the user reviews the rest. R4 must reconcile B8's holds and 15-min grace with this (proposal in ADR-151 §11.7) | **Done**: both ADRs accepted; R2, R3, R4 and R6 build from them |
| R2 | **Adapter and conformance** (local) | Protocol adapter library; conformance suite in sema-bench (tiers 1–4, errors, limits, duplex); a CPU fake engine that passes it | Suite green against the fake; stock OpenAI Python and JS SDKs connect to it unchanged |
| R3 | **Front door** (local) | Model resolver; `/v1/realtime`, `/v1/realtime/calls`; `client_secrets`; caller-pays admission; locked grants; timeouts; end reasons; 429 caps | Gateway tests incl. wrong-org app name → `model_not_found`; payload-blind check holds |
| R4 | **Catalog and billing** (local) | Catalog migration and operator API; revisions, aliases, retirement dates; licence gate; per-second pricing; holds and cut-off; `/v1/models` extension; dedicated per-replica-second charges; free playground credits | Ledger tests: hold, low-credit, cut-off, settle, refund on failed setup; no charge before `session.created` |
| R5 | **Console** (local) | Catalog and model pages, playground (WebRTC, WebSocket fallback), benchmark pages with raw data, deploy-dedicated flow | E2E: sign in, talk, see credits drop, deploy dedicated, call it by app name |
| R6 | **Intake and packaging** (local) | HF watcher writing release records; wrapper-drafting agent workflow; review checklist | Dry run on Qwen3-Omni and PersonaPlex produces records and draft wrappers |
| | *R6 status 2026-12-17* | Built on branch `claude/plan39-r6-intake-3bd18b`: `sema-app catalog-intake run|proposals|decide` (off by default; operator API under `/v1/operator/catalog`, migration 0116; licence proposals are R4's 0115 records), Hub watcher (idempotent, cursor-resumable, rate-limited, metadata only), ADR-152 §5 licence evidence and class proposals (operator confirms), draft wrappers (app spec with `session.realtime_adapter`, Dockerfile on vLLM-Omni 0.34.0 + R2 adapter, weights pin, conformance command, review checklist). Runbook [`docs/operations/catalog-intake.md`](../operations/catalog-intake.md) | **Dry run done** on live metadata ([results](../results/2026-12-17-r6-intake-dryrun/README.md)): Qwen3-Omni and MiniCPM-o propose `commercial`, Haru-4B `needs_review` ("released for research"), PersonaPlex `commercial_conditions` (NVIDIA + CC-BY-4.0 families). Open: PersonaPlex's family needs the user's approval before `commercial_conditions` can be confirmed; MiniCPM-o and Haru need adapter bindings |
| R7 | **Pilot qualification** (paid, approval) | Qwen3-Omni on 2 GPUs through the platform: conformance, capacity at SLO, cost per minute, open-engine comparison. Combine with Plan 38 M6's Qwen3-Omni row and engines O2 into one campaign | Conformance table settled ("verify" rows closed); price computed from measured concurrency |
| R8 | **Launch** (prod, approval) | Qwen3-Omni preview via the release pipeline (CodePipeline `semafore-release`); warm replica for the pilot; then PersonaPlex in playground and benchmarks | First external session billed correctly end to end; metering matches the gateway clock |
| R9 | **Tune** | A Plan 33 engine takes the alias after beating the preview on the same suite | New dated revision; old revision retired on schedule |

## 8. Approvals and conflicts to resolve

- **Paid qualification runs.** The memory rule "paid runs only for proprietary engines" blocks
  preview benchmarks. Ask per run or change the rule.
- **Model APIs entry rule** (catalog lists tuned engines benchmarked against the best open engine)
  is relaxed for previews. ADR-152 records it.
- **ADR-136** (first-party engines) gains the preview tier and the alias swap.
- **PersonaPlex licence** (NVIDIA Open Model License, gated repo): someone reviews hosting and
  attribution terms before API listing.
- **Warm pilot replica cost.** One idle 2×H100 replica is about $4,400 a month at ~$3/GPU-hour
  (RunPod figure from the engines doc; no reviewed H100 price exists in `infra/provider-catalog`).
  Needs approval with a provider quote.

## 9. Economics

Cost per session-minute = GPU $/hour × GPUs per replica ÷ (60 × sessions per replica × utilisation).
Price = cost ÷ (1 − margin), floor at measured cost (ADR-152 §6.2; *corrected 2026-12-19, Plan 40
A5*: the earlier `cost × (1 + margin)` is a markup, which at a 50% target gives a 33% gross margin). Illustrative only, not measured: reference code
at ~$0.042/min vs a tuned engine at ~$0.005/min. Public reference points from the research: fal sells
PersonaPlex at about $0.06/min; Baseten claims about $0.01 per audio minute; NVIDIA's 96 PersonaPlex
sessions on one RTX Pro 6000 is unproven at latency targets. The decision is to price only from R7's
measured numbers.

## 9a. Playground and sandboxes (adopted by the user 2026-12-17)

Design and sources: [`reports/Playground and sandbox design.md`](../../reports/Playground%20and%20sandbox%20design.md).
All 13 of its recommendations are adopted:

- One playground in two places: catalog model pages and the app Test tab (on `model=<app-name>`
  for apps that declare the realtime adapter). Every try-out is a `purpose = playground` grant on
  the real `/v1/realtime` front door, billed at the API price and shown on a live meter.
- Access: anonymous visitors get recorded samples and benchmarks only. Free-credit-only users get
  1 live session, 5-minute sessions, 60 s idle, 30 minutes a day, and one cold-model start request
  a day (counted against the loss cap). Paying orgs get keys and dedicated deploys; their playground
  sessions count toward the org's 20-session cap, still 1 per user.
- Abuse controls: paying orgs admitted first and free sessions shed first under load; a daily
  free-credit burn ceiling with an automatic kill switch (placeholder 5% of the $2,000 monthly loss
  cap per day until R7 prices); verified email, disposable-domain block and a bot check at signup;
  no phone calls from the playground; no owner-paid embeds (try links are visitor-pays).
- Session view: states with queueing and warm-up shown as free; live time, cost, credit left,
  per-turn first-audio latency and network RTT; transcript beside the raw event log; controls
  generated from capabilities; browser-only recording; "Get code" pinning the dated revision beside
  "Create API key"; private permalinks; talk-first mobile layout; a preview status line everywhere.
- Comparison: model switcher and benchmark links at launch; replay comparison later.
- Test mode: test keys (distinct prefix, response header, console banner) open only CPU fakes
  `semafore/echo`, `semafore/fake-turn`, `semafore/fake-duplex`; free, rate-limited, never a GPU.
  Test grants accept `x_semafore.simulate` to force `concurrency_limit_reached`,
  `insufficient_credit` after N s, `credits_low`, `going_away` after N s, `model_error`, `unjoined`
  or `idle_timeout`, plus a fake-ledger clock helper.
- Deferred: dev environments for own apps (use a second app), saved presets by id.

Milestone mapping: **R2** fakes as public catalog entries, `simulate` in the adapter, per-model
control schema. **R3** playground grant limits, per-user and per-IP checks, admission priority,
test-key mode, start-on-request with a per-user daily limit. **R4** daily playground minutes, the
burn ceiling and kill switch, cold-start loss accounting, `/v1/models` console fields, fake ledger.
**R5** the UI and seven funnel events (model page view → first playground session → get-code copy →
key created → first API session → first top-up → dedicated deployed). **R6/R7** sample
conversations and stock replay prompts. **R8** B7 Stripe test mode before launch.

## 10. Open questions

1. Free playground credit amount, and per-user abuse limits.
2. Cost-plus margin percentage for previews.
3. Retirement window for dated revisions (proposal: 90 days' notice).
4. What "preview" promises (no SLA? best-effort latency bar?).
5. Moving TTS ids to `owner/name` with old ids kept as aliases.
6. When to add the per-app hostname (`<app>.<host>`) and custom domains.
7. Lab partnership terms (early access, who supplies the wrapper, co-marketing).

## 11. Risks

| Risk | Signal | Response |
|---|---|---|
| Every model needs bespoke work, so the pipeline becomes consulting | Wrapper + review > 5 engineer-days on the second model | Tighten the internal interface; push more to the shared adapter |
| Engine releases break conformance | Suite fails on an engine bump | Pin per revision; don't move the alias until green |
| Preview margins are negative at real concurrency | R7 cost per minute above comparable public prices | List as playground and benchmarks only until tuned |
| OpenAI changes the GA protocol | New event names in their changelog | Tier 1 tracks GA; adapter versioned per revision |
| Unprefixed duplex names collide with future OpenAI events | OpenAI ships a same-named event | Rename in a new dated revision; old pins keep working |
| Scale-to-zero previews are unusable while cold start is ~20 min | B6 | Warm pilots only; queue message in the playground |

## 12. References

- Research report and notes: `reports/Realtime speech API design.md`, `research_notes/Realtime speech API design/`
- [Plan 33](33-realtime-engines.md), [Plan 37](37-instant-start.md), [Plan 38](38-multi-gpu-first-class.md), [Plan 32](32-replay-evals-observability.md)
- [Model APIs](../model-apis.md); ADR-056, ADR-090, ADR-122, ADR-136, ADR-141, ADR-142, ADR-150
- semafore-engines: `docs/engine/s2s-qwen3-omni-plan.md`, `docs/engine/s2s-bench-lane.md`
- [vLLM-Omni realtime and duplex API](https://docs.vllm.ai/projects/vllm-omni/en/latest/serving/realtime_openai_duplex_api/)
