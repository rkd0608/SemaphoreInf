# Deferred host-sample settlement: the next selected-path engine requirement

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
