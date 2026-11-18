# ADR-093 — A never-connected session moves once; an unreachable replica is suspect

Accepted, 2026-11-18 (user direction, staging fix plan items 1 and 2). Related:
[ADR-089](0089-warm-reuse-by-default.md), [ADR-090](0090-capacity-aware-admission.md),
[ADR-091](0091-worker-self-enrollment.md), [Plan 20](../plan/20-local-end-to-end.md).

## Context

In the second staging suite run (`s5-20261118-1555-2ffd`, worker-kill), a gateway admitted two
sessions to a worker 3 s after EC2 terminated it. Each upstream dial failed, the client got
HTTP 502, and the session was lost. Nothing noticed the dead worker for 63 s, until its agent
lease lapsed. Locally the single edge proxy hid this.

A session whose upstream dial failed before the gateway accepted the client's WebSocket has
exchanged no application data. The client has received no session ID. Moving it is invisible
to the client and to the app.

## Decision

**Reroute (gateway, item 1).** When the upstream dial of a new WebSocket session fails before
the client upgrade is accepted, the gateway moves the session once to another replica, inside
the same handshake deadline.
- Only a failure that never reached the app counts: no HTTP response (refused, reset, timeout,
  TLS failure), or a refusal the worker's ingress marks as its own (`X-Semaphore-Ingress-Refusal`:
  `app_unavailable` or `not_serving`). An HTTP refusal from the app itself is the app's answer
  and is returned as today (502), without a move.
- The session keeps its ID, its consumed grant, its quota place and its handshake clock. One
  transaction releases the failed replica's slot (draining it, as any incomplete setup does
  under ADR-089), takes a slot on another admittable replica of the current serving revision,
  and resets `upstream_touched`. `app_sessions.rerouted_from` records the first replica; a
  session with it set is never moved again.
- If no other replica is free, the gateway polls for one until the handshake deadline, then
  answers 502 as today. Capacity that is still booting is not waited for.
- **Never moved:** resident sessions (`attachment_epoch` set), resident resume (keeps 410,
  state lost), WebRTC signaling attachments (bound to a relay and ICE address), a session the
  directory already ended, a client that went away, and a gateway shutting down.
- The client still sees no session ID on a final 502, so its own retry (ADR-095) is safe.

**Suspect replica (directory and controller, item 2).** The same dial failure marks the
replica suspect in PostgreSQL, so every gateway stops admitting to it at once.
- `app_replicas.suspect_at`, `suspect_reason` and `suspect_generation` record it, fenced to the
  replica generation that failed and to the reporting gateway's live lease.
- A replica behind a mutual TLS ingress also loses its passing gateway path probe. Any gateway
  probes it again within about a second; a passing probe clears the mark and readmits it. A
  replica without an ingress is readmitted 30 s after its last mark.
- The controller confirms each suspect with the provider on its next pass, without waiting for
  the agent lease or the absence grace. Any phase other than pending or running, or
  authoritative absence, settles that worker's replicas as lost at once (their open sessions
  end as `replica_lost`). A running instance leaves the mark to the probe. Providers without
  direct inspection (local Docker) rely on the probe and the agent lease, as before.

## Consequences

- A worker killed between admission and dial costs the client one longer handshake instead of
  a failed session, and the fleet stops admitting to it within one dial.
- A false mark costs at most one probe interval of capacity on an ingress replica, and 30 s on
  a replica without one. A gateway that loses its own network marks replicas it cannot reach;
  the other gateway's passing probes readmit them.
- The failed replica restarts, exactly as when the session was released after a failed dial.
- Metrics: `semaphore_gateway_session_reroutes_total{outcome}` and
  `semaphore_gateway_replica_suspects_total{reason}` (fixed codes only, ADR-066), and the
  controller's `suspects_confirmed_lost` in its scale-pass report.
