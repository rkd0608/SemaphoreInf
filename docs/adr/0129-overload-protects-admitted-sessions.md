# ADR-129 — Under overload, protect admitted sessions and shed new ones

Status — direction accepted by the user, 2026-12-05 ET ([Plan 31](../plan/31-scale-and-robustness.md)
M2). Not built. Extends ADR-090 (capacity-aware admission) and Plan 25 P6.

## Context

A realtime session that slows down is a failed session: audio stutters, video stalls, replies
arrive late. Request platforms can let every request get a little slower under load; a session
platform cannot. Today:
- each waiting session writes a waiter row, so database load grows with waiting clients;
- there is no per-app or per-org rate limit at the gateway;
- a gateway restart drops its sessions (pilot: 2 of 40).

## Decision

1. **Priority order under load:** relaying media for admitted sessions, then lease renewal
   (Plan 25 P4), then admission. Admission work never delays the first two.
2. **Shed new sessions, never degrade admitted ones.** Past capacity the gateway refuses with
   ADR-090's typed refusals and `Retry-After`. Admitted sessions are never cut or slowed to make
   room.
3. **Waiters live in gateway memory.** The gateway keeps a bounded queue per app and pushes a
   per-app demand count to the scaler every second. No row per waiting session. When the queue
   bound is hit, new requests are refused at once.
4. **Rate limits at the gateway** per app and per org (token buckets), configured with the app
   and the org's quotas, so one tenant's burst cannot fill shared gateway capacity.
5. **Graceful gateway drain.** A gateway that is stopping stops admitting, tells clients to
   reconnect through resident reattach (ADR-077/078) to a peer, and exits after its sessions have
   moved or a bound passes.

## Gates

- 10× burst: admitted sessions keep their cadence (frame/audio rhythm within the app's budget),
  refusals carry reasons, database load stays flat (Plan 25 P6).
- Database writes per admitted session ≤2.
- A gateway restart under load drops 0 of 40 sessions.

## Consequences

- Gateway memory holds waiters; a gateway crash loses its queue, and those clients retry.
- The scaler reads demand counts, not rows; its decisions stay on the controller (until ADR-126
  step 3).
