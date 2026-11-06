# Local execution-Future ownership: source and CPU evidence

2026-11-05. [ADR-045](../adr/0045-local-execution-future-ownership.md),
[reproduction setup](../../engine/README.md), [remaining gates](wave2-closeout-checklist.md).

All **19 patches** replay from the pinned upstream base; **48 files** match the manifest, including
the unchanged phase-lock dependency. The full CPU suite passes **763 checks**, including **30 new
execution-Future checks**. All **44 candidate Python files** compile and pass engine Ruff/formatting;
platform engine tests/tools pass Ruff/formatting and diff whitespace checks. Omni checks **82 owners /
883 fields**; vLLM remains **21 owners / 305 fields**. These are declarations, not a complete runtime
object graph, active-state codec or image attestation.

## What runs

The actual new ownership module loads against AST-selected pinned UniProcExecutor/AsyncOutputFuture
classes and the pinned output contract. Worker calls, scheduler setup, logging and engine/device
initialization use collaborators; no vLLM runtime, weights or CUDA context is initialized. Tests also
execute the actual pinned core `step` and `step_with_batch_queue` bodies with those collaborators.

Reservation precedes worker launch. Standard Futures retain their exact type and normal repeated
result/wait behavior. Lazy async Futures are not consumed early; their original timeout behavior is
preserved. Completion alone does not pass observation while the Future lives. Real collection retires
successful objects; cancelled/failed/abandoned pending objects remain uncertain, even after collection.
The registry stores weak references/booleans only, never payloads or traceback objects.

The single-step path drops its Future naturally when the method returns, while its returned CPU result
can still exist outside the Future. The batch-queue path retains both execute and sampling Futures
until the queued batch is popped and processed. Callback cycles block until actual collection; the
test controls collection timing but production code neither forces GC nor clears Future internals.
A separate real-thread test forces collection during reservation and demonstrates reentrant weakref
callback handling without deadlock. The registry's idle observation blocks a new launch before the
worker call. Retained successful Futures still count toward the 64-entry bound.

Other tests cover pre-return worker errors, malformed nested Futures in blocking results, unreviewed
Future/executor types, phase-lock composition, explicit constructor argument binding and installation
before parent core initialization. Selected native controls refuse live/unknown/changed scheduler,
batch queue, executor/config/registry and invalid stage identity. Known empty bounded native queues
are accepted; external result/callback/worker-wide absence and admission flags remain false.

## Review and remaining proof

The existing serving contract documents the option, lifetime requirements and scope. No new production
dependency, Python example, inference tensor copy or core-thread wait is added. Standard Future APIs
are preserved instead of inventing a result-clearing interface. Exceptions latch uncertainty and rethrow.
Constructor binding uses the pinned parent signature; reviewed tracing decorators preserve it. These
source checks do not execute full instrumented startup or certify an image. Full upstream runtime/
pre-commit/hardware suites remain unrun. This is a private extension, not an upstream PR review.

This covers registered local execute/sample Future objects only. It does not retire every returned
result alias, callback-private object, custom executor operation, inherited core field or output queue
tail. Fixed batch/device buffers, model/connector/other-process aliases and full cleanup composition
remain open. Independent whole-session absence verification still defaults false and native capacity
stays held. Complete typed export/import/activation/continuation remains unimplemented and is the
largest current uncertainty before full Wave-2 qualification. Private heard-context proof, measured
profiles, exact integrated image/dependencies, fault cases and the continuous hour remain open.

A narrow GPU development experiment and a full Wave-2 closeout are different acceptance scopes.
The current user choice is to finish full-qualification prerequisites before another paid attempt;
this CPU result does not authorize a GPU run or imply a near-complete timeline.

No GPU, cloud action, image build, source upload, new reservation or publication occurred.

## Reproduce

Use the pinned source/dependency and CPU environment in engine/README.md; apply the entire series:

```sh
make test-engine-state SEMA_ENGINE_SOURCE=/absolute/path/to/patched-vllm-omni \
  SEMA_VLLM_SOURCE=/absolute/path/to/pinned-vllm \
  SEMA_ENGINE_PYTHON=/absolute/path/to/cpu-env/bin/python
```

Focused checks after preparation:

```sh
SEMA_ENGINE_SOURCE=/absolute/path/to/patched-vllm-omni \
SEMA_VLLM_SOURCE=/absolute/path/to/pinned-vllm \
  /absolute/path/to/cpu-env/bin/python -m pytest infra/engine/tests/test_executor_future_ownership.py -q
```
