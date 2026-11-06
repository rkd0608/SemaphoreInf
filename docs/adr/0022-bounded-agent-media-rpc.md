# ADR-022 - Bounded authenticated agent media RPC

Status: Implemented and locally verified, 2026-11-04. Local FakeEngine qualification only.

Add generated Relay unary and Watch server-streaming RPCs carrying the existing Envelope. Relay ACK
means the runner consumed the command, preserving the gateway's emission-receipt-before-client-ACK
ordering. One Watch attachment per resident session issues an opaque attachment token, required by Relay;
a second consumer cannot steal output. The stream remains attached across same-runner epoch rebind.

Both RPC directions use mTLS role checks. The agent independently consults CP authority per command,
output and idle poll. Only current ACTIVE work may be forwarded. RECOVERING permits authority lookup
but not input; older output is fenced, while current pending output waits a bounded interval for ACTIVE.
Changing runner/model ends authorization. The child is never started by a media request.

Bound message size, subscriptions, queued client output and network waits. Stream sequence numbers
start at one and detect missing/reordered frames. No transparent reconnect or command retry after an
uncertain response: a network/protocol/buffer failure permanently marks that attachment gapped. Gateway
reports explicit state loss, detaches delivery and cannot claim resident resume over that gap. Confirmed
stop remains independently available and capacity is not returned from a socket disconnect.

This is fail-closed local network transport, not durable cross-gateway replay or exactly-once delivery.
Generated bindings and gRPC streaming authentication are required; media cannot bypass the unary role
checks. Runtime epoch/lease authority still comes from Postgres, never from stream data.

Limits: 2 MiB media/64 KiB lifecycle, 16 live subscriptions/service, 64 RPC streams/connection,
32 queued client outputs. Terminal buffers are discarded and confirmed-stop handles are tombstoned.
Full lifecycle/history retention and durable output recovery remain separate requirements.
