# Private Whole-Euler graph lifetime: source and CPU evidence

2026-11-05. [ADR-040](../adr/0040-private-whole-euler-graph-retirement.md),
[reproduction setup](../../engine/README.md), [remaining gates](wave2-closeout-checklist.md).

All **fourteen patches** reconstruct the candidate; **41 files** match the fingerprints, including
the unchanged encoder stream-helper dependency. The full CPU suite passes **590 checks**, including
**42 new private-graph checks**. All **37 candidate Python files** compile and pass engine Ruff/
formatting. Platform engine tests/tools pass Ruff/formatting and diff whitespace checks. The Omni
ledger checks **69 owners / 762 fields**; the separate vLLM ledger remains **17 owners / 288 fields**.
The new graph/arena/slot declarations remain unresolved for full active-state capture and transitive
ownership. Counts do not establish runtime completeness, allocator release or GPU readiness.

## What runs, and what is isolated

Tests load the actual selected Whole-Euler constructor, capture-context/record, retirement, hot-flush,
failure guards, arena and attention-slot methods. Constructor/arena tensors are real CPU tensors;
CUDA device metadata, streams, graph handles/capture/reset and synchronization are collaborators.
No CUDA context is created. Actual capture/reset on a GPU is not tested.

The selected capture/record code passes explicit private pool/stream arguments, separates arena and
slot groups, waits between caller/capture streams, retains streams across retirement and creates new
pool generations afterward. Legacy capture keeps its existing global-pool arguments. Duplicate pool
identity and private creation/interruption/capture failure refuse; uncertain private state cannot
retry capture or fall back silently.

CPU tensors and weak references demonstrate that both graph groups reset before any declared static
storage is dropped. Ordinary arena hot-flush preserves the slot group and its retained payload;
explicit full-wrapper retirement clears both declared owners. The actual ResidentAttCache finalizer
returns a slot only when its handle is collected. A live handle or malformed/duplicate/incomplete free
list blocks retirement. An externally retained pool deliberately keeps storage alive after the
wrapper drops it, while allocator-release and broader absence flags remain false.

Other checks cover unknown/legacy/non-CUDA/capturing layouts, missing private ownership, malformed
cache/arena metadata, synchronization/reset/hot-flush failures, stale owner/entry/stream bindings,
late output after reset, and poisoned capture/replay/precapture/retirement refusal. Selected native/
worker/model controls reach the wrapper and reject malformed or overclaiming nested ACKs and invalid
control types. Existing model/output/scheduler/transport regressions continue to pass.

## Remaining proof

The encoder helper that creates a private CUDA stream is fingerprinted but its CUDA runtime calls
are not executed. Real driver/stream workspace behavior, graph-pool teardown, allocator reuse, memory
headroom, model quality and SLOs require matching-image hardware qualification. Full upstream runtime
initialization and native upstream suites have not run. The opt-in flag remains false by default and
is not configured in the platform image; no production or MRv2 support claim is added.

This retires only one wrapper's declared graph/arena/slot owners. HiFT, encoder/other graph owners,
model/output/batch/device aliases, callbacks and other processes remain separate. The independent
whole-session verifier, global composition and all-stage checkpoint/restore/activation remain open,
along with private heard-context/allocator probes and integrated image/runtime qualification.

No GPU, cloud call, image build, source upload, new reservation or publication occurred. Existing
image pins and paid-run blocks remain unchanged.

## Reproduce

Apply all fourteen patches with the pinned sources/CPU environment from engine/README.md, then run:

```sh
make test-engine-state SEMA_ENGINE_SOURCE=/absolute/path/to/patched-vllm-omni \
  SEMA_VLLM_SOURCE=/absolute/path/to/pinned-vllm \
  SEMA_ENGINE_PYTHON=/absolute/path/to/cpu-env/bin/python
```

For the focused regression after exact preparation:

```sh
SEMA_ENGINE_SOURCE=/absolute/path/to/patched-vllm-omni \
SEMA_VLLM_SOURCE=/absolute/path/to/pinned-vllm \
  /absolute/path/to/cpu-env/bin/python -m pytest infra/engine/tests/test_private_codec_graph_retirement.py -q
```
