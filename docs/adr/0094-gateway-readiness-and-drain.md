# ADR-094 — A gateway leaves the load balancer before it stops

Accepted, 2026-11-18 (user direction, staging fix plan item 3). Related:
[ADR-093](0093-never-connected-session-reroute.md), [ADR-095](0095-client-upgrade-retry.md),
[Plan 20](../plan/20-local-end-to-end.md).

## Context

In the second staging suite run (gateway-restart), the load balancer kept routing to a killed
gateway for about 6 s: 5 WebSocket upgrades got HTTP 502 and 2 admitted sessions were lost. The
gateway target group checked `/` with matcher `200-499` and AWS default timings, so any answer,
even a 404, counted as healthy. On SIGTERM the gateway closed its listener at once.

A second problem was in the shutdown itself: the gateway's directory lease ran on the signal
context. Draining sessions after SIGTERM would have stopped renewing it, and the directory
would then sweep the very sessions being drained as `gateway_lost`.

## Decision

- **Readiness.** `GET /readyz` on the gateway listener answers 200 only while the gateway is
  serving: its directory lease is not fenced and it is not draining. Otherwise 503. The body is
  a fixed word (`ready`, `draining`, `unavailable`).
- **Shutdown on SIGTERM**, in order:
  1. Fail readiness at once. New sessions are still served.
  2. Wait `--readiness-wait`, long enough for the load balancer to see the failure and stop
     routing new connections. With unhealthy threshold 2 that is two intervals, so staging uses
     10 s rather than one 5 s interval; one interval would leave a window where the balancer
     still routes to a gateway that refuses.
  3. Drain for up to `--drain-timeout`: new requests get 503 with `Retry-After: 1` and no
     session ID (clients retry them, ADR-095); sessions already relayed continue.
  4. Close what is left with `gateway_shutdown` (1001), stop the listener, then leave the
     directory.
  - The directory lease is renewed until the very end, independent of the signal.
  - Both flags default to 0, which keeps the old immediate stop for local development.
- **Staging target group** (`infra/terraform/staging/edge.tf`): gateway health path `/readyz`,
  matcher `200`; every service group checks every 5 s with a 2 s timeout, unhealthy and healthy
  thresholds of 2; the gateway's deregistration delay equals its drain time (30 s). The gateway
  unit stops within `TimeoutStopSec=75`, above wait plus drain plus close.

## Consequences

- A planned gateway restart costs no session: the balancer stops routing first, the gateway
  refuses only what still arrives, and the client retries those.
- A crash is still detected by health checks, now within about 10 s instead of AWS defaults;
  the client retry covers the 502s in that window.
- A gateway stop takes up to 45 s on staging. Sessions longer than the drain still end with
  `gateway_shutdown`; resident sessions can reattach elsewhere as before.
