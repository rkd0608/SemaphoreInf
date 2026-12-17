# Design notes per screen

These notes used to sit in dashed boxes on each mockup page; they were moved here so the pages show only the UI. **Gap** items are also collected in [api-gaps.md](api-gaps.md).


## 01-catalog.html

### Design notes
- Same grid of `.model-card`s as today's Models page; the speech-to-speech filter is selected. Each card adds three lines the catalog does not have today: **warm state** (top left of the art), **licence badge** and the **status line** (ADR-152 §6.1 wording, shortened).
- Warm state values: `Warm · instant` (a warm pilot), `Asleep · starts in ~N min` (`start_on_request` or scaled to zero), `Starting · ~N min`, `Starts on request` (past the loss cap). Needs an API field: a live warm/cold/starting state and a start ETA on `GET /v1/models` (R4).
- Licence badge colour: green `commercial`, amber `needs_review` or `non_commercial` with "playground only", grey before review.
- Every price and latency is a dashed-underline placeholder until R7 measures it; the console should render the same mark when the catalog's price record says `illustrative` (gap: no such flag exists).
- Free-credit banner shows only to strict orgs with untouched credit; it disappears after the first session.


## 02-model-page.html

### model page
- Public page: anonymous visitors see the sidebar's "Explore" variant and a sign-up card instead of an org. Everything here is readable without signing in; only live talk needs an account (adopted design, access tiers).
- **Samples** are recorded by R6/R7 qualification runs and served from the catalog. Gap: `GET /v1/models/{ref}` needs `samples[]` (audio URL, title, duration, median first audio, transcript + events URL) (R4).
- **Conformance** renders the table ADR-152 §7 returns; "Verify" rows stay amber until R7 settles them.
- **Status line** under the title is the same everywhere: preview · engine · no SLA · revision · 30 days' notice.
- **Break-even calculator**: per-minute price × minutes vs replica $/h × 730 h; capacity per replica from the R7 benchmark. Gaps: the dedicated replica price and sessions-per-replica at SLO must be on the model record (R4/R7). All numbers are placeholders.
- Price card wording follows ADR-151 §11.1 (per connected second, free queueing and warm-up, silence at full rate).


## 02b-model-benchmarks.html

### benchmarks
- Rows come from sema-bench's imported `report.json` (R7). Each row links to its run and the published method page; the "adapter overhead" story (Semafore vs direct) is the first row pair.
- Gap: `benchmark` on `GET /v1/models/{ref}` is "headline numbers + raw link" (ADR-152 §7); the console needs per-engine rows with run ids and the SLO definition.


## 02c-model-api.html

### API tab
- The access checklist is the funnel in miniature; a strict org sees "Add credit to use the API" as the current step (adopted design: API use needs a paid top-up).
- Code defaults to the **pinned** revision with a comment explaining the alias, to protect developers from the alias swap to a tuned engine.
- Gap: "Your access" needs the org's regime (`strict`/`paying`) and "first API session seen" on a console read (R4); today `first_paid_at` is internal.


## 03-playground.html

### playground session
- **One page, eight states** (`?s=`): ready → (mic blocked) → queued → warming → connecting → live → live, ending soon → ended. The step line and the state cell at the left of the meter always name the state. Queue, start and connect are labelled **free**: the clock starts at `session.created` (ADR-151 §11.1).
- **Meter**: connected time against the session cap; cost so far = connected seconds × the frozen `price_micros_per_minute`, computed in the browser from the gateway's own figures; credit left with the strict cut-off marked at $0.00; last and median first-audio from `semafore.latency`; network RTT from `RTCPeerConnection.getStats()` so bad Wi-Fi isn't blamed on the model.
- Gap: the browser cannot see the gateway's clock or the hold mid-session. The meter needs either a `semafore.billing` tick event (charged micros, balance, hold remaining, every accrual) or a console poll route. Proposed for R3/R4: a server event after each 60 s accrual; the meter interpolates between ticks.
- **Controls** come from `capabilities`: voice list, turn-detection types, text input. Missing capabilities are named, not hidden silently. Playground grants lock every field the console sets (ADR-151 §4.5), so settings show "locked for this session" while live; change them and start a new session.
- **Limits card** shows the strict-org rules honestly: 5-minute session, 30 minutes a day, 1 live session, 60 s silence. Gap: "minutes used today" needs a read route (R4), and the 60 s playground idle needs a per-grant idle override (R3; ADR-151 fixes idle at 120 s).
- **Transcript ↔ events**: transcript from `response.output_audio_transcript.*` and input transcription; each model turn shows its first-audio latency. Event log is the raw JSON; `semafore.*` rows are highlighted; audio deltas can be collapsed.
- **Recording** is browser-only (MediaRecorder, both tracks); nothing is uploaded.
- Under 700 px the page becomes talk-first: big button, meter, transcript; events, settings and code move behind tabs (see the mobile screenshots).


## 04-cold-model.html

### cold model
- States (`?s=`): **request** (asleep, start offered), **starting** (warm-up with honest phases and ETA), **limit** (today's start request used), **capped** (loss cap reached: start-on-request paused this month).
- Starting a model is free to the user and charged to the model's loss cap (ADR-152 §6.4). Free-credit users get one start request a day; paying users are limited only by the cap.
- The model stays warm 15 minutes after the last session; anyone can use it while warm, so the starter is told others may join.
- Gaps: a start-request route (`POST …/start`), its per-user daily counter, start ETA and phase progress, "notify me when ready" (email or browser notification), and a distinct refusal code for the loss cap (today only `capacity_starting` 503 exists) — R3/R4.


## 05-app-test.html

### app Test tab (adapter)
- Same playground component as the catalog page; the meter swaps "cost so far" for **replica cost per hour** and replica state, because app-ref sessions carry no per-second charge (ADR-151 §11.9).
- Session limits come from the app spec (`session.max_duration_s`, `idle_timeout_s`), not the 5-minute playground rule.
- Get code uses `model=support-voice`. Gap: a console-minted grant for an app ref with `purpose = playground`, so the tab no longer needs today's 5-minute try key (R3).
- During a cold start the waiting panel shows worker and deployment state with a link to Logs (reusing `startup-progress`).

### raw console fallback
- Today's Test tab (Plan 26 J5), kept for any app without the adapter, so the platform stays modality-agnostic. Upgrade: frames are listed with direction, size and timing, like the event log.
- The mode switch is shown on both so people discover the playground; on apps without the adapter the playground option explains how to add it.
- Signal used: `session.realtime_adapter` in the app spec (R3), or a 409 `model_not_realtime` on connect.


## 06b-test-playground.html

### test mode
- Test mode is a credential mode, not a separate console: the striped banner says which key is active and that nothing is billed. Only `semafore/*` fakes resolve; real models are not in the model picker.
- The simulate picker lists exactly the outcomes in the adopted design; "Expect" spells out the events and close code production would send, so the test doubles as documentation.
- The fake replies with tones and canned transcripts; the event log and meter behave as in production, including `semafore.latency`.
- **Gaps:** test-key prefix (proposed `svc_test_`), a `Semafore-Mode: test` response header, the fake ledger's read/advance/reset routes, and how the console enters test mode for a signed-in user (a console-minted test grant, R3/R4).


## 07a-signup.html

### signup
- Reuses the console's Auth layout (`auth.css`). Coming from a model page carries the model through sign-up (`?next=/models/qwen/qwen3-omni/playground`) so the first screen after verification is the playground in its "ready" state.
- Credit is granted at verification (ADR-151 §11.8, `promo:signup:<user_id>`); the bot check runs on submit. Gap: the console needs a "credit granted / not eligible (already claimed, disposable domain)" result to show the right message (R4).


## 07d-api-key.html

### key → first call
- The modal reuses the console's `OneTimeSecret` pattern. Behind it, the checklist waits for the first API session and turns it into a confirmation, the "time to first call" moment the funnel measures.
- Gap: the console needs a way to see "first API session for this org/key" (an org event or a filter on sessions by `purpose = api` and key), R3/R4.


## 07e-top-up.html

### top-up
- Reached from the in-session "credit low" banner (`semafore.credits.low`), the Get code drawer and the API tab. Existing Billing page components; the regime table is new and states ADR-151 §11.2 in plain words.
- Auto-recharge is designed but built after Stripe test mode (B7); it shows here only once enabled.
- Gaps: the regime and "playground minutes today" on the billing read (R4); Stripe has never run in test mode (B7), so this step can't yet be demonstrated end to end.


## 07f-deploy-dedicated.html

### deploy dedicated
- Only `commercial` revisions show the button enabled; strict orgs see it with "Add credit to deploy".
- Break-even compares the org's own last-30-days minutes on this model with the replica price.
- **Gaps:** a "copy catalog revision into my org" route (app spec + image digest + weights), replica price per hour for the GPU set, capacity at SLO from R7, and the org's per-model minutes (R4, B8).


## 07g-dedicated-by-name.html

### dedicated, called by name
- Existing app overview page; the new bits are the success notice after a catalog copy and the before/after snippet showing the one-line change (`model=support-voice`, ADR-151 §3).
- This is the funnel's last event: "dedicated deployed", then first session on the app ref.


## 07h-playground-paused.html

### kill switch
- Shown to strict orgs when the daily free-credit burn ceiling trips (adopted design; placeholder 5% of the $2,000 monthly loss cap per day). Live free sessions already running finish; only new ones are refused.
- Tone: plain and not alarming; says what still works and that the user's credit is safe.
- Gap: R4-billing refuses with `429 free_playground_closed` and `Retry-After` to 00:00 UTC, so a click gets the right message; a status read is still needed so the page can show this before the user presses Start (R4).


## 08-non-commercial.html

### non-commercial / needs-review model
- Licence class `needs_review` with `playground_allowed = true` (ADR-152 §5). The badge in the title, the lock on the API tab, greyed "Get code" and "Deploy dedicated" all carry the same reason; nothing is silently hidden.
- A paying org is shown on purpose: payment does not unlock it. A `non_commercial` model reads the same with "Research / non-commercial licence".
- Full-duplex controls: no turn detection (the model decides), push-to-talk disabled, a headphones hint. The duplex events `response.listen` and `overlap.decision` appear as markers in the transcript and the event log when live.
- Gap: the reason text and licence URL for `needs_review` should come from the catalog (`licence.note`), not be hard-coded in the console (R4).
