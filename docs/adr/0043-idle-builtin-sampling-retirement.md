# ADR-043 — Retire idle built-in sampling cache references explicitly

Status: Experimental source implemented and CPU-tested, 2026-11-05. Full session release,
portable state and integrated runtime/CUDA qualification remain open.

## Observed ownership

The pinned vLLM MinP processor's normal removal path can set its active count to zero while retaining
the preceding nonempty tensor view. Its apply method correctly bypasses that view when inactive;
this is not evidence of an inference correctness bug. It does mean a zero count alone cannot prove
that all declared request cache references have been retired. Sparse built-in processors also own
separate tensor caches in addition to their request dictionaries. Fixed buffers survive these caches.

## Decision

Add the private native `omni_settle_idle_sampling_processors(request_ids)` utility and its worker
control. It runs only at the existing idle paused local V1 boundary, after scheduler/page ownership,
worker requests/outputs/payloads, batch updates, generators and prompt/encoder owners have settled.
Thinking-budget state remains unsupported. It validates the exact pinned LogitsProcessors container,
its SamplingMetadata alias and the three reviewed built-ins: MinP, logit bias and minimum tokens.
Unknown/custom processors, duplicate types, wrong partitions, extra fields and malformed cache layouts
refuse. Active request counts/maps or nonzero MinP host configuration refuse without clearing them.

Prepare all replacement cache references before changing any owner. Synchronize, recheck idle owners
and identities, swap the declared caches to empty tensors/views, then recheck the exact expected
bindings and empty results. MinP retains its fixed backing buffer; sparse caches get fresh empty
tensors rather than empty views retaining old dynamic storage. Immutable constants stay resident.
Normal inference/removal behavior is unchanged; later ordinary updates can reuse these processors.

Uncertainty during replacement preparation, synchronization or retirement poisons the existing
output-work registry. Further idle verification refuses until worker reconciliation; there is no
automatic reset/retry. Initial busy or unsupported preconditions refuse before mutation. Native
controls validate the exact partial receipt, stage/rank and renewed scheduler ownership.

## Scope

The result covers declared built-in request state and cache references only. Fixed batch/device
buffers, their contents, allocator reservations, external aliases, custom processors, thinking-budget
holders, model state, executor Future/result/exception ownership and output transport remain separate.
All worker-wide absence, admission and allocator flags stay false. No complete release verifier or
checkpoint capability is enabled by this control.

Source and CPU validation exercises actual pinned constructors/update/apply methods and verifies the
observed retained view, explicit retirement and subsequent reuse. CUDA copy/synchronization/allocator
behavior still requires matching-image hardware tests. See [evidence and composition handoff](../verification/idle-sampling-processors.md).

This implements the user's authorized private engine prerequisite work. No new configuration/default,
third-party dependency, inference hot-path copy, platform image or upstream contribution is introduced.
No GPU, cloud action, image build, source upload, new reservation, push or publication occurred.
