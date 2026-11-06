# Quarantined parked AR installation and native next-input preparation

2026-11-05. [ADR-051](../adr/0051-quarantined-ar-installation.md),
[provider map](wave2-state-provider-map.md), [remaining qualification gates](wave2-closeout-checklist.md).

Patch 25 adds an actual parked scheduler/worker installation helper on top of the staged request and
verified native KV target. It preserves quarantine and PAUSED_ALL; no activation/public restore API is
provided. Native next-input metadata preparation works in the tested CPU path, but complete all-stage
save/restore and useful model continuation are still absent.

The full CPU suite passes **1,057 checks in 87.70 seconds**, including **40 new installation cases**;
**164 affected checks** pass. All **25 patches / 54 candidate files** reproduce; **50 Python sources**
compile and pass Ruff/format. Ledgers check Omni **84 owners / 915 fields** and vLLM **22 / 348**.
These are regression/drift checks, not a completion percentage or native runtime/GPU attestation.

## Focused evidence

**40 installation cases** pass across the existing four layout/precision variants. The affected request,
KV and installation suites pass **164 checks**. They use the actual pinned OmniARScheduler/native
Scheduler method bodies, native FCFS queues, native worker wrapper/core idle methods, allocator and
Request/CachedRequestState classes. The actual native InputBatch, BlockTable/MultiGroupBlockTable,
CpuGpuBuffer, batch-update builder, sampling metadata and CPU tensor storage are constructed/exercised.
Runtime startup fields, distributed group discovery, CUDA kernel warmup, tracing/logging, pooling
plumbing, thinking-budget initialization, authority and device synchronization are isolated collaborators.
No CUDA slot-mapping kernel, weights, complete serving image or model inference is executed.

Tests demonstrate:

- Install exact registered owner aliases, WAITING_FOR_STREAMING_REQ, holding/deferred queue membership
  and waiting-input counter, with an empty runnable batch and no native core work while PAUSED_ALL.
- Repeated confirmed install is idempotent; verified detach removes metadata/queue owners before native
  zero/free. Standalone KV discard cannot free registered owners behind the installer's back.
- Native next input keeps the confirmed token prefix, discards the old uncomputed terminator, decrements
  the streaming-input counter, and becomes runnable under the native scheduler's ordinary count rules.
  Native allocation adds the required page; worker streaming update and InputBatch construction rebuild
  actual token/frontier/page-table/sampling arrays without replacing or reseeding the restored generator.
- Restoring parked metadata leaves live process RNG unchanged, even if that RNG advanced after staging.
- Mutated staged causal history or advanced private RNG fails the original-component commitment before
  registration. Rebound owner maps cannot produce a positive installed receipt or free capacity.
- A lost quarantine gate, unexpected queue dispatch, failed post-registration fence, partial queue
  mutation or native free whose acknowledgement is lost cannot produce an activation/release claim.
  Uncertain installation/free cannot be blindly retried; objects/pages remain held for reconciliation.
- A valid portable mixed-prompt-mask snapshot is explicitly refused for installation because the pinned
  streaming updater does not replace those masks on append. Codec support alone is insufficient.

The continuation test deliberately invokes native metadata methods without an all-stage activation
coordinator. It does not run inference. Once another actor advances the request, the old parked-only
receipt refuses to certify it. The test uses the ordinary non-windowed token append; MiniCPM window
state, media input construction and quality/cadence continuity are separate required evidence.

## What remains before the full GPU attempt

This helper still needs native/public restore control and runner integration inside an all-stage
coordinator. Thinker device/session helper state and surviving Talker/Code2Wav state (or independently
verified drained-state reconstruction) must be installed before execution. Apply process/device RNG
at the correct guarded activation boundary, bind a coherent snapshot generation and input/output/heard
frontiers, revalidate authority and continue the actual model. The present digest checks mutable staged
request values; it does not prove atomic coherence of independently captured KV and metadata images.

The independent whole-session cleanup verifier, private next-input heard-context comparison,
per-session/shared resource measurements, full-size transport/workspace bounds, runtime/dependency
attestation, exact serving image and fail-fast qualification harness remain open. The full-run contract
still requires a useful continuous one-hour session and its functional/fault/resource checks after
separately approved compute. This CPU result does not lower those gates or make hardware qualification
ready. No near-complete ETA follows from counts of tests, patches or owners.

Native request events/metrics and fixed engine buffers are not a recovered delivery/billing ledger.
The model/global cleanup gate remains separate from verified AR-only detach. Other installed components
must be removed by the future coordinator before the KV transaction can return to isolation. Unknown
owners keep the target nonemitting and native reservations conservative.

## Reproduce

Use the [pinned engine CPU environment](../../engine/README.md) and the full `make test-engine-state`
target. For the affected suites, set `SEMA_ENGINE_SOURCE` and `SEMA_VLLM_SOURCE`, then run
`python -m pytest infra/engine/tests/test_ar_restore_install.py infra/engine/tests/test_request_state.py infra/engine/tests/test_native_kv_target.py -q`.

The profile lock changes source provenance only; resolved deployment choices are unchanged. Candidate
image stays null, complete checkpoint/activation/release/admission/GPU flags stay false, and no GPU/cloud
execution, image build, source upload, new allowance/reservation, commit, push or publication occurred.
