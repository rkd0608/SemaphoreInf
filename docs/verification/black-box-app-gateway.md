# Black-box admitted app gateway — B3 local evidence, 2026-11-07

**Subsequent B4 result:** [warm-pool/scaling evidence](black-box-app-pool.md) supersedes
the eager single-replica command limit below; distributed/durability limits remain.

## Implemented path

`cmd/sema-app gateway` composes the existing app-spec replica runner, a new local
app-session authority (`pkg/appcontrol`), and `gateway.AppProxy`:

1. A server-owned token policy selects the tenant and allowed app. The client
   connects to `GET /v1/apps/<app>/sessions` as a WebSocket upgrade. The gateway
   does not accept tenant IDs, capacity or replica addresses from request bodies.
2. The authority reserves one declared session slot on a ready replica. Excess
   sessions queue for up to two seconds by default (at most 128 waiting requests),
   then receive HTTP 503; a full queue receives 429. Authentication and ordinary
   HTTP refusals happen before admission. This path does not require an integrated
   tier's measured execution profile.
3. The receipt pins one session to one replica endpoint and generation. The proxy
   forwards text/binary application messages using streaming readers/writers and
   bounded buffers, without parsing JSON or assigning model semantics. It preserves
   negotiated subprotocols and forwards the connection query. The platform bearer
   token is not forwarded to the app. WebSocket framing/control messages are handled
   by the transport library; this is application-byte preservation, not identical
   network frames. Default message bound is 16 MiB, set by `AppProxyConfig`.
4. Client/upstream disconnect, idle timeout, maximum duration or shutdown ends the
   session. Either-direction application traffic refreshes idle time using the
   monotonic clock. Shutdown explicitly closes and joins hijacked WebSockets.
5. Usage starts after both handshakes succeed and ends before recycle. Records
   include session, tenant, app, replica, start/end, session-minutes and end reason;
   no payloads or credentials. The local JSONL journal appends and syncs records,
   deduplicates by session ID, rejects conflicting duplicates/partial journals,
   and takes an exclusive writer lock. Operator `/usage` reports tenant/app totals
   and admission state. These are connected session-minutes, not qualified useful
   model-output minutes or billing integration.
6. Under `restart_after_session`, the first touched session end marks its replica
   draining. New sessions cannot refill it; remaining live sessions continue.
   Restart happens only after all sessions have drained. No slot is readmitted
   until restart/health/device-release checks succeed. A failed release or usage
   write quarantines the replica and is surfaced in management state/logs; it is
   not silently retried. `reuse` releases the slot without a restart. Even a failed
   client upgrade recycles if an upstream connection attempt may have touched state.

Management `/recycle` goes through the same authority and refuses active or
quarantined replicas. Management and session credentials must differ, are supplied
only through process environment, and have distinct permissions. Standalone
`sema-app serve` remains available for operator-controlled B2 execution.

## Verification

Passed:

- `go test -race ./...` and `go vet ./...`.
- `SEMA_TEST_DOCKER=1 go test -race ./pkg/appcontrol -run '^TestAdmittedAppGatewayEchoLifecycle/docker$' -count=1 -v`.

The actual CPU Docker proof admitted a WebSocket through the gateway, preserved
opaque text/binary bytes, refused a concurrent second client without disrupting
the first, refused operator recycle while busy, automatically restarted the
replica into a fresh instance on close, admitted the next tenant and recorded
separate usage totals. Integration cleanup closes the gateway and removes the
owned replica via the B2 cleanup path.

Local checks additionally prove concurrent declared-capacity enforcement, shared
replica drain before restart, no admission while restart is pending, duplicate
release protection, cancelled-wait isolation, release/metering quarantine,
idempotent journal replay and exclusive writer lock, megabyte payloads and
subprotocols, idle/max-duration termination, authentication and active-WebSocket
shutdown. The command composition test proves echo, busy management refusal,
control/session token separation, usage reporting and shutdown on the CPU command
path. Shorter test-only deadlines are injected in unit tests; product session
bounds remain those of the app spec.

## Deliberate limits

This meets B3's local WebSocket/echo acceptance path. The authority is **in memory
and owned by one process**, composed locally with the agent through interfaces;
it does not yet use the existing durable distributed directory/RPC path. Do not
run multiple authorities over the same replica. The end-record journal survives
restart; in-flight authority state and crash-time usage do not. Quarantined
replicas require explicit reconciliation; no automated recovery API is claimed.
The local command binds only to loopback and eagerly starts one replica.

HTTP streaming and WebRTC signalling remain unimplemented by this gateway (the
spec still accepts their declarations). Application-specific handshake headers
and backend credentials are not forwarded; the current path forwards queries,
subprotocols and application messages. The transport's normal same-origin browser
checks remain in effect. This is not public multi-tenant production deployment,
crash recovery, billing, GPU qualification or an unrestricted transport claim.

B4 warm pools/scaling is next. B1's second-stack model example and B5 real model
runs remain. No new GPU or cloud work, compute claim or spend occurred; cumulative
reservations remain $150.143333 (not billed spend). MiniCPM-o Gate A remains paused.
