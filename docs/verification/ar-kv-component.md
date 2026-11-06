# Full-attention KV component and explicit host-copy evidence

2026-11-05. [ADR-048](../adr/0048-full-attention-kv-component.md),
[provider map](wave2-state-provider-map.md), [remaining gates](wave2-closeout-checklist.md).

The private paused native/worker route now captures selected committed AR KV values, and the decoder
rebuilds detached logical pages on CPU. Stage0 also has an explicit host-copy provider in its worker
route. **893 full CPU checks pass**, including **76 KV cases**, an explicit host-copy regression and a
completed-turn guard regression. The affected component suites pass 125 checks. All **22 patches / 51
candidate files** reproduce; **47 Python sources** compile and pass Ruff/format. These are regression
counts, not a percentage of Wave-2 completion.

## What this proves locally

Tests use actual pinned FullAttentionSpec/KV allocation dataclasses and the native view/stride functions,
Request/CachedRequestState classes, local UniProc RPC, native/worker control bodies and real CPU tensor
storage. Constructors, weights, CUDA, complete native scheduler/worker startup and real pause/device
fences remain isolated. The same reviewed Python 3.12 CPU environment is used as the preceding evidence.

The native allocation tests construct shared backing and real per-layer views under LBHNC, BLNHC,
LHBNC and BF16 LBNHC layout/precision combinations. Source physical pages are deliberately out of logical
order. Uncommitted tail rows, extra reserved pages and unrelated source pages contain NaN. Portable
bytes capture only the finite committed rows; restored spare capacity is zero and source bytes remain
untouched. The typed portable metadata excludes native block IDs and pool size.

After restore, append one token to the detached logical pages and compare the real PyTorch
scaled-dot-product attention operation with the original committed values. Results match in the tested
CPU formats/layouts. One-token, exact-page and multi-page frontiers also round-trip. This verifies KV
component values/order and local attention continuation, not a full MiniCPM inference session.

An authoritative scheduler count of seven is captured while the source CachedRequestState still says
four. The native request/allocator/page plan is checked before and after capture. A changed frontier
refuses. Negative cases cover shared/null/missing pages, pending counters/updates/deferred frees,
incorrect backing/strides/tables, kernel splitting, shared layers, a worker frontier ahead of the
scheduler, nonfinite committed rows, forged dimensions/extents, foreign binding and digest corruption.
Malformed restore bytes refuse before tensor/page allocation in the tested cases.

Stage0's explicit host-copy callback is tested with actual blocking CPU copies and invalid callback
outputs. The copied image matches the prior CPU image exactly, including repeated tensor identity
semantics. CUDA branches have not executed. Neither a CPU callback nor a synchronization collaborator
establishes device stream/fence correctness.

## Limits that remain open

| Area | Current boundary |
|---|---|
| AR KV | One request/group, supported FullAttentionSpec and FP32/BF16. Quantized/hybrid/host/shared/kernel-split modes refuse. Actual selected-model runtime compatibility still needs attestation. |
| Restore | Detached CPU logical pages only. Native allocator reservation/remapping, request/input reconstruction, sampling/RNG and model/positional state are unfinished. |
| GPU | Device-to-host copy code is authored. No real GPU copy, host-to-device restore or model continuation is qualified. |
| Other stages | Thinker/audio-encoder component exists. Talker/Code2Wav state or independently verified drained-state reconstruction is still missing. |
| Coordination | No complete frontend-authorized all-component capture/publication, target installation or atomic activation. Input/output/heard frontiers and lease revalidation remain required. |
| Operational proof | Private heard-context/memory probes, full release verifier, reversible streaming pause, exact image/config/identity path, fault cases and the continuous hour remain open. |

The 64-MiB component ceiling can reject a larger configured context; it is not admission sizing. Host/
GPU peak memory includes copies and gather workspaces and must be measured. Local UniProc's timeout
argument is not a preemptive execution deadline. Component hashes detect corruption; authenticated
encrypted storage and authority checks remain external requirements.

The new native dependencies (`kv_cache_layout`, model layer-order helper and worker allocation/binding
utility source) are fingerprinted in the manifest. This attests reviewed source files, not installed
image dependencies. Candidate image remains null; complete recovery/admission/GPU flags stay false.

## Reproduce

Use the exact source/processor/dependency setup in [engine instructions](../../engine/README.md):

```sh
make test-engine-state SEMA_ENGINE_SOURCE=/absolute/path/to/patched-vllm-omni \
  SEMA_VLLM_SOURCE=/absolute/path/to/reviewed-vllm \
  SEMA_ENGINE_PYTHON=/absolute/path/to/cpu-env/bin/python \
  SEMA_PROCESSOR_SOURCE=/absolute/path/to/processing_minicpmo.py
```

Recorded full result: **893 passed in 49.96 seconds**. Focused KV target:
`python -m pytest infra/engine/tests/test_ar_kv_codec.py -q`, with source/dependency paths set.
No GPU/cloud action, source upload, image build, new allowance/reservation, commit, push or publication
occurred. A full Wave-2 attempt remains blocked; the work above does not authorize a paid retry.
