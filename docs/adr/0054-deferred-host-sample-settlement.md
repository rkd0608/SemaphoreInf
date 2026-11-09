# ADR-054 — Explicit host settlement before read-only capture

Status: Accepted for the private experimental dedicated V1 path (2026-11-06).

## Trigger and contract

The real Stage0 capture in `gpu-checkpoint-20261106g.json` refused
`stage0_capture_model_work_pending`. A native deferred sample owner remained after keep-pause.
The native commit clears its pending field before waiting on the device event and applying host
bookkeeping. An empty field after an exception cannot prove completion. The later v0.26 paired
resident pass did not exercise capture or resolve this owner.

Add an explicit private operation between acknowledged all-stage keep-pause and read-only capture.
The operation preserves the existing exclusive local V1/TP1/PP1/DP1, eager, synchronous, one-session
profile and source/model pins. Unsupported/mixed batches refuse. No arbitrary callable crosses RPC.

## Decision

`DuplexOrchestrator.settle_dedicated_session` invokes `DedicatedTurnBarrier.settle`, then a named
Stage0 core utility and worker method. Bind receipts to native operation/lease/state generation,
request IDs, session/profile and unchanged frontend frontier. A retry returns a detached identical
receipt only for that operation; a consumed generation cannot execute new work.

Reuse the actual pinned model host-commit implementation. Retain the original pending owner in a
separate worker record before device fencing or mutation. Validate the exact pending-owner type,
one selected row/slot/session, stable append/payload identity, tensor layout and native rewind
closure. Compare host results against the pinned native bookkeeping methods applied to a shallow
detached scalar/history expectation; do not copy model tensors to generate that expectation.
Verify private generator preservation/rewind, saved row-binding restoration and the original worker
boundary again before confirming the receipt. Capture itself remains read-only.

An ambiguous worker effect retains the owner and forbids worker execute/sample/capture. The native
core marks its dispatch uncertain before RPC and blocks capture and scheduler resume until its
receipt is validated. The frontend marks settlement uncertain before dispatch and keeps input,
output, resume, close/reuse and admission fenced on failure, cancellation, timeout, lease loss,
frontier change or a malformed/late receipt. A raw orchestrator resume also checks the sticky marker.
No reconciliation/reset API is provided: an uncertain settlement requires process retirement.

## Limits

This is a Stage0 host-settlement receipt, not complete all-stage export, encrypted publication,
restore, activation, resource absence or hardware qualification. Public protocol capability flags
stay false. The new v0.27 source candidate has no qualified image or new GPU result. The prior
v0.26 paired pass remains evidence for its original hashes only. Tests use actual pinned native
methods and CPU tensors/private RNG with collaborator device events and transport/authority objects.
Further Talker/codec/device apply and coordinated restore work remains on the selected path.
