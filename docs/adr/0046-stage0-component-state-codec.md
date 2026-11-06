# ADR-046 — Typed Stage0 component state with detached CPU restore

Status: Experimental source implemented and CPU-tested, 2026-11-05. This implements the first codec
in the [selected state-provider map](../verification/wave2-state-provider-map.md). Complete all-stage
recovery, device copies, worker integration and activation remain unimplemented/unqualified.

## Decision

Add private `duplex/state_codec.py` in the engine patch series. `export_stage0_state` reads the actual
`_MiniCPMO45Stage0SessionState`, window units and explicit `StreamingAudioKVCache` at a caller-held
exclusive, settled boundary. `stage_stage0_restore` validates a component and constructs a detached
owner on CPU. It never inserts the result into the runtime's sessions, resumes work or returns capacity.
There is no public checkpoint RPC or new capability advertisement.

Require a completed turn, no staged prefill and no mismatched attempted/prepared append identity.
Preserve prepared caches, pending window/terminator/speech fields and append identities rather than
discarding them. Those local checks do not establish worker/transport quiescence. The caller must
eventually compose the real barrier and input/output/heard frontiers before capture or apply.

The trusted binding supplies native session identity, pinned model revision, profile digest, embedding
width/vocabulary and encoder KV dimensions. It is an identity/config expectation, not a lease token,
proof of effective runtime configuration or the platform's authority recheck. Source/default assumptions
cannot replace obtaining these values from the actual integrated target.

## Representation and refusal

Use a versioned bounded JSON metadata envelope, typed schema and contiguous binary tensor extents,
with component/per-extent SHA-256. No pickle, imported classes, arbitrary executable objects, raw
storage addresses, sockets or threads appear in the format. Validate exact schema, canonical encoding,
binding, sizes, extents/digests, finite values, token/embedding alignment, counters and supported owners.
Reject missing/extra owner fields, unknown values, unsupported cache representations and incomplete work.

CPU FP32/BF16 tensors retain their dtype and values. Repeated references to the same tensor retain
identity inside the restored component, with fresh storage detached from source state. Distinct tensor
views sharing storage are refused until a reviewed alias representation exists; copying them independently
would silently change semantics. Export only committed audio KV rows. Restore a fresh paged cache with
unused capacity zeroed, subject to an allocation bound. Opaque Transformers caches and CUDA tensors refuse.

The default serialized component ceiling is 512 MiB, metadata 2 MiB, 4,096 tensors and 100,000 nodes,
with additional sequence/audio/context bounds. These are engineering limits, not measured admission
profiles or a guarantee that the maximum configured context fits. Host peak includes source/artifact/
staging copies; the byte ceiling is not a total process-memory reservation.

Bind MiniCPMOProcessor/StreamingMelProcessorExact/MiniCPMAAudioProcessor to the reviewed complete source
hash. Reuse their snapshot helpers while validating buffer/frontier state and requiring the same mel
configuration and inherited feature-extractor instance configuration, including filter-array fingerprints.
Dynamic normalization fields are state. Unknown processor/mel fields or unsupported inherited config
objects refuse. Tokenizer/image/model assets remain trusted pinned shared assets; their actual image
loading and immutability are not attested by this source codec.

Validate the complete component before invoking a processor factory. That factory must return a fresh,
isolated target processor configured from trusted assets; a nonempty target refuses. Apply the validated
mel snapshot only to that target and return it inside the detached owner. Failed construction never
installs partial state. Engine/supervisor integration must enforce isolation and cleanup on failure.

Checksums detect corruption, not an attacker replacing both bytes and checksums. Authenticated encrypted
checkpoint storage, complete component manifests, lease validation and atomic activation remain external
requirements. Component bytes contain private model/audio/context state and are not logged.

## Limits and next integration

This is one actual component codec, not an all-stage checkpoint or a proof of model continuation.
Optional dynamic Stage0 reanchor fields and distinct storage views currently refuse; support must be
established against the selected runtime, not silently omitted. Processor source identity does not attest
Transformers dependencies or monkeypatches in a running image. CPU frontend tests isolate inherited call
plumbing and use test filter coefficients; full checkpoint processor/model quality is not qualified.

Next establish actual request/KV/RNG/Talker/Code2Wav survivors at the selected idle boundary, add their
providers and compose the target protocol with delivery/heard state. Device transfer/fences, native
configuration validation, complete absence verification, streaming pause and integrated GPU evidence
remain open. See [verification](../verification/stage0-component-state-codec.md).
