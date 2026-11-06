# Isolated native KV target reservation and verified discard

2026-11-05. [ADR-049](../adr/0049-native-kv-target-reservation.md),
[provider map](wave2-state-provider-map.md), [remaining gates](wave2-closeout-checklist.md).

Patch 23 installs decoded full-attention KV pages into fresh native target reservations and verifies
readback before acknowledging worker-zeroing markers. The target remains unscheduled and inactive.
It requires a caller-supplied fresh native Request and a held exclusive target barrier. It does not
capture/reconstruct that request's tokens, inputs, positions, sampling parameters or RNG, create its
CachedRequestState/InputBatch entry, or integrate a native restore control/public API.

The full CPU target passes **925 checks in 55.38 seconds**, including **32 focused target cases**.
All **23 patches / 52 candidate files** reproduce; **48 Python sources** compile and pass Ruff/format.
Omni's ledger checks **83 owners / 902 fields**; vLLM remains **21 / 305**. These are regression/drift
results, not a completion percentage or hardware evidence.

## Local proof

The 32 focused cases use the actual pinned BlockPool/free queue, FullAttentionManager, no-prefix
coordinator, KVCacheManager allocation/free methods and native Request constructor bodies. Registry,
unsupported-mode and sampling-constructor collaborators isolate package initialization; weights,
complete engine startup, authority/pause and device fences are not exercised. Native KV view creation
and actual CPU Torch tensor storage execute under four layout/precision combinations. The existing
source route supplies typed component bytes; target pages use fresh IDs `[1, 2]`, distinct from source
`[5, 2, 7]` ordering. Exact restored rows and zero spare tails match. Real Torch attention against
remapped values matches the source operation; this is not full-model continuation.

Tests cover native capacity refusal without reservation, corrupt bytes rejected before reservation,
failed device synchronization retaining ownership, modified page readback refusing KV readiness,
rebound native owners blocking discard, verified zero/native free and idempotent confirmed discard.
A native free that completes but loses its acknowledgement remains uncertain and cannot be retried.
The allocator's pending worker-zeroing queue is drained only after verified copy; no request is
registered or activated. Synchronization collaborators do not establish CUDA stream correctness.

## Remaining acceptance

Native Request/input/position/RNG metadata reconstruction and worker registration must precede any
handoff. Complete Thinker device apply, surviving Talker/Code2Wav providers (or verified drained-state
reconstruction), authority/frontier/storage composition and atomic all-stage activation remain open.
So do the independent whole-session release verifier, private heard-context/memory probes, effective
runtime/image attestation, full-size bounded transport/workspace sizing and actual hardware proof.

The new class owns local target reservations; its 19 fields are recorded as state to settle, never
portable checkpoint data. Owner-ledger drift checks are not complete heap or alias verification.
The profile lock is refreshed for manifest provenance; resolved deployment choices are unchanged.
Candidate image remains null, and complete recovery/release/admission/GPU flags remain false.

## Reproduce

Use the [pinned CPU setup](../../engine/README.md), then run the full `make test-engine-state` target.
For the focused cases, set `SEMA_ENGINE_SOURCE` and `SEMA_VLLM_SOURCE` and run
`python -m pytest infra/engine/tests/test_native_kv_target.py -q` in that environment.

No GPU/cloud execution, source upload, image build, new allowance/reservation, commit, push or
publication occurred. This component result does not authorize a paid retry or close Wave 2.
