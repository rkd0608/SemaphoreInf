# ADR-030 — Scheduler ownership census and finished-model settlement

Status: Experimental source implemented and CPU-tested, 2026-11-04. Whole-session absence,
checkpoint/restore and GPU qualification remain unsupported.

## Decision

Read scheduler request and KV-group ownership directly on the paused local engine-core thread.
Use existing-map get() operations; allocator convenience methods may create an empty defaultdict
entry and must not be used to establish absence. Preserve deferred-free page observations even when
both request and request-to-page maps are empty. Bound request, group, page, allocation and report work.

Expose this census over the existing internal utility channel only after local TP1/PP1/DP1 pause has
no remaining core work. Paused native session inspection now collects it from every exclusive stage
in addition to model/worker diagnostics, validates stage identity and bounds, then rechecks native
session generation/expiry. A failed or replaced stage/session cannot return an accepted inventory.
Public realtime commands and platform state capabilities are unchanged.

Counts distinguish references, unique non-null pages, shared/exclusive references and null pages.
Byte metadata separates logical full-attention layer pages from sums of declared backing tensor sizes.
These declarations may alias and are not measured unique physical allocations or an admission profile.
Unknown layouts cannot manufacture a byte measurement or a checkpoint capability.

## Finished Talker state

The existing Talker on_requests_finished hook defers cache removal until the next model forward.
A CPU source test observes that retained state after notification. Add an explicit owner hook to
settle those already-finished maps/slots without requiring another generation. Keep ordinary forward
behavior unchanged; selected settlement leaves other finished/live owners intact.

Require scheduler request/page ownership and all deferred frees absent before calling the worker.
The worker refuses cached/live batch IDs or pending sampling, fences the device, rechecks exact map
ownership and delegates through the model's explicit hook. The native core checks ownership again
after the worker ACK. Missing hooks, failed fences, stale/reappearing owners and partial cleanup fail.
The architecture wrapper delegates only the implemented Talker role; other stages stay unsupported.

This operation never invents a finish notification, cancels live requests, zeroizes shared graph memory
or certifies whole-worker absence. Slot/map settlement ACKs keep worker_transfer_absence_verified and
admission_eligible false. The production verify_session_released hook remains unimplemented/default-false.

## Dependency and evidence discipline

Add a pinned vLLM declaration ledger for Request, streaming updates, CachedRequestState/InputBatch,
KV manager/coordinator/single-type manager, BlockPool/block metadata and cache configuration. Each
field has a disposition; unresolved reconstruction stays unresolved. Source drift is rejected by the
same offline checker as the Omni ledger. This is not exhaustive runtime ownership or image attestation.

The fourth patch is reproducible over the original immutable base and first three patches. See
[scheduler evidence](../verification/scheduler-ownership.md). Full upstream runtime, CUDA behavior,
receiver/connector/async-output absence, shared-codec coverage, typed export/import, private causal
context, measured allocator profiles and configured integrated qualification remain required.
No image, cloud job, source upload, GPU allocation or new compute reservation was made.
