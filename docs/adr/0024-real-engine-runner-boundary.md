# ADR-024 - Real-engine runner boundary and qualification honesty

Status: Implemented and locally verified, 2026-11-04. Real GPU integration remains unqualified.

The user requires production execution to use real engines. Deterministic engine doubles remain useful
for fault tests; they cannot provide engine capability, capacity or GPU qualification evidence.

## Decision

- The normal `sema-runner` / `python -m semaphore_runner` entry point is a real sidecar process bridge.
  It imports no FakeEngine or fake adapter runtime. The old harness is explicitly
  `python -m semaphore_runner.testing --fake`; dev commands/tests name that harness directly.
- Separate engine-independent lease contracts from the fake runtime. A real child starts unarmed;
  only its authenticated supervisor may convey a confirmed ownership deadline. It cannot extend that
  deadline itself. An independent watchdog fences idle execution and closes native I/O after expiry.
- The operator supplies immutable model/engine revision pins, engine address and session config.
  Require TLS except on an explicit loopback address, prevent runtime replacement of the configured
  session/model and require ack-only playback commitment. Authenticate native endpoints through an
  optional header supplied from an environment variable. Do not include it in configuration/evidence.
  These are configured pins, not remote model/image attestation.
- The Go supervisor requests the expected model pin before native session creation and checks the
  returned identity, model and real binding at readiness. A test harness cannot satisfy that boundary.
  A bounded independent poll loop transports asynchronous engine events without another client input.
- The real bridge uses strict output receipts bound to canonical native-event digests/cursors.
  A client/gateway cannot manufacture a heard-output record from arbitrary payload bytes. Bound pending
  receipts/output/response tracking; compact acknowledged playback while preserving the prefix frontier.
  Do not treat queued or unreceipted output as successfully transferred during a rebind.
- `sema-agent --engine-config` runs the real bridge behind the existing authenticated lifecycle/media
  RPC, with a configured agent identity and reduced child environment. `--dev-python` remains explicit
  test mode. A fresh agent cannot silently adopt/restart unknown preexisting execution.
- Real checkpoint requests reach the actual binding. The pinned binding rejects export/import/pause;
  no transcript, FakeEngine serialization or empty reply is an acceptable substitute. Consequently,
  managed real-engine checkpoint recovery remains unavailable. Do not expand a fake-only recovery
  controller as though it solved the real engine's absent state contract.
- Closing the runner/socket is not proof of native GPU session eviction. Real runtime Stop kills/reaps
  its child but cannot acknowledge native absence without an explicit trusted removal verifier.
  The shipped real-agent mode has no such verifier and therefore retains capacity. Qualified native
  termination/container discovery is a prerequisite to a complete production lifecycle.

## GPU gate

The offline preflight identifies missing state operations, private heard-context evidence, allocator
instrumentation, integrated GPU-path probes and native removal confirmation. `--gpu-seal` refuses
before reservation/auth/upload/allocation. Its plan mode reports blockers without spending. Existing
`--gpu-qualification` is retained as an alias of `--gpu-baseline`, a public-history/continuous-hour
experiment that cannot seal full Wave 2. It still requires a new explicitly approved allowance.

The current unsupported engine binding must change through the documented/upstream path required
by ADR-006/016, or a separate explicit product/architecture decision must narrow the guarantee.
More GPU time cannot replace missing operations. Passing transport fixtures is not model/GPU proof.

## Limits

This adds production execution boundaries and real transport, not a production-readiness certificate.
The bundled CP still has dev policy/identity/profile configuration. Trusted measured-profile ingestion,
production CP activation policy, fleet discovery, native stop verification, actual cloud storage/KMS
qualification, real-engine checkpoint/apply, durability across gateways and operational deployment
remain open. A failure yields explicit loss/error and held capacity, not false successful recovery.

Evidence: [real runner and GPU readiness](../verification/real-runner-readiness.md).
