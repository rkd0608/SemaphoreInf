# Worker readiness diagnostics — 2026-11-06

The unchanged [v0.28 H100 report](gpu-settlement-capture-20261106b.json) has SHA256
`0a011f62be413e20fbce7acc22874dfbe11b4c9fd93560545ee93c0e3861419d`.
It identifies NVIDIA H100 80GB HBM3, UUID `GPU-bf8ee22a-0eff-c81d-a5ea-d42d922eb19a`.
Its traceback reaches `settle_worker`'s initial check before append binding, device fencing or
host mutation. It records no individual readiness predicates. Its failed outcome remains unchanged.

## Local diagnostic change

Experimental v0.29 / patch 30 preserves the same five boolean requirements, including permission
for the known deferred-sample owner only during settlement. On refusal, the existing
`stage0_capture_model_work_pending` error carries bounded JSON with explicitly declared booleans:

- `execute_model_idle`: runner execution state is absent.
- `turn_ended`: the session latch is exactly true.
- `staged_prefill_absent`: no staged prefill remains.
- `pending_samples_allowed_or_absent`: the existing settlement exception or absence requirement.
- `prefetch_empty_declared_dict`: declared vision prefetch is an empty exact dictionary.

Every failing predicate is retained, with phase `settlement_initial`, `settlement_fenced`,
`settlement_committed` or `capture_check`. Diagnostics read no tensor contents, serialize no owner
representations or payloads, and perform no fence, drain, commit, latch change or resume. Ownership
and configuration checks still run before readiness; output-registry and sticky-settlement checks
still follow readiness. The initial worker refusal still leaves the core/frontend uncertain.

The pinned native `EngineCoreProc._invoke_utility_method` preserves the error in `failure_message`;
the existing client/manager route preserves its text. The validation HTTP bridge decodes only this
bounded schema, adding `worker_readiness_failure` with explicit failed reason names while keeping
`ok: false`, the original error and absent inventory. The probe retains this failed control response
and stops before any further capture/resume. Both returned failures and raised native rejections
are covered. Malformed or unknown metadata is never accepted as diagnostic evidence.

## Pinned owner review and remaining uncertainty

Reviewed Omni base `5917730a4b02aedb44d374173cdc1b10484ccd52` plus the retained patch series and
vLLM base `5df63a7203cdb9328d824a27b682e77c7b9928be`:

- `gpu_model_runner.py` sets `execute_model_state` during execution and clears it in sampling.
- `duplex/stage0.py` owns staged prefill and the declared vision-prefetch map. Their normal take
  methods consume those owners; observation does not establish that consumption is safe now.
- `minicpmo_4_5_omni.py` stages host samples with a device event. Its native commit clears the
  model pending field before synchronizing, applies generation/terminator bookkeeping, then restores
  row bindings. `_record_minicpmo45_duplex_terminator` can set `current_turn_ended` for turn EOS;
  subsequent ordinary token bookkeeping can clear it.
- `settle_worker` requires the turn-ended latch before that commit. A CPU case with a false latch
  and a pending turn EOS demonstrates that the native terminator would set a detached expectation's
  latch, while the actual initial guard refuses without changing the original owner or waiting on
  its event. This proves a possible sequencing conflict, **not the condition observed on H100**.

There is no implemented coherent pre-settlement worker quiescence provider that handles a live
execution owner, staged prefill, prefetch or an uncommitted turn latch under the current strict
boundary. The existing host-settlement helper assumes those prerequisites. Identifying the actual
loaded-model predicate is still required before selecting a correction; this diagnostic patch
does not claim to resolve it or authorize another hardware run.

## Verification and limits

All **1,122 engine CPU tests**, **194 validation tests** and **20 handover tests** pass. Engine tests
include each readiness refusal at all three settlement phases, simultaneous capture refusals,
malformed prefetch owners, pinned terminator sequencing and actual native utility error propagation.
The full engine suite reproduces all 30 patches / 56 files. Both source inventories, frozen profile
verification, affected Python lint/format and repository diff whitespace checks pass.

The initial restricted full-suite attempt failed shared-memory/socket operations (47 failures /
1,071 passes); a diagnostic stop-on-first-failure run confirmed `Operation not permitted` on shared
memory. After local access approval, the complete suite passed in 98.79s. The four subsequently
added cases are included in the final 1,122 result. No product workaround was introduced for the
environment restriction. The default system Python lacked `omegaconf`; the pinned engine CPU
environment verified the profile successfully.

Current manifest SHA256: `e0adfa4466c329172f7be70ff2b637824a88d4debb37dda39f258b0fb90b7cee`.
The resolved H100 deployment,
raw failed reports and budget remain unchanged. Only the profile lock's candidate-manifest hash
changes. Prior consumed authorizations remain pinned to their old candidates. Reservations remain
$57.409995 under $57.443328. No cloud/GPU resource was launched.

Complete all-stage capture/restore/device apply/activation, private heard context, independent
native release, real serving/fault qualification and a useful continuous hour remain open.
