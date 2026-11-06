# ADR-018 - Authenticated lifecycle service and local agent reconciliation

Status: Implemented and locally verified, 2026-11-04. Development integration only.

## Decision

Add an HTTP lifecycle boundary (`pkg/sessions`) over directory activation. An operator-owned bearer
credential selects a tenant and allowed immutable model configurations. Clients supply only a model
alias and a bounded client session ID; tenant, owner, profile, locality and price policy are server-owned.
Internal IDs are hashes of tenant + client ID, keeping retries stable and preventing cross-tenant ID
collisions. Handler configuration is copied. Tokens are never returned or logged. This static credential
mechanism is for local integration, not a production tenant identity/rotation/session-token system.

Bind this initial service to one configured agent and GPU-host identity; fail closed if inventory does not
match. This avoids assigning another host's placement to an arbitrary agent. Multi-agent routing remains
future work rather than an implicit mapping from GPU IDs to agent IDs.

Creation commits RESERVED intent before dispatch. Dispatch failure leaves recoverable intent and a 202
status, not a false ready response. GET is tenant-scoped. DELETE persists DRAINING before requesting a
stop; it never directly frees capacity. Identical create retries cannot restart a CLOSED identity.

The agent controller rereads intent/ownership, serializes its own lifecycle acts, and only launches a
current live RESERVED generation. Runtime EnsureReady must be generation-idempotent and confirm real
readiness, not merely successful fork. ACTIVE reconciliation uses AdoptOnly: missing model execution
cannot silently cold-start under the existing epoch. A failed probe retains reservation and reports an
error; this milestone does not yet persist a health/state-lost status, so ACTIVE means last acknowledged
readiness, not current verified availability. An expired lease or DRAINING intent is stopped before release;
failed/ambiguous stop retains reservation. Heartbeat only follows observed ready/live execution.

The local process adapter uses an agent-lifetime context, not an HTTP request context. A callback must
verify readiness and propagate lease authority. Its retained registry supports controller restart within
the same runtime; an unknown handle cannot prove absence after agent-process restart. New local process starts require
positive evidence from a separately supplied trustworthy absence verifier; a missing verifier or failed
registry lookup blocks the start. A production
adapter needs a recoverable execution registry, self-fencing and transport-independent adoption.

`sema-cp --dev-fake` wires the HTTP service, Postgres authority, bounded periodic reconciliation and
simulated in-memory execution. It binds loopback only and cannot allocate GPUs or run user code. ACTIVE
in this mode means simulated-ready, not model inference. The separately deployed `sema-agent` remains
a stub; no cross-binary protocol/RPC has been changed or replaced with an undocumented transport.

## Remaining production work

Versioned authenticated agent RPC, durable external execution discovery, real Python runner lease/ready
handshake, failure/state-lost status reporting, multi-agent dispatch, TLS/tenant identity and quotas,
profile provenance/freshness, streaming gateway integration, billing and full GPU qualification remain.
The default executable refuses to run without explicit local fake mode. This is not production auth or
an integrated realtime inference endpoint.
