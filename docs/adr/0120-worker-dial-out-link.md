# ADR-120 Workers dial out to the gateways (worker link)

Status: **accepted** 2026-11-29 by the user, including the yamux dependency, for Plan 18 CORE-02d /
Plan 26 M3 ([plan 27](../plan/27-private-worker-networking.md), option B). Build started the same
day. The library, command wiring, and control-plane delivery of gateway addresses are implemented
locally. [Local verification](../verification/adr120-worker-link-core-20261129.md).

## Context

Gateways reach a bound replica by dialing the worker ingress on port 18443 over mutual TLS
(`pkg/ingress`). The gateway keeps one `http.Transport` per epoch identity (`TransportPool`,
plan 24 A3) and sends HTTP/1.1 requests and WebSocket upgrades through it. The ingress checks the
replica generation on every request and forwards only to the loopback app port. To be reachable,
Nebius workers carry public IPs and a security group that admits 18443.

Plan 27 chose to remove all inbound reachability: the worker opens the connection. Nebius VMs
with no public IP still reach the internet through the default egress gateway, but from a
pool shared between projects, so the gateway cannot trust the source address. Identity must
come from certificates alone.

## Decision

1. **One link per (worker epoch, gateway).** After `Install`, the worker agent dials every
   gateway in the worker-link list it gets with its epoch credential. The control plane supplies
   the list (plain TLS, not WebSocket, on a dedicated gateway port, proposed 18444). Each dial is one
   TCP + TLS 1.3 connection: the worker presents its epoch certificate, the gateway presents its
   gateway certificate, and both chain to the ingress CA. The worker connects to all gateways
   (the fleet is small), so any gateway that admits a session already holds a link to the
   bound replica. Operators configure `SEMA_WORKER_LINK_GATEWAYS` on the API as a comma-separated
   list of `host:port` addresses. Workers launched with `--worker-path=link` read the list from
   the authenticated join response. The worker's `--worker-link-gateways` remains a fixed override
   for local testing and rollout.
2. **Certificate roles.** The epoch certificate gains `ClientAuth` next to `ServerAuth`, and the
   gateway certificate gains `ServerAuth` next to `ClientAuth`. The URI identities stay the same:
   `semaphore://allocation/{id}/epoch/{n}` and `semaphore://gateway`. The gateway accepts a link
   only if the identity's epoch is live in the control plane (checked at accept, then cached
   until the epoch ends). The worker verifies the gateway identity before sending anything.
3. **Multiplexing: one stream per HTTP connection, gateway-opened only.** A stream multiplexer
   (proposed: `github.com/hashicorp/yamux`, MPL-2.0, keepalive built in) runs over the link. The
   gateway's per-identity `http.Transport` gets a `DialContext` that opens a stream on that
   identity's link in place of a TCP dial. HTTP/1.1, WebSocket upgrades, warm-up (`WarmHeader`)
   and the ingress refusal codes (ADR-093) are all unchanged on top of it. The worker serves its
   streams to the existing `ingress.Worker` handler through a `net.Listener` adapter. The
   **worker can never open a stream**: the gateway rejects worker-opened streams and closes the
   link. Streams per link are capped at the replica's slots plus warm and probe headroom.
4. **No inner TLS.** The link's mutual TLS already authenticates both sides. The ingress's
   `r.TLS != nil` precondition becomes "the request arrived on a verified link or a verified
   TLS connection", carried in the connection context. The per-request serving check
   (replica + generation) is unchanged.
5. **Liveness and reconnect.** Keepalive every 5 s; a link with no answer for 15 s is closed.
   The worker redials with exponential backoff and jitter (250 ms to 5 s) for as long as its
   epoch is live. Each gateway records which epoch identities hold a live link. Its readiness
   probe of a replica runs over the link, so the readiness trigger still requires a proven path.
   A gateway with no live link for the bound replica refuses the dial as one that never
   reached the app (ADR-093), so the client's existing retry or reroute applies. Losing a link
   ends that replica's sessions on that gateway, the same in-flight loss Q-008 accepted for worker
   kill.
6. **Epoch rotation.** A new epoch means a new key, certificate and links. The old epoch's links
   stop taking new streams at once and close when their streams end or the epoch is revoked.
7. **Rollout behind a flag.** `--worker-path=dial|link` (gateway and agent). `dial` stays the
   default until the link passes the acceptance below. Then Nebius (and EC2) workers launch with
   no public IP and **no ingress rule**. Their security group keeps only the egress allowlist:
   gateways' link port, control plane, registry, object store.

## Consequences

- No worker listens on any routable address. A compromised guest can reach only the allowlisted
  destinations, and a gateway accepts only that epoch's identity.
- The per-session TCP + TLS dial to the worker goes away (the link exists before the first
  session). Plan 24 counted that dial in the ~62 ms TTFT overhead. The gain must be measured, not
  assumed.
- Each gateway now has a public worker-facing listener (18444) that accepts any source address.
  It needs handshake rate limits and a bound on unauthenticated connections. Because the worker
  side accepts nothing inbound, it has no such exposure.
- Multiplexed streams share one TCP connection, so a lossy path or a large stream can delay the
  other streams on the same link (head-of-line blocking). With one session slot per replica
  this does not matter. Multi-slot replicas may need one link per slot, measured first. The
  multiplexer's window size must be raised for streaming bandwidth (default 256 KiB).
- Gateway restarts drop that gateway's links. Workers redial within the backoff bound.
- Not covered: gateways inside other clouds (plan 27 option C), customer-declared egress
  destinations (an app-spec field, separate ADR), CA custody in KMS.

## Acceptance (local first)

1. Unit: link accept refuses a wrong CA, a wrong EKU, a dead epoch, a gateway identity on the
   worker side, and worker-opened streams. Stream DialContext returns a typed "no link" error
   that the proxy maps to ADR-093 never-reached-app.
2. Local stack with `--worker-path=link` and no listening port on the worker: echo, streaming
   (bench-llm-style SSE) and WebSocket sessions pass. Warm-up and readiness work over the link.
3. Kill and recycle suites: worker kill (RS-01 judgement), gateway restart (links redial, new
   sessions admitted after redial), and epoch rotation (old links drain, no request crosses
   epochs).
4. TTFT and echo overhead measured `dial` vs `link` on the same stack (n ≥ 100 per arm).
5. Hosted proof (paid, separate approval): one Nebius worker with no public IP and no ingress
   rule serves sessions through an AWS gateway, and egress to a non-allowlisted destination
   fails.
