# ADR-052 — Initialized context is compatible with an idle resident barrier

Status: narrow correctness fix implemented after the 2026-11-06 GPU checkpoint; a subsequent v0.25
H100 run obtained all-stage keep-pause ACKs, while retained-state capture/continuation remains open.
The full Wave-2 contract is unchanged.

## Observed failure

The [remaining-control H100 run](../verification/gpu-checkpoint-20261106c.json) started the actual
v0.24 patched MiniCPM deployment, generated audio, reconnected the same session and verified public
heard-history. A real native query passed and a positive noncurrent lease generation was rejected
with `stale_generation`. Pause then refused with `session_policy_owners_not_idle`.

`AppendAttempt._submit` sets `model_state.context_locked = True` when input is accepted. This is a
sticky policy latch: `SessionControl.on_session_update` uses it to reject instruction changes after
native context initialization. It is not an outstanding task, lock acquisition or activity counter.
Our idle-boundary guard incorrectly treated the latch as active work. Every accepted input could
therefore make the otherwise idle session permanently ineligible for pause. The GPU error combines
three policy predicates; this source finding establishes a definite blocker without claiming the
run independently measured each of them.

## Correction and evidence boundary

Patch 26 removes only the initialized-context latch from that activity predicate. It preserves its
value and the instruction-change policy. Active responses, draining output, mailbox/input work,
append/response/background/timer tasks, reserved input, committed/deferred input, VAD, tools,
transcription and history-calibration work continue to refuse. Native device pause/capture guards,
authority checks and uncertainty retention are unchanged.

The regression executes the actual pinned `AppendAttempt._submit`, followed by actual barrier
quiesce/resume methods with CPU collaborators for model submission and stage ACKs. The accepted-input
case failed on v0.24 with the exact GPU refusal; the rejected-input case passed. Both pass with the
fix, and the latch remains set after pause/resume. Existing active-owner cases now start with the
latch already set, exercising the realistic initialized-session state while retaining every refusal.
These tests do not execute the complete serving engine or CUDA.

The ordered patch/manifest, owner-file fingerprints and profile provenance lock advance to experimental
v0.25. Deployment policy, model pins, owner/field counts and capability flags do not change. Earlier
GPU results belong to v0.24; no v0.25 GPU pass, component capture, restore, resource-release or full
Wave-2 completion is inferred. Multiple persistent sessions remain a separate planned checkpoint.

Subsequent evidence: [v0.25 H100 retest](../verification/gpu-checkpoint-20261106d.json) confirms the
sticky-latch refusal no longer blocks acknowledged native keep-pause. However, the history scenario
had cancelled the turn: current input sequence was zero and inventory reported no registered owners.
That does not prove retaining model state across pause. The corrected harness establishes another
uncancelled, naturally completed turn and live owners before capture; it has 66 passing local validation
checks but no GPU retest. The recorded full engine CPU suite has 1,059 passes. No full capability claim
or final Wave-2 pass is promoted by this narrower hardware observation.
