# ADR-090 — Capacity-aware admission instead of a fixed queue timeout

Accepted, 2026-11-17 (user decision). Replaces the gateway's fixed 2 s admission wait.
Related: [ADR-089](0089-warm-reuse-by-default.md).

## Context

The gateway held a session's WebSocket upgrade until a slot was free or a fixed
`--queue-timeout` (2 s) passed, then refused with HTTP 503 and `Retry-After: 1`. In the first
local run 16 of 30 sessions were refused while their workers were recycling, though a slot
freed moments later ([run](../verification/local-steady-20261117.md)). No fixed number fits
every app: an echo app recycles in seconds, a GPU model in minutes.

Comparable platforms avoid a hidden timeout. Modal queues requests and scales on queue depth.
Reactor accepts the session, shows the client a `waiting` state while it assigns a GPU, and
refuses with 429 plus `Retry-After` and `retry_after_seconds` when no capacity exists.

## Decision

The gateway decides from the platform's own capacity state, not a constant.

1. **Wait while capacity is coming.** A session waits while the app has capacity in
   transition: a replica starting or recycling, or a worker allocated but not yet serving.
   Each transition already ends on its own bounds, a failed start or recycle or a dead
   worker, so the wait needs no separate timeout.
2. **Refuse at once when none is coming.** With every slot held and nothing in transition,
   the gateway records the demand, gives the controller one reaction window to start capacity
   (`--scale-reaction`, default 3 s, a measure of controller latency and not a queue limit),
   then refuses.
3. **The client sets its own patience.** A session request may carry `max_wait_ms` as a query
   parameter or the `Sema-Max-Wait-Ms` header. A browser cannot set WebSocket headers, hence
   the parameter. The gateway refuses at that deadline even when capacity is coming.
   `--queue-timeout` remains as an optional operator ceiling, off by default.
4. **Refusals say why and when.** A capacity refusal is HTTP 503 with a JSON body
   `{"ok":false,"error":...,"code":...,"retry_after_seconds":...}` and a matching
   `Retry-After`. The codes are `capacity_busy` (all held, nothing coming),
   `capacity_starting` (the client's deadline passed while capacity was coming) and
   `capacity_unavailable`. The estimate is the app's recent median replica start time, at least
   one second.
5. **Clients retry.** The load generator and reference clients retry capacity refusals,
   honoring `Retry-After`, within their own dial deadline.

## Not built in this step

- A visible `waiting` state reported to the client while it waits. A black-box WebSocket
  cannot carry platform messages before the app's own stream, so this needs the session
  protocol of the integrated tier, or a grant-time status endpoint.
- Recycle-aware warm sizing in the scaler, from measured arrival rate and recycle time.

## Consequences

- No fixed admission timeout. A session waits only while the platform is actually producing
  capacity, or until the client's own deadline.
- A long wait holds an open upgrade request; edge and client idle timeouts must allow it.
- Status codes are unchanged (503 for capacity), so existing clients keep working; the body
  and `Retry-After` become informative.

## Amendment 2026-11-21 — a client with a deadline waits in line for a busy slot

Accepted, 2026-11-21 (user decision after the CM-03 rehearsal finding,
[report](../verification/local-r4-rehearsal-20261121.md)).

**Finding.** Rule 2 refused every waiter about one reaction window after it started waiting
whenever all slots were held and nothing was coming. With sessions longer than the window, an
old waiter was refused and retried while a younger one, still inside its window, took the freed
slot. Only sessions still waiting were served in order; a refusal and client retry lost the
waiter its place. Modal queues work at its container limit instead; Reactor holds the session in
a visible waiting state. Both keep arrival order.

**Decision.**

1. Rule 2 now applies only to a session that states no deadline. A session that carries
   `max_wait_ms` (`Sema-Max-Wait-Ms` or `sema_max_wait_ms`) waits in line for a busy slot up to
   that deadline, as an organization-quota wait already does, and is admitted in arrival order
   by the existing waiter rows.
2. At that deadline the refusal says `capacity_busy` when nothing was coming at the last check,
   `capacity_starting` when capacity was on its way.
3. Bounds are unchanged: the per-app waiter limit (`ErrQueueFull`, HTTP 429), the operator's
   optional `--queue-timeout` ceiling and `MaxClientWait` (24 h). The waiter row keeps demand
   visible to the scaler throughout.
4. Every refused admission is logged by the gateway with app, transport, wait, and for capacity
   refusals the code and the retry estimate given. The load generator records each capacity
   refusal it receives (`capacity_refusals`: time, status, code, `retry_after_ms`).
5. A session grant's expiry is judged when the grant is presented. A grant presented in time
   keeps its place in line until the client's deadline and can be redeemed after its own
   60 s expiry passes; a grant presented late is refused as before, and key revocation or
   expiry still refuses a waiting grant at once. Found by the CM-05 rerun: two flood sessions
   waited 60 s and were refused with 401 when their grants expired in line.

**Consequences.** The platform's Go clients (`sessionclient`, the load generator) already send
their dial deadline as `Sema-Max-Wait-Ms`, so they now queue for that long instead of retrying;
a browser that sets no `sema_max_wait_ms` keeps the prompt refusal. Held upgrades must fit the
edge idle timeout (staging and hosted ALBs: 3600 s). A visible `waiting` state for the client is
still not built.
