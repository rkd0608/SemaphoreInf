# ADR-132 — One session recording for observability, replay and evals

Status — direction accepted by the user, 2026-12-07 ET ([Plan 32](../plan/32-replay-evals-observability.md)
R0–R2). Not built.

## Context

Customers need to see inside their deployed agents' sessions, re-run them against real models and
compare revisions. Today the SDK has a deterministic virtual-clock simulator and conformance
transcripts, and the platform records session lifecycle events, but nothing records what happened
inside a live session. Signals also lack a shared key: the usage record's `session_id` is a gateway
key, not the resident `sess_…` ID.

## Decision

1. **One session ID** is carried by gateway, worker, runtime, usage records, logs and spans.
2. **One recording format**, versioned in `sdk/protocol/v1/recording.schema.json` with
   conformance cases shared by Python and TypeScript.
3. **Recorded at the SDK's `SessionReducer` boundary**, on the session's monotonic timeline:
   - inbound: client events, media chunk references (hash, track, size) with arrival times,
     timers and interrupts;
   - results the agent observed: model outputs, tool results, durable action results;
   - settings: seeds and sampling parameters where the model exposes them;
   - identity: app, revision, image digest, model identity and SDK version.
4. **Media bodies are off by default.** With opt-in they are stored as separate objects referenced
   by hash. Without them a recording still supports the timeline and text replay.
5. **The recorder never blocks the media path.** Writes are bounded and asynchronous; overflow is
   counted and marked in the recording, never stalls a session.
6. **Storage and access:** bodies in per-org encrypted object storage (ADR-119 key path), fixed
   retention, deletion on request; read through the API with `recordings:read`, media gated
   separately, every read audited.

## Consequences

- Platform code stays modality-agnostic (ADR-056): recordings carry frames and references, never
  interpreted payloads.
- Apps not built on the SDK get platform events and transport-level timing only, until they adopt
  the SDK or emit the format themselves.
- Recordings hold customer conversation data, so retention, deletion and cross-org refusal are
  tested before any hosted use.
