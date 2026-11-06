# ADR-035 — Retire last-step worker references behind an idle device fence

Status: Experimental source implemented and CPU-tested, 2026-11-05. Selected reference retirement;
complete resource absence and checkpoint/restore remain open.

## Decision

The pinned InputBatch removal/condensation/metadata-refresh lifecycle can leave previous sampled
tokens, sampled host tokens and their copy event attached to an empty batch. The Omni runner also
retains its last model output and scheduled-count metadata. Successful output consumption does not
remove these distinct references. Add an explicit control for retiring them at an exclusive idle boundary.

The native omni_settle_idle_worker_feedback utility requires an idle paused local TP1/PP1/DP1 stage,
empty scheduler requests and retired selected scheduler/page ownership. Its worker control first
requires the existing payload/output-work idle checks and an exact observable V1 InputBatch schema.
All declared request/sampling maps, generators, prompt/encoder owners and previous request bindings
must already be empty. Normal batch removal, condensation and metadata updates must have completed.
Pending updates are refused, not applied or discarded by this control. Thinking-budget holders are
explicitly unsupported; custom processor-private state is not certified by this operation.

Synchronize the worker device, then repeat output/payload and owner checks and compare the selected
reference identities. Only then set the following six fields to None:

- InputBatch.prev_sampled_token_ids
- InputBatch.sampled_token_ids_cpu
- InputBatch.async_copy_ready_event
- InputBatch.prev_req_id_to_index
- OmniGPUModelRunner._omni_last_model_output
- OmniGPUModelRunner._omni_num_scheduled_tokens_np

Release temporary old-reference ownership before constructing the receipt. The native core validates
the exact scope/stage/rank/count and explicit false absence/admission flags, then repeats scheduler
checks. Failed device synchronization or changed ownership cannot produce a successful ACK. The
operation is idempotent after a successful retirement and adds no work to normal inference steps.

## Constructor-disabled payload transport

Some stages do not initialize a worker payload runtime. Use the same needs_omni_connector predicate
as the runner constructor to verify this case. Require no initialized or partially initialized runtime
owners. Required-but-missing runtime state remains an error; an explicit false initialization marker
is not evidence that no work started. Keep separate KV transfer-manager verification false.

## Proof boundary

This retires selected Python references after a device fence. It does not release fixed batch tensors,
clear custom logits-processor state, zeroize storage, establish allocator byte counts or release model
session/codec state. Aliases in other owners can retain storage. Device waits can block or fail; caller
timeouts remain uncertain and are not successful reclamation. The caller retains the native exclusive
pause and must check its authorized generation around the complete future lifecycle operation.

Whole-session resource absence, verify_session_released, checkpoint export/import and admission
release remain unimplemented/default-false. No configuration's GPU behavior is qualified here.

See [CPU evidence](../verification/idle-worker-feedback.md) and patch 0009 in engine/. No cloud
action, source upload, image build, GPU allocation, new compute reservation or upstream publication.
