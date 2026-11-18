# ADR-095 — Clients retry an upgrade refused before any session existed

Accepted, 2026-11-18 (user direction, staging fix plan item 4). Related:
[ADR-090](0090-capacity-aware-admission.md), [ADR-093](0093-never-connected-session-reroute.md),
[ADR-094](0094-gateway-readiness-and-drain.md).

## Context

In the second staging suite run (gateway-restart), 5 WebSocket upgrades got HTTP 502 from the
load balancer while it still routed to a killed gateway. Nothing retried them. Locally Caddy
retried failed connections itself, which hid the gap. A balancer cannot replay an upgrade safely
(the request carries a one-use grant), so the retry belongs to the client.

## Decision

- **What is retried:** an upgrade answered 502 or 503 that carries **no session ID**
  (`X-Semaphore-Session-ID`) and **no capacity code**. That covers a load balancer with no
  healthy or a dead target, a draining or closing gateway (ADR-094) and a gateway that could
  not reach any replica (ADR-093). No session exists for such a refusal, so a retry cannot
  duplicate one.
- **What is not:** a refusal that names a session (admitted, then refused) stays one session
  of its own; the caller decides whether to start a new one, as before. A capacity refusal
  keeps the ADR-090 path: wait its Retry-After while the deadline allows. 401, 404, 410 (state
  lost) and 429 are final. A resume and a WebRTC signaling attachment are never retried here.
- **Schedule:** up to 3 retries within 5 s of the first refusal, at about 0.3 s, 0.9 s and
  2.7 s, each jittered between half and one and a half times, and never past the caller's
  deadline. A longer Retry-After is honored when it still fits, otherwise the refusal is final.
- **Each retry uses a fresh grant.** A refused upgrade may have spent its grant (the gateway
  admitted, then failed), so the client asks its grant source again.
- **Where:** `pkg/sessionclient` (the reference client, `DialWebSocketRetrying`), the load
  driver behind `sema-app load` (WebSocket, and the browser WebRTC admission when the page can
  read the status), with the count reported per session as `edge_retries`.

## Consequences

- A gateway restart or kill costs clients a short delay instead of a failed session, as long
  as another gateway serves within about 5 s.
- A browser cannot read a status the balancer sends without CORS headers; such a failure looks
  like a network error and is not retried by the load page. Browser apps should treat it the
  same way only if their grant source can issue another grant.
- The schedule is a constant of the client libraries, not a server setting.
