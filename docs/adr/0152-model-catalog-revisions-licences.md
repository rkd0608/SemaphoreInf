# ADR-152 — Model catalog: PostgreSQL, release records, dated revisions, licence classes, prices

Status — **accepted (user, 2026-12-17)** (Plan 39 R1). Nothing here is built. Decisions marked
*(user, …)* were made by the user, in Plan 39 or in answer to this ADR's review questions (§11); the
user accepted the rest as written. R4 and R6 build from this text.

**Amends** [ADR-136](0136-first-party-realtime-engines.md) (adds the preview tier and the alias swap,
§9) and the **Model APIs entry rule** (§9). Companion to [ADR-151](0151-realtime-speech-api.md), which
defines the `/v1/realtime` API that serves catalog models.

**Amended (Plan 40 A5, proposed 2026-12-19):** video classes (world models, avatars) are judged by a
**frame-rate SLO** instead of the first-audio latency bar; the bars are in §6.5. Video tiers and
their catalog ids are in [ADR-155](0155-realtime-video-sessions.md) §6. Builds on the Model APIs catalog
(`pkg/modelapi/catalog.go`), the credit ledger (migration 0096) and cost attribution (migration 0065,
[ADR-108](0108-cost-attribution.md)).

## 1. Context

Today the catalog is a JSON file named by `SEMA_MODEL_CATALOG`, parsed by `ParseCatalog`
(`pkg/modelapi/catalog.go`) and served by `GET /v1/models` (`modelPublicRoutes`,
`pkg/appapi/model_apis.go`) as `{"ok": true, "data": [...]}`. Each entry has a hand-typed private
`upstream` URL, a `status` (`live`, `preview`, `coming_soon`), a `category`, and a price in
micro-USD per million characters. Only `live` entries with a price and upstream are invocable
(`Model.Invocable`). It knows nothing of revisions, licences, apps, or time-based prices.

Plan 39 needs: open releases listed quickly as **preview** on stock engines, a tuned Semafore engine
replacing them later **behind the same name**, customers able to pin what they tested against,
non-commercial models kept out of paid use, and prices computed from measured cost. *(User,
2026-12-17: catalog in PostgreSQL with an operator API; the JSON becomes a seed.)*

## 2. Entities

```
release ──< model ──< revision >── app (Semafore org)
                 └── alias (the model's floating pointer to one revision)
```

| Entity | Is | Identity |
|---|---|---|
| **Release record** | What a lab published: one Hugging Face repo at one commit, or one partner drop. Created at intake (HF watcher or operator), before anything runs. | `rel_…` opaque id |
| **Model** | A catalog entry customers address. | `owner/name`, e.g. `qwen/qwen3-omni` |
| **Revision** | One immutable serving build: **weights + engine build** together. | `owner/name@YYYY-MM-DD` |
| **Alias** | The model's pointer to its current recommended revision. Moves. | the bare `owner/name` |
| **App** | The ordinary app (ADR-136 rule 2) in the **Semafore org** that serves exactly one revision. | its global app name |

**One app per revision.** App revisions roll forward in place (a new digest replaces the old,
`Deploy`, `pkg/directory/appdir/registry.go`), but a dated catalog revision must keep serving while
the alias moves on. So each catalog revision is its own app. App names in the Semafore org use the
reserved prefix `catalog-` (e.g. `catalog-qwen-qwen3-omni-20261217`); R4 makes the registry refuse
`catalog-*` names from every other org.

## 3. Ids

- `owner`: `^[a-z0-9][a-z0-9-]{0,38}$`. The publishing lab's slug, normally its Hugging Face
  organization lower-cased (`qwen`, `nvidia`, `openbmb`). Owner slugs live only in the catalog's
  namespace; ADR-151 §3 explains why they can't collide with app names.
- `name`: `^[a-z0-9][a-z0-9.-]{0,63}$` (the existing catalog `idPattern`).
- **Revision id**: the UTC date it was first published, `YYYY-MM-DD`. At most one revision per model
  per day; a second build on the same day waits for the next date. Revision ids never change meaning
  and are never reused.
- Existing TTS ids (no `/`) stay as they are and stay on `/v1/audio/speech`. Moving them to
  `owner/name` with the old ids as aliases is deferred (Plan 39 §10 Q5).

## 4. Records

Migration numbered at build time (0107 is taken by the R0 billing work in progress). Columns listed
are the contract; types and indexes are R4's.

### 4.1 `catalog_releases`

| Column | Meaning |
|---|---|
| `release_id` | `rel_…` |
| `source` | `huggingface` or `partner` |
| `repo`, `revision` | HF repo id and the **full commit SHA** (ADR-122 pinning) |
| `licence_id`, `licence_url` | The licence as declared (SPDX id where one exists, e.g. `apache-2.0`; otherwise the HF `license` tag, e.g. `other`) and a link to its text |
| `licence_class` | §5, set at intake |
| `gated` | The HF repo requires accepting terms |
| `modality` | `speech_to_speech`, `speech`, `speech_recognition`, `world_model` (the existing categories) |
| `size_bytes`, `parameters` | From the repo; drive GPU sizing |
| `popularity` | Likes and 30-day downloads at intake, with the time read |
| `intake_by`, `intake_at` | Watcher or operator |
| `state` | `new`, `packaging`, `rejected`, `published` |
| `notes` | Free text for the reviewer |

### 4.2 `catalog_models`

| Column | Meaning |
|---|---|
| `model_id` | `owner/name` |
| `display_name`, `tagline`, `provider` | As today's catalog fields |
| `category` | Existing categories |
| `status` | Availability, existing meaning: `live` (callable and charged) or `coming_soon` (listed, refused). See §6.1 on today's `preview` value. |
| `serving_tier` | `preview` (stock engine or lab reference code) or `tuned` (a Semafore engine) — of the revision the alias points at |
| `licence_class` | §5, of the alias's revision; the strictest of the model's serving revisions decides API access to the bare alias |
| `alias_revision` | The revision the bare `owner/name` resolves to |
| `playground_allowed` | §5 |

### 4.3 `catalog_revisions`

| Column | Meaning |
|---|---|
| `model_id`, `revision_id` | Key |
| `release_id` | The weights it serves |
| `weights` | Artifact identity: HF repo + commit SHA, and the prepared artifact digest (ADR-141/142) |
| `engine` | Engine name and version (e.g. `vllm-omni` + exact version, or `reference`), engine image digest (`@sha256:`), adapter `protocol_version` (ADR-151 §5.3) |
| `app` | The Semafore-org app serving it |
| `serving_tier` | `preview` or `tuned` |
| `licence_class` | Copied from the release; may only get **stricter** after publication (§5) |
| `capabilities` | The ADR-151 §5.3 object; the same JSON is announced in `session.created` |
| `conformance` | Reference to the sema-bench conformance `report.json` (path + SHA-256) and the per-feature table derived from it |
| `benchmark` | Reference to the capacity-at-SLO `report.json` (path + SHA-256): sustainable sessions per replica at the stated latency bar, GPU type and count |
| `price_id` | §6 |
| `state` | `candidate` → `serving` → `deprecated` → `retired` |
| `published_at`, `deprecated_at`, `retires_at`, `replacement` | Lifecycle; `replacement` is a revision id |

Revisions are **immutable** once `serving`, except `state`, the lifecycle dates, and a stricter
`licence_class`. A change to weights, engine digest, adapter version or price is a new revision.
*(Price changes: see §6.3.)*

### 4.4 `catalog_alias_history`

Append-only: `model_id`, `from_revision`, `to_revision`, `moved_at`, `moved_by`, `reason`. The
model page shows it, so a customer can see when and why the alias moved.

### 4.5 Seed

The JSON file stays readable as a seed: on start, if the tables are empty, `ParseCatalog` loads it
and each entry becomes a model (with no revisions; TTS entries keep using their `upstream`). After
that the database wins and the file is ignored, with a warning if it differs. `SEMA_MODEL_CATALOG`
keeps gating whether Model APIs are on at all (`docs/model-apis.md`).

## 5. Licence classes and gating

*(User, 2026-12-17, amended the same day: "adopt the four licence classes". The first rule (only
Apache/MIT/BSD, and only when the Hugging Face repo carries the licence file) blocked most of the
catalog on paperwork: 13 of 15 candidate repos have no LICENSE file, and several licences that allow
commercial use with conditions were treated as forbidden. Licences are a process to work through,
not a reason to stop. Research: `reports/Open models targets and moat.md`.)*

| Class | Examples | API key / API grant | Dedicated deploy | Playground | Public benchmarks |
|---|---|---|---|---|---|
| `commercial` (permissive) | Apache-2.0, MIT, BSD-2/3-Clause | yes | yes | yes | yes |
| `commercial_conditions` | CC-BY-4.0, NVIDIA Open Model License, OpenMDW, LFM Open License (under its revenue cap), Llama-style community licences | yes, with the recorded conditions applied | yes, with conditions | yes | yes |
| `needs_agreement` | Licences that require a written agreement for hosting (e.g. Fish Realtime), custom terms | **no** until the agreement is recorded → `403 model_not_licensed_for_api` | **no** until recorded | yes, if `playground_allowed` | yes |
| `non_commercial` | CC-BY-NC, research-only terms | **no** → `403 model_not_licensed_for_api`, unless the lab grants a commercial licence (then reclassified) | **no** | yes, if `playground_allowed` | yes |
| `needs_review` | Intake state only: not yet classified | **no** | **no** | only with a recorded `playground_allowed` decision | yes |

**Evidence, not file presence.** Every class decision writes a dated **licence record** on the
release: the declared tag on the model card, the licence text from the publisher's official source
(Hugging Face LICENSE file if present, otherwise the official GitHub repo at a pinned commit, or the
lab's licence page), the base model's licence when the model is a fine-tune, any card wording that
narrows use (e.g. "released for research"), who decided and when. A missing Hugging Face LICENSE file
is not a blocker when another official source carries the text.

**Who decides.**
- `commercial`: an operator (including an agent) may set it from the evidence checklist. Any
  conflict (card says research-only, base model is non-commercial, sources disagree) goes to review.
- `commercial_conditions`: each **licence family** is reviewed once (by the user, with counsel
  recommended) and its conditions recorded as a reusable template: attribution text, use
  restrictions to pass through into Semafore's customer terms, revenue or user caps, guardrail or
  safety requirements. After a family is approved, an operator applies the template to each model
  under it; a model whose terms differ from the template goes to review.
- `needs_agreement`: the record names the signed agreement (counterparty, date, scope). Outreach to
  the lab is the default path, not refusal.
- `non_commercial`: reclassified only by a recorded commercial grant from the licensor.

**Applying conditions.** For `commercial_conditions` models: the model page and `GET /v1/models/{id}`
show the attribution text and the restrictions; the restrictions are passed into the customer terms
that apply to that model; caps are checked at grant time where they can be (otherwise recorded as a
contractual condition).

- The gate is checked at **resolution** (ADR-151 §3), so it applies to `/v1/realtime`,
  `client_secrets` and `/calls` alike. Only `purpose = playground` grants (console-minted, ADR-151
  §4.5) can open `needs_agreement`, `non_commercial` or `needs_review` models.
- "Deploy dedicated" (R5) copies `commercial` and `commercial_conditions` revisions; the conditions
  travel with the copy.
- A class can be made **stricter** at any time (a licence change upstream). Live API sessions on that
  revision continue to their end; new ones are refused.
- Starting positions: Qwen3-Omni, Haru-4B, MiniCPM-o 4.5 and Qwen3-TTS enter as `commercial` once
  their licence records are written (no Hugging Face LICENSE file needed; Haru-4B's "released for
  research" wording goes to review). PersonaPlex (NVIDIA Open Model License) and Moshi (CC-BY-4.0)
  enter as `commercial_conditions` pending the one-time family review, with `playground_allowed =
  true` meanwhile. Fish Realtime enters as `needs_agreement`.

## 6. Status, serving tier, prices

### 6.1 Status vs serving tier

Plan 39 uses "preview" for *callable on a stock engine*. Today's catalog already uses
`status: "preview"` for *listed, requests refused* (`docs-site/src/pages/model-apis/index.mdx`,
Statuses table). *Correction:* the two meanings must not share a field. This ADR keeps `status` for
availability and adds `serving_tier` for the engine kind. Today's `status: "preview"` value is
**folded into `coming_soon`** *(user, 2026-12-17)* when the tables are seeded, and `ParseCatalog`
stops accepting it, so `preview` means only one thing in the API: `serving_tier: "preview"`.

| | `serving_tier: preview` | `serving_tier: tuned` |
|---|---|---|
| Engine | Stock open engine or the lab's reference code, pinned | A Semafore engine (Plan 33), passed the same suite |
| Promise | **No SLA.** Best-effort latency (frame rate for video classes, §6.5), published from our measurements; published conformance table; clearly labelled "Preview" on every catalog page, playground and model detail; may be **withdrawn with 30 days' notice** *(user, 2026-12-17)* | As preview, plus the class's SLO bar (§6.5) from its own benchmark |
| Price | Cost-plus (§6.2) | Same rule, at the tuned margin target |
| Warm capacity | Scales to zero, except pilots *(user)* | As decided per model |

### 6.2 The price rule

*(User, 2026-12-17: cost-plus from our own measured sessions per GPU at a stated latency bar, never
vendor figures; margin rule from B8 §9.)*

```
cost_per_session_minute = gpu_hourly_cost × gpus_per_replica
                          ÷ (60 × sustainable_sessions_per_replica × planned_utilisation)

price_per_minute        = cost_per_session_minute ÷ (1 − margin)
```

- `gpu_hourly_cost`: a **reviewed provider price** for that GPU type. None exists yet for H100 in
  `infra/provider-catalog` (B8 §9.3), so no price can be published until one is reviewed.
- `sustainable_sessions_per_replica`: from the revision's capacity-at-SLO `report.json` at its
  class's SLO bar (§6.5): the first-audio latency bar for speech classes, the frame-rate SLO for
  video classes. Never a vendor figure (for example NVIDIA's 96 PersonaPlex sessions per GPU).
- `planned_utilisation` *(user, 2026-12-17)*: the fraction of paid replica time expected to carry
  sessions: **50%** for scale-to-zero previews, **40%** for warm pilots. Stated on the price record and
  **revisited monthly** against measured utilisation from cost attribution.
- **Margin** (B8 §9, user's rule): `tuned` revisions target **≥ 70%** gross margin; the company aims
  for **~60%** blended. `preview` revisions use the dedicated rule *(user, 2026-12-17)*: **50%**
  target, **40%** floor. A revision is never priced below cost.
- If the computed preview price is far above comparable public prices (e.g. fal's PersonaPlex at
  about $0.06/min), the model stays playground and benchmarks only until tuned (Plan 39 §11 risk), not
  priced below the floor.
- Margin is checked afterwards from cost attribution (cost per catalog app) against session revenue
  (ADR-151 §11.5).

The formula's inputs are frozen on the price record so a reader can recompute it.

### 6.3 Price records

`catalog_prices`: `price_id`, `model_id`, `revision_id`, `micros_per_minute` (integer micro-USD per
connected minute, the unit ADR-151 §11.1 bills), `effective_from`, and the frozen inputs above
(`gpu_type`, `gpu_hourly_cost_micros`, `gpus_per_replica`, `sessions_per_replica`, `utilisation`,
`margin`, `benchmark_ref`). Immutable; a change is a new row with a later `effective_from`. A
session freezes the price in effect at admission. Price **increases** on a serving revision take
effect no sooner than **30 days** after they are announced *(user, 2026-12-17)*; decreases at once. The public unit is
per minute; billing is per second (`floor(seconds × micros_per_minute / 60)`).

### 6.4 Loss cap for previews

*(User, 2026-12-17.)* Previews scale to zero, so cold starts and idle replica time that no session
pays for are our loss. It is capped:

| Cap | Value |
|---|---|
| Per preview model | **$300 per calendar month** of unrecovered GPU cost |
| All previews together | **$2,000 per calendar month** |
| Alert | operators alerted at **80%** of either cap |

- **Unrecovered GPU cost** = the model's catalog apps' GPU cost from cost attribution (migration 0065,
  every allocation from start to release, all revisions) minus its session revenue (ADR-151 §11.5),
  floored at zero, month to date. Read from the same tables, so no new meter.
- **Past a model's cap** (or once the all-preview cap is reached, for every preview without a warm
  pilot): the model stays listed but becomes **start on request**. It keeps no idle replica; the
  playground and the API say so, and a session request queues a start (the existing admission wait,
  ADR-090) instead of finding a warm replica. The catalog entry shows `start_on_request: true`.
- **30-day review**: a preview whose revenue doesn't cover its cost over its first 30 days, and every
  30 days after, moves to playground and benchmarks only (API refused with
  `model_not_licensed_for_api`'s sibling `model_playground_only`, 403) until repriced or tuned.
- **Warm pilot replicas** are approved separately, each with its own cost, and are **outside** the cap.

### 6.5 SLO bars by class

*(Plan 40 A5, proposed 2026-12-19.)* `sustainable_sessions_per_replica` is the **largest
concurrent session count per replica at which every session meets its class's bar under every seed**
(the Plan 33 statistics rule), measured end to end through the gateway with the platform's own
pieces in the loop: for video, encoding by the Runtime SDK (ADR-154) and delivery over the product
transport (WebRTC VP8). A session that fails, is refused below the declared capacity, or misses any
condition below does not count.

**Speech classes** (unchanged): the first-audio latency bar from the revision's own benchmark
(ADR-151 §5.4 `first_audio_ms`), plus no playback gaps and quality non-inferior (ADR-136 decision 6).

**World class** (frame-rate SLO; replaces the first-audio bar):

| Condition | Bar |
|---|---|
| Delivered fps | ≥ **95%** of the tier's target fps, counted as frames decoded by the client over the session's wall time after the first frame |
| Frame interval | p99 ≤ **2×** nominal (1000 ms ÷ target fps); no bursts (late chunks are dropped, not queued) |
| Input-to-frame | p95 ≤ **150 ms**, from sending a `world.action` to the first decoded frame that reflects its `action_seq` |
| Time to first frame (TTFF) | p95 ≤ **800 ms** end to end, from the episode's setup (`session.update` / `reset`) to the first decoded frame; the seed frame is reported apart |

These are the world bars of Plan 40 §A5 and Family 3 in the engine metrics
(`semafore-engines/docs/engine/metrics.md`). Family 3's engine-only targets (TTFF p95 ≤ 500 ms,
input-to-frame p95 ≤ 150 ms in the engine) are diagnosis numbers; the catalog price uses the end-to-end
bars above.

**Avatar class** (provisional until the first avatar benchmark):

| Condition | Bar |
|---|---|
| Delivered fps | ≥ **95%** of 25 fps |
| Audio-to-lip latency | p95 ≤ **200 ms** over playout: from an audio sample's arrival at the adapter to the decoded frame lip-synced to it (`audio_pts_ms`, ADR-154 §5) |
| A/V offset | within **−125 ms / +45 ms** at the client (positive: audio ahead of the picture; negative: audio behind), the ITU-R BT.1359 detectability thresholds |
| Frame interval | p99 ≤ 2× nominal, as for world |

- **Quality guardrails** gate a revision but do not enter the session count: world, a VBench subset
  plus action-following accuracy where the model takes keyboard and mouse; avatar, Sync-C/Sync-D,
  FID against the reference output and identity similarity with a non-InsightFace embedder. No PSNR
  on chunked samplers. A speed change that worsens them does not ship (ADR-136 decision 6).
- **Network profiles.** The headline count is taken on a clean same-region network. A second run at
  50 ms RTT and 1% loss is published beside it; it does not set the price.
- **Encode cost** is inside the measurement: sessions per replica is the smaller of what the GPU and
  the host's vCPUs (ADR-154 §8) sustain at the bar.
- The bar each revision was priced at is frozen in its `benchmark` reference (§4.3) and shown on the
  model page.

## 7. Public reads

`GET /v1/models` keeps its envelope (`{"ok": true, "data": [...]}`) and every existing field, so the
console and current clients keep working. Realtime entries add:

| Field | Value |
|---|---|
| `id` | `owner/name` |
| `serving_tier` | `preview` or `tuned` |
| `license_class` | §5 (API field spelled the American way, like `model_not_licensed_for_api`) |
| `revision` | The alias's revision id |
| `price` | `{"unit": "minute", "micros_per_unit": n}` (a new unit beside `1M characters`) |
| `capabilities` | ADR-151 §5.3 |
| `endpoint` | `/v1/realtime` |
| `start_on_request` | `true` when the model keeps no warm replica because of the loss cap (§6.4); the first session waits for a start |
| `withdraws_at` | Set when a preview's withdrawal is announced |

`GET /v1/models/{owner}/{name}` (and `…@{date}`) returns one entry plus: `revisions` (id, state,
serving tier, engine name and version, published, retires, replacement), `conformance` (the table),
`benchmark` (headline numbers + raw `report.json` link), `alias_history`, `licence` (id, URL, class,
`playground_allowed`). Public, `Cache-Control: public, max-age=60` as today. Never the app name,
engine digest's registry host, or upstream address.

## 8. Operator API

Under the existing operator routes of `pkg/appapi` (`/v1/operator/…`, admin token, like `setOrgSessionLimit`), audited:

| Route | Does |
|---|---|
| `POST /v1/operator/catalog/releases` | Create a release record (the HF watcher and operators). |
| `PATCH /v1/operator/catalog/releases/{id}` | Set state, notes, licence class (with reviewer and reason). |
| `PUT /v1/operator/catalog/models/{owner}/{name}` | Create or update a model's display fields and `playground_allowed`. |
| `POST /v1/operator/catalog/models/{owner}/{name}/revisions` | Register a `candidate` revision: release, engine digest, adapter version, app, capabilities. |
| `POST …/revisions/{date}/publish` | `candidate` → `serving`. Requires a passing conformance report and a price (unless the model is playground-only). |
| `POST …/alias` | Move the alias to a `serving` revision. Requires conformance green on that revision; writes `catalog_alias_history`. |
| `POST …/revisions/{date}/deprecate` | Set `retires_at` (at least **90 days** ahead, *user, 2026-12-17*) and `replacement`. |
| `POST …/models/{owner}/{name}/withdraw` | Announce withdrawal of a preview model (at least **30 days** ahead). |
| `POST /v1/operator/catalog/prices` | Add a price record (§6.3). |

Retirement: at `retires_at` the revision becomes `retired`; pinned refs get `410 model_retired`
naming the replacement; its app is scaled to zero and later deleted. An alias can never point at a
`deprecated` or `retired` revision.

**Free credits.** **$5** per verified account, once *(user, 2026-12-17)*, granted through the existing
`GrantCredit` (`pkg/directory/appdir/model_credit.go`) as specified in
[ADR-151 §11.8](0151-realtime-speech-api.md). The playground allows one live session per user.

## 9. Amendments

**ADR-136 (first-party engines).** Adds a **preview tier**: a catalog model may be served on a
pinned stock open engine or the lab's reference code before any Semafore engine exists, listed as
`serving_tier: preview`. ADR-136's gates (win under the Plan 33 statistics rule, WER non-inferior,
failures at or below the open engines) now govern the **alias swap**: a tuned revision takes the
alias only after passing them and the same conformance suite as the preview. Rule 2 (engines run as
ordinary apps) and rule 4 (no model names in base-tier code) are unchanged. The amendment note is
also added to ADR-136.

**Model APIs entry rule.** *Correction to Plan 39 §8:* there is no single written rule "the catalog
lists tuned engines benchmarked against the best open engine". The rule as recorded is the
activation contract in `docs/model-apis.md` (a reviewed catalog entry must name "the exact Semafore
engine/version", with a readiness check of that exact route) plus the 2026-12-13 product decision
that Model APIs list models tuned on our engines. This ADR relaxes both for previews: an entry may
name a pinned **stock** engine or reference code, provided it carries `serving_tier: preview`, a
published conformance table and its benchmark. The activation contract's other requirements (exact
version, readiness check of that route, no fixture URL, nothing marked live untested) still apply.
`docs/model-apis.md` gets a pointer to this ADR.

## 10. Consequences

- Catalog changes become data, not deploys; the JSON file becomes a seed.
- Every catalog revision costs one app in the Semafore org; scale-to-zero keeps idle previews cheap
  (but see Plan 39 B6 on cold start).
- Pinned customers are protected from engine swaps until a published retirement date.
- Licence class is a hard gate at resolution, shared by every entry point.
- `serving_tier` and `status` split today's overloaded "preview".

## 11. Review decisions (user, 2026-12-17)

The questions this ADR raised were answered by the user and are applied above:

1. **Today's `status: "preview"`**: folded into `coming_soon` (§6.1).
2. **Preview margin and utilisation**: 50% target, 40% floor; utilisation 50% for scale-to-zero
   previews and 40% for warm pilots, revisited monthly; plus a loss cap of $300 per preview model and
   $2,000 across previews a month, alert at 80%, start-on-request past the cap, a 30-day review, warm
   pilots approved separately (§6.2, §6.4).
3. **Notice**: 90 days before a dated revision retires; 30 days before a price increase (§6.3, §8).
4. **What preview promises**: no SLA, best-effort latency published from measurements, withdrawable
   with 30 days' notice, clearly labelled (§6.1).
5. **Licences** (amended 2026-12-17): four classes, `commercial`, `commercial_conditions`,
   `needs_agreement`, `non_commercial`, decided from a dated licence record rather than the presence
   of a Hugging Face LICENSE file; licence families are reviewed once and applied as templates (§5).
