# Talker model state, Talker KV and Code2Wav boundary evidence (patches 44–45)

Status: CPU-tested only (2026-11-07). Engine extension `semaphore-session-state-v0.44-experimental`.
No GPU result is claimed. The resolved deploy profile is unchanged (`9ac5b4db…`); the lock records
the new manifest digest.

## What the H100 boundary holds

The settled H100 inventory (`gpu-settlement-capture-20261106m.json`) defines the scope.

**Stage 1 (Talker)** holds one session request:
- an audio-state dict: `finished`, `step`, `max_tokens`, `min_tokens`, `turn_end_drain`, a 16-code
  `recent_codes` and `_gpu_slot`;
- a committed condition: `condition_seq`, a bf16 `[3, 768]` `condition` and a 16-code
  `base_recent_codes`;
- one `CodecState` slot row.

Every per-step owner is empty at that boundary. The stage-1 scheduler also keeps 6 KV pages
(89 tokens) for the request.

**Stage 2 (Code2Wav)** holds no per-request work. It keeps a 64-hex prompt key and a native request
with no KV.

## What patch 44 adds

`talker_state_codec.py`:
- **Capture.** Read-only capture of the audio state, the condition and the device-authoritative
  slot row (step, finished, limits, drain and penalty history), after a device fence.
- **Refusals.** Capture refuses, by name:
  - any unreviewed field;
  - any per-step owner that holds a value;
  - pending deferred cleanup;
  - a slot mismatch;
  - out-of-range values;
  - a model that does not match the binding.
- **Format.** A canonical JSON header plus raw tensor bytes. There is no pickle. Slot indices are
  not part of identity.
- **Staging.** Strict staging refuses a wrong magic, a non-canonical header, a foreign binding,
  short or trailing bytes and condition shapes outside the profile.
- **Install and discard.** Install goes into a Talker that has no state for the request. It is
  all-or-nothing: on failure, the request is absent again. Discard zeroes and releases the slot.
  An absence check covers every request owner, the codec slot and deferred cleanup.
- **Code2Wav evidence.** Read-only evidence that no per-request vocoder work is left, plus the
  prompt identity.

`talker_capture.py` and the worker/core entry points:
- `omni_capture_talker_component` and `omni_code2wav_boundary` run only from a paused local core,
  with no queued work and an unchanged resident request map.
- They require the frozen single-session profile for their stage, rank 0 and the exact model type.
- Results carry false checkpoint, admission and install claims.

ADR-055 model package `adapters/src/semaphore_adapters/minicpmo_state.py`:
- **Ten components** are declared, bound to engine utilities through a port.
- **Refusals:** missing captures and restores refuse by name.
- **Tier:** negotiation returns `RESIDENT_ONLY` with eight named reasons.

## What patch 45 adds

**Talker KV through the reviewed AR KV codec.**
- The codec now takes a binding kind, `stage0` or `talker`.
- Stage0 components are unchanged byte for byte. A Talker component cannot be staged as Stage0, or
  for another session.

**`omni_capture_talker_kv_component`.**
- It builds the scheduler page plan from the paused stage-1 core. One worker RPC copies only the
  committed rows. The scheduler frontier is rechecked afterwards.

**Stricter Talker worker boundary, now shared by both Talker routes.** It requires:
- a canonical `stage1` request ID for the bound session;
- settled output work and no execute state;
- unchanged request and slot maps;
- a device synchronize between checks.

Code2Wav evidence now requires a canonical `stage2` request ID.

**Evidence.** On four cache layouts and two dtypes, the Talker KV copy equals the proven Stage0
export of the same pages. It also refuses a frontier change, unsettled output work and a Stage0
request.

## Evidence

- `infra/engine/tests/test_talker_state_component.py` (28), `test_talker_capture_routing.py`
  (21) and `test_talker_kv_component.py` (20). They run the real codec, the real `CodecState`, and the actual worker and core methods on
  CPU tensors.
- `adapters/tests/test_minicpmo_state.py` (11).
- Full suites: 1,302 engine CPU tests, 261 validation tests and 69 adapter tests pass.
- All 45 patches and 58 files reproduce. The owner ledger matches (84 owners, 919 fields).

## Not done

- Talker and Code2Wav native request metadata. The Stage0 request codec checks exact native
  `Request` fields, status and prompt shape, and the stage-1/2 shapes have not been observed on
  hardware yet.
- Process RNG.
- Device restore routing, then one atomic activation across all stages.
- Hardware validation of any of the above.
