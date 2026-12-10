# Paid-run backlog

**Unified wiring, 2026-12-10:** generate the offline index with
`infra/validation/.venv/bin/python infra/localstack/paid_validation.py --out /tmp/sema-paid-validation-index.json`.
It uses the existing M0 rows/Plan 28 windows, includes the `pre-m0-copy-reuse` companion,
and preserves explicit hardening, D4, cost, SDK/media and human prerequisites.
[Execution mapping and result indexing](../verification/paid-validation-wiring-20261210.md).
It never launches resources and does not claim every plan is built or every gate is ready.

The user decided on 2026-12-06 to keep development local and collect every run that needs
paid AWS, GPUs or paid API calls here, so they run together in one approved campaign. Nothing
here is approved: each run still needs a fresh, exact cost approval, a frozen packet and a
reviewer pass on the running diff (AGENTS.md, CONTINUATION_STATE constraints). Stacks are kept
until the user says to tear them down.

Most items can share one stack: the Plan 31 M0 topology (Stockholm, non-burstable RDS such as
`db.m6i.large`, one H100 with a current-agent bake receipt).

**2026-12-08 preparation:** [Plans 24–28 build/proof order](../plan/pre-m0-backlog.md).
Hop timing/coverage and the [D6 database freeze/readback contract](../verification/plan25-d6-20261208.md)
are built locally. Next: selected delivery/cache companion probes, private-worker hardening and inventory.
The private delivery companion now requires the new CLI's per-upload reports to qualify transfer
reduction; [local evidence](../verification/plan28-upload-receipts-20261208.md). Hosted transfer,
fresh-worker placement-copy reuse and the other delivery/cache gates remain open.
These companion cases keep their own frozen topology/windows; they do not replace M0's baseline.
Admission rewrites, checkpoint research, capacity fallback and default tuning await their gates.

## On the M0 stack

| # | Run | Needs | Source |
|---|---|---|---|
| 1 | Plan 31 M0 rows in order: `m0-pilot-a` (`--run --keep` creates the stack), `m0-pilot-b`, `m0-admission`, `m0-resilience`, `m0-platform-soak` (full two hours), `m0-soak-1`, `m0-soak-declared`, `m0-gpu` (`--attach --keep`). Nothing shortened; four-hour bound per H100 invocation. | Config with `plan31_m0: true` carried into the packet (automatically enables Server-Timing), `topology.database_class` and `topology.database` (D6 budget; live provider and per-service SQL readback before load), H100 bake receipt; user agreement on Plan 31 section 3 targets before gates are judged | docs/plan/31-scale-and-robustness.md |
| 2 | `m0-voice` (`m0-curve-haru`) | Haru-4B image built and digest-pinned, then an H100 smoke (Moshi is the fallback) | apps/fixtures/haru-voice/README.md |
| 3 | SDK PostgreSQL ActionStore against RDS: `sdk/scripts/pg_test.sh` pointed at the stack's RDS (D4 matrix, property test, backend kit, TLS checks) | A database and role on the stack's RDS, its CA bundle | Plan 30 S3 |
| 4 | Hosted WebRTC end to end: the starter deployed with `app.webrtc.json`, a browser on `connectHostedWebRtc` through the real TURN relay, then a network drop and `resumeHostedWebRtc` (resident reattach through ingress mTLS, replay) | The stack with WebRTC and TURN enabled (the local stack has neither); a person with a browser and microphone | Plan 30 S3, ADR-078 |
| 5 | A real world model behind `WorldModel` on the H100, streamed to the browser demo's world view | A chosen model and its runtime, a pinned image | Plan 30 S3 |
| 11 | S1 hosted exit: the `agent-starter` deployed with `sema-app deploy` to the hosted stack over WebSocket, an app-scoped session minted, an echo turn and a tool turn through the real gateway, `restart_after_session` recycling the process. S1 exit evidence so far is the local stack only. | The stack; the starter image built for linux/amd64 | Plan 30 S1 ("Left after S1") |
| 12 | `models.openai_compatible` (Python) and `models.openaiCompatible` (TypeScript, S4) against vLLM served on Semafore on the H100: a streamed reply, a tool round trip, prompt cancellation on interrupt, and a camera still to a vision model if the served model has vision | A pinned vLLM image and model on the H100 | Plan 30 S1, S2, S4 |
| 13 | vLLM-Omni duplex engine smoke (`VllmOmni`, pinned v0.32.0 contract, `engine_revision` pinned) and `adapters/conformance` against it: three spoken turns, barge-in with truncate at the heard offset | The pinned vLLM-Omni engine on the H100 | Plan 30 S2 ("S2 testing still to do") |

## Paid API calls (no stack)

| # | Run | Needs |
|---|---|---|
| 6 | Browser demo `--live` (Claude + Deepgram + OpenAI/ElevenLabs/Cartesia, OpenAI Realtime, Gemini Live), latency file downloaded against the agreed p95 targets | Keys in `~/.sema-bench.env`, sourced only into the approved command; Gemini AI Studio prepaid credit (it was depleted on 2026-12-05) |
| 14 | Gemini Live smoke rerun (`sdk/examples/realtime_smoke.py gemini`); the 2026-12-05 attempt stopped at "prepayment credits are depleted" | Gemini AI Studio credit |
| 15 | Camera smokes for the realtime models: OpenAI Realtime (`input_image` on user messages) and Gemini Live (`realtimeInput.video` at 1 frame/s), each answering a question about what the camera shows | `OPENAI_API_KEY`; Gemini credit |
| 16 | One scripted smoke per Python provider, separate from the person-driven demo: `sf.models.anthropic` chat with a tool call, Deepgram transcription of `sdk/target/models/speech.wav`, and OpenAI, ElevenLabs and Cartesia speech, each checking format, cancellation and that no key appears in errors | Each provider's key in `~/.sema-bench.env` |

## Older paid items still open

The Plan 28 delivery companion now includes an opt-in `delivery-copy-reuse` workload, requiring
its own frozen CPU Nebius copy-placement profile and lifecycle allowances. It cannot use the
GPU-only M0 fixture path. [Configuration and local boundary](../verification/plan28-copy-reuse-20261210.md).
Its simulated checks do not close hosted fresh-worker reuse.

| # | Run | Source |
|---|---|---|
| 7 | PersonaPlex Appointment Voice and Matrix-Game media workloads: each a direct GPU smoke before matched validation | December 4 preparation receipt |
| 8 | Pilot Dispatch native run (paid CPU draft with 1/2/4/8 slots) in the original pilot | CONTINUATION_STATE next steps |
| 9 | `pre-m0-remote-builds` / `remote-build`: baked guest boot/rootless RUN, frozen SG/metadata denial, Docker-free weighted useful release, reconnect, failure/cancel/lost-worker and confirmed cleanup; currently unrun | [Plan 29 implementation and prerequisites](../verification/plan29-remote-build-20261210.md) |
| 10 | `pre-m0-remote-build-gpu` / `remote-build-gpu`: separate Docker-free build/upload/reconnect path, real-device sample, 128 model events, exact usage and release; requires reviewed CPU fault evidence for the same AMI/configuration; unrun | [AMI/GPU preparation](../verification/plan29-bake-gpu-preparation-20261210.md) |

## Not paid, but needs a person

- The browser demo over WebRTC with a real microphone in Chrome or Safari
  (`serve.py --webrtc`, then the printed `&transport=webrtc` URL).
- The offline browser demo with microphone and camera in a real room (first AEC and
  barge-in figures against the agreed p95 targets), and Opus in Safari and Firefox (S2).
- Create the `semafore-sdk` repository, reserve the PyPI, crates.io and npm names, and run CI.
- Teardown of the two Nebius `benchraw` registrations, only on the user's word.
