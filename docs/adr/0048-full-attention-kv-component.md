# ADR-048 — Capture committed full-attention KV rows and explicitly copy to host

Status: Experimental source implemented and CPU-tested, 2026-11-05. Extends
[ADR-047](0047-private-stage0-worker-capture.md), without enabling full recovery or GPU qualification.

## Decision

Add a private native/worker AR KV component route and `worker/ar_kv_codec.py`. Support one resident
request and one exclusive, nonquantized, causal full-attention KV group, FP32/BF16, with no kernel-block
splitting or shared layers. Refuse unsupported layouts/state instead of inferring a generic cache shape.

Use the scheduler's completed-token frontier. A worker CachedRequestState can legitimately retain
the preceding step's count; equality with that stale count would truncate a valid snapshot. Require
no in-flight/placeholding/stale-output tokens, queued streaming updates, deferred pages, null/shared/
duplicate/missing blocks or unrelated owners. Bind actual request/allocator/map/block objects and
recheck the plan after worker capture. Source page IDs are private routing data, never portable IDs.

The pinned runtime allocates shared backing with logical per-layer `[B,H,N,C]` views. Validate each
runner view against the actual pinned `create_kv_cache_views`, loaded layout/allocation records and
native layer ordering. Check dtype, shape, stride, offset and shared-storage binding; dimensions alone
are insufficient. Match the worker's page table to the scheduler plan and refuse a worker frontier
ahead of the authoritative completed frontier.

Gather complete committed pages in a batch and copy only the committed tail slice. Encode canonical
`[heads, completed_tokens, K+V content]` values per layer. Never export unused rows, page padding,
lookahead capacity or unrelated pages. The versioned typed envelope binds source model/profile/session/
request and logical geometry, with bounded metadata/payload and a digest. It contains no source page IDs.

Detached restore validates all identity/schema/extents and allocation bounds before allocating compact
CPU logical pages. Spare tail capacity starts at zero. This rebuilds component values in logical page
order; it does **not** allocate/remap a native KVCacheManager request or activate a model runner.
The 64-MiB private component ceiling is an engineering bound, not a measured maximum-context guarantee.

## Explicit host copies

Extend the Stage0 codec with an optional blocking host-copy provider. Default direct export still
requires CPU tensors unless an explicit provider is supplied. Check the original tensor byte budget,
identity and storage aliases before copying, and validate returned CPU dtype/shape before encoding.
Copy only committed audio-encoder KV rows, preserving repeated tensor references in the artifact.

The private worker route supplies the blocking Torch copy after its existing device synchronization
and owner checks, then rechecks ownership. Portable Stage0 bytes remain schema-compatible. Its private
reply scope becomes `stage0_host_component_only`; the engine extension version changes. Full checkpoint,
target-installed and admission flags stay false. CUDA copy code is authored, **not hardware-qualified**.

Both private component routes require the completed-turn/no-staged-prefill boundary. They do not commit
pending model samples, end requests, reset caches or introduce a public checkpoint operation.

## Remaining recovery work

Request/sampling/output/MRoPE/window metadata, RNG, native target allocation/page remapping, host-to-device
restore, Talker/Code2Wav state and coordinated activation remain separate required providers. So do
frontend authority/input/output/heard frontier composition, authenticated storage/publication and full
cleanup verification. Component capture cannot substitute for a complete checkpoint.

The source/image/platform/model/config must still be validated in the actual runtime. CPU attention
continuation is component evidence, not full-model generation, device synchronization, latency or
production readiness. See [verification](../verification/ar-kv-component.md). No paid execution is authorized.
