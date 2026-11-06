# ADR-034 — Track asynchronous output work at the V1 worker boundary

Status: Experimental source implemented and CPU-tested, 2026-11-05. Normal output work can be
settled by consumption; this does not complete worker absence or implement checkpoint/restore.

## Decision

Empty request maps and idle payload loops do not account for detached AR builders, generation
output wrappers or device-to-host copy snapshots. The local V1 executor receives each through
AsyncModelRunnerOutput and calls get_output once. Track that boundary instead of introducing
independent counters in each model runner and snapshot implementation.

OmniGPUWorkerBase owns one bounded OutputWorkRegistry. Reserve an identity before delegating
execute_model or sample_tokens, so errors during output construction also retain uncertainty.
Synchronous results settle on successful return. An asynchronous result is wrapped through the
same abstract get_output interface; its identity settles only after the underlying method succeeds.
That method already owns the builder join and copy-event wait. Preserve the inherited GPU worker
execution/decorator path; add no device synchronization, tensor copies or background threads.

The wrapper serializes consumption, caches its successful result and drops its underlying output
reference. Repeated consumption cannot invoke the original output twice. The registry keeps only
bounded identity metadata, never payloads, request content or exception tracebacks. A maximum of
64 unresolved calls/outputs refuses additional work before model launch. Successful consumption
frees a slot; reaching the limit does not discard earlier ownership.

Failures poison the registry and are re-raised. An abandoned output, cancelled executor Future or
garbage collection does not settle ownership. There is deliberately no automatic reset or destructor
release. In-process reconciliation of these uncertain cases is not implemented; worker replacement
is required rather than asserting an unobserved result is safe to release.

The paused worker payload-idle control requires an observable, idle registry before and after its
existing owner checks. Replacing the registry during observation refuses. The native utility also
requires tracked_async_output_work_settled literally true in its worker report.

## Proof boundary

Settled work means the tracked worker call and asynchronous get_output completed. It does not prove
that executor Futures, returned CPU outputs, wire delivery or batch sampling feedback have released
all references; it does not attest device allocations, transfer managers, model/shared-codec state or
the whole process. Existing async_model_outputs_verified, worker_transfer_absence_verified and
admission_eligible flags remain false. Native release still defaults to false.

Qualification remains the declared single-replica local V1 GPU path. No additional model, hardware,
distributed executor or throughput capability is qualified by this private patch. Normal inference
still needs exact-image upstream runtime and GPU testing; no performance claim follows from CPU tests.

See [CPU evidence](../verification/async-output-ownership.md) and patch 0008 in engine/. No image
build, GPU allocation, source upload, cloud action or upstream publication is part of this change.
