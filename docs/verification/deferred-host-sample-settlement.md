# Deferred host-sample settlement: the next selected-path engine requirement

**Latest correction and hardware boundary:** [the v0.27 H100 run failed before capture/resume](settlement-hardware-result-20261106.md)
because the new provider read append identity from media instead of the actual native outer mapping.
The whole native row builder reproduces the failure; patch 29 / **v0.28** corrects it while preserving
stale/alias/fence refusal. **1,105 engine CPU tests**, including 28 settlement cases, and **164 harness
tests** pass. No corrected exact-image or GPU retest occurred; all owned containers terminated and
the one-attempt reservation is retained. The implementation/evidence checkpoints below are historical.

**Subsequent implementation, 2026-11-06:** patch 28 / experimental v0.27 implements the explicit
private orchestrator → native core → worker host-settlement operation in
[ADR-054](../adr/0054-deferred-host-sample-settlement.md). All-stage keep-pause precedes settlement;
read-only Stage0 capture reuses its original boundary checks afterward. The worker retains the
original pending owner on ambiguity, verifies native host/RNG outcomes and preserves row bindings.
Core/frontend dispatch markers remain sticky across failed or late RPC outcomes; uncertain
settlement forbids capture, native resume and close/reuse until process retirement. The source and
profile lock are updated; no capability is promoted. The workplan below records the original failure
and remains the hardware acceptance map. The previous v0.26 resident pass did not test this new code.

Focused CPU evidence: **23 passing settlement tests**, including the actual orchestrator, three
collaborator stage-pause ACKs, pinned UniProc/core/worker dispatch, actual native host bookkeeping,
actual read-only capture/CPU restore, private generator rewind/preservation and idempotent receipts.
Failure cases cover mixed ownership, stale input/operation generation, active output/model work,
event failure, partial host mutation, postcondition failure, missing receipts, timeout, cancellation,
lease/frontier changes, output during settlement and late success. Events/transport/authority are
collaborators; these tests do not execute a CUDA event or a loaded model.

Final verification on the v0.27 source: **1,100 engine CPU tests pass in 91.64 seconds**, including
all 23 settlement tests and complete patch-series reconstruction. **147 validation-harness tests**
pass separately in 4.12 seconds. All 28 patches / 55 source files and the profile lock verify;
the reviewed owner census is 84 owners / 919 fields, without a completeness claim. Changed native
sources compile and pass their Ruff checks; new tests/conftest pass lint and format checks.
The first restricted full run could not create OS shared-memory objects; the permitted local run
then exposed a missing new-file marker in patch 28. That packaging error was corrected before the
final fully passing run. No test was skipped to conceal either failure.

Current manifest SHA256: `7696bb177b282579f8641a0b59795a7c0959df5d40bc2e61a1b475bbf5eb09d5`.
The resolved deployment/model/base-engine pins are unchanged; the manifest hash in the profile lock
changes with this source candidate. Candidate image remains null and GPU/all-stage qualification
flags remain false. Budget reservations remain $54.876661 under $54.893328, with no further GPU
attempt under the completed continuation. The next software gap is coordinated all-stage/device
application and activation, including Talker/codec state and process RNG; actual-device settlement
and complete capture remain unqualified. This provider does not make a full recovery claim.

2026-11-06. **Workplan and reproduced boundary, not an implemented provider.** This follows the
[third autonomous H100 attempt](gpu-checkpoint-20261106g.json). It adds no GPU qualification flag
and does not waive the existing full Wave-2 contract.

Subsequent same-date [A10 component evidence](cheap-gpu-and-resident-baseline-20261106.md) confirms
native host-commit/private Philox rewind with real CUDA events on small callback fixtures, plus
native KV codec copies and attention continuation. It **does not implement this settlement provider**
or its failure/poisoning state machine. The separate H100 resident baseline does not invoke component
capture and cannot replace the quiesce → settle → capture acceptance below.

## Evidence from the actual engine

The v0.26 model produced real audio and two fresh, naturally completed responses after six input
chunks in the same persistent session. Read-only inventories for stages 0/1/2 succeeded. The native
keep-pause receipt had positive input sequence 8 and accepted model-output sequence 66. Paused
scheduler diagnostics reported zero in-flight tokens, zero output placeholders and zero pending
streaming updates for the selected Stage0 request, with 14 exclusive non-null page references.
Those are ownership observations, not measured per-session allocator/admission costs.

The real native → worker capture route then refused `stage0_capture_model_work_pending`. The
inventory records a live `_MiniCPMO45PendingSamples` owner, a CUDA event, a host int64 tensor of
shape `[1, 3]`, row bindings and rewind callbacks. The grouped capture predicate checks several
owners; the deferred sample is a definite blocker, without assuming every other predicate is clear.
No component bytes were exported, and no resume/continuation assertion was reached.

`MiniCPMO45OmniForConditionalGeneration._commit_minicpmo45_duplex_pending_samples` applies the
completed step's deferred host updates on a subsequent model call. A device synchronization alone
does not execute that Python bookkeeping. The code waits on the recorded event, applies generation/
terminator updates and conditionally rewinds the private generator to match the synchronous path.
Its `session_ids` filter determines whether a batch intersects selected sessions; it does not promise
isolated per-session mutation inside a mixed batch.

The native helper clears its pending field **before** waiting on the event. If event waiting or a
later callback fails, another call can find an empty field without having completed the first update.
Consequently, simply calling that helper inside the current read-only capture method, clearing the
field, ignoring it, sending extra input, or blindly retrying is not a valid settlement receipt.

## Required bounded implementation

1. Add an explicit **quiesce settlement operation** on the owning worker thread, reached through a
   named primitive-only native utility. Keep component export read-only. Require the existing local
   V1/TP1/PP1/DP1, dedicated-session and native keep-pause conditions, idle worker/output execution,
   the pinned implementation, exact pending-owner schema and stable row/session/input identities.
   Refuse an unrelated or mixed-session batch on this first supported path.
2. Retain the original pending owner and operation/generation identity until settlement is confirmed.
   Fence the device/event, execute the pinned host-commit semantics once, and verify that expected
   row bindings, model state and private RNG outcomes agree. Recheck *all* capture preconditions;
   draining this owner does not prove the rest are ready. Do not infer success from an empty field.
3. Represent partial/failed/timed-out settlement as an explicit uncertain generation. It must block
   capture publication, capacity reuse **and native resume** until verified reconciliation or process
   retirement. The current barrier permits resume from some uncertain pause states, so extending
   quiesce with host mutations requires a distinct settlement receipt/poison guard and an audit of
   every resume/output/input path. A capture exception alone is insufficient.
4. Compose all-stage pause ACKs, settlement receipts and coherent source frontiers in the native
   barrier. Revalidate platform/native authority before declaring the snapshot boundary ready. Only
   then capture the supported Stage0/KV/request components and test resident continuation. Preserve
   uncertainty on every failed device event, host update, RNG rewind or receipt check.

This is a concrete missing provider on the selected path, not an optional cleanup sweep or a request
to support all engine variants. Its state machine must be implemented and checked before another
hardware capture attempt. Ordinary concurrent serving remains a separate experiment; this dedicated
settlement design does not imply shared-engine checkpoint support.

## CPU and hardware acceptance

Five [focused tests](../../infra/engine/tests/test_deferred_sample_boundary.py) execute the actual
pinned pending-owner and host-commit method with CPU tensors, a real CPU generator and a collaborator
CUDA event. They verify event-before-update ordering, generation versus rewind paths, saved binding
restoration, one-time application, refusal to touch a nonintersecting batch, and the empty-field
ambiguity after an event failure. These are source-level diagnostics, not CUDA or settlement-provider
qualification. The last complete engine suite is **1,072 passes**; these five are additional focused
checks. **70 validation-harness checks** pass, including the named primitive RPC path.

Before hardware, add provider tests for selected/mixed batches, stale owner/generation, real event
failure, partial callbacks, repeated/late receipts, poisoning, forbidden resume/publication, unchanged
normal inference and successful complete revalidation. Then use a short bounded hardware run for
quiesce → settle → capture → resident resume → new audio, preserving all failure evidence.

All three GPU attempts in this continuation have terminated. Their retained compute envelopes total
**$8.499999** under the agent-announced **$9** cap; historical plus current reservations total
**$48.549995** against **$49.05**. Actual billing is unverified. No further GPU allocation was started.
Full checkpoint restore/activation, other-stage providers, independent release, private heard-context,
memory/admission measurements, concurrent-session proof and the continuous-hour gate remain open.
