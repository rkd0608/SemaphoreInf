# Customer journey: first visit → dedicated deploy

Plan 39 R5. Each step names the screen that shows it (in `screenshots/`), what the person sees, what the
platform does, and the funnel event it emits. The seven funnel events come from the adopted design:
**① model page view → ② first playground session → ③ Get code copied → ④ key created → ⑤ first API
session → ⑥ first top-up → ⑦ dedicated deployed.**

Sample people: Maya, a developer at Northwind Labs, building a travel voice assistant.
Sample data: Qwen3-Omni (preview), Qwen2.5-Omni 7B (scale-to-zero preview), PersonaPlex (playground only).
**Every price and latency below is a placeholder until R7 measures it.**

| # | Step | Screen | What Maya sees | What the platform does | Event |
|---|---|---|---|---|---|
| 1 | Lands on a public model page from search or a link | `02a-model-page-anonymous` | Recorded samples with first-audio latency, the conformance table, licence and notices, price per connected minute, a break-even calculator, and "Sign up to talk · $5 free". No account needed to read or listen | Serves catalog data and sample files. No session, no cost | ① |
| 2 | Checks the benchmarks and the API | `02b-model-benchmarks`, `02c-model-api` | Our engine against open engines, each with a run id and a method link; code pinned to `@2026-12-17` | Static reads | — |
| 3 | Signs up | `07a-signup` | "Talk to Qwen3-Omni in two minutes", $5 credit, no card, the free-credit limits stated up front | Verifies the email, grants $5 once per person (`promo:signup:<user>`), bot check. The org starts in the **strict** regime | — |
| 4 | Lands in the playground, ready | `07b-first-session-ready` | "Email verified. $5.00 added." Big talk button, meter at $0.000, limits card: 5-minute sessions, 30 minutes a day | Nothing runs until she presses talk | — |
| 4a | Blocks the microphone by accident | `03b-playground-mic-blocked` | How to allow it in her browser, or type instead. No charge | `getUserMedia NotAllowedError` is shown in the log | — |
| 5 | Presses talk | `03c`–`03e` | Queued (if busy) → warming → connecting, each with "free" on the step line | Credit check; strict hold; grant minted (`purpose=playground`), WebRTC `/v1/realtime/calls` | — |
| 6 | Talks | `03f-playground-live` (desktop and mobile) | Live transcript with per-turn first audio, raw event log beside it, the meter ticking (time, cost, credit left, first audio, RTT), barge-in shown as `response.cancel` | Clock starts at `session.created`; per-second metering; `semafore.latency` per turn | ② |
| 7 | Nears the 5-minute cap | `03g-playground-ending-soon` | "Ends in 0:48: 5-minute limit on free credit", with Add credit | `semafore.session.going_away {reason:max_duration}` | — |
| 8 | Session ends | `03h-playground-ended` | "Session ended: 5-minute limit", `end_reason: max_duration · close 1008`, a summary, then New session / Get code / recording downloads / copy as test case | Settle. Charged $0.30 | — |
| 9 | Copies the code | `07c-get-code` | Drawer with the exact settings she used, pinned revision, backend grant mint + browser WebRTC. Footer: "Add $10 to use the API" or "Try it free with a test key" | Snippet built from the session's effective config | ③ |
| 9a | Tries test mode first (optional) | `06a-test-key`, `06b-test-mode-simulate` | A `svc_test_…` key, a striped banner, `semafore/fake-turn`, and a simulate picker that forces `insufficient_credit` after 30 s with the expected events | CPU fakes, fake ledger, never a GPU | — |
| 10 | Credit runs low / wants the API | `07e-top-up` | $0.31 left, "about 5 minutes of talk"; a free-vs-paid table; Stripe card payment; optional auto top-up | First paid top-up moves the org to **paying**: no holds, floor −$25, 60-minute sessions, live keys, dedicated deploys | ⑥ |
| 11 | Creates a live key | `07d-api-key-first-call` (modal) | One-time `svc_…` secret, scope `models:invoke`, "your Get code snippet already reads SEMAFORE_API_KEY" | Key stored hashed | ④ |
| 12 | Runs her code | `07d-api-key-first-call` (behind the modal) | Checklist "Waiting for your first API session…", then "First API session received · 0:42 · first audio 398 ms" | Normal API session, billed per second | ⑤ |
| 13 | Traffic grows; considers dedicated | `02a` calculator, `07f-deploy-dedicated` | Break-even against her own last 30 days. A warning that at 61k min/month dedicated costs more, and when it is worth it anyway | Copies the catalog revision into her org as an app | — |
| 14 | Deploys and switches by name | `07g-dedicated-by-name` | "support-voice is ready". One-line change `model="support-voice"`; replica cost per hour; sessions not charged per minute | Replica-second billing (B8); only her org's keys resolve the name | ⑦ |
| 15 | Tests her app in the console | `05a-app-test-realtime` | The same playground on `model=support-voice`, with replica cost instead of per-minute cost and app-spec limits | App ref resolved; `purpose=playground` grant on her own app | — |

## Branches off the main path

| Situation | Screen | What it says |
|---|---|---|
| The model is asleep | `04a-cold-request` | ~20-minute start, free for her, 1 start request left today, email when ready, or talk to a warm sibling now |
| She starts it | `04b-cold-starting` | ETA and real phases (GPU found, image pulled, weights 9.8/15.2 GB, engine load, warm-up); stays warm 15 minutes |
| She already used today's start | `04c-cold-daily-limit` | Next one at 00:00 UTC; add credit to remove the limit; join if someone else starts it |
| The model's loss cap is used up | `04d-cold-loss-cap` | Starts paused until 1 January; deploy a dedicated copy instead |
| Free-credit burn ceiling trips (kill switch) | `07h-playground-paused` | "The free playground is paused until tomorrow". Her $4.70 is safe, paying accounts are unaffected, samples / benchmarks / test mode still work |
| A playground-only model | `08-playground-only-model` | PersonaPlex: talk and benchmarks only, because the licence review isn't finished. Get code and Deploy are greyed out with the reason and the API's error code, even on a paid account |
| An app without the realtime adapter | `05b-app-test-raw-fallback` | The raw frame console, plus how to add the adapter |

## Where people may drop off, and how the design responds

- **Before signup:** samples and benchmarks are public, so she can judge quality without an account.
- **The first 10 seconds:** no form between signup and talking; the button is the first thing on screen.
- **Surprise costs:** cost and credit left are always visible; queueing and warm-up are labelled free; the
  cut-off point is marked on the credit meter.
- **Playground → API:** Get code reproduces what she just heard, pinned. Test keys let her build before
  paying.
- **Limits:** every limit is stated where it applies, with its reset time and what removes it.
