# Turn-latch readiness evidence and next bounded H100 diagnostic — 2026-11-06

Claude Code takeover checkpoint (handover `e2becbaefda388f96878f018`). This adds diagnostic evidence
only: no worker-quiescence semantics, guards, owners, profile or capability flags changed. The
preserved [v0.28 H100 report](gpu-settlement-capture-20261106b.json) (SHA256
`0a011f62be413e20fbce7acc22874dfbe11b4c9fd93560545ee93c0e3861419d`) and the earlier v0.27 report are unchanged.

## What the retained H100 report does and does not show

The report has no per-predicate values (v0.28 predates patch 30). Its pre-pause read-only owner
inventory records node *kinds*. It does not record values. Reviewed against the pinned source:

- `staged_prefill` is `NoneType`. No append occurred between that inventory and settlement
  (frontier `input_seq 7` unchanged through pause), so `staged_prefill_absent` very likely held.
- `_prefetched_vision` is initialized as `{}` and is only populated for video frames. The probe
  sends audio only. `prefetch_empty_declared_dict` very likely held.
- `execute_model_state` is set by `execute_model` and cleared at the start of `sample_tokens` in the
  same engine-core step. The synchronous selected profile pauses between steps, so
  `execute_model_idle` very likely held.
- `pending_samples_allowed_or_absent` is permitted during settlement.
- A live `_MiniCPMO45PendingSamples` owner (one row, host `[1, 3]`) exists. Both
  `pending_terminator_token` and `last_terminator_token` are `NoneType`. The value of
  `current_turn_ended` is not recorded.

By elimination, the **turn-ended latch is the most likely failing predicate**. This is a
source-review inference, not an observation. The `None/None` terminator pair is consistent with
both readings:

1. **Latch true.** A committed `<|turn_eos|>`, after which the logits processor's speech-row branch
   cleared `last_terminator_token` while the unit terminator stayed pending. Under this reading the
   latch passes, and some other predicate failed despite the reasons above.
2. **Latch false.** The last committed token was ordinary text, or a response completed without a
   committed `<|turn_eos|>`. For example, `<|turn_eos|>` itself is the uncommitted pending sample,
   which is the conditional CPU case.

These readings need different corrections. Under (2), one of two things is true. The latch
requirement may need evaluating against the native post-commit outcome. Or the selected idle
definition may be wrong. Choosing without hardware evidence would be a blind semantic change, so
none is made.

## Local change: v0.30 / patch 31 (diagnostic only)

`engine/patches/0031-turn-latch-readiness-evidence.patch` changes only
`vllm_omni/worker/stage0_capture.py`. When `turn_ended` is false at any check phase, the existing
refusal JSON also carries a bounded `latch` object:

- Committed flags: `current_turn_ended`, `pending_speech_response_open` and
  `pending_speech_context` (`true`/`false`/`other`).
- Committed `pending_terminator` and `last_terminator`, reported **as declared duplex roles**
  (`listen`, `chunk_eos`, `chunk_tts_eos`, `turn_eos`, `tts_bos`, `text`, `none`, …). Raw token ids
  and payloads are never emitted.
- `pending_sample`: `null` without an owner. Otherwise, the event status is taken from the
  **non-blocking** `event.query()`. The values are classified only when the event is complete (or
  absent on CPU) and the owner schema matches. The classification covers the final and raw role
  classes, the boundary bit, stage2, force-listen, and `turn_ended_after_commit`. That last field
  comes from applying the pinned native `_record_minicpmo45_duplex_terminator` to a detached
  shallow copy, which is the expectation method settlement already uses.

The diagnostic never waits on or synchronizes the event and never calls the native commit. It does
not mutate the session, pending owner, row bindings or generators. An incomplete or unqueryable
event reports `readable: false`. The refusal, its phase and all sticky-uncertainty behavior are
unchanged.

The validation bridge (`infra/validation/checkpoint_server.py`) accepts `latch` only under that
exact schema, and only when `turn_ended` is false. Raw ids, extra keys, wrong types and
readable-but-unfinished samples reject the whole diagnostic. A `turn_ended` failure without latch
evidence is no longer the current schema. The full refusal fits the existing 1,024-byte bound.

## Verification

- 7 new engine CPU cases run on the actual pinned settlement path:
  - completed pending `turn_eos` (`turn_ended_after_commit: true`) with no mutation or waits
  - incomplete and raising events
  - pending ordinary text keeping the latch false
  - latch evidence absent when only other predicates fail
  - no pending owner
  - engine-to-bridge round trip
- 12 new or updated bridge cases (206 validation tests pass in total).
- **All 1,128 engine CPU tests pass.** This is 1,122 + 6 new cases. The full run passed 1,124 in
  111 s. The 4 processor-codec cases skipped there for lack of `SEMA_PROCESSOR_SOURCE`, then passed
  separately against the pinned processor (`3a1f0173…`). The run includes whole-series reproduction
  of all 31 patches / 56 files. Ruff check and format pass for all changed files.
- The profile lock changes only `engine_manifest_sha256`. The resolved H100 profile is unchanged
  (`9ac5b4db…`).

## Proposed bounded hardware diagnostic (NOT authorized)

| Item | Value |
|---|---|
| Purpose | Observe the actual selected-path readiness predicates and latch evidence on loaded MiniCPM-o 4.5 |
| Source | v0.30 / 31 patches (manifest `3c9058a6…`); exact image `vllm/vllm-omni@sha256:6b44ee50…`; unchanged profile `9ac5b4db…` |
| Hardware | One H100 80GB (frozen V1 TP1/PP1/DP1 BF16 eager profile; no L4 or other substitution) |
| Flow | Existing `settlement_capture` scenario: CPU exact-image canaries → H100 serve → pre-capture turn → pause → settle. Fail fast on the first refusal. If settlement succeeds, the existing capture/resume checks continue unchanged. |
| Limits | CPU ≤240 s, GPU ≤600 s, one attempt, no retries |
| Envelope | **$1.266667** (CPU $1.50/h, GPU $7/h; same as the v0.28 attempt) |
| Budget effect | Reserved $57.409995 → $58.676662. This requires raising the ceiling from $57.443328 to at least **$58.676662**, because only $0.033333 remains. |
| Side effects | Uploads the source/validation bundle to the user's Modal app `semaphoreinf-gpu-validation`; all containers terminated and recorded |
| Pass condition | A retained report with exact predicate values and `latch` evidence (or a settlement pass). A failed report is still a successful diagnostic. |

The next correction is selected from that observation and specified with regression cases before
implementation. All-stage restore, independent release, private heard context, integrated serving
and the continuous hour remain open, and this run does not advance them.
