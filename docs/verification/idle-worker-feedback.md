# Idle worker feedback: source and CPU evidence

2026-11-05. [ADR-035](../adr/0035-idle-worker-feedback-retirement.md),
[reproduction](../../engine/README.md), [remaining gates](wave2-closeout-checklist.md).

All **nine patches** reconstruct the candidate from the pinned base. The complete source CPU suite
passes **331 tests**, including **46 new feedback/disabled-runtime checks**. All **30 candidate files**
match the manifest. The 29 candidate Python files compile and pass engine Ruff and formatting;
platform engine tests/tools also pass lint and formatting. The Omni declaration ledger checks
**60 owners / 623 fields**, and the separate vLLM ledger **17 owners / 288 fields**. These counts do
not establish complete ownership, state portability, physical memory reclamation or GPU qualification.

The tests use the actual pinned InputBatch, BatchUpdateBuilder, LogitsProcessors and SamplingMetadata
definitions. Without initializing a model or GPU, they drive the real remove_request, condense,
refresh_metadata and sampled-token setter methods. Metadata allocation/device setup are collaborators.
After normal removal, weak references show that old CPU tensor objects remain retained. The actual
new retirement helper releases those references after the device-fence collaborator returns, while
preserving fixed shared batch tensors. A second retirement succeeds idempotently.

Other checks cover live/unknown request and sampling owners, orphan slots, retained generators,
prompt/encoder owners, pending batch updates, speculative rows, previous bindings, unsupported
thinking-budget state and missing reference schemas. Unknown speculative containers cannot count
as empty. Device-fence failure, reappearing requests, replaced batches/references and late outputs
refuse without clearing the old references. The actual output registry blocks the worker control
until successful consumption. Replaced registries also refuse.

Disabled-runtime tests use the actual constructor and connector-role predicates. A genuinely disabled
payload runtime is observable; required full-payload/producer/receiver configurations and partial
runtime/thread owners refuse. This supports the no-payload-runtime case without treating missing
required owners as absent.

Selected actual native utility/worker control methods run against scheduler/RPC/device collaborators.
They test pre/post scheduling checks and reject unpaused/live/late state, worker errors, missing or
malformed reports, wrong stage/rank/scope/count and overclaims. Whole-session admission stays false.
The full suite also reruns earlier tensor, thread, barrier, output-work and real POSIX SHM checks.

No CUDA event/driver behavior, model inference or full upstream runtime was exercised. Two native
upstream CPU precondition tests were added but not executed because the local environment lacks
normal engine runtime dependencies. They are not included in the 331 passing checks. Test-owned
resources are cleaned up; no cloud call, source upload, image build, GPU or new reservation occurred.

Remaining shared batch/device aliases, custom processor state, KV transfer-manager/connector
internals, all model/shared-codec owners and the independent whole-session release verifier remain
open. Complete typed checkpoint/restore, private heard-context and allocator proof, the integrated
candidate image and GPU qualification remain open. Paid-run gates and existing image pins are unchanged.

## Reproduce

Use the exact source revisions and CPU environment in [engine setup](../../engine/README.md), with
all nine patches applied. From the platform checkout:

```sh
SEMA_ENGINE_SOURCE=/absolute/path/to/patched-vllm-omni \
SEMA_VLLM_SOURCE=/absolute/path/to/pinned-vllm \
  /absolute/path/to/cpu-env/bin/python -m pytest infra/engine/tests/test_idle_worker_feedback.py -q
```

With normal upstream development/import dependencies installed, run the additional native L1 tests
from the engine checkout. No GPU, model weights or HF cache is needed by these tests:

```sh
python -m pytest tests/worker/test_idle_feedback.py -q
python -m pytest tests/worker/test_idle_feedback.py -m 'core_model and cpu' --run-level=core_model -q
```

Those native commands have not passed here. No upstream CI or Buildkite job was launched.
