# ADR-049 — Reserve and verify fresh native KV target pages before any activation

Status: Experimental source implemented and CPU-tested, 2026-11-05. Extends
[ADR-048](0048-full-attention-kv-component.md). Full request restore, all-stage activation and GPU
qualification remain unimplemented/unqualified.

## Decision

Add `worker/kv_restore_target.py` as an isolated target transaction for the selected single-request,
one-group FullAttention path. The caller must hold the target admission/lease barrier and supply a
fresh native Request from a separately validated metadata provider. That provider is not implemented
here. This class does not register requests, expose a public restore API or activate the target.

Validate the entire existing typed KV image before native allocation. Require the selected pinned
single-replica configuration, a paused/idle local core, an empty worker/model/request mapping and an
idle output registry. Require the actual native KVCacheManager, no-prefix coordinator and exclusive
FullAttentionManager, with a fresh native page pool and compatible loaded layer views. Unsupported
allocator modes refuse. Validate a fresh WAITING Request with matching session/request identity and
enough token extent; matching identity/length does not prove metadata reconstruction.

Use native `allocate_slots` with delayed caching and full-request-fit checking. Obtain fresh native
physical IDs; portable source IDs are never reused. Bind the actual allocation/manager/view owners and
check them around device fences and copies. Copy the decoded logical pages to the target's actual
views, including the zero spare tail. Read back and compare every restored value before acknowledging
the allocator's pending worker-zeroing list. Clearing that list earlier could leave a partial copy;
leaving it pending could erase restored values at the next worker step. Advance only the detached
request's KV frontier after verification.

The receipt reports a KV-only result. Request registration, metadata/RNG validation, checkpoint
restoration, activation and admission remain false. A future coordinator must compose these bytes with
request/input/position/sampling state, other stages, delivery/heard frontiers and fresh authority.

## Failure and discard

A proven no-effect capacity refusal reports no reservation. A failure after reservation reports an
uncertain outcome and retains pages; it never implies capacity release. An explicit discard first
revalidates exclusive ownership, zeroes all reserved pages, fences and verifies zero values, then
calls the actual native free path and checks its result. A partial or ambiguously acknowledged free
cannot be retried as confirmed cleanup. No destructor frees reservations.

This component assumes the caller's exclusive target barrier remains held. It does not manufacture a
platform lease from a local core generation. It retains no portable checkpoint or all-stage recovery
claim. Native runtime wiring, real Request/CachedRequestState/InputBatch reconstruction and target
handoff remain the next selected-path integration work.

## Evidence and limits

[CPU evidence](../verification/native-kv-target.md) exercises the pinned native page pool,
coordinator, full-attention allocator/free and Request constructor bodies with actual Torch storage.
Runtime constructors/config registries, pause/authority/device fences and sampling setup are isolated
collaborators. This is not a running complete vLLM engine or real MiniCPM inference. CUDA copy code is
authored but unqualified; installed dependencies, full-size memory budgets and GPU behavior remain open.
The 64-MiB component bound is unchanged. No normal serving API or complete capability flag is enabled.
