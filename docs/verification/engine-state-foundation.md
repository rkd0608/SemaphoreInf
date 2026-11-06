# Engine state foundation: source implementation and CPU evidence

2026-11-04. [ADR-028](../adr/0028-engine-state-foundation.md),
[reproduction instructions](../../engine/README.md), [manifest](../../engine/manifest.json).
No image build, source upload, GPU allocation, cloud execution or new compute reservation was performed.

This records the initial two-patch milestone. The newer
[confirmed-SHM cleanup evidence](confirmed-shm-cleanup.md) records the third patch, expanded ledger
and 134-test CPU suite. Complete state and whole-session absence verification are still open.

## Implemented

| Boundary | Behavior and limit |
|---|---|
| Source inventory | Ledger covers 42 reviewed owners / 408 declared or directly assigned fields, with fingerprints and explicit disposition. Rejects revision, field and source drift; transitive/dynamic dependency coverage is unfinished. |
| Model hooks | Actual Stage0 context/audio KV/pending samples, Talker codec/RNG/history and Code2Wav request/codec/prefetch owners expose bounded metadata. TTS architecture wrapper delegates correctly to the Talker hook. Opaque/shared owners remain explicit. |
| Worker hooks | Inspect selected real CachedRequestState owners, reviewed optional CPU payloads, request intermediate buffers and batch RNG. Reject changed schema/attributes and inconsistent slots. No other sessions' shared buffers are walked. Absence in these maps is not native absence proof. |
| Native controls | Private inspect, query, quiesce and resume-generation messages/results are typed and bounded. Query works without worker inspection. Generation, terminal state and expiry checks fence stale requests. No new public client event is enabled. |
| Resident barrier | Actual coordinator and orchestrator methods gate an exclusively owned idle-turn deployment and require every stage pause/resume ACK. Active turns, VAD/tool/calibration/background work, shared layouts and unknown stages are refused. |
| Output frontier | Accepted model-output count excludes config/error observations and failed queue acceptance. Cursor domain is explicit; wire-journal/heard mapping is not established. |
| Cleanup | All normal native release paths retain pending teardown and require independent absence verification. Failed reopen retains reservation/gate. Default verifier is false; successful GPU reclamation is unimplemented. |

A source review of the pinned model processor found streaming snapshot/restore methods for the mel
buffer and counters. The URL, revision, hash and mutable fields are recorded in the owner ledger.
Those methods have not been integrated into a complete bounded snapshot/configuration codec. Inherited
processor/cache state and scheduler/worker/shared-codec ownership remain unresolved.

## Local validation

The full CPU target passes **104 tests** on the freshly reconstructed patch candidate. It checks exact
base and patch fingerprints, all 17 candidate files, reviewed vLLM dependency source and owner drift.
The two ordered patches apply from a clean detached upstream checkout and reproduce the candidate
byte for byte. Reproduction does not depend on the development checkout's private index.

Recorded runtime: Python 3.12.6, torch 2.13.0, numpy 2.3.5, msgspec 0.20.0, pytest 9.2.0.
Direct pins are in `infra/engine/cpu-requirements.txt`. Tests execute selected actual source methods,
dataclasses and typed messages under collaborator isolation, using real CPU tensors and generators.
They verify alias/storage metadata, no content/seed leakage, unchanged tensors/RNG, unknown-owner
refusal, schema/size budgets, stale/expired/replaced owners, late output, cancellation/timeouts,
idempotency, no work accepted during pause, failed teardown/reopen and cleanup retry safety.

The original pinned manager's incorrect terminal-to-release inference is reproduced separately.
Positive release tests explicitly provide a successful independent verifier collaborator. They do not
establish an implemented production verifier or model/GPU resource absence.

The existing adapter/bench regressions pass 64 tests; validation/preflight regressions pass 43 tests.
Local WebSocket checks used temporary loopback servers and exited. All 16 changed engine Python files
compile and pass the engine's Ruff rules; new platform tools/tests pass repository lint/format checks.
No full Go test rerun was needed for this Python/source-only change.

Full upstream runtime suites, actual model inference, CUDA synchronization behavior, allocator/device
reclamation, streaming continuity, checkpoint restoration and concurrency quality have **not** been
run or qualified. The reviewed vLLM source revision does not attest the current image's installed wheel.

## Next required implementation

1. Complete scheduler KV/page ownership, pending worker/sampling/connector and shared codec coverage;
   build acknowledged worker/transfer reclamation and independent post-cleanup absence verification.
2. Bind the all-stage barrier to frontend wire/delivery/heard frontiers; extend beyond the current
   dedicated idle boundary with explicit settlement of active work.
3. Implement bounded typed component export, staged import and verified activation. Integrate encrypted
   storage and current platform authority; no transcript-only or arbitrary-object substitute.
4. Add causal next-input heard-history and allocator hooks, authenticated configured platform control,
   exact candidate image identity and the integrated fault/restore/soak harness.
5. Only then evaluate readiness for a separately approved bounded GPU qualification run.

Current image pins, non-packable/checkpoint-disabled profiles, GPU gate and budget authorization remain
unchanged. E1/E2 are partial, E3–E6 are open, and full Wave 2 is not sealed.
