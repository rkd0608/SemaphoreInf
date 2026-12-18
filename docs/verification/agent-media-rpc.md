# Bounded agent media RPC - local proof

Verified 2026-11-04. Actual CP/agent binaries, mTLS gRPC, Postgres and Python FakeEngine. No GPU/cloud
allocation or production deployment. [ADR-022](../adr/0022-bounded-agent-media-rpc.md).

## Why this boundary exists

WebSocket is the client-facing connection. Relay/Watch RPC carries generated Envelope messages between
the gateway and the worker that owns model execution. This permits separating the user-facing gateway
from a GPU host while retaining lease fencing, playback acknowledgements and controlled buffering.
Lifecycle RPC alone can start a runner but cannot transport its media or confirm consumption of a frame.

## Implemented path

Authenticated client WebSocket -> gateway -> mTLS Relay/Watch -> agent -> Python FakeEngine ->
Watch -> gateway sequencing/emission receipt -> client output. The existing CP lifecycle/lease-confirmation
RPC remains independent. --dev-agent now exercises both lifecycle and media across separate processes;
--dev-python still supports the co-hosted local path.

- Relay returns ACCEPTED only after Python consumes a command. Emission receipts use the same typed
  path before a client can acknowledge played output. Relay is serialized at the client and with epoch
  rebind at the Python runtime; old commands are fenced rather than spuriously treated as transport loss.
- Watch carries monotonic stream sequence numbers and one resident's output. Independent authority checks
  occur per input, per output and on idle polling. Same-runner epoch handoff keeps the attachment alive;
  stale output is fenced and current RECOVERING output waits a bounded interval for ACTIVE.
- Mutual TLS role authorization applies to streaming handlers as well as unary RPCs. Each Watch issues an
  opaque attachment ID required by Relay. A second consumer cannot steal the current resident output.
- Output consumption is recorded once in the resident process registry. Recreating the RPC server or
  client cannot silently open a new consumer after potentially lost output. Unknown initial subscription
  outcomes are terminal too. No media method starts a process or grants ownership from frame fields.
- Missing/reordered frames, EOF/disconnect, ambiguous relay outcomes and client output overflow produce
  a terminal stream-gap error. The gateway emits explicit state loss, detaches delivery and rejects a
  claimed resident resume over the gap. It does not transparently reconnect or retry an uncertain command.
- Confirmed stop is independently available after a data gap. Capacity is retained until stop/reap ACK;
  closing a socket alone cannot free it. Terminal queued output is discarded; confirmed stops drop client
  attachments and retain only a small process tombstone rather than its payload buffers.

## Bounds and costs

Media messages: <=2 MiB; gateway client frame limit remains 1 MiB. Lifecycle unary requests remain capped
at 64 KiB. There are at most 16 live subscriptions per media service, 64 concurrent RPC streams per
connection and 32 queued output envelopes per client attachment. Authority calls are bounded at 2 seconds,
relay/header/network send waits at 4 seconds, and TLS handshakes at 5 seconds. A pending same-epoch
handoff waits at most 4 seconds for ACTIVE. The Python process transport has its own existing bounds.

These are per-attachment/transport limits, not a certified total heap or GPU memory profile. Registry and
gateway history retention still need production lifecycle/GC policy. Per-frame authority queries are a
correctness baseline, not a latency/density claim; optimization needs measured evidence and equivalent
fencing. No engine pause or packing capability is inferred from bounded network queues.

## Evidence

- Full local Go race suite passes with Postgres, Python and mTLS RPC.
- Real integration streams fake audio through both RPC directions, resumes the same process at epoch 2,
  continues streaming and rejects resume after an injected agent disconnect. Capacity stays reserved
  until a recovered RPC endpoint over the same runtime confirms stop.
- Separate executables smoke passes HTTP create/retry -> authenticated WebSocket -> mTLS agent media ->
  actual Python audio -> client disconnect/reconnect -> resident resume -> epoch-2 output -> close/reap ->
  clean CP/agent shutdown. Temporary identities are generated and removed by the test.
- Tests cover wrong streaming peer role, duplicate consumers, invalid attachments, stale-input fencing,
  stream sequence/session mismatch, queue overflow, unknown relay reply and interrupted subscription.
  A new RPC server/client over the same runtime is denied a fresh consumer after a lost stream.
- Gateway tests assert a source gap produces a state-loss event and cannot invoke successful resume.
- Required coverage floors pass: directory 85.9%, agent 86.0%, agentrpc 85.3%, gateway 79.0%, sessions 84.0%,
  runnerlink 88.5%, admission 100%, placement 97.6%. Go lint/format, protobuf lint/breaking checks and
  repository Ruff checks pass. No remote CI execution result is claimed.

All test processes and disposable Postgres were stopped after verification. No extra JSONL progress
recorder, private keys or runtime credentials were written to the repository.

## Reproduce

The same separate-process smoke described in [RPC setup](agent-lifecycle-rpc.md#reproduce-without-provisioning-certificates-manually)
now tests media and reconnect as well as lifecycle. Build both binaries from current source and run
TestSeparateProcessAgentRPC with the explicit binary, Python and disposable Postgres environment.
The CI process test exercises the extended path automatically.

For a manual local pair, follow the mTLS setup in that document and run sema-cp --dev-agent plus
sema-agent --dev-python. Create model fake through POST /v1/sessions, then connect to
ws://127.0.0.1:8090/v1/legacy-realtime/{public_id} with the same tenant Authorization header. Media JSON and
resume usage are the same as [managed resident resume](managed-resume.md#local-use).

## Remaining limits

This proves transport/lifecycle correctness with FakeEngine, not real-model quality, WAN latency, GPU
capacity, full-hour stability or crash/host checkpoint recovery. Agent discovery, PKI rotation/revocation,
production tenant/session credentials, quotas, WebRTC, encrypted object storage and billing remain open.

A stream gap requires close/new session or an explicitly qualified recovery path. Durable cross-gateway
replay, exactly-once input delivery and seamless reconnection after lost RPC output are not implemented.
One-shot consumption history survives RPC server recreation within the same runtime; it is not durable
provider execution discovery after agent-process loss. Wave 2 is still not production-sealed.
