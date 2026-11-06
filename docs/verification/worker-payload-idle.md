# Worker payload idle: source and CPU evidence

2026-11-05. [ADR-033](../adr/0033-worker-payload-idle-observation.md),
[reproduction](../../engine/README.md), [remaining gates](wave2-closeout-checklist.md).

The **seven-patch** source candidate passes **261 CPU tests**, including **34 new worker payload-idle
checks**. All **26 candidate files** match their manifest hashes. All 25 candidate Python files compile
and pass engine Ruff and formatting. The Omni ledger checks **53 owners / 569 fields** and the pinned
vLLM dependency ledger remains **12 owners / 238 fields**. These declarations remain incomplete state
coverage; the passing counts do not establish CUDA behavior or a production capability.

The new checks execute the actual fence module and selected real receive/send loops, iteration methods,
sender/count cleanup, worker RPC and native utility. Connector I/O, completion/sink timing and scheduler
observations are controlled collaborators; no vLLM/model initialization or device execution occurs.
Real threads and weak references establish these specific transitions:

- With no queued send and a zero/removed pending count, a blocked completion still owns a payload and
  the observation refuses. After the actual sender iteration returns, the payload is no longer retained.
- After receive registration removal, a poll/sink frame still owns its payload and blocks observation.
  Payload-free idle waits are outside the fence and do not block observation.
- New iterations park during observation; concurrent observations refuse. Observation exceptions
  release the gate, failed loops cannot acknowledge and shutdown invalidates an ongoing observation.
- Remaining queue/count/token/metadata/optional owners, unknown layouts, dead threads, stopping and
  synchronous transport configurations refuse without clearing evidence.
- Worker live request/batch/intermediate/sampling owners refuse; reappearing ownership is detected.
  Native controls reject live/reappearing scheduler state, remaining pages, unpaused controls,
  worker failures and malformed or overclaiming reports.

The full target also reruns the earlier tensors, barrier, SHM, generation-fence and receiver checks.
Test-owned threads and local POSIX resources are cleaned up. No cloud service, source upload, image
build, model weights, GPU allocation or new compute reservation was involved.

The patch adds two upstream fence tests with CPU/core marks. An attempt to collect them in the local
CPU environment failed because importing vllm_omni requires the unavailable aenum dependency before
test execution. They are **not counted as passed**. The 261 checks are exclusively the platform's
isolated engine-source suite; full upstream runtime tests remain unrun.

Complete delayed-output ownership, KV transfer-manager and connector internals, shared model/codec
state, independent whole-session release, typed checkpoint/restore, exact image attestation and
integrated GPU qualification remain open. This observation cannot independently enable admission or
capacity reuse. Current image pins and paid-run blocks are unchanged.

## Reproduce

For the platform checks, use the pinned checkout and Python/CPU dependencies described in
[engine setup](../../engine/README.md). From the platform repository, after applying all seven patches:

```sh
SEMA_ENGINE_SOURCE=/absolute/path/to/patched-vllm-omni \
  /absolute/path/to/cpu-env/bin/python -m pytest infra/engine/tests/test_worker_payload_idle.py -q
```

For the two additional upstream tests, use an engine development environment with its normal import
and test dependencies installed; no GPU, model weights or HF cache is needed by these tests. From
the patched engine checkout, the focused and CI-style L1 commands are:

```sh
python -m pytest tests/worker/test_payload_io_fence.py -q
python -m pytest tests/worker/test_payload_io_fence.py -m 'core_model and cpu' --run-level=core_model -q
```

Those upstream commands have not passed here; collection stopped at the missing dependency above.
No Buildkite run or upstream CI change is part of this private extension.
