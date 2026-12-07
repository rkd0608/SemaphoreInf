# ADR-133 — Session replay runs against real models

Status — accepted by the user, 2026-12-07 ET ([Plan 32](../plan/32-replay-evals-observability.md)
R4). Not built.

## Context

The purpose of replay is to show customers how a real model behaves on a real session, with the
deployed revision or a new one. Replaying a session's recorded model answers only shows what
already happened. GPU inference is also not bit-deterministic, so a live replay will differ from
the original even with the same inputs.

## Decision

1. **Replay is live.** It feeds a recorded session's user inputs, with their original timing, into
   a real deployment: the session's revision or one the user picks. Re-feeding recorded model
   answers on the virtual clock (`semafore replay --exact`) stays an internal reproduction and
   debugging tool, not the product feature.
2. **Two modes:**
   - **As recorded:** every user turn plays as recorded, whatever the model answers. For latency
     and regression checks.
   - **Fork at turn N:** recorded turns up to N, then a simulated user continues (ADR-134).
3. **No repeated side effects.** Read-only tools run live. Write actions return their recorded
   results by default, or run against a sandbox backend the customer declares. Built on durable
   actions and their confirmation step (Plan 30 S3).
4. **Variance is explicit.** Each replay pins revision and model identity, sets seed and
   temperature where the model allows, and can run N times; results show the spread.
5. **Cost is explicit.** Replays use billed GPU time (and simulated-user model and speech time).
   The console and CLI show an estimate and require confirmation; replays are billed to the org.
6. **Every replay is itself a recorded session**, linked to its source, viewable side by side.

## Consequences

- A replay needs capacity: it is admitted like any session and can be refused under overload
  (ADR-129).
- The customer's agent cannot tell a replay from a live user unless it reads the replay marker
  the platform sets in session metadata; using that marker is the customer's choice.
- Hosted replay is a paid action and follows the fresh-approval rule in our own testing.
