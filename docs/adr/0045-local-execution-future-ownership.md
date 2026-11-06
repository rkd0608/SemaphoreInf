# ADR-045 — Observe local execution Future lifetimes without clearing results

Status: Experimental source implemented and CPU-tested, 2026-11-05. Off by default; complete
session absence, portable state and integrated runtime/GPU qualification remain open.

## Decision

Add the exact boolean `stage_connector_config.extra.semaphore_executor_future_ownership`, default
false. Before parent core initialization, bind the existing constructor signature and wrap only the
reviewed local UniProc executor or its reviewed phase-lock wrapper. Preserve phase initialization
locks; custom/distributed executors and changed execute/sample method implementations refuse.

Reserve metadata before execute/sample RPCs. Blocking results must have the reviewed result shape.
Nonblocking calls keep their original standard Future or pinned lazy AsyncOutputFuture. Attach only
a completion callback and weak reference: no Future proxy, cached-result/exception clearing, callback
list mutation, device wait, tensor copy or forced garbage collection is introduced. The registry
holds no result, traceback or Future strongly. At most 64 calls/live Future objects can be registered.

Completion and object retirement are distinct. Successful completion with a live Future still blocks
observation because that Future may retain results, raw async outputs or callbacks. Its weak-reference
retirement callback can remove metadata only after normal successful completion. Cancelled, failed,
unobservable or abandoned pending Futures leave uncertainty and block new tracked launches and idle
verification until reconciliation. There is no reset, automatic retry or synthetic completion on GC.

The metadata lock is reentrant: allocation while reserving can trigger cyclic collection, which can
synchronously invoke another registered Future's weak-reference callback. A non-reentrant lock could
deadlock that path. A real threaded regression forces this collection during metadata allocation.

## Observation boundary

`omni_inspect_execution_futures(request_ids)` requires the existing idle paused local scheduler/page
boundary, empty scheduler requests, the exact registry and a known empty native batch queue. While
observing it fences new tracked launches and rechecks core/executor/registry/config/queue bindings.
The receipt covers registered execute/sample Future objects only, not every inherited executor field.

External result aliases, callback-private owners, untracked operations, model/device buffers and
worker-wide absence remain unverified; admission remains false. Ordinary control RPCs are not part
of this model-execution registry. A CPU result can outlive its Future and must be handled separately
by output/delivery ownership controls. No complete cleanup verifier or checkpoint capability is added.

## Validation and limits

CPU tests execute actual pinned UniProc/AsyncOutputFuture methods, native core single-step and batch
queue methods, and the phase-lock wrapper with collaborators for worker/scheduler/device setup. They
check unchanged repeated-result/wait/cancellation/timeout behavior, lazy completion, retained objects/
callback cycles, failures, abandonment, bounds and native observation. Full constructor/engine startup,
GPU work, overhead and integrated deployment behavior remain untested. The option stays off and no
platform image enables it. The constructor/tracing/phase-lock sources are fingerprinted dependencies.

See [CPU evidence](../verification/execution-future-ownership.md) and patch 0019. This follows the
user-authorized private engine prerequisite work. No GPU, cloud action, image build, source upload,
new reservation, push or upstream publication occurred.
