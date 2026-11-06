# Corrected single-session soak — attempt 6, 2026-11-04

**Result: interrupted; not a one-hour pass. All containers are stopped. No retry ran.**

The user approved one corrected H100 attempt, up to $10 additional compute and an 80-minute hard
container lifetime, with no retries. CPU preparation passed, including the exact upstream question
fixture's hash/format, decoder imports and cumulative-playback/history canaries. The actual provider
configuration confirms a 4,800-second lifetime and a 60-second idle timeout.

## What was observed

The engine became healthy after **339.374 seconds**. The probe entered the continuous session only
after its stored-item history gate passed. Unlike the earlier voice-reference workload, the corrected
question/turn workflow produced recurring output: the last consumed checkpoint was **1,383 seconds
(23 minutes 3 seconds)** with **439 generated audio chunks**. That checkpoint did not report an
early-stop failure. The engine log records additional completed requests up to the interruption.

The launcher subsequently received **`ConflictError: Modal Sandbox is shutting down.`** Its total
wall time was **1,948.411 seconds**, including preparation, startup and shutdown handling. The target
sandbox was `sb-DlXeo1Nv9pPt4E0QH220AC`. [Launcher result](gpu-attempt-06.json),
[engine log](gpu-engine-startup-06.log).

The extra independent JSONL recorder was stopped and its partial file removed at the user's request.
The actual soak continued afterward. No replacement progress recorder was started.

## Termination evidence and limits

An independent app-scoped listing confirmed zero active sandboxes. A read-only query of the stopped
sandbox returned `poll() == 137`. Its retained structured status, queried **after cleanup**, says
`GENERIC_STATUS_TERMINATED` / `Container terminated due to user termination request`.

That retained status does **not** establish the initial shutdown cause: the launcher's `finally`
cleanup also requests termination after an execution error. Exit 137 alone is not proof of a kernel
OOM, idle timeout or provider preemption. The available record does not support choosing among them.
[Termination detail](gpu-attempt-06-exit-detail.json), [task/configuration diagnostic](gpu-attempt-06-task-diagnostic.json).
Modal's [idle-timeout contract](https://modal.com/docs/guide/sandboxes#idle-timeouts) considers an active
exec command active; we have not established that stopping the extra recorder triggered this event.

The current probe's final `probe.json` was unavailable after shutdown. The cached `gpu-result.json`
belonged to attempt 5 and was **not adopted** as current evidence. Therefore attempt 6 has no complete
memory sample series, new per-item history hashes, completed-hour verdict or admission profile.
The complete stored-item proof from attempt 5 remains valid within its documented public-item scope;
private model KV context, acoustic alignment and pause/checkpoint support remain unverified/absent.

## Local hardening after the interruption

These fixes are locally tested and have **not** been GPU-retested:

- Failed stream/report fetches retain their invocation ID and the latest in-memory checkpoint in
  the final failure artifact. No extra progress file or JSONL recorder is created; console progress
  is rendered as plain text by the launcher.
- The launcher records sandbox identity and polls status **before** cleanup, then records cleanup
  success separately, instead of leaving the sandbox ID absent on an execution error.
- The existing in-process sampler records visible Linux cgroup host-RAM counters in the final test
  report. It stops at 95% of a known RAM limit, rather than relying solely on GPU memory. This is
  diagnostic protection, not a conclusion that RAM caused attempt 6's shutdown. Resource limits
  were not increased, and no new compute was allocated.

All **71 local Python tests** and repository Ruff lint/format checks pass after these changes.
Regression cases cover interrupted streams, interrupted report retrieval, pre-cleanup status order
and the host-memory guard. Full GPU qualification remains incomplete; see
[the engine-state contract](../adr/0016-engine-session-state-qualification.md).

## Budget

Cumulative managed reservations are **$28.666664 of $29.20 approved**, not verified billed spend.
The failed/interrupted run retains its full reservation. Provider resource-usage counters were
retrieved for diagnosis but are not treated as an invoice or used to release the reservation.
The one approved attempt is finished. No additional attempt, scaling or retry is authorized or scheduled.
