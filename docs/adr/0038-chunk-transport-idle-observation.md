# ADR-038 — Retire chunk-transport frames before observing adapter idleness

Status: Experimental source implemented and CPU-tested, 2026-11-05. Adapter component only;
complete session release, checkpoint/restore and hardware qualification remain open.

## Decision

The scheduler's chunk adapter owns a different connector and different threads from worker payload
transport. Its original recv_loop and save_loop keep their last request/task local across idle waits,
even after the queues empty. CPU weak-reference checks reproduce both retained objects against the
pinned original base. Empty queues and per-request cleanup receipts are insufficient for this owner.

Move payload-bearing work into separate receive/send iteration methods. Reuse PayloadIOFence to count
the entire frame, including synchronous Future completion callbacks, and prevent new loop iterations
during inspection. Return before idle condition waits so the last request/task can be released. Keep
existing polling cadence, queue order, retry/give-up behavior and scheduler failure collection.
Shutdown closes the fence to invalidate observations and wake parked loops; it is not a thread-join ACK.

Failure-path tests also reproduce a retained failed request through a buffered log record: passing
the exception object as a log argument retains its traceback and task. Log its text instead, retaining
the existing failure signal for scheduler collection. Do not suppress errors to make cleanup pass.

## Observation boundary

The private inspect_idle_transport method requires the exact SHM connector and live supported loop
fence. Under that fence and adapter/publication/name-ledger locks, it checks the known sender/receiver
maps, parked queues, failure/finish markers and confirmation registries. Required missing/unknown or
nonempty owners refuse. Optional cached initial-chunk and TTS watermark maps must also be empty.
It requires an empty tracked-name ledger and confirms this connector's local mapping retirement.
Connector/fence identity changes refuse. Inspection does not cancel, drain into a sink, clear state,
unlink resources or change transfer defaults.

The native omni_inspect_chunk_transport_idle utility uses existing exclusive local pause and selected
scheduler/page ownership checks before and after observation. It requires empty scheduler requests,
the exact adapter and stage, validates the bounded partial ACK and checks scheduler/request/adapter
identity afterward. The worker and adapter native utilities share one mapping-ACK validator. Existing
sender/receiver completion receipts remain separate; their callbacks and frames must return before
an idle observation succeeds.

## Proof boundary

This covers declared adapter data, both loop frames and local mappings at one instant. It does not
verify callback-private/global caches, another connector/process, model/codec/output/batch/device
state, all POSIX names or released allocator bytes. An empty tracked ledger is not a scan proving
global name absence. FIFO resources are shared connector control resources. All broader worker/
process/admission flags remain false, and the external session barrier must remain held while a
future verifier composes the component reports. Unknown/non-SHM/absent adapters have no positive
support claim through this control.

The independent whole-session verifier still defaults to false. Per-stage owner composition,
callback-private state review and remaining model/device/codec cleanup remain prerequisites, followed
by complete export/import/activation, private heard/allocator probes and integrated runtime/GPU proof.
No latency, throughput, CUDA correctness or production-readiness claim follows from this CPU change.

See [CPU evidence](../verification/chunk-transport-idle.md), patch 0012 and the
[closeout checklist](../verification/wave2-closeout-checklist.md). No GPU, image build, cloud action,
source upload, new reservation or upstream publication occurred.
