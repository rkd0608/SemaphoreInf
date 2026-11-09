# Restore spike design (M0, 2026-11-07)

Time box and stop rule: [scope control, decision 2026-11-07](wave2-scope-control.md). This note is
the spike's first milestone. It is a source-tied design, not an implementation or a result.

## The question

Can all-stage **engine** state be rebuilt from the captured component bytes and continue the
conversation on exact H100 (R1)? Orchestrator and frontend session state and cross-process restore
(R2) are outside the spike.

## Method: in-process engine-state replacement

At the settled boundary of a `settlement_capture` run:

1. Capture every component (done on H100 v0.48: Stage0 ×3, Talker state/KV/request, Code2Wav
   request).
2. With all three cores still `PAUSED_ALL`, **remove** each stage's live session owners.
3. Stage, verify and **install** each component into the emptied owners, still quarantined.
4. Apply process RNG per stage process.
5. Verify every installed component against its original digest, then **activate once** (resume all
   stages).
6. The distinct follow-up must answer and complete naturally, and the native counters must advance in
   the same identity and epoch.

The duplex session, runner and orchestrator objects are untouched. They stay valid because request
ids, session id and epoch are unchanged. Any failure before activation leaves the session refused and
closed honestly, never resumed on partial state.

## Per-stage work

| Stage | Remove live owners (new) | Install (existing → needed) |
|---|---|---|
| 0 Thinker | Parked request (the exact inverse of `NativeARInstallation.install`), batch slot, KV pages, model `helper.sessions[sid]`, request→session map, pending-sample owner, audio-encoder caches | KV target and parked install exist (CPU). **Needed:** install the detached Stage0 owner into the live model with device placement (today: detached CPU restore only). |
| 1 Talker | Parked request, batch slot (H100: present), KV pages, Talker model state (`discard_talker_state` exists) | Talker state install exists (CPU, with `_place`). **Needed:** a Talker binding for the KV target and parked install (both Stage0-bound today). |
| 2 Code2Wav | Native request in `WAITING_FOR_CHUNK`, worker request, and the chunk adapter's references (`_pending_load_reqs` `_LoadEntry`, `waiting_for_chunk_*` deques, chunk counters) | **Needed:** register the staged request in `WAITING_FOR_CHUNK` and re-register it with the adapter (`load_async`) under the target's endpoint. The background receive thread writes into the request object, so the old one must be fully unreferenced first. |
| all | — | **Needed:** process RNG apply (CPU and CUDA) at the activation fence; one coordinator that replaces all stages all-or-nothing, verifies digests and resumes once. |

## Build order (riskiest first, so a stop comes early)

1. Stage0 Thinker live install/remove with device placement. This is the largest Stage0 state
   (context window, audio-encoder KV, prepared embeddings, terminator and speech latches).
2. Code2Wav remove/install with chunk-adapter re-registration (threaded connector path).
3. Talker KV target and parked install generalization; Stage0 and Talker live-request removal.
4. Process RNG apply; the all-stage coordinator with rollback to an honest refusal.
5. The `restore_continue` validation scenario (hooks, probe judgement, launcher limits).
6. At most two short H100 runs.

## Size and risk

This is several focused engineering days before the first H100 attempt. No step needs scheduler
semantics, model forward or CUDA-graph changes. Steps 1 and 2 are the most likely to hit the stop
rule: Stage0 device placement could expose state that the detached codec does not reconstruct, and
the adapter's thread and timeout bookkeeping could resist re-registration without connector changes.
Either outcome is a valid spike result: report it and fall back to option B.
