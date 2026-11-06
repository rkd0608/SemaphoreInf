# Real runner and Wave-2 GPU readiness

Date: 2026-11-04. Local CPU/protocol-fixture testing; **no GPU run, cloud allocation or source upload**.
[ADR-024](../adr/0024-real-engine-runner-boundary.md). Previous GPU evidence and budgets are unchanged.

## Implemented

The default Python entry point is now the real SidecarRunner process bridge. FakeEngine has a useful
test purpose and remains in the explicit testing module and development commands. A subprocess import
test asserts the real entry path imports neither FakeEngine nor its fake adapter runtime.

`sema-agent --engine-config /absolute/path/engine.json` uses real execution, requires `SEMA_AGENT_ID`,
the existing distinct CP/agent mTLS identities and certificates, and rejects mismatched model pins.
The configured Python environment is under `--root/runner/.venv`. The child inherits only selected
runtime/TLS environment settings and optional `SEMA_ENGINE_AUTHORIZATION`, not CP/agent credentials.
Operator configuration is bounded to 64 KiB, immutable revision IDs, TLS or literal loopback transport,
an explicit model and ack-only commitment policy. Clients cannot issue session.update to replace it.

Example configuration shape (replace the session body with the validated deployment configuration;
voice/reference inputs are operator-owned and must not be copied into verification artifacts):

```json
{
  "engine_url": "ws://127.0.0.1:8000/v1/realtime",
  "engine_revision": "5917730a4b02aedb44d374173cdc1b10484ccd52",
  "model_revision": "eb4141de24550a3a1a4082f718be58f46b761728",
  "session": {
    "model": "openbmb/MiniCPM-o-4_5",
    "playback_commit_policy": "ack_only"
  }
}
```

Configuration pins are not attestation of a remote engine. Authority/admission must authorize the
same model pin and qualified deployment. The bundled dev CP's fake model/profile is deliberately
incompatible with real-mode readiness; it does not become a production scheduler by changing a flag.

The child opens the engine only after a parent-confirmed live lease and matching expected pin.
The parent verifies real binding, identity and model at readiness. Native output is received independently
of commands and transferred by the Go poll loop. An idle watchdog closes native I/O at lease expiry;
renewal cannot revive a permanently fenced child. Queue overflow, lost native stream and ambiguous
process failures terminate delivery explicitly. No silent restart or checkpoint fabrication exists.

Output receipts must match generated native events. Production tracking is bounded at 32 queued
envelopes, 1,024 pending receipts/outputs and 128 unacknowledged responses. Heard playback is compacted
to a retained frontier anchor plus outstanding chunks; old duplicate ACKs cannot advance it. Native
frame cap is 1 MiB, parent request cap 2 MiB, config cap 64 KiB. Parent I/O is bounded at five seconds;
native handshake/send at four seconds; the Go poll interval is 10 ms. These are safety bounds, not
throughput, latency, whole-process heap or admission-profile measurements.

The generic playback state format adds an optional prefix-start field, preserving reads of previous
local snapshot data. Production engine snapshots remain unsupported; no real-engine schema migration
or backward deployment qualification is inferred from this local fixture compatibility.

## Evidence

- Go -> supervised real Python entry -> actual localhost WebSocket native protocol -> Go output passes.
  Native events arrive without another input. Audio receipts, model-pin mismatch, binding mismatch,
  unsupported checkpoint refusal and idle expiry are checked. The native peer is a protocol fixture,
  not FakeEngine or a GPU model; this verifies the actual serving transport implementation only.
- Python tests cover config pins/transport/policy, unarmed lease behavior, permanent expiry fencing,
  output overflow, generated-event receipt validation, out-of-order arrival of native chunks and
  gateway receipts, completed-response cleanup and 10,000 ACK/compaction steps with prefix round trip.
- Real runtime Stop cannot mistake a closed child for native session absence; explicit verifier
  errors retain capacity. Without native absence verification, the shipped real mode cannot release
  its reservation. This is an intentional blocker, not a completed production close operation.
- Full local Go race suite and per-package coverage floors pass, including the prior separate-service
  lifecycle/media and encrypted-storage tests. Final Python regressions: **41 adapter/bench + 39
  validation tests** pass. Go/Python lint and format pass. Coverage floors pass: agent 86.3% (final
  worker-loss target), runnerlink 81.5%, directory 86.0%, checkpoint 93.3%, agentrpc 85.3%, gateway
  79.0%, sessions 84.0%, placement 97.6% and admission 100%. No remote CI result is claimed.
- A real Python child is killed/reaped through the agent runtime. Repeated EnsureReady/AdoptOnly
  cannot cold-restart it, no substitute checkpoint is produced, and native absence remains unconfirmed
  so stop cannot return capacity. This establishes explicit failure handling, **not recovered GPU state**.
- GPU seal refusal is tested before either budget reservation or cloud authentication, even with a
  larger requested budget. Offline preflight also detects missing/stale capability audit pins.

## Run the offline GPU gate

```sh
python3 infra/validation/preflight.py --require-seal-ready
infra/validation/.venv/bin/python infra/validation/run.py --gpu-seal --plan-only
```

The first command currently exits **1**, correctly. The second reports the blocked plan without
contacting cloud services. `--gpu-seal` without plan mode refuses before any reservation or upload.
`--gpu-baseline` (legacy alias `--gpu-qualification`) is a different experiment: public stored history
plus a continuous hour. It cannot close the full state/pause/allocator gates and requires new budget
approval. No new run is authorized or scheduled by this work. No JSONL progress recorder was added.

## What blocks production and a full GPU seal

1. The pinned real binding lacks full all-stage state export/import, output-watermark quiesce and
   reversible pause. Until a documented/upstream implementation exists, supervised real checkpoint
   recovery cannot be implemented honestly. The encrypted storage library is ready for an actual
   producer, but no real snapshot is published here.
2. Native GPU-session removal/absence needs a qualified engine/container control operation. Transport
   close alone cannot return capacity. Agent/fleet discovery and unknown-outcome reconciliation remain.
3. Real private heard-context verification, per-session allocator measurements and corresponding
   admission profiles remain absent. Whole-device measurements are not per-session reservations.
4. The real pipeline needs a qualified production CP policy/profile path and an integrated GPU test.
   Authenticated local transport and protocol-fixture results cannot substitute for that test.
5. The continuous 60-minute GPU soak is still unpassed. The last historical run reached 23m3s before
   provider shutdown; its original shutdown cause remains unknown. Future runs require approved bounded
   compute, immutable pins, a CPU canary of the exact uploaded workload, preserved failure evidence,
   cleanup/no retries and a report for the same invocation.
6. Complete production operations still need cloud/KMS tenant-policy qualification, key lifecycle,
   recovery/apply orchestration, host I/O budgets/retention and durable input/output recovery.

These are explicit blockers. This report does not claim the platform is production-ready or Wave 2
is sealed. No new GPU evidence has been created.

Cleanup: local protocol fixtures/runner children and emulator instances were terminated by their test
owners. The disposable real-runner database was removed and the owned Postgres instance was stopped.
