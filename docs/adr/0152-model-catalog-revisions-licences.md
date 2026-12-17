# ADR-152 — Model catalog: PostgreSQL, release records, dated revisions, licence classes, prices

Status — **proposed 2026-12-17** for the user's review (Plan 39 R1). Nothing here is built. Decisions
marked *(user, …)* were made by the user; the rest is this ADR's proposal. Open questions are in §11.

**Amends** [ADR-136](0136-first-party-realtime-engines.md) (adds the preview tier and the alias swap,
§9) and the **Model APIs entry rule** (§9). Companion to [ADR-151](0151-realtime-speech-api.md), which
defines the `/v1/realtime` API that serves catalog models. Builds on the Model APIs catalog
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

*(User, 2026-12-17: non-commercial or research licences get playground and benchmarks only, no API
keys or dedicated deploys; PersonaPlex is playground and benchmarks now, API only after a licence
review.)*

| Class | Meaning | API key / API grant | Dedicated deploy | Playground | Public benchmarks |
|---|---|---|---|---|---|
| `commercial` | Licence reviewed; commercial hosting allowed (e.g. Apache-2.0, MIT) | yes | yes | yes | yes |
| `non_commercial` | Research or non-commercial terms (e.g. CC-BY-NC) | **no** → `403 model_not_licensed_for_api` | **no** | yes, if `playground_allowed` | yes |
| `needs_review` | Not yet reviewed, or custom terms (e.g. NVIDIA Open Model License, gated repos) | **no** → `403 model_not_licensed_for_api` | **no** | only if an operator records a decision in `playground_allowed` with a reason | yes |

- Intake sets the class from the declared licence: a fixed allowlist of SPDX ids maps to
  `commercial`; known non-commercial ids map to `non_commercial`; everything else (including `other`
  and every gated repo) is `needs_review`. Moving a model **to** `commercial` needs a named reviewer
  and a note on the release record. Never automatic.
- The gate is checked at **resolution** (ADR-151 §3), so it applies to `/v1/realtime`,
  `client_secrets` and `/calls` alike. Only `purpose = playground` grants (console-minted, ADR-151
  §4.5) can open `non_commercial` or `needs_review` models.
- "Deploy dedicated" (R5) copies only `commercial` revisions.
- A class can be made **stricter** at any time (a licence change upstream). Live API sessions on that
  revision continue to their end; new ones are refused.
- PersonaPlex enters as `needs_review` with `playground_allowed = true`, citing the user's
  2026-12-17 decision. Qwen3-Omni (Apache-2.0) enters as `commercial` after the reviewer confirms the
  repo's licence file.

## 6. Status, serving tier, prices

### 6.1 Status vs serving tier

Plan 39 uses "preview" for *callable on a stock engine*. Today's catalog already uses
`status: "preview"` for *listed, requests refused* (`docs-site/src/pages/model-apis/index.mdx`,
Statuses table). *Correction:* the two meanings must not share a field. This ADR keeps `status` for
availability and adds `serving_tier` for the engine kind. Today's `status: "preview"` value is folded
into `coming_soon` when the tables are seeded (the console labels both "not available yet"), so
`preview` means only one thing in the API: `serving_tier: "preview"`. See §11 Q1.

| | `serving_tier: preview` | `serving_tier: tuned` |
|---|---|---|
| Engine | Stock open engine or the lab's reference code, pinned | A Semafore engine (Plan 33), passed the same suite |
| Promise | Published conformance table; best-effort latency; no SLA (§11 Q4) | As preview, plus the latency bar from its own benchmark |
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
- `sustainable_sessions_per_replica`: from the revision's capacity-at-SLO `report.json` at the stated
  first-audio latency bar. Never a vendor figure (for example NVIDIA's 96 PersonaPlex sessions per
  GPU).
- `planned_utilisation`: the fraction of paid replica time expected to carry sessions. Stated on the
  price record; §11 Q2.
- **Margin** (B8 §9, user's rule): `tuned` revisions target **≥ 70%** gross margin; the company aims
  for **~60%** blended. For `preview` revisions the user decided *cost-plus* but did not set a
  percentage (Plan 39 §10 Q2): this ADR proposes the **40% floor** of the dedicated rule as the
  preview minimum, with **50%** as the target, pending the user's answer (§11 Q2). A revision is
  never priced below cost.
- If the computed preview price is far above comparable public prices (e.g. fal's PersonaPlex at
  about $0.06/min), the model stays playground and benchmarks only until tuned (Plan 39 §11 risk), not
  priced below the floor.
- Margin is checked afterwards from cost attribution (cost per catalog app) against session revenue
  (ADR-151 §11.4).

The formula's inputs are frozen on the price record so a reader can recompute it.

### 6.3 Price records

`catalog_prices`: `price_id`, `model_id`, `revision_id`, `micros_per_minute` (integer micro-USD per
connected minute, the unit ADR-151 §11.1 bills), `effective_from`, and the frozen inputs above
(`gpu_type`, `gpu_hourly_cost_micros`, `gpus_per_replica`, `sessions_per_replica`, `utilisation`,
`margin`, `benchmark_ref`). Immutable; a change is a new row with a later `effective_from`. A
session freezes the price in effect at admission. Price **increases** on a serving revision take
effect no sooner than 30 days after publication (§11 Q3); decreases at once. The public unit is
per minute; billing is per second (`floor(seconds × micros_per_minute / 60)`).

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
| `POST …/revisions/{date}/deprecate` | Set `retires_at` (≥ the notice window, §11 Q3) and `replacement`. |
| `POST /v1/operator/catalog/prices` | Add a price record (§6.3). |

Retirement: at `retires_at` the revision becomes `retired`; pinned refs get `410 model_retired`
naming the replacement; its app is scaled to zero and later deleted. An alias can never point at a
`deprecated` or `retired` revision.

**Free playground credits.** Granted to an org through the existing `GrantCredit`
(`pkg/directory/appdir/model_credit.go`) with `ref = 'promo:<org>:<campaign>'`, so it is idempotent
and visible in the statement. Amount and abuse limits are the user's (Plan 39 §10 Q1).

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

## 11. Open questions for the user

1. **Today's `status: "preview"`.** Fold it into `coming_soon` (proposed), or keep it and rename the
   new field's value (e.g. `serving_tier: "stock"`)?
2. **Preview margin and utilisation.** This ADR proposes the dedicated rule's 50% target / 40% floor
   for previews. And what `planned_utilisation` should a preview price assume (scale-to-zero means
   paid replica time is mostly session time; a warm pilot is not)?
3. **Retirement notice and price notice.** 90 days' notice before a dated revision retires (Plan 39
   §10 Q3 proposal)? 30 days before a price increase on a serving revision?
4. **What "preview" promises.** No SLA, best-effort latency, may be withdrawn with notice?
5. **Licence allowlist.** Which SPDX ids count as `commercial` without review (proposal: Apache-2.0,
   MIT, BSD-2/3-Clause), and who may review the rest?
