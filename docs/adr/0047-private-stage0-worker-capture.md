# ADR-047 — Capture resident Stage0 state through the private native worker route

Status: Experimental source implemented and CPU-tested, 2026-11-05. This connects the
[Stage0 component codec](0046-stage0-component-state-codec.md) to native/worker entry points.
It does not implement frontend-authorized publication, device state transfer or all-stage recovery.

## Decision and reason

Add private `StageEngineCoreProc.omni_capture_stage0_component` → local executor collective RPC →
`OmniGPUWorkerBase.capture_stage0_component` → the existing actual Stage0 codec. Keep the capture logic
in `worker/stage0_capture.py`; no ordinary inference path calls it automatically.

The older cleanup controls require selected requests/KV ownership to be retired. They cannot be reused
as a recovery capture boundary: terminating requests would discard the resident state being saved.
The new route preserves selected scheduler requests, worker requests, batch slots and model session
maps. It neither clears memory nor reports absence to make capture succeed.

## Native and worker boundaries

Require Stage0, V1 duplex, one session/sequence, eager execution, synchronous scheduling and local
TP1/PP1/DP1. Check the model revision against the pinned source revision and binding, and the loaded
HF text width/vocabulary against the binding. A missing revision is refused; a historical local-model
path is not silently accepted as image/source attestation. The profile digest remains a trusted caller
label, not proof that the entire deployment YAML was applied at runtime.

The native core must be fully keep-paused (`PAUSED_ALL`), with no step work or batch queue. Allow only
the reviewed local UniProc executor, its reviewed phase wrapper and optional execution-ownership mixin;
verify inherited dispatch methods. If the Future registry exists through that mixin, hold its idle
observation across capture. A completed but retained execution Future still blocks. Recheck native
configuration, selected request identities, executor/registry identity and pause/batch state afterwards.

The worker must be rank zero and own the exact MiniCPM model/runtime types, one matching native
session, and matching request-to-session mappings. Derive audio-cache dimensions from the loaded encoder
and its configured page size, instead of accepting checkpoint dimensions alone. Require settled async
output work, no pending execution/sampling state and no prefetched vision work. Synchronize the device
then recheck worker/model/session/mapping/slot/config identities before encoding, and check them again
afterward. Preserve input binding/request IDs against in-place changes during the fence.

These checks cover component capture on the owning thread; they do not prove cross-process transport
quiescence, accepted/heard frontiers or the absence of all mutable aliases. A pending model sample is
refused rather than committed as a hidden side effect of capture.

## Bytes and claims

Normalize tuple/list KV dimensions at the private RPC boundary and validate the existing typed binding.
Bound the private result to 64 MiB, check exact result shape, binding/stage/rank and outer digest, and
require checkpoint/admission/installed flags to remain false. The deep component schema/digest checks
remain in the existing codec and detached restore. Raw component bytes are internal private state;
they are not included in diagnostic JSON logs or exposed through a new public session event.

The private RPC byte cap is an engineering guard and can reject a larger otherwise valid context.
It is not measured admission sizing or a claim that the whole configured context fits. UniProc's
synchronous dispatch does not make the `timeout=4` argument a preemptive wall-clock deadline.

## Remaining integration

The caller must hold the exclusive frontend/native lease and barrier. This route checks local stage
scheduling and ownership, not platform authority. No frontend API/publication or supervised checkpoint
capture flow calls it yet. That composition must retain the barrier through errors/cancellation, recheck
authority/frontiers before publication, and represent all other required components.

The codec still refuses CUDA state, opaque audio caches, distinct tensor storage views and unknown
dynamic fields. A native capture entry point is not GPU copy support. No live target restore/install,
AR paged KV codec/remap, Talker/Code2Wav/RNG state, full pause or complete release claim is added.
Integrated runtime/image/configuration/quality validation remains open.

See [CPU evidence](../verification/stage0-worker-capture.md). No paid execution or source transfer is
authorized by this implementation.
