# Terminal Code2Wav encoder graph retirement: source and CPU evidence

2026-11-05. [ADR-042](../adr/0042-terminal-private-encoder-graph-retirement.md),
[reproduction setup](../../engine/README.md), [remaining gates](wave2-closeout-checklist.md).

All **16 patches** replay into a clean checkout of the pinned upstream source; **44 files** match
the manifest, including the encoder and NPU-runner declaration dependencies. The full CPU suite passes
**672 checks**, including **45 new encoder checks**. All **40 candidate Python files** compile and
pass engine Ruff/formatting. Platform engine tests/tools pass Ruff/formatting and diff whitespace
checks. The Omni ledger checks **75 owners / 854 fields**; vLLM remains **17 owners / 288 fields**.
These are declared fields, not exhaustive transitive ownership or implemented portable state.

## What runs and what is isolated

Tests load the actual encoder lifetime module, the full AST-selected `FlowEncoderGraphs` class and
helpers, and the actual selected NPU-runner declaration. The shared capture, exact capture and sentinel
creation paths execute with real CPU tensor allocations/kernels; device eligibility, CUDA graph/stream/
pool/capture/reset and synchronization use collaborators. The actual device guard is separately checked
for CPU/NPU/ROCm refusal. No CUDA context, weights or complete serving runtime is initialized.

Tests establish registration before capture for all three graph groups, complete graph-set matching,
and reset-before-clear ordering. CPU weak references show that declared shared, exact and sentinel
static tensors drop after retirement. Streams intentionally remain owned. Terminal capture/run/replay/
eager entry points refuse before accepting arguments or doing work; the default legacy path still
captures but cannot use the private retirement control.

Other checks cover empty-cache failed warmup; partial shared/sentinel/exact capture; orphan graphs;
missing slots/static tables; duplicate/unknown graph/stream ownership; unexpected NPU state; prior
failure; busy preconditions; cross-thread operation exclusion; synchronization/reset/late-output/owner
mutation uncertainty; and refusal to retry uncertain retirement. A regression checks that legacy shared
capture cannot bypass its existing failure latch. The selected native→worker→model path deduplicates
encoder aliases, refuses an unknown second wrapper before resetting the first, and returns no combined
receipt after a second wrapper's reset fails. Exact boolean controls and malformed/overclaiming receipts
are rejected. Active CUDA capture refuses before synchronization, and malformed shared storage refuses
before reset. These checks remain CPU/source evidence with CUDA calls isolated.

## Review and remaining proof

The existing MRv2 performance design page now documents the private option, default, terminal behavior
and hardware limits. The change adds no third-party dependency, example or hot-path tensor copy. The
guard is synchronous worker code and holds no lock across a device call or await. Exceptions retain
uncertainty and rethrow. The existing HiFT/CFM generation helper has a different pool/rewarm contract;
using it directly would hide the encoder's sentinel and terminal-lifetime boundaries. No broader
simplification or unrelated refactor was introduced. This is a local private extension, not an upstream
PR review. Complete upstream runtime/pre-commit/hardware suites remain unrun.

Defaults stay off, the platform image pin is unchanged and the candidate image remains null. Real CUDA
capture/reset and driver/stream workspace behavior, memory, cadence and quality are untested. The
retirement is terminal and requires rebuilding the stage; it is not resident resume or state recovery.
Static aliases outside the declared caches, allocator release, other model/codec/batch/device/output/
callback/process owners, global cleanup composition and independent whole-session absence verification
remain open. Complete typed export/import/activation/continuation, private next-input heard proof,
measured profiles, integrated image/dependencies, faults and a continuous hour remain open.

No GPU, cloud action, image build, source upload, new reservation or publication occurred.

## Reproduce

Use the exact base/dependency and CPU environment in engine/README.md; apply the full ordered series:

```sh
make test-engine-state SEMA_ENGINE_SOURCE=/absolute/path/to/patched-vllm-omni \
  SEMA_VLLM_SOURCE=/absolute/path/to/pinned-vllm \
  SEMA_ENGINE_PYTHON=/absolute/path/to/cpu-env/bin/python
```

Focused CPU checks after preparation:

```sh
SEMA_ENGINE_SOURCE=/absolute/path/to/patched-vllm-omni \
SEMA_VLLM_SOURCE=/absolute/path/to/pinned-vllm \
  /absolute/path/to/cpu-env/bin/python -m pytest infra/engine/tests/test_encoder_graph_retirement.py -q
```
