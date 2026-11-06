# Scheduler chunk-transport idleness: source and CPU evidence

2026-11-05. [ADR-038](../adr/0038-chunk-transport-idle-observation.md),
[reproduction setup](../../engine/README.md), [remaining gates](wave2-closeout-checklist.md).

All **twelve patches** reconstruct the candidate from the pinned engine base with **37 matching
files**. The full CPU suite passes **493 checks**, including **51 new chunk-transport checks**.
All **34 candidate Python files** compile and pass engine Ruff/formatting. Platform engine tests/tools
also pass Ruff/formatting and diff whitespace checks. The Omni ledger checks **64 owners / 664 fields**;
the separate vLLM ledger remains **17 owners / 288 fields**. These counts are source regression/drift
evidence, not exhaustive runtime ownership, deployed dependency attestation or hardware qualification.

## Reproductions and regressions

Real threads run the pinned original and candidate transfer-base constructors and loop methods.
Controlled condition waits hold each loop at its actual idle point. After successful polling/sending
and an empty queue, weak references show the original receiver retains its last request and the
original sender retains its last task's request. The candidate drops both before waiting. Shutdown
joins test-owned threads and releases the original retained references.

A failed-send test keeps buffered logging records alive. The exception-object log argument retains
the failed task through its traceback; logging text fixes that reference while the actual scheduler
failure map remains observable. Collection still returns the original request ID and error reason.
The idle control refuses the uncollected failure and succeeds only after normal failure collection.

Actual selected chunk-adapter/base methods run with the real SHM mapping owner, real POSIX objects,
real threads and the actual iteration fence. Tests cover successful local observation; sender/receiver
work with empty queues but active callbacks; a completed Future with a still-running sender callback;
remaining sender, receiver, payload, parked, confirmation, finish and failure owners; unknown/optional
schemas; tracked names; active mappings; and shutdown invalidation. Refusal preserves evidence.

Actual native controls call the selected adapter/connector methods. Scheduler census and process
plumbing are isolated collaborators; existing tests cover the census against pinned dependency
schemas. Native checks reject live/missing requests, unsupported adapters, late pages/requests,
replaced scheduler/request/adapter ownership, wrong stages and malformed/overclaiming ACKs. The actual
native idle-local guard also rejects unpaused, busy and distributed TP/PP/DP layouts. Earlier worker
mapping controls still pass with the shared mapping-ACK validator.

## Limits and next work

The constructor/transport/frame tests isolate Linux lockfile locations and byte serialization on
macOS CPython 3.12.6. The adapter layout is populated with reviewed owner containers while selected
source methods run; full chunk/model/runtime initialization and cross-process RPC are not exercised.
No native upstream suite, model weights, deployed Linux framing, CUDA/device behavior or throughput
test was run. This is not a safe-reuse or production qualification result.

Callback-private state, other process/connector owners and remaining output/batch/device/model/codec
ownership still need review and composition under a global barrier. The complete independent release
verifier, typed all-stage state save/restore/activation and heard/delivery frontiers remain unfinished.
Private heard-context/allocator probes, exact integrated image/runtime checks and full GPU acceptance
remain open. Source hashes do not attest a deployed image.

No GPU, cloud call, source upload, image build, new reservation or publication occurred. Existing image
pins and paid-run blocks remain unchanged.

## Reproduce

Apply all twelve patches with the pinned sources/CPU environment from engine/README.md, then run:

```sh
make test-engine-state SEMA_ENGINE_SOURCE=/absolute/path/to/patched-vllm-omni \
  SEMA_VLLM_SOURCE=/absolute/path/to/pinned-vllm \
  SEMA_ENGINE_PYTHON=/absolute/path/to/cpu-env/bin/python
```

For the focused regression after exact preparation:

```sh
SEMA_ENGINE_SOURCE=/absolute/path/to/patched-vllm-omni \
SEMA_VLLM_SOURCE=/absolute/path/to/pinned-vllm \
  /absolute/path/to/cpu-env/bin/python -m pytest infra/engine/tests/test_chunk_transport_idle.py -q
```
