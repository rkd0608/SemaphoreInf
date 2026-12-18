# Managed Python runner and authenticated local streaming

Verified 2026-11-04. Local Postgres 17, real Python child process, FakeEngine, authenticated HTTP/WebSocket.
No real model, GPU, external source upload or cloud allocation. [ADR-019](../adr/0019-managed-python-local-stream.md).

## What is connected

POST session -> Postgres reservation/ownership -> agent PythonRuntime -> Python adapter initialization ->
identity-bound ready/lease ACK -> ACTIVE -> authorized WebSocket -> gateway -> generated envelopes ->
Python FakeEngine -> streamed fake audio -> durable close -> child stop/reap -> capacity release.

- `pkg/runnerlink` is the shared bounded local process transport. Gateway retains its existing public
  ProcessMesh name as a compatibility alias; agent and gateway do not import each other.
- Python starts unarmed. Lease updates require matching session/runner identity, non-decreasing epoch
  and a positive absolute expiry within 30 seconds. Expiry is converted conservatively to a monotonic
  deadline on the same host; IPC delay cannot create a fresh full TTL. This is not a cross-host clock proof.
- Ready replies identify the session, runner and epoch. Parent rejects mismatches or replies received after
  expiry. Initialization/fork alone does not make the directory session ACTIVE.
- Controller probes existing readiness, heartbeats Postgres, rereads ownership and publishes the newly
  extended lease back to Python before acknowledging ACTIVE. A successful DB heartbeat alone cannot
  silently extend a child's local authority.
- PythonRuntime keeps exact-generation handles through controller recreation, adopts existing execution
  and refuses to cold-start missing ACTIVE state. Dead handles are retained so stop/reap remains provable.
  Root agent lifetime, not individual HTTP request lifetime, owns the process.
- New spawn needs an explicit absence verifier. The local executable accepts only leases created after
  its runtime startup; pre-existing unknown processes after restart need operator reconciliation. It
  does not provide durable OS/container discovery or cross-process exactly-once launch.
- Lifecycle HTTP auth resolves public client IDs within a tenant, checks ACTIVE status and authorizes
  the upgrade before gateway access. Neither path IDs nor client envelope fields can select another tenant.

## Validation

- Full local Go race suite passes with real Postgres and Python process integration.
- A new real HTTP/Postgres/WebSocket test covers create/retry without duplicate process, real ready ACK,
  unauthenticated upgrade rejection, cross-tenant rejection before upgrade, fake audio streaming, renewal
  across the original child expiry, explicit managed-resume rejection and close/reap/capacity release.
- Python-process tests reject wrong owner, backwards epoch, excessive/expired lease and mismatched
  readiness. Unarmed or expired children cannot emit usage; fenced children cannot be silently revived.
- Transport tests exercise invalid JSON/base64/protobuf, bounded output saturation, hung child timeout,
  closed/cancelled reads and process reaping. Runtime tests cover missing execution, unavailable absence
  proof, wrong model/owner, request cancellation after startup and repeated stop.
- Built `sema-cp --dev-python` passed an executable smoke using real loopback HTTP/WebSocket, an ephemeral
  credential and Postgres: creation, actual Python ready handshake, fake audio, close and graceful shutdown.
  Another live child was stopped and its reservation released on shutdown.
- Python adapter/bench regressions: 35 passed. Ruff lint/format and Go lint/format pass.
- Coverage floors pass: directory 85.2%, agent 84.8%, sessions 84.0%, gateway 78.8%, runnerlink 88.5%,
  admission 100%, placement 97.6%. No remote CI or production evidence is claimed.

All smoke children/service and the disposable database were stopped after verification. The database
used for tests must be disposable; smoke runs leave historical CLOSED sessions/fleet inventory, so use a
fresh database before the test suite's empty-inventory fixtures. No progress JSONL recorder was added.

## Try locally

From the repository root, with a disposable Postgres database and installed runner environment:

```sh
make setup-wave2
export SEMA_DEV_PG='postgres://USER:PASSWORD@127.0.0.1:PORT/DATABASE?sslmode=disable'
# Set SEMA_DEV_API_TOKEN to a random local-only credential of 32+ characters.
go run ./cmd/sema-cp --dev-python --init-db
```

Choose either --dev-fake (in-memory simulated execution) or --dev-python (actual Python FakeEngine
process), never both. The service binds loopback only, default port 8090. No GPU mode is provided.

Create `{"id":"demo","model":"fake"}` at POST /v1/sessions with a bearer Authorization header.
Once ACTIVE, connect ws://127.0.0.1:8090/v1/legacy-realtime/demo with the same header. Send:

```json
{"type":"input_audio_buffer.append","audio":"AA=="}
{"type":"input_audio_buffer.commit"}
```

The gateway emits response.output_audio.delta with generated sequence/clock fields. Audio is synthetic
FakeEngine output; this establishes transport/lifecycle correctness, not audio quality or latency.
GET /v1/sessions/demo reads status; DELETE persists close, stops/reaps the child and releases capacity.

## Still open

- **Historical limit, now superseded by [managed resident resume proof](managed-resume.md):** managed resume was intentionally unavailable in this initial slice. The legacy gateway's standalone epoch bump is not
  permitted for managed sessions. session.resume returns an explicit unavailable/taken-over event.
  A capacity-preserving ownership/rebind transaction and replay verification are future work. Fresh
  authenticated connections do not imply replay, heard-history recovery or reconnect continuity.
- This local co-hosted development composition is not production cross-binary gRPC, authenticated agent
  registration, recoverable provider execution discovery, TLS/session credentials, quotas or WebRTC.
- Missing or unhealthy execution is not yet persisted as a failure/state-lost lifecycle status. ACTIVE is
  last acknowledged readiness; no production health/SLO guarantee follows from it.
- Real vLLM-Omni inference remains a separate probe path. Full-hour stability, qualified memory profiles,
  pause/checkpoint hooks, private heard-context evidence and safe GPU packing remain unproved.

Wave mapping: runner readiness/lease propagation and gateway streaming are Wave 2; durable admission,
reservation integration and usage economics are Wave 3. This slice crosses their boundary but seals
neither wave for production.
