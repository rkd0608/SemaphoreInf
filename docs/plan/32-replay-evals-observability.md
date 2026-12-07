# Plan 32 — Session replay, simulated users, evals and customer observability

## Completion status

- [ ] Implementation Done
- [ ] Environment Testing Done

Status — direction agreed with the user on 2026-12-07 ET. Nothing in this plan is built yet. Every
paid or hosted step keeps the fresh, exact approval rule.

ADRs written with this plan: [ADR-132](../adr/0132-session-recording.md) (session recording),
[ADR-133](../adr/0133-live-session-replay.md) (live replay against real models),
[ADR-134](../adr/0134-simulated-users-and-judges.md) (simulated users and judges) and
[ADR-135](../adr/0135-customer-observability.md) (customer-facing observability).

## 1. Why

Customers deploy realtime agents they cannot see inside. When a session goes wrong they need to
see what happened, re-run it against real models, and check that a new revision does not make it
worse. One recording serves all three:

| Use | Question it answers | Runs against |
| --- | --- | --- |
| **Observability** | What happened in this session, and where did the time go? | Nothing re-runs |
| **Live replay** | What does the model do with this session now, or with my new revision? | Real models on real GPUs |
| **Evals** | Across many sessions and scenarios, is revision B better than A? | Real models, many replays, scored |

User decisions (2026-12-07):
- Replay runs against **real models**. Its purpose is to show customers how a real model behaves.
  Re-feeding a session's recorded model answers is an internal reproduction tool only.
- Conversations that drift are handled with **replay as recorded** and **fork at turn N** with a
  simulated user.
- Write actions never repeat side effects during a replay.
- Replays and evals bill GPU time; the console shows an estimate and asks for confirmation;
  users can replay N times to separate a real change from model variance.

## 2. What exists

| Piece | Where | Reused for |
| --- | --- | --- |
| Deterministic simulation on a virtual clock | `sdk/crates/semafore-py/src/sim.rs`, `semafore.testing.simulate` | Internal exact reproduction; SDK tests of the recorder |
| Conformance transcripts | `sdk/protocol/conformance/` | Pattern for the recording schema and its cross-language tests |
| Context snapshots by version, `runtime.replay` | Plan 30 S3 | Reconnect replay only; not session replay |
| Durable actions with effect keys and confirmation | Plan 30 S3 | Safe handling of write actions during replay |
| Platform session events and timing | Console Session detail ("What happened", timing card) | The platform half of the merged timeline |
| App output and lifecycle feed, 30-day retention | ADR-067 | Log correlation and shipping path |
| Cold start by step | ADR-109 | Shown in the session and worker timelines |
| `tracing` spans in the Rust crates | `semafore-server`, `semafore-models` | Span sites for OpenTelemetry export |
| Load-test clients that dial hosted sessions | `pkg/loadtest`, `infra/localstack` | Transport for simulated users |
| Locally synthesized fixture speech | `python -m infra.validation.moshi_fixture --speech` | Voice for the first simulated users and tests |

Gaps: no recording of live sessions, no replay command, no simulated user, no evals, no
OpenTelemetry export, and no single session ID across signals (the usage record's `session_id`
is a gateway key, not the resident `sess_…` ID — Plan 30 local gateway session, 2026-12-04).

## 3. How it reaches users

Data path: the SDK runtime inside the customer's container records and traces each session; the
worker agent ships it like app output (ADR-067); large recordings and opt-in media go to per-org
encrypted object storage with fixed retention; spans and index rows go to the API (ClickHouse per
[architecture §14](02-architecture.md), the existing store first); the console (served by the API,
ADR-096) reads it under `/v1/` with org and app scoping.

| Console page | Today | Adds |
| --- | --- | --- |
| Session detail | Platform events, details, timing | One timeline: platform events and agent turns, per-step latency (speech-to-text, model, text-to-speech, tools, actions, interrupts), errors in place, audio scrubber when media is recorded. Buttons: **Replay**, **Fork at this turn**, **Add to eval set**, **Download recording** |
| Sessions | A list | Filters: errored, slow first audio, interrupted, eval failed; latency columns |
| Overview | App summary | Per-stage latency percentiles, error rate, eval pass rate of the active revision |
| **Evals** (new tab) | — | Eval sets from saved sessions and scenarios; runs per revision with scores and a comparison against the live revision; each replay opens in Session detail |
| Deployments | Revisions, stage and promote | Eval result on each staged revision; promotion can be blocked on regression |
| Test | One request | Run a scenario with a simulated user; the result is a normal recorded session |
| Logs | App output | Logs linked to traces; settings for media recording and OTLP export |

Every view has a CLI command that prints its console link (ADR-099): `sema-app session trace`,
`sema-app session replay [--fork-at N] [--runs N] [--revision R]`, `sema-app eval run`. Local
`semafore dev` writes the same recording format, so local and hosted sessions replay the same way.

## 4. Milestones

| # | Milestone | Depends on |
| --- | --- | --- |
| R0 | Contract: one session ID, recording schema, ADRs | — |
| R1 | Recorder in the SDK, local recordings, internal reproduction | R0 |
| R2 | Shipping, storage, permissions, retention | R1 |
| R3 | Observability: OpenTelemetry, merged timeline, OTLP export | R0, R2 |
| R4 | Live replay as recorded | R2 |
| R5 | Simulated users and fork at turn N | R4 |
| R6 | Evals, judges and the deploy gate | R5 |

### R0 — Contract
1. One session ID carried by gateway, worker, runtime, usage records, logs and spans. Fix the
   usage-record key first.
2. Recording schema `sdk/protocol/v1/recording.schema.json` (ADR-132), versioned, with
   conformance cases shared by Python and TypeScript.

Exit — the schema and its conformance cases are committed; one local session carries the same ID
in its usage record, logs and runtime events.

### R1 — Recorder (SDK)
1. Record at the `SessionReducer` boundary (ADR-132): inbound client events and media references
   with arrival times; model, tool and action results; seeds and sampling settings; revision,
   image digest and model identity.
2. `semafore dev` writes recordings locally; `semafore replay --exact` re-runs one on the virtual
   clock with recorded results and reports the first divergent event (internal debugging).
3. Bounded overhead: recording must not delay the media path (budget agreed before the gate).

Exit — exact reproduction of the conformance sessions and the starter passes in CI; recording
overhead is measured against the agreed budget.

### R2 — Shipping and storage
1. The worker agent ships recordings and spans off the session path, with backpressure and drop
   accounting (never blocking a session).
2. Per-org encrypted object storage for recording bodies and media; fixed retention; deletion on
   request.
3. API: list, read and delete recordings; new permission `recordings:read` (media separate from
   `logs:read`); audit entries for reads.

Exit — a local-stack session's recording is readable through the API by an authorized member and
refused across orgs; retention deletes it.

### R3 — Observability
1. OpenTelemetry spans per session, turn, generation, tool call and durable action; W3C trace
   context from gateway to runtime to model (ADR-135).
2. Stage latency metrics (time to first byte and first audio per stage) without per-session
   Prometheus labels.
3. Console: merged Session detail timeline, Sessions filters, Overview percentiles.
4. OTLP export to the customer's own backend.
5. `sema-app session trace <id>`.

Exit — one local session shows gateway, worker and agent spans in one trace in the console and in
an OTLP collector; cardinality checks pass.

### R4 — Live replay as recorded
1. Replay feeds the recorded user inputs, with their timing, into a real deployment: the original
   revision or a chosen one (ADR-133).
2. Write actions return recorded results by default or go to the customer's declared sandbox.
3. Cost estimate and confirmation before start; `--runs N`; pinned revision, model, seed and
   temperature where supported.
4. Console side-by-side view: original against replays, turn by turn, with per-step latency.

Exit — a recorded local session replays against a real model on the local stack with no repeated
side effects; the hosted run is a separate approved step.

### R5 — Simulated users
1. Persona builder from a recording: goal, facts given, style, history to turn N, stop rule
   (ADR-134).
2. Text simulated user, then voice: listen via the agent's text track or speech-to-text, decide
   with the persona model, speak with text-to-speech and a turn-taking policy (pauses, backchannels,
   interruptions, optional noise and loss). Stock voices only; never clone a caller.
3. Simulator health: off-persona, contradicted facts or stuck runs are labelled "simulator failed".
4. Personas editable in the console and as repository scenario files.

Exit — fork at turn N works for text and voice on the local stack; a calibration set shows
simulator health on recorded turns.

### R6 — Evals
1. Eval sets, runs per revision, rule checks plus a model judge separate from the simulated user.
2. Evals tab, deploy-gate setting on staged revisions, CI runs from scenario files.

Exit — an eval run compares two revisions with variance across N runs and blocks a promote on a
configured regression in the local stack.

### Later
A full-duplex simulated user (Haru or Moshi class); forking for vision, world-model and robotics
sessions with an action or frame policy; shared public scenario libraries.

## 5. Boundaries

- Platform code stays modality-agnostic (ADR-056): recordings store frames and references, not
  interpreted payloads. Persona and judge logic lives in the SDK and the eval service, not in the
  gateway or worker.
- Raw audio and video are off by default. Without them the timeline still shows everything except
  playback.
- No paid or hosted replay, eval or simulation run without fresh, exact approval.
- Replaces Plan 31 M7 item 3 (customer visibility), which now points here.
