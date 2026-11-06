# Native AR request capture, RNG staging and inactive KV composition

2026-11-05. [ADR-050](../adr/0050-native-ar-request-state.md),
[provider map](wave2-state-provider-map.md), [remaining gates](wave2-closeout-checklist.md).

Patch 24 supplies the native metadata provider missing from the preceding KV target. A private paused
native utility reaches the worker through the pinned local UniProc dispatcher and captures the actual
native Request and CachedRequestState. Detached restore uses native request/sampling constructors,
retains advanced request RNG and cross-checks the KV frontier before native reservation. It never
registers the worker request, restores scheduler waiting queues, applies process RNG or activates stages.

The full CPU suite passes **1,017 checks in 77.06 seconds**, including **88 request-state** and **36
native KV target** focused cases. All **24 patches / 53 candidate files** reproduce; **49 Python sources**
compile and pass Ruff/format. Omni's ledger checks **83 owners / 903 fields**; vLLM checks **22 / 348**.
These are regression/drift results, not a completion percentage or installed-runtime evidence.

## Proven locally

**88 focused request-state cases pass** across the existing four KV layout/precision variants. The
updated native target tests also cover actual WorkerWrapperBase binding and reject a direct worker
handle before reservation. Native constructors, paused utility/worker methods, UniProc dispatch,
Request's streaming update and real CPU Torch storage/RNG execute. Environment/config registries,
structured-output constructor plumbing, logging/tracing, complete runtime construction, native pause,
authority and device synchronization remain isolated collaborators. No weights or serving image run.

The tests capture a source at seven completed tokens while its cached worker counter remains four.
The segment output list is empty after native resumable-stop behavior, while all-token history still
retains the completed segment and its sampled terminator. The actual native next-input updater produces
the same causal history from the source and the staged request, discarding the old uncomputed terminator.
This tests native token-history behavior, not the full MiniCPM multimodal input builder or model inference.

An already-advanced private Torch generator produces the same subsequent draws after restore; simply
reseeding would fail that case. Process RNG is captured and staged, and restore leaves live process RNG
unchanged. Prompt tensors/masks, repeated tensor identity, stop/EOS settings and worker intermediate-data
aliasing round-trip. The actual native AdditionalInformation payload decoder is exercised, including
refusal of incorrect tensor extents before decoding the tensor.

A matching metadata/KV pair supplies the native target with a reconstructed Request, reserves fresh
physical pages and verifies restored KV; the cached target page IDs are then rebound while the target
remains inactive. A mismatched request identity/frontier refuses before native reservation. The helper
hands the caller the transaction before prepare so uncertain reservations remain reachable for cleanup.
This is component composition, not coordinated worker installation or full-model continuation.

Negative cases cover unknown owners/metadata, in-flight work, source routing references, unsupported
multimodal/M-RoPE state, malformed masks/counters/seeds/RNG, corrupt bytes, source RNG mutation during
host copy and metadata growth beyond budget before tensor copying. Image and tensor/node schemas,
canonical encoding and byte bounds are validated independently of native page allocation.

## Corrected evidence limit

The earlier KV tests used a direct worker handle. Pinned UniProc actually holds WorkerWrapperBase;
the old target guard would reject that native shape. Patch 24 corrects the guard and runs the pinned
wrapper constructor/forwarding in the target and metadata-route tests. It checks the wrapper remains
bound to the same worker/config/ranks. This strengthens the source/CPU evidence, but a fully initialized
native engine and device are still untested. Do not treat the earlier fixture as runtime qualification.

## Explicit limits

- Only the selected one-request, settled waiting-for-streaming-input path is implemented. Loading a
  different model, sharing a stage topology or passing fake conformance does not confer compatibility.
- No pooling/LoRA/grammar/thinking/custom sampling owner, multimodal-feature or M-RoPE provider exists
  here. Unknown state refuses. Actual MiniCPM data-plane compatibility must be observed in the candidate.
- Native Request is staged WAITING with computed frontier zero until KV preparation. Cached worker
  state remains detached. InputBatch registration, waiting-status/queue/counter reconstruction and
  scheduler handoff remain missing; manually changing status in a test is not production activation.
- Process RNG is staged only. Device RNG/copies are authored, not hardware-qualified; GPU numeric/model
  continuation cannot be inferred from CPU random draws or a synchronization collaborator.
- Thinker device apply and surviving Talker/Code2Wav state or verified drained-state reconstruction,
  all-component validation, delivery/heard frontiers, authority/storage and atomic activation remain open.
- The independent whole-session release verifier, private heard-context/memory probes, effective runtime
  and image attestation, bounded full-size transport/workspaces and actual GPU run remain open.

Operational Request event/metric objects are recreated, not claimed as recovered delivery/billing state.
Process addresses, old KV page IDs and source routing handles are not portable. The 64-MiB cap and
conservative metadata accounting can reject larger snapshots; peak copies/workspaces require actual
measurement. Local UniProc's timeout argument remains non-preemptive. Storage authentication and
platform ownership are external requirements; checksums alone do not establish either.

## Reproduce

Use the [pinned CPU environment](../../engine/README.md) and the full `make test-engine-state` target.
For focused execution, set `SEMA_ENGINE_SOURCE` and `SEMA_VLLM_SOURCE`, then run
`python -m pytest infra/engine/tests/test_request_state.py infra/engine/tests/test_native_kv_target.py -q`.

Candidate image remains null. Complete recovery/release/activation/admission/GPU flags stay false.
No GPU/cloud execution, source upload, image build, new compute allowance/reservation, commit, push or
publication occurred. Full Wave-2 qualification remains blocked; no retry budget is implied.
