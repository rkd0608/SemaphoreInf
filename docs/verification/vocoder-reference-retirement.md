# Idle vocoder references: source and CPU evidence

2026-11-05. [ADR-039](../adr/0039-idle-vocoder-reference-retirement.md),
[reproduction setup](../../engine/README.md), [remaining gates](wave2-closeout-checklist.md).

All **thirteen patches** reconstruct the source candidate. **39 files** match the fingerprints,
including the unchanged backend eviction/setup-key dependency. The complete CPU suite passes
**548 checks**, including **55 new reference-retirement checks**. All **35 candidate Python files**
compile and pass engine Ruff/formatting; platform engine tests/tools pass Ruff/formatting and diff
whitespace checks. The Omni ledger checks **65 owners / 698 fields** and the separate vLLM ledger
remains **17 owners / 288 fields**. The new vocoder field declarations remain unresolved for complete
state capture and graph ownership. Counts are source evidence, not runtime completeness or GPU readiness.

## What runs

The checks load actual prompt/state dataclasses and selected model/backend finish, pin-release,
eviction, setup-key and retirement methods. Real CPU tensors and local files establish ownership;
there is no model initialization, WAV decode or synthesis. Weak references show ordinary finish
clears request/prefetch owners while its warm runtime file and feature/setup tensor references remain.
The new explicit control removes those tracked files/cache entries; the tensor is released when no
other alias remains. Repeated retirement returns zero. A default cache entry and an externally held
tensor alias deliberately survive, while all broader absence flags stay false.

Tests cover active/unknown model owners and pins, optional setup holders, entry field/path/cache-ID
drift, symlinks/directories, orphan runtime cache keys, malformed cache layouts, full-preflight refusal,
bounded indexes, unexpected reference/temp files, no-op eviction/unlink, permission failures, uncertain
post-unlink observation and retry. Failed/uncertain entries remain in the registry; unknown files are
not deleted. The actual setup-key function produces both disabled-bucketing zero and enabled bucket
keys. Owner changes during retirement cannot produce a positive ACK.

Selected worker/native controls call those actual model methods. Device synchronization and some
payload/scheduler/RPC collaborators are isolated. A separate check uses the real output registry and
actual worker payload-idle method: pending asynchronous output blocks retirement, and successful
consumption permits it. Worker failure/replacement/role checks and native live/late/replaced ownership,
stage/rank/schema/count/scope/missing/extra/overclaiming ACK cases also refuse. Earlier tests exercise
the actual idle-local guard and pinned scheduler/page schemas; no cross-process runtime is initialized.

## Limits and next work

Model/backend construction is isolated to reviewed owner containers and selected source methods;
shared graph/resident codec buffers and transitive aliases are not inspected or freed. The byte files
are test sentinels, not an audio-quality experiment. CPU reference removal is not CUDA allocator,
zeroization, global file absence, production runtime or safe capacity-reuse proof. No full native
upstream suite, GPU model run, dependency/image attestation or throughput benchmark was run.

Whole-session cleanup still needs callback-private/other-process owners, remaining codec/model/
output/batch/device ownership and global composition with independent verification. Complete typed
save/restore/activation, heard/delivery frontiers, private heard/allocator probes and the integrated
image/runtime path remain open before GPU qualification. The release verifier still defaults to false.

No GPU, cloud call, image build, source upload, new reservation or publication occurred.

## Reproduce

Apply all thirteen patches with the pinned sources/CPU environment from engine/README.md, then run:

```sh
make test-engine-state SEMA_ENGINE_SOURCE=/absolute/path/to/patched-vllm-omni \
  SEMA_VLLM_SOURCE=/absolute/path/to/pinned-vllm \
  SEMA_ENGINE_PYTHON=/absolute/path/to/cpu-env/bin/python
```

For the focused regression after exact preparation:

```sh
SEMA_ENGINE_SOURCE=/absolute/path/to/patched-vllm-omni \
SEMA_VLLM_SOURCE=/absolute/path/to/pinned-vllm \
  /absolute/path/to/cpu-env/bin/python -m pytest infra/engine/tests/test_vocoder_prompt_retirement.py -q
```
