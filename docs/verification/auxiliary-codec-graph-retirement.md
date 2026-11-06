# Private HiFT and CFM-step graph retirement: source and CPU evidence

2026-11-05. [ADR-041](../adr/0041-private-hift-and-cfm-graph-retirement.md),
[reproduction setup](../../engine/README.md), [remaining gates](wave2-closeout-checklist.md).

All **15 patches** replay from the pinned upstream base; **42 files** match the manifest.
The full CPU suite passes **627 checks**, including **37 new auxiliary graph checks**.
All **38 candidate Python files** compile and pass engine Ruff/formatting. Platform engine tests/tools
pass Ruff/formatting and diff whitespace checks. The Omni ledger checks **72 owners / 811 fields**;
the separate vLLM ledger checks **17 owners / 288 fields**. Declarations remain unresolved for complete
transitive ownership and active-state capture. These counts do not establish GPU readiness.

## What executes

Tests load the actual new lifetime module and selected HiFT/CFM constructors, capture, priming, flush,
failure guards and retirement methods, plus selected model/worker/native control methods. Tensor
allocations and kernels use real CPU tensors. CUDA device metadata, streams, pool creation, graph
capture/replay/reset and synchronization use collaborators. No CUDA context is created. This does
not initialize the complete upstream serving runtime or test actual driver behavior.

Checks cover distinct private streams/pools, warmup on the eventual capture stream, registry ownership
before capture, reset-before-clear ordering and CPU static-tensor weak-reference release. Legacy capture
retains its global pool. Empty/malformed/incomplete tables, unknown types, owner changes, active capture,
busy preconditions, uninstalled graphs, failed warmup, priming/capture failures and synchronization/
reset/clear uncertainty refuse. Poisoned owners cannot capture, replay, retire or silently fall back.
Both private owner types must be present before either member of the pair retires. The actual selected
native→worker→model path validates exact scoped receipts and rejects malformed/overclaiming receipts.
The test harness supplies module package context for the model method's real relative import.

The existing Whole-Euler private path now also warms kernels on its eventual private capture stream.
The shared/default paths and all three opt-in flags remain off by default. No platform image enables
the new controls. Streams intentionally remain warm after retirement; receipts do not claim allocator
release, zeroization, stream destruction, full codec/session absence or admission eligibility.

## Encoder handoff and outstanding proof

The pinned `FlowEncoderGraphs` has separate shared graph/static arena owners, exact-shape graph entries,
and slot entries retaining a sentinel graph, pool, static views and stream. Resetting only its main
graph dictionary would miss owners. Complete retirement must account for all three groups, refuse
live/unknown owners and preserve or explicitly rebuild startup capture behavior. The raw-stream helper
uses a finalizer; no confirmed explicit stream-destruction receipt currently exists. NPU runners are
separate and are outside these CUDA controls. No encoder retirement was implemented in this patch.

After that component, compose every stage/transfer/output/device owner under the exclusive barrier
and implement the independent whole-session verifier. Complete typed state export/staged import/
activation and continuation, private next-input heard proof, allocator profiles, exact integrated image/
dependencies, fault cases and continuous hour qualification remain open. Partial pair teardown failures
require reconciliation and cannot be converted into a positive pair or session receipt.

No GPU, cloud action, image build, source upload, new reservation or publication occurred.

## Reproduce

Apply the full ordered series with the pinned sources and CPU environment in engine/README.md:

```sh
make test-engine-state SEMA_ENGINE_SOURCE=/absolute/path/to/patched-vllm-omni \
  SEMA_VLLM_SOURCE=/absolute/path/to/pinned-vllm \
  SEMA_ENGINE_PYTHON=/absolute/path/to/cpu-env/bin/python
```

For focused checks after exact preparation, run the same CPU Python with `SEMA_ENGINE_SOURCE` and
`SEMA_VLLM_SOURCE` set, using `-m pytest infra/engine/tests/test_auxiliary_codec_graph_retirement.py -q`.
