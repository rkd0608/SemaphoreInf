# ADR-135 — Customer-facing observability for deployed agents

Status — direction accepted by the user, 2026-12-07 ET ([Plan 32](../plan/32-replay-evals-observability.md)
R3). Not built. Implements [architecture §14](../plan/02-architecture.md) for customers.

## Context

The console shows platform session events, timing, logs and cold start by step, but nothing from
inside the agent. The SDK uses Rust `tracing` with no export. Plan 31 M7 item 3 asked for
per-session timelines; that item moves to Plan 32.

## Decision

1. **OpenTelemetry spans** per session (root), turn, generation, tool call and durable action,
   emitted by the SDK; gateway and worker spans join the same trace through W3C trace context
   passed from gateway to runtime to model.
2. **Stage latency metrics** (time to first byte and first audio per stage) as aggregates;
   Prometheus never carries per-session labels; per-session detail goes to ClickHouse with TTL.
3. **No raw media or prompt text in spans by default**; content capture is an org opt-in with the
   recording retention rules (ADR-132).
4. **Console:** merged Session detail timeline (platform events, agent spans, cold start by step,
   errors, logs), Sessions filters, Overview percentiles. **CLI:** `sema-app session trace`.
5. **OTLP export** to the customer's own backend (Datadog, Honeycomb, Grafana), configured per app.

## Consequences

- Apps not using the SDK still get gateway and worker spans, and can add their own by honouring
  the propagated trace context.
- Export is off the session path, bounded and drop-counted, like recording.
