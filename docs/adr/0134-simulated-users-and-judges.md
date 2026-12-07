# ADR-134 — Simulated users and judges

Status — direction accepted by the user, 2026-12-07 ET ([Plan 32](../plan/32-replay-evals-observability.md)
R5–R6). Not built.

## Context

Fork-at-turn replay and evals need something that plays the user once a conversation leaves the
recording. Its failures must not be mistaken for the agent's.

## Decision

1. **A simulated user is an SDK agent acting as a client.** It connects through the gateway like
   a real caller, so the deployment under test sees an ordinary session.
2. **Persona from the recording or a scenario file:** goal, facts the user gave (reused, never
   invented), style (length, patience, interruption rate), history up to the fork turn, and a stop
   rule (goal met, turn limit, time limit). A persona model plays it at low temperature with a
   recorded seed. Personas are editable in the console and as repository scenario files.
3. **Modalities:**
   - text: direct;
   - voice, first version: listen through the agent's text track when negotiated, otherwise
     speech-to-text; speak with text-to-speech and a turn-taking policy (pauses, rate,
     backchannels, interruptions, optional noise and packet loss); a full-duplex speech model may
     replace the cascade later;
   - vision, world models and robotics: replay as recorded only until an action or frame policy
     exists.
4. **Stock voices only.** A simulated user never clones a real caller's voice.
5. **The judge is separate:** rule checks (goal reached, tool calls, latency targets) plus a model
   judge. The simulated user never grades the run it played.
6. **Simulator health is reported:** off-persona, contradicted facts or stuck runs are labelled
   "simulator failed", not "agent failed". A calibration set compares simulated turns with recorded
   ones; reviewers can flag bad simulations in the console.
7. **Runs in real time** on CPU workers in the deployment's region (real GPUs cannot be put on a
   virtual clock), or from the CLI during development.

## Consequences

- Persona and judge models are billed and included in replay and eval estimates.
- Simulated users are themselves recorded, so a bad simulation can be inspected and replayed.
