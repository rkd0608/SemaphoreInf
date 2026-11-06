# ADR-050 — Capture native AR request metadata and stage its RNG without activation

Status: Experimental source implemented and CPU-tested, 2026-11-05. Extends
[ADR-049](0049-native-kv-target-reservation.md); full Wave-2 recovery/GPU qualification remain open.

## Selected-path requirement

The previous native KV target requires a separately supplied fresh native Request. KV values alone
cannot recreate the causal token history, prompt embeddings/mask, sampling settings, cached worker
metadata or an already-advanced random stream. The next streaming update also depends on native
waiting status and queue counts. A new request with the old seed would not preserve its RNG position.
Implement this named provider before attempting worker registration and coordinated activation.

## Decision

Add `worker/request_state.py` and a private keep-paused native utility → verified local UniProc → worker
capture route. The native core makes/rechecks its existing authoritative KV/request plan. Only this
verified in-process route passes a native Request reference to the worker; the result contains portable
bytes, never that object or source page addresses. The existing worker/device/completed-turn guards
remain in force. No public checkpoint/restore capability is enabled.

Support one settled native Request waiting for streaming input, the selected causal full-attention path
and the corresponding CachedRequestState. Preserve native prompt/all/output histories separately: a
resumable stop clears the segment output list while retaining causal tokens. Preserve worker history
and its possibly lagging computed-token counter, prompt embeddings/masks, explicit intermediate data,
external request identity and supported sampling settings. Recreate native read-only token-list wrappers
through the actual constructor rather than serializing objects. Recreate operational event/metric
objects; these are not delivery/heard receipts. Scheduling sequence fields must be zero on this path.

Fingerprint and validate all 43 SamplingParams fields and construct through the pinned native class.
Refuse unsupported structured output/thinking/custom sampling state, pooling, LoRA, multimodal-feature
owners, M-RoPE, pending work, opaque dynamic fields and live source routing references. The MiniCPM
native data-plane path must satisfy these restrictions at runtime; its compatibility is not assumed
from these CPU checks. This provider does not establish support for other model classes.

Capture request-local Torch generator state plus CPU/process-device RNG state under the caller's
settled device boundary. Restore a fresh private request generator with `set_state`, retaining its
advanced position. Stage process RNG without installing it. A future all-stage activation coordinator
must apply process RNG at the appropriate guarded boundary. Model-specific RNG outside these owners
still needs its own provider. CUDA code is authored but hardware-unqualified.

Use a strict typed MessagePack tree and tensor table with a version/binding envelope and global digest.
Enforce metadata, nodes, dimensions, tensor extents and aggregate byte limits before expensive copying
or native page reservation. Canonical encoding refuses duplicate/unknown metadata. The 64-MiB component
limit is an engineering bound, not measured full-profile sizing. No pickle or data-selected constructor
is used. Digests do not replace authenticated encrypted storage or platform lease checks.

Staged restore creates detached native Request/CachedRequestState objects and private RNG. The Request
remains WAITING with a zero KV frontier until the native KV target verifies its fresh reservation/copy.
A composition helper validates request identity and completed-token frontier against the KV image
before handing the caller an inactive transaction. The caller owns the transaction before prepare,
including any uncertain failure. Worker registration, waiting queues/counters, process RNG installation,
other-stage application and authority revalidation must precede any real activation.

## Observed native-wrapper correction

The pinned UniProc executor owns WorkerWrapperBase, whose `worker` is the actual GPU worker. The prior
KV target guard compared `driver_worker` directly with that worker; its old CPU fixture used the same
direct handle and therefore missed the native mismatch. Correct the guard to bind the real wrapper,
its actual worker/configuration and rank throughout the transaction. Update fixtures to execute the
pinned wrapper constructor/forwarding and add an explicit direct-handle rejection regression.
This corrects an observed selected-path integration gap; it does not justify an unrelated owner sweep.

## Evidence and remaining work

[Request-state evidence](../verification/native-ar-request-state.md) records native constructors,
actual paused dispatch bodies, RNG/streaming continuation, KV composition and refusal tests on CPU.
This does not exercise complete engine startup, weights, real pause/device synchronization or inference.
Complete worker/InputBatch installation and scheduler handoff, Thinker device apply, Talker/Code2Wav
providers, all-stage activation, cleanup/context/memory probes and the exact qualification image/harness
remain required. No GPU allocation, image build, upload or paid retry is authorized by this ADR.
