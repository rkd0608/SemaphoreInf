# ADR-033 — Observe worker payload loops outside their I/O frames

Status: Experimental source implemented and CPU-tested, 2026-11-05. Partial ownership evidence;
complete worker absence, checkpoint/restore and hardware qualification remain open.

## Decision

Request-map removal and zero pending-send counts do not establish that worker payload I/O has
finished. A read can still be running after cancellation, and a sender decrements its count before
completion callbacks return. These owning frames can retain payloads while the maps appear empty.

Use a shared process-local PayloadIOFence around complete receive/send iterations. Put payload-bearing
work in separate iteration functions so their local references are released before leaving the fence;
keep idle event waits outside it. Preserve receive wakeup-generation waiting and send retry behavior.
Shutdown wakes parked iterations, without claiming to interrupt a blocked read or stop its thread.

Observe only from the paused model-owner thread. Observation refuses immediately if an iteration is
active, another observer holds the fence, a loop failed or shutdown started. While observing, new
iterations park. Require the expected thread layout and empty declared payload maps, queues, cursors,
registration tokens, pending counts, metadata and optional watermark state. Even an empty queue or a
zero count stored under a request key is remaining state. Never clear evidence to make a check pass.

The private native omni_inspect_worker_payload_idle utility requires an idle paused local TP1/PP1/DP1
stage, retired selected scheduler/page ownership and an empty scheduler request map. Its worker RPC
requires empty request, batch and intermediate owners and no execute-model state; it rechecks those
owners after observation. Native scheduling/page checks also run again before returning the report.
Malformed, missing, wrong-stage/rank or overclaiming worker reports are rejected.

## Proof boundary

This is an instantaneous observation of two payload-loop iteration frames and declared maps. It
releases its local observation gate on return; the caller must retain the native exclusive pause.
It does not drain delayed model-output builders or device copies, inspect KV transfer-manager or
connector internals, establish packet replay safety, unmap all readers or prove whole-session absence.
Idle waits can still call connector readiness methods; those connector internals are outside this scope.
No automatic retry or new polling coordinator is introduced by the observation API.

The report keeps async_model_outputs_verified, kv_transfer_manager_verified,
worker_transfer_absence_verified and admission_eligible false. The normal release verifier still
defaults to false. This adds an ownership observation needed for a future complete verifier; it does
not finish that verifier or change client capabilities, image pins or GPU spending authorization.

See [CPU evidence](../verification/worker-payload-idle.md) and patch 0007 in engine/. Private source
development only; no upstream contribution or publication is part of this work.
