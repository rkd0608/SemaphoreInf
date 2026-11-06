# Stage0 state codec: source and CPU evidence

2026-11-05. [ADR-046](../adr/0046-stage0-component-state-codec.md),
[selected profile](../../infra/engine/qualification/README.md),
[provider map](wave2-state-provider-map.md), [remaining gates](wave2-closeout-checklist.md).

Later extension: [explicit host-copy and KV component work](ar-kv-component.md) authors CUDA-to-host
copy support. This document records the earlier CPU component proof; device restore and all-stage
recovery remain unfinished, and no CUDA copy result is qualified.

The first actual Stage0 component codec now exports and restores real source-owned state into a
detached CPU owner. **16 focused checks pass; the full engine CPU target passes 784 checks**, including
the five previously separate profile checks. All **20 patches** replay from the pinned base, **49 file
fingerprints** match and **45 candidate Python sources** compile and pass Ruff/format. Omni owner drift
remains 82/883; vLLM remains 21/305. These regression/declaration counts are not a completion percentage.

## What executes

The new engine module executes directly with AST-selected, unchanged pinned Stage0/window/cache owner
classes. Tests also execute the actual native sliding-window reconstruction method and committed KV
write methods. They verify context, prepared append/result state, pending window/terminator state,
tensor identity sharing, fresh target storage and continued cache writes. Unused source KV capacity is
filled with NaN in a test; only finite committed rows are saved and restored spare capacity is zeroed.

The processor fixture verifies the full reviewed `processing_minicpmo.py` hash before extracting its
MiniCPMOProcessor, StreamingMelProcessorExact and MiniCPMAAudioProcessor classes. Their real streaming,
snapshot/restore, normalization and torch STFT methods run. The inherited Whisper call interface is
isolated and filter coefficients are a deterministic test matrix. No Transformers installation,
checkpoint filter assets, tokenizer, image processor or model weights are loaded. This tests codec/
frontend-state continuation, not the quality/equivalence of the full model's real audio features.

With 1,035-ms initial input, 1,000-ms subsequent units, 20-ms redundancy and 30-second/10-second sliding
configuration, save after 29 units and continue both source/restored processors across the slide.
CPU feature tensors, native counters/metadata and subsequent encoded component bytes match. Feature
normalization is copied into a fresh target extractor; source/target mutable state is separate.

Negative cases cover unknown Stage0/processor fields, opaque cache types, pending prefill/active turns,
partial appends, token/embedding mismatch, unsupported arbitrary values and distinct aliased views.
Corrupt digests, foreign session/profile bindings, forged shapes/offsets and extent digests refuse before
tensor allocation or target-factory invocation. Unknown wire fields and invalid state refuse before
the factory; changed source/configuration, inconsistent mel frontiers and component budgets refuse.
No malformed snapshot is installed into a runtime session.

The candidate manifest records only partial CPU Stage0 codec availability. Candidate image stays null;
full checkpoint, reversible pause, native whole-session release verification and GPU flags stay false.
The development profile's manifest fingerprint was refreshed; deployment choices are unchanged.

## Reproduce

Use the pinned checkouts and CPU environment from [engine setup](../../engine/README.md). Obtain the
public processor source at the exact URL/hash in `engine/state-owners.json:model_processor_source_review`
and pass its local file explicitly. This file is a CPU test input; it is not loaded as a complete model
package. The full target requires the path so the processor checks cannot silently skip.

```sh
make test-engine-state SEMA_ENGINE_SOURCE=/absolute/path/to/patched-vllm-omni \
  SEMA_VLLM_SOURCE=/absolute/path/to/reviewed-vllm \
  SEMA_ENGINE_PYTHON=/absolute/path/to/cpu-env/bin/python \
  SEMA_PROCESSOR_SOURCE=/absolute/path/to/processing_minicpmo.py
```

Recorded environment: Python 3.12.6, torch 2.13.0, numpy 2.3.5, msgspec 0.20.0, pytest 9.2.0,
PyZMQ 27.2.0/libzmq 4.3.5; profile resolution uses OmegaConf 2.3.0, PyYAML 6.0.3 and antlr4 runtime 4.9.3.
Full result: 784 passed in 35.47 seconds. Shared-memory/socket permissions are for local CPU tests.

## What remains

No complete all-stage round trip, GPU copy, actual model inference continuation, KV allocator remap,
Talker/Code2Wav/RNG codec, installed-target activation or supervised capture/apply is proved here.
The native session barrier and delivery/heard frontiers still need composition. Dynamic reanchor state,
unsupported tensor aliases/cache forms and actual inherited processor dependencies require selected-path
validation; they fail explicitly rather than being treated as empty state. This source codec is not
called from the normal serving path and does not change ordinary inference behavior.

Continue with actual selected-runtime ownership at the idle boundary and providers for surviving
per-stage state. Private heard context, allocator profiles, complete cleanup, integrated image/harness,
streaming pause, tested faults and the continuous hour remain open. No image build, network upload,
GPU/cloud use, new allowance/reservation, commit, push or publication occurred.
