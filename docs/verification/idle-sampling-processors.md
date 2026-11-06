# Idle built-in sampling retirement: source and CPU evidence

2026-11-05. [ADR-043](../adr/0043-idle-builtin-sampling-retirement.md),
[reproduction setup](../../engine/README.md), [remaining gates](wave2-closeout-checklist.md).

All **17 patches** replay into a clean pinned engine checkout; **45 files** match the manifest.
The full CPU suite passes **712 checks**, including **40 new sampling checks**. The focused sampling/
last-feedback group passes **86 checks**. All **41 candidate Python files** compile and pass engine
Ruff/formatting; platform engine tests/tools pass Ruff/formatting and diff whitespace checks. The Omni
ledger remains **75 owners / 854 fields**. The vLLM ledger now checks **21 owners / 305 fields**,
including the processor container and three built-ins. Factory, interface and built-in source hashes
are pinned. These declarations do not prove exhaustive transitive ownership or active-state portability.

## Executed behavior

Tests load the actual pinned processor base, built-in constructors/update/apply methods, batch-update
builder and container; tensor allocations/kernels are real CPU operations. The H2D constructor helper
uses a CPU tensor collaborator; no CUDA/DMA context is initialized. Actual private sampling helper and
selected worker/native methods execute. Existing output registry code provides the real failure latch;
payload transport/device synchronization and scheduler observations are collaborators.

An actual add/remove lifecycle reproduces MinP's zero count with a retained nonempty previous view.
Explicit retirement drops that declared view, preserves its fixed buffer and leaves constants intact.
Weak references establish CPU view release; an externally retained alias deliberately survives and
the report denies external-alias absence. New real updates and apply calls still work after cleanup.
An empty typed processor container returns zero retired fields. Three built-ins retire five fields.

Active counts/maps/host configuration, pending updates, live worker requests, unknown/custom/duplicate/
mispartitioned processors, extra fields, broken SamplingMetadata/NumPy aliases, malformed sparse caches
and thinking-budget state refuse before synchronization or mutation. Tests cover synchronization and
late output/request/processor/view/worker-binding changes, including changes after the swap. Uncertain
outcomes poison the real registry, and another attempt refuses before a second device fence. Native
checks reject live scheduler ownership and malformed/overclaiming/wrong-stage/rank receipts.

The source serving contract documents this private utility and its limits. Self-review found no new
example, third-party dependency, hot-path copy or event-loop wait. Broad exception handling retains
uncertainty and rethrows. Existing idle-batch validation is reused. Full upstream runtime/pre-commit
and actual hardware suites remain unrun; this is not an upstream PR or production qualification.

## Cleanup composition handoff

The manager still calls `DuplexStagePort.verify_session_released`, whose inherited default returns
false. It must remain false until every required owner is independently covered. A positive scoped
receipt below cannot be promoted to whole-session absence or capacity release.

| Boundary | Available component control/evidence | Remaining composition work |
|---|---|---|
| Scheduler/request KV maps | Paused scheduler census and finished-state settlement | Cover remaining inherited/deferred owners and preserve request/generation identity across the complete barrier. |
| Sender/receiver/payload transport | Confirmed name cleanup, receiver drain, local mappings and adapter/worker loop fences | Callback-private state, peer/other-process owners and decoded aliases remain unresolved. |
| Worker outputs and step feedback | Output-work registry and six-field feedback retirement | Executor-held Future results/exceptions/callbacks, delivery queues and downstream aliases remain separate. |
| Sampling processors | This exact built-in idle request/cache-reference control | Fixed batch/device buffers, their contents, custom processors and thinking-budget holders remain separate. |
| Code2Wav references/graphs | Idle reference files/cache cleanup and opt-in Whole-Euler/HiFT/CFM/terminal Flow encoder controls | Other model/device aliases and actual CUDA/allocator behavior remain unverified; terminal encoder close requires a rebuilt stage. |
| Complete session release | No independent verifier is implemented | Compose every stage under the exclusive barrier with configuration-bound evidence, failure reconciliation and complete owner coverage before permitting admission release. |

The inherited core output-socket loop also retains its last output/encoded buffers across queue waits,
and keeps pending transport trackers separately. That source observation and inherited Future storage
need a dedicated ownership/drain review; an empty scheduler or settled worker registry does not cover
them. Fixed batch allocations are not automatically session snapshots or evidence of allocator release.
No new output-thread or Future cleanup is implemented by this patch.

The next major capability milestone remains a complete typed state export/import/activation/continuation
round-trip. Whole-session cleanup verification, private next-input heard comparison, measured allocator
profiles, integrated serving/image/dependencies, faults and the continuous hour remain open. Candidate
image stays null, current platform pins stay unchanged and paid qualification remains blocked.

No GPU, cloud action, image build, source upload, new reservation or publication occurred.

## Reproduce

Use the pinned sources and CPU environment in engine/README.md, apply the entire series, then run:

```sh
make test-engine-state SEMA_ENGINE_SOURCE=/absolute/path/to/patched-vllm-omni \
  SEMA_VLLM_SOURCE=/absolute/path/to/pinned-vllm \
  SEMA_ENGINE_PYTHON=/absolute/path/to/cpu-env/bin/python
```

Focused CPU checks after preparation:

```sh
SEMA_ENGINE_SOURCE=/absolute/path/to/patched-vllm-omni \
SEMA_VLLM_SOURCE=/absolute/path/to/pinned-vllm \
  /absolute/path/to/cpu-env/bin/python -m pytest infra/engine/tests/test_idle_sampling_processors.py -q
```
