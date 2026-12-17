# API fields and behaviours the mockups need that aren't specified yet (for R3 / R4)

Plan 39 R5, 2026-12-17. Checked against ADR-151, ADR-152, Plan 39 §9a, and the R3 / R4-billing
hand-over notes from the same day. "Owner" is my suggestion, not a decision. Names are proposals.

## Catalog reads (R4-catalog)

| # | Need | Screens | Proposal |
|---|---|---|---|
| C1 | Warm / asleep / starting state and a start ETA per model | 01, 02a, 04 | `GET /v1/models` and `/v1/models/{ref}` gain `availability: {state: warm\|asleep\|starting\|coming_soon, eta_seconds, warm_until}` |
| C2 | Mark prices that aren't measured yet | 01, 02a, 07f | `price.illustrative: true` until R7 publishes, so the console can render the placeholder style without hard-coding |
| C3 | Recorded samples | 02a | `samples[]: {title, audio_url, duration_s, median_first_audio_ms, transcript_url, events_url, recorded_at}` on the model detail |
| C4 | Per-engine benchmark rows with method links | 02b | `benchmarks[]: {engine, engine_version, p50_ms, p95_ms, sessions_at_slo, slo_ms, cost_per_min, run_id, method_url, report_url}` |
| C5 | Dedicated-deploy economics | 02a, 07f | `dedicated: {gpu_set: "2xH100", replica_price_per_hour, sessions_per_replica_at_slo, slo_ms}`; `null` when the licence doesn't allow it |
| C6 | Licence reason text and URL for `needs_review` / `non_commercial` | 08 | `licence: {class, playground_allowed, note, url}`, so the console doesn't hard-code why a model is playground-only |
| C7 | Conformance rows | 02a | ADR-152 §7 returns them; confirm the shape includes `status: supported\|unsupported\|verify` and `note` |

## Session and playground (R3 gateway)

| # | Need | Screens | Proposal |
|---|---|---|---|
| S1 | **A console playground grant route** (session cookie, not an API key) | 03, 05a, 06b | `POST /console/v1/playground/grants {model, session}` → same shape as `client_secrets`; `purpose=playground`. Works for catalog refs **and** own-org app refs (replaces today's 5-minute try key on the app Test tab) |
| S2 | A live cost / credit figure during a session | 03 meter | The browser can compute cost from `price_micros_per_minute` and the connected seconds, but **credit left** needs the server. Either a `semafore.billing` event every Accrue (`{charged_micros, balance_micros, hold_remaining_micros}`), or a poll route. Recommendation: the event, since R4's Accrue already runs every 60 s |
| S3 | Per-grant idle timeout for the playground | 03 | Strict playground sessions idle-cut at 60 s; ADR-151's default is 120 s. A grant field or a purpose rule |
| S4 | Effective session caps in `session.created` | 03, 05a | `x_semafore.max_session_seconds` and `idle_timeout_seconds`, so the meter's "of 5:00" / "of 60:00" isn't guessed |
| S5 | Queue position / wait while capacity is busy | 03c | If the gateway queues: `semafore.queue {position, eta_ms}`. If it refuses instead (`capacity_starting` 503), the console retries and shows "waiting" without a position. **Decide which** |
| S6 | Distinguish "the model is starting" from "busy" | 03d, 04b | `capacity_starting` carries `Retry-After`; add `starting_eta_seconds` and a phase if known |
| S7 | Adapter detection for the Test tab | 05 | R3 adds `session.realtime_adapter` to the app spec. Expose it on the console's app read so the tab chooses playground vs raw console without a probe |

## Limits, credit and the funnel (R4-billing)

| # | Need | Screens | Proposal / status |
|---|---|---|---|
| B1 | The org's regime and first-paid date | 02c, 07c, 07e, sidebar | R4 has `first_paid_at`; expose `regime: strict\|paying` on the console billing read |
| B2 | Playground minutes used today | 03 limits card, 07e | R4 caps the strict hold at minutes left today; expose `playground_seconds_today` and the reset time |
| B3 | Daily limit and kill switch refusals | 03, 07h | **Covered by R4:** `429 playground_daily_limit` and `429 free_playground_closed`, both with `Retry-After` to 00:00 UTC. Still needed: a **status read** (`free_playground: open\|closed, reopens_at`) so the page shows it before Start |
| B4 | Cold-start request quota | 04a, 04c | `POST /v1/models/{ref}/start` (or console equivalent), with `start_requests_left_today` and `next_at`; refusal `start_request_limit` 429 |
| B5 | Loss-cap refusal for starts | 04d | A distinct code (e.g. `start_paused_loss_cap`, with `until`) instead of a generic 503 |
| B6 | "First API session" signal | 07d | An org event or a sessions filter (`purpose=api`, key id, first), so the checklist can turn green |
| B7 | Signup credit outcome | 07a, 07b | The verification result says `credit_granted: true` or `credit_ineligible: already_claimed\|disposable_domain` |
| B8 | Credit-low threshold for the UI | 03g, 07e | `credits_low` fires at about 5 minutes of burn; expose `time_left_ms` on the billing read too, so the Billing page can say "about 5 minutes of talk" |
| B9 | The org's per-model minutes over 30 days | 07f | For the break-even against her own usage |

## Test mode (R3 + R4)

| # | Need | Screens | Proposal / status |
|---|---|---|---|
| T1 | Test-key prefix | 06a | `svc_test_` (proposed). Lets people and secret scanners tell modes apart |
| T2 | A response header in test mode | 06a | `Semafore-Mode: test` on every response and in `session.created` |
| T3 | `x_semafore.simulate` | 06b | The outcomes are listed in the adopted design; specify the shape: `{outcome, after_seconds}` on the grant or `session.update` |
| T4 | Fake-ledger HTTP routes | 06b | R4 has `SetTestLedger` and `AdvanceTestClock` in the store; **no HTTP route yet**. Proposal: `POST /v1/test/ledger {regime, balance_micros}`, `POST /v1/test/clock {advance_seconds}`, `DELETE /v1/test/ledger`, test keys only |
| T5 | Test mode for a signed-in console user | 06b | A console-minted test grant (S1 with `mode=test`), so the console doesn't need a test key in the browser |

## Dedicated (R4 + B8)

| # | Need | Screens | Proposal |
|---|---|---|---|
| D1 | Copy a catalog revision into my org | 07f | `POST /console/v1/apps:from-catalog {ref, app_name, replicas}` → app with pinned image digest and weights; only for `commercial` licences |
| D2 | Replica price for a GPU set | 07f, 07g | Same number as C5, but per org (if prices can differ) |
