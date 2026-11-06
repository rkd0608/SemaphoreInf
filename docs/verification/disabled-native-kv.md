# Disabled native KV transfer: source and CPU evidence

2026-11-05. [ADR-036](../adr/0036-disabled-native-kv-observation.md),
[reproduction](../../engine/README.md), [remaining gates](wave2-closeout-checklist.md).

All **ten patches** reconstruct the candidate from the pinned engine base. The complete source CPU
suite passes **396 tests**, including **65 new disabled-KV checks**. All **32 candidate files** match
the manifest. The 31 candidate Python files compile and pass engine Ruff and formatting; platform
engine tests/tools also pass lint and formatting. The Omni ledger checks **63 owners / 655 fields**;
the separate vLLM ledger remains **17 owners / 288 fields**. None of these counts is complete runtime
ownership coverage, image dependency attestation or hardware qualification.

The tests load actual pinned OmniKVCacheConfig, OmniKVTransferManager, KVTPTopology and runtime
callback definitions. They invoke the real manager constructor/factory on CPU, with TP-rank detection
as a collaborator. The actual stage routing resolver and engine-argument injection functions produce
a nonempty sender connector configuration; the native KV manager remains disabled and observable.
A factory sentinel and unchanged lazy-resource fields confirm that inspection creates neither a
connector nor a cached topology context.

The actual manager discard method removes a future while a real CPU executor job remains held in
controlled I/O. An empty future map cannot produce a positive disabled-mode result. After the job
finishes and the actual shutdown method clears the executor, the unsupported prefetch mode still
refuses. The test-owned executor is joined; this is not a GPU prefetch/drain test.

Other checks cover AR/generation layouts, initialized/constructor-disabled payload cases, standard
callback bindings, declared/effective enabled modes, retained runtime owners, pending futures,
closed/failed markers, alias disagreement, unknown manager/configuration/topology fields, malformed
callbacks, nonlocal rank mapping and bounded primitive metadata. Cyclic/opaque/oversized metadata
refuses without invoking opaque object operations or creating resources.

Actual selected worker/native control methods run with scheduler/RPC/payload collaborators. Tests
reject busy state, replaced registries/aliases, changed settings, unpaused/live/late scheduler state,
remaining pages, worker failure and malformed/overclaiming ACKs. The real output registry also blocks
the worker control until asynchronous output consumption completes. Report content is bounded metadata;
payload connector internals, whole-worker absence and admission flags remain false.

The full suite reruns earlier ownership, barrier, tensor, thread, output and real POSIX SHM checks.
Full engine initialization, actual model weights, deployed effective configuration, CUDA transfer,
device memory and full upstream runtime tests remain untested. Two native upstream CPU precondition
tests were added but not executed because the local environment lacks normal engine dependencies;
they are not included in the 396 passing checks. No source upload, cloud action, image build, GPU
allocation or new reservation occurred.

The disabled-native-KV component now has a reproducible implementation and local tests. Full cleanup
still needs payload connector and remaining model/codec/batch/device/output owners reconciled and the
independent verifier wired. Checkpoint/restore, private heard-context/allocator probes, integrated
image and full GPU qualification remain open. Existing image pins and paid-run gates are unchanged.

## Reproduce

Use the exact sources and CPU environment in [engine setup](../../engine/README.md), with all ten
patches applied. From the platform checkout:

```sh
SEMA_ENGINE_SOURCE=/absolute/path/to/patched-vllm-omni \
SEMA_VLLM_SOURCE=/absolute/path/to/pinned-vllm \
  /absolute/path/to/cpu-env/bin/python -m pytest infra/engine/tests/test_disabled_kv_transfer.py -q
```

With normal upstream development/import dependencies installed, the additional native L1 checks can
run from the engine checkout. No GPU, model weights or HF cache is needed by these tests:

```sh
python -m pytest tests/worker/test_disabled_kv_transfer.py -q
python -m pytest tests/worker/test_disabled_kv_transfer.py -m 'core_model and cpu' --run-level=core_model -q
```

Those native commands have not passed here. No upstream CI or Buildkite job was launched.
