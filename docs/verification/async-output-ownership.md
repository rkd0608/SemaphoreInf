# Async output ownership: source and CPU evidence

2026-11-05. [ADR-034](../adr/0034-worker-async-output-ownership.md),
[reproduction](../../engine/README.md), [remaining gates](wave2-closeout-checklist.md).

The complete **eight-patch** candidate reconstructs from the pinned engine source and passes
**285 local CPU tests**, including **24 new output-ownership/report checks**. All **28 candidate files**
match the manifest. The 27 candidate Python files compile and pass engine Ruff and formatting;
platform engine-test/tool lint and formatting also pass. The Omni declaration ledger checks
**59 owners / 606 fields**, and the separate vLLM ledger checks **15 owners / 264 fields**. Neither
ledger is complete runtime state coverage or image dependency attestation.

The tests load actual pinned ModelRunnerOutput/AsyncModelRunnerOutput declarations and the new
ownership module. They exercise selected actual worker overrides/controls and the original
AsyncOutputFuture, AR output builder/get_output, upstream sampled-token finalization, generation
wrapper and payload snapshot wait methods. Real threads and CPU tensors are used. GPU worker
initialization, CUDA events/stream entry and model output construction are isolated collaborators;
controlled events allow a build or copy wait to be held in flight. No model or CUDA work is executed.

Specific evidence covers reservation before a worker call returns, pending consumption, successful
settlement, underlying-owner reference release, once-only concurrent consumption, construction and
consumption exceptions including cancellation-class exceptions, invalid result types, unknown tokens,
the 64-slot bound and reuse after successful settlement. Dropped wrappers and cancelled actual
executor Futures retain uncertain ownership; they never silently clear the registry.

The actual AR builder and upstream copy-event finalizer must both finish before settlement. Builder
and copy-fence failures retain uncertainty. The actual generation snapshot keeps its source references
until its copy wait finishes. The worker idle RPC refuses an unconsumed output before inspecting
payload maps, accepts successful tracked consumption and rejects missing/replaced registries. Existing
native report validation now also requires the explicit output-work settlement flag.

The complete suite reruns earlier ownership, barrier, thread, tensor and real POSIX SHM checks.
Test-owned threads/resources are cleaned up. No cloud call, model download, source upload, image build,
GPU allocation or new compute reservation occurred.

Two native upstream registry tests were added but **not run** in the local environment, which lacks
normal vLLM-Omni/vLLM runtime dependencies. They are not included in the 285 passing checks. Full
upstream integration, deployed executor behavior, CUDA copy behavior and performance remain unproved.

Uncertain abandoned/error outputs currently require worker replacement: no in-process reconciliation
or automatic token reset exists. Remaining batch/device/output delivery owners, transfer-manager and
connector internals, shared model/codec state and the independent whole-session verifier are open.
Typed checkpoint/restore, exact candidate image and integrated GPU qualification remain open too.

## Reproduce

Use the pinned sources and CPU environment in [engine setup](../../engine/README.md), applying all
eight patches. From the platform checkout:

```sh
SEMA_ENGINE_SOURCE=/absolute/path/to/patched-vllm-omni \
SEMA_VLLM_SOURCE=/absolute/path/to/pinned-vllm \
  /absolute/path/to/cpu-env/bin/python -m pytest infra/engine/tests/test_async_output_ownership.py -q
```

With the normal upstream development/import dependencies installed, the additional native L1 tests
can run from the patched engine checkout. They need no GPU, model weights or HF cache:

```sh
python -m pytest tests/worker/test_async_output_ownership.py -q
python -m pytest tests/worker/test_async_output_ownership.py -m 'core_model and cpu' --run-level=core_model -q
```

Those native commands have not passed here. No upstream CI or Buildkite job was launched.
