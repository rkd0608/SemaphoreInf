# Wave-2 hardware campaign log — 2026-11-06

On 2026-11-06 the user removed the hard GPU ceiling for Wave-2 closure work. The ledger records this
as `standing_wave2_campaign_authorization`. Each run still gets its own single-claim
`campaign_*_authorization` record, pinned to an exact manifest and profile. Each run is registered in
`active_resources` before launch and stops at the first failure. No retry happens without a code or
evidence change in between. Every run uses the frozen one-session V1 TP1/PP1/DP1 BF16 eager H100
profile (`9ac5b4db…`). Envelopes are conservative reservations, not billed spend.

| Gate | Source | Report | Result | Next change |
|---|---|---|---|---|
| D | v0.30 | `gpu-settlement-capture-20261106c.json` | Readiness held; **Stage0 host settlement passed** (first hardware pass). Export refused `audio_cache_byte_budget`. | Patch 32: exact element-size pricing; one 1 GiB inline transport ceiling shared by export and restore; distinct `…_requires_chunked_transport` refusals |
| 1 | v0.31 | `gpu-settlement-capture-20261106d.json` | Initial readiness refused `turn_ended`. Patch 31 evidence: committed latch false after ordinary text, pending sample `chunk_eos` at a boundary hit, `turn_ended_after_commit: false`. The **model turn was still open** while the frontend reported idle, because the probe stopped streaming input. | Patch 33: read-only settlement precheck (no dispatch or uncertainty when not ready). The probe acts as a live duplex client: resume, stream paced silence, re-pause (at most 6 cycles). |
| 2 | v0.32 | `gpu-settlement-capture-20261106e.json` | The precheck reported the open turn without poisoning anything. After 2 s of paced silence the model **naturally completed its response** (647,040 audio bytes, playback confirmed). The read-only owner inventory then refused `state_inventory_metadata_limit`, because per-item window-unit nodes grow with the conversation. | Patch 34: exact compaction of homogeneous scalar and tensor sequences (count, dtype, shape bounds, distinct storages, bytes). Aliases still resolve, and mixed or shared-storage sequences keep the per-item walk. |
| 3 | v0.33 | `gpu-settlement-capture-20261106f.json` | One turn-closure cycle, then the model completed its response. Inventory passed and **settlement passed**. **Stage0 component capture passed on H100** (62,193,802 bytes, digest-committed). AR KV refused `kv_codec_group`. The scheduler census shows Stage 0's single KV group is not exactly `FullAttentionSpec`, while Stage 1's is. | Patch 35: a `UniformTypeKVCacheSpecs` group whose layer specs are all the identical plain `FullAttentionSpec` resolves per layer, as vLLM does; per-layer views are still verified. Any other group refuses with bounded class names and flags. |
| 4 | v0.34 | `gpu-settlement-capture-20261106g2.json` | Turn closure, inventory, settlement and Stage0 capture all passed again (52,077,946 bytes). AR KV refused with the new precise reason: `spec=MiniCPMO45DuplexWindowSpec`. Patch 35's uniform-group guess was wrong; only its precise refusal helped. | Patch 36: removes the speculative uniform-group acceptance. Supports the exact Omni duplex-window layout (a sizing-only window over a table that trims keep dense, with keys re-RoPE'd in place), requiring validated geometry, `computed ≤ window`, every page non-null and exclusive, and no unapplied `stage0_reanchor` in the worker buffer. The component header records `attention` and `window_tokens`; the restore target must match them. A CPU test caught a field-access bug on `SlidingWindowSpec` that would have failed on H100. |
| 5 | v0.35 | `gpu-settlement-capture-20261106h2.json` | Turn closure passed. The stage-1 (Talker) worker request-state inventory then refused `state_inventory_scan_limit` at depth 3, so settlement and capture did not run. The location was not recorded. | Patch 37: the scan-limit refusal reports root, depth, container kind/length and per-root work (structural counts only). Validation sweep mode: an inventory `state_inventory_*` limit at the paused settlement boundary is recorded and **fails the run**, while settlement, capture, resume and fresh audio still run under the same pause. Pending-owner transition evidence is marked `unverified`. |
| 6 | v0.36 | `gpu-settlement-capture-20261106i.json` | CPU prepare passed. Modal fulfilled `gpu="H100"` with an **NVIDIA H200**. The job refused `checkpoint_hardware_mismatch` before engine start, as the frozen-profile guard requires. | The launcher now requests `gpu="H100!"`, which Modal documents as exact H100 hardware (no automatic H200 upgrade). Earlier gates got H100s by chance. |
| 6b | v0.36 | `gpu-settlement-capture-20261106j.json` | Exact H100. Turn closure and settlement passed. **Stage0 capture (108,384,710 bytes) and the duplex-window AR KV capture (65,325,211 bytes) both passed on H100.** The AR request refused `request_native_owner_fields`. Sweep mode located the stage-1 inventory overflow: root `request.0` (Talker cached request) holds a 96,256-item list at depth 3. | Patch 38: the request component accepts `OmniRequest.prompt_embeds_payload` only as `None`, and exports/restores the scheduler's window bookkeeping (`_minicpmo45_reanchor_count`, `_window_units`, `_window_open_start`) with schema validation. The field refusal now names identifiers only. The inventory scan refusal gains a structural path, with dict keys as 12-hex digests. |
| 7 | v0.37 | `gpu-settlement-capture-20261106k.json` | Exact H100. The precheck passed first time and the inventory passed. Settlement passed. Stage0 (41,765,733 bytes) and duplex-window AR KV (31,852,699 bytes) captured. The native request field set passed. The AR request refused `request_native_identity`: it required vLLM's streaming `Request.session_id` to equal the duplex session. | Patch 39: identity binds through the canonical `duplex-s.<b64 session>.e.<epoch>.r.stage0` request ID (session and role). The native `session_id` is captured as observed (absent or this session only) and restored exactly. The refusal names the failing part. The CPU fixtures now use the canonical Stage0 ID. |
| 8 | v0.38 | `gpu-settlement-capture-20261106l.json` | Exact H100. Turn closure, inventory and settlement passed. Stage0 (52,077,945 bytes) and AR KV (38,340,763 bytes) captured. **Request identity passed.** The AR request refused `request_scalar_size`: the last append's base64 float32 audio (85,336 characters) exceeds a fixed 64 KiB scalar cap. | Patch 40: the per-scalar bound derives from the Stage0 codec's audio limit (640,000 float32 samples, ≤ 3,413,336 base64 characters). The 64 MiB total metadata budget is unchanged. |
| 9 | v0.39 | `gpu-settlement-capture-20261106m.json` | Exact H100. Settlement passed. **All three private components captured** (Stage0 41,765,734; duplex-window AR KV 31,852,699; AR request 1,795,626 bytes). **Native resident resume passed.** The post-resume turn sent 6 chunks and native input 8→14 and output 35→41 advanced, but the model emitted only `response.listen`, with no fresh audio in 60 s. The earlier paired runs without settlement or capture (`gpu-resume-comparison-20261106d.json`) answered the same stimulus in about 5 s in both arms. | **Open:** a controlled same-image A/B (pause-only / settle-only / settle+capture; fresh process per arm; repeated trials) before any semantic change. The capture paths were re-reviewed as read-only (the processor snapshot is a copy; KV and request reads are host copies). |

## Status after gate 9

The selected-path state lifecycle now works on real H100 hardware through: turn closure → settlement
precheck → Stage0 host settlement → capture of all three private components → resident resume. Continuation after
settlement and capture is **not yet demonstrated**: the model did not answer post-resume. The cause is unproven.
All-stage restore into a fresh target, the release verifier, heard context, faults, streaming pause,
integration and the continuous hour remain open. Eleven campaign runs reserved $13.933337
(from $57.409995 to $71.343332). All sandboxes are recorded terminated.

## Why the boundary changes are not workarounds

- **Turn closure.** The dedicated idle-turn barrier already required the native turn latch inside
  settlement. Gate 1 showed that frontend idleness doesn't imply a closed model turn. The duplex model
  needs further input units to finish speaking. Feeding paced silence is what a live client does. No
  token is forced, nothing is cancelled, and every guard is unchanged. The new precheck only moves the
  existing predicates *before* any dispatch, so "not yet" is a reversible answer instead of a
  poisoned session.
- **Sizing.** The 64 MiB caps were arbitrary, and one of them priced bf16 at 4 bytes per element.
  Structural bounds still come from the profile (`max_model_len`, audio positions and samples). The
  inline ceiling is named as a transport property. Full-context AR KV (about 5.6 GiB at 40,960 tokens)
  still needs chunked transport, which is required before the durable-recovery gate.
- **Inventory.** The diagnostic now has an exact, constant-size representation for per-token owners.
  It doesn't drop information that the ownership checks use.

## Spend

Each run reserves $1.266667 (CPU 240 s at $1.50/h plus H100 600 s at $7/h). Reserved before this
campaign: $57.409995. Cumulative reservation is tracked in `gpu-budget.json`.

## Continuation A/B — 2026-11-06

`gpu-continuation-ab-20261106b.json`: one exact-H100 allocation with five fresh-engine arms. Every
process boundary was clean (engine stopped, device memory back to its start value). Attempt 1
(`gpu-continuation-ab-20261106.json`) failed a CPU prepare canary before any GPU was allocated. The
launcher's canary refusal masked the cause, and it now preserves the job's own error.

| Arm | Turn-closure cycles before pause | Settle | Capture | Post-resume answer |
|---|---|---|---|---|
| 0 | 1 | yes | no | yes, first audio 5.5 s |
| 1 | 1 | yes | yes (108,384,709 / 65,325,211 / 1,840,709 bytes) | yes, 5.5 s |
| 2 | **0** | yes | no | **no**, listened for 60 s |
| 3 | 1 | yes | yes | yes, 5.5 s |
| 4 | 0 | no | no | yes, 0.34 s |
| gate 9 | **0** | yes | yes | **no**, listened for 60 s |

**Capture is excluded.** The failure occurs only when settlement runs at a boundary where the model had
already closed its own turn (the precheck was ready immediately). At the same kind of boundary without
settlement, the model answered within 0.34 s. The native commit code is the same in both paths, so the
divergence must be in the state the early commit leaves behind. The next step records that state
read-only before and after settlement. No guard or semantics change before it is found.

The stage-1 inventory overflow is identified by digest path:
`additional_information_cpu["codes"]["ref"]`, the 6.016 s reference-voice audio (96,256 samples).
It is fixed-size, not per-session growth. The inventory scan bound should derive from the
reference-audio limit.

## Idle-listening capture boundary — 2026-11-06

**Patch 41 (v0.40)** adds the read-only readiness predicate `idle_listening`. A session is
checkpointable only when the model's latest decision was `listen` on a non-speech unit with its turn
closed. With a deferred sample present, the completed sample is classified without blocking. With
no deferred sample (after settlement), the committed terminators must both be `listen`. A refusal
carries the latch evidence, which now includes whether the unit was speech. The live client's
silence then brings the model to that point, so no guard changed meaning. A sample that would reopen
the turn is now refused before any mutation, instead of after it.

`gpu-continuation-ab-20261106c.json` (exact H100, 5 fresh-engine arms, all clean):

| Arm | Result |
|---|---|
| 0 settle-only | The predicate **refused** an immediate boundary read-only: `listen` on a *speech* unit, with user speech still awaiting a response (`pending_speech_context: true`). This is the boundary class that failed before. The probe's fixed 2-chunk silence then timed out (see below). |
| 1 settle+capture | All three components captured; **answered after resume** (5.56 s). |
| 2 settle-only | **Full pass**: settled, resumed, answered (0.57 s), live continuation verified. |
| 3 settle+capture | All three components captured; **answered after resume** (5.64 s). |
| 4 pause only | Pass. |

Arms 1 and 3 failed only at the very end, in sweep mode, on the known reference-voice inventory
bound.

Across both A/Bs, every settlement taken at an idle-listening point (6/6) continued correctly. The
two failures both settled at immediate boundaries, which the predicate now refuses.

Two harness and inventory fixes follow:
- **Probe:** `stream_silence` keeps pacing silence (at least the requested chunks, then 1 per
  second) until no response is open, all audio is confirmed played and there has been no response
  activity for 1.5 s. A duplex model only generates as input arrives, so a response it starts must
  be fed. `SimulatedPlayback.complete()` is false for an empty set and for responses without audio,
  which made a listen-only wait unbounded. The idle test no longer uses it.
- **Patch 42 (v0.41):** the Talker worker request inventory uses the constructor's documented
  maximum scan bound. The pinned reference voice (96,256 samples) plus Talker tokens is about 300k
  units, above the generic 262,144. A regression test fails on the old bound and passes on the new
  one.

### Correction: idle-listening was not the cause (2026-11-06/07)

`gpu-continuation-ab-20261106d.json` (v0.41) **refuted** the idle-listening explanation. Three
settlement arms that reached an idle-listening point still did not answer after resume. Up to that
point, settled arms had answered 7 times and failed 5 times, while pause-only arms answered 5/5. The
comparison lacked a control for the turn-closure workload itself.

`gpu-continuation-control-20261106.json` (v0.42, 6 fresh-engine arms) adds that control.
`closure_resume` runs the identical turn closure to an idle-listening point, then pauses and resumes
**without settling or capturing**. Read-only boundary evidence was recorded in every arm.

| Arms | Post-resume answer |
|---|---|
| closure only (0, 2, 4) | 2 of 3 (arm 0 failed) |
| closure + settle (1, 3, 5) | 2 of 3 (arm 3 failed) |

All six boundaries had identical evidence:
- turn closed, no pending speech context;
- committed `listen`;
- pending `listen` on a silence unit.

After settlement the expected commit was applied: both terminators were `listen` and nothing was
pending. **Settlement and capture are exonerated.**

The cause was the probe. In failing arms, the model listened through every stimulus unit, intending
to answer once speech ended. The probe sent no input after the stimulus and its commit, and a duplex
model generates only as input units arrive, so it could never answer. Passing arms answered during
the stimulus. The probe now keeps streaming silence after each stimulus, as a live client does. The
acceptance criterion is unchanged: a fresh, naturally completed response with confirmed playback and
advancing native counters in the same identity and epoch.

The `idle_listening` predicate (patch 41) stays as boundary hygiene: it avoids capturing while user
speech still awaits a response. It is **not** the continuation fix. Patch 43 makes the precheck
always return the boundary's bounded state evidence, which made this comparison possible.

`gpu-continuation-control-20261106b.json` (same v0.42 engine; the probe streams trailing silence
after each stimulus) **refutes the starvation explanation as well**:

| Arms | Post-resume answer |
|---|---|
| closure only (0, 2, 4) | 1 of 3 |
| closure + settle (1, 3, 5) | 1 of 3 |

The failing arms received 54 trailing silence units and still never answered.

Conclusions across both control runs:
- **Settlement and capture are not the cause.** Closure-only arms failed 3/6 and settle arms 3/6.
- Arms that pause directly after the first turn, with no closure, answered 5/5.
- Non-response tracks the turn-closure workload: an extra pause and resume, silence, then the same
  pinned stimulus a third or fourth time.
- Still undetermined: whether pause/resume contributes, or this is simply how the model responds to a
  repeated identical utterance.

The next decisive control is the same silence with **no pause at all**, plus a distinct second
stimulus. The trailing-silence probe behavior stays, because it is the realistic client.

### Resolved: the continuation gap is model behaviour, not the state lifecycle (2026-11-06)

**Re-analysis of the 16 earlier arms** (`gpu-continuation-ab-20261106d.json`,
`gpu-continuation-control-20261106.json`, `…-control-20261106b.json`). Each arm fell into one of
three classes, fixed before the first pause. Audio byte counts repeat exactly within a class.

| Class at first pause | During turn-closing silence | Arms | Follow-up answered |
|---|---|---|---|
| A: turn open, `pending_speech_context=false` | model answers (647,040 or 453,120 bytes) | 7 | 7 |
| B: turn open, `pending_speech_context=false` | model says about 4 s more (193,920 bytes) | 3 | 0 |
| C: turn already ended, `pending_speech_context=true` | model stays silent | 6 | 0 |

The split is identical for closure-only and settlement arms.

**Parallel single-arm runs** (`gpu-continuation-arm-20261106-NN-*.json`, v0.42 engine, one exact
H100 per arm, 10 concurrent allocations). Each arm now records bounded response transcripts and its
class. "Same" repeats the pinned response-required question. "Distinct" is the first speech segment
(0–7 s, pcm sha256 `72bbcd1d…`) of the soft-interrupt fixture at the same upstream commit.

| Arm | Pause | Follow-up | Class | Follow-up turn |
|---|---|---|---|---|
| 00, 06 | no | same | A | answered |
| 03, 08 | no | same | **C** | **not answered in 60 s** |
| 09 | yes | same | A | answered |
| 01 | yes | distinct | A | answered |
| 07 | yes | distinct | A | answered; the long answer did not complete within 60 s |
| 04 | yes | distinct | **C** | **answered** |
| 05 | no | distinct | B | answered |
| 02 | no | distinct | n/a | CPU prepare canary exited abnormally; no GPU allocated; not retried |

Transcripts show the mechanism:
- In every class, the pre-capture "responses" are greetings spoken over the user ("Hello! How can I
  help you today?").
- In class A, the model gives the real answer only in the silence that follows (staying safe,
  calling the police).
- In class C, the model never answers the first question. It then ignores a byte-identical repeat
  for 60 s, **with no pause, settlement or capture anywhere in the session** (arms 03, 08).
- The same class-C state answers a different question after pause and resume (arm 04).

Conclusions:
- **Pause, resume, settlement and capture are all exonerated.** The post-boundary non-response is
  how this model treats a byte-identical repeat of a question it chose not to answer. It also
  happens unpaused.
- The continuation probe will use a **distinct follow-up utterance**. That is realistic (users do
  not replay identical audio), and it removes a model-behaviour confound from a state-lifecycle
  check. The acceptance criterion is unchanged: a fresh, naturally completed response with confirmed
  playback and advancing native counters in the same identity and epoch.
- The 60 s follow-up limit is too short for a complete long answer (arm 07). Extending the time
  bound keeps the natural-completion requirement intact.
- Arm 02 is an infrastructure fault in the CPU prepare container under concurrent load: the canary
  was killed mid-dump. It cost no GPU time. It is preserved as a failed report.
- Release remains `native_close_unconfirmed` in every arm, as before. The whole-session release
  verifier is still open work.

Cost: 10 single-claim reservations of $1.85 each ($18.50 reserved); 9 GPU allocations ran.
Wall-clock time for the batch was about 15 minutes instead of about 60 sequentially.

**Probe switched (2026-11-06, CPU only, not yet run on hardware).**
- Every post-boundary turn now follows up with the distinct utterance by default.
- Each CPU prepare stages its verified slice, and the GPU run binds the probe to that pcm digest. A
  missing or mismatched digest refuses the run; it never falls back to the first utterance.
- `+same` arm specs keep the repeated-question diagnostic. Plain arm names in reports before this
  switch (00–09 above and all earlier runs) used the repeated question.
- The follow-up turn limit is 120 s, up from 60 s. A natural completion is still required. Probes in
  this batch used 32–82 s of their 200 s bound, so the overall bound is unchanged.


### Talker and Code2Wav at the settled boundary on H100 (2026-11-07)

`gpu-settlement-capture-20261107a.json` used engine v0.45, one exact H100 and a single claim.
Reserved: $1.266667.

**Captured at the same settled boundary:**
- Stage0 was settled and its three components captured.
- Talker model state: 5,679 bytes.
- Talker KV: 5,469,700 bytes. That is 89 tokens × 20 layers × 12 heads × 64 dims × K/V × bf16, plus
  the header, which confirms the full-attention layout.

**After resume.** The resident session resumed and answered the distinct follow-up (Four Great
Inventions). The answer completed naturally in 58 s, inside the new 120 s limit.

**The one failure.** The run failed only because Code2Wav evidence refused
(`stage_capture_execution_policy`). The route assumed stage 2 disables async scheduling, but the
frozen profile leaves it to the engine default. Patch 47 makes the policy per stage and names each
predicate. It is CPU-tested only.

**Request shapes.** The value-free stage-1/2 native request shapes are summarized in
[stage12-native-request-shapes-20261107.md](stage12-native-request-shapes-20261107.md).

### Talker and Code2Wav request components on H100 (2026-11-07)

`gpu-settlement-capture-20261107b.json` used engine v0.47 (patch 48, after an independent review's
four fixes), one exact H100 and a single claim (`campaign_v047_stage12_request_capture_authorization`).
Reserved: $1.266667. Both sandboxes terminated, and the device returned to 4 MiB used.

**Passed at the same settled boundary:**
- Stage0 settled, and its three components were captured.
- Talker model state (5,679 B) and Talker KV (5,469,700 B), as on v0.45.
- **Talker request component: 218,750 B.** This is the first hardware capture of the stage-1 native
  and worker request, with classified buffers, the `RANDOM_SEED` generator and process RNG.
- **Code2Wav boundary evidence passed.** This confirms the patch-47 per-stage policy on hardware.

**After resume.** The resident session resumed and answered the distinct follow-up. It completed
naturally in 55 s (3,530,880 audio bytes, playback confirmed), and the live frontier advanced.
Release stays `native_close_unconfirmed`, as before.

**The one failure.** The Code2Wav request refused `request_worker_prompt_length`.
`GPUGenerationModelRunner._update_request_states` replaces the cached prompt with each chunk and
never recomputes `num_prompt_tokens`, so the stage-2 worker keeps a stale length; `InputBatch` derives
its own. Stage0's equality check does not hold for this runner. Patch 49 (v0.48) captures the stale
value as-is and restores it exactly for the Code2Wav profile only; Stage0 and the Talker keep the
check (the Talker passed it on H100). CPU-tested; re-run on v0.48 below.

**Re-run on v0.48: PASS.** `gpu-settlement-capture-20261107c.json` used one exact H100 and a single
claim (`campaign_v048_code2wav_request_capture_authorization`, after the patch-49 code change).
Reserved: $1.266667. Both sandboxes terminated, and the device returned to 4 MiB used.
- Stage0 settled, and its three components were captured.
- All five stage-1/2 components passed at the same settled boundary: Talker model state
  (5,671 B), Talker KV (5,101,060 B), Talker request (218,654 B), Code2Wav boundary evidence and
  **Code2Wav request (16,683 B)**.
- The resident session resumed and answered the distinct follow-up. It completed naturally in 36 s
  (2,119,680 audio bytes, playback confirmed), and the live frontier advanced.
- Release stays `native_close_unconfirmed`. No restore was attempted: every stage-1/2 capture is
  read-only, and restore routing is the next build item.

Spend for the two request-component runs: $2.533334 reserved. Cumulative reserved: $121.076665
(envelopes, not billed spend).


## 2026-11-07 local release checkpoint, v0.49

Patch 0050 implements the [resident native-release verifier](resident-session-release.md), with required observation on the unchanged frozen profile. All 1,517 engine CPU checks pass across the two halves and POSIX SHM access reruns; 271 validation checks pass. The short exact-H100 gate uses `--require-native-release` and an unclaimed `campaign_v049_native_release_authorization`; serving/capture success without confirmed native close cannot pass. No v0.49 cloud result yet. Reserved compute remains $121.076665; the working allowance is $122.343332 for its $1.266667 envelope.


## Mandatory release gate, v0.49 — failed; v0.50 correction

[gpu-native-release-20261107.json](gpu-native-release-20261107.json): exact-H100 serving/history, settled capture and distinct-followup resident continuation passed. Native close failed on `invalid_state_inventory_request_ids`, before the absence census; the stricter gate correctly reports FAIL. Both containers terminated, process stopped and GPU returned to 4 MiB. Reservations **$122.343332**. Patch 0051 / v0.50 fixes the source-reproduced manager identity-union duplication; all 52 affected CPU checks pass. See [release evidence](resident-session-release.md). The new unclaimed v0.50 authorization has a $1.266667 envelope and $123.609999 working allowance, retaining the v0.49 failure and reservation.


## v0.50 repeated close refusal; v0.51 diagnostic

[gpu-native-release-20261107b.json](gpu-native-release-20261107b.json) still fails at invalid close-list validation after deduplication; duplicate union is not the established H100 cause. Serving/capture/productive continuation pass and owned cleanup is confirmed. Reservations **$123.609999**. Patch 0052 / v0.51 adds shape-only refusal reasons with identical bounds. Its 106 affected engine and 272 validation checks pass. A fresh single-use diagnostic authorization requires the exact-image shape canary before H100; one $1.266667 envelope, working allowance $124.876666, no new reservation until claim.


## v0.51 count=0 result; v0.52 ordered-close correction

[gpu-native-release-20261107c.json](gpu-native-release-20261107c.json) confirms the invalid close list is empty. Serving/capture/resident continuation pass and owned cleanup is confirmed. Reservations **$124.876666**. Patch0053 / v0.52 fixes the source/CPU-reproduced ordered-wire-close teardown-before-snapshot ordering. 108 affected engine / 272 validation checks pass; the exact-image handoff canary is required before a fresh single-claim H100 gate.


## v0.52 mandatory-release result; user-requested stop (2026-11-07)

[gpu-native-release-20261107d.json](gpu-native-release-20261107d.json) **FAIL**:
installed shape and ordered-close canaries, serving/history, settled capture and
productive resident continuation pass. The close path now reaches stage-2
retirement/census and refuses `session_release:finished_output_ledger`. The
underlying ledger condition is undiagnosed; no all-stage native release proof.
Both sandboxes terminated, engine stopped, same H100 returned to 4 MiB. The
single claim is consumed; cumulative reservations **$126.143333** (not billed
spend). Per user instruction, record and stop: no fixes, new runs or successor
dispatch. See [release evidence](resident-session-release.md).

## v0.54 mandatory-release result: all refusals in one run (2026-11-07)

Patches 0054 (per-stage finished-output ledger) and 0055 (exhaustive census report) were tested on
CPU, then one single-claim gate ran under `campaign_v054_census_report_authorization`.
[gpu-native-release-20261107e.json](gpu-native-release-20261107e.json) **FAIL**: canaries,
serving/history, capture and productive resident pause/resume pass; the stage-2 ledger refusal is
gone; the census reports seven refusals in one run (see
[release evidence](resident-session-release.md#h100-v054-result-all-remaining-refusals-in-one-run-2026-11-07)).
Both sandboxes terminated; H100 back to 4 MiB. Reservations **$127.41** (envelopes, not billed
spend). No patch until the user reviews the result.

## v0.55 mandatory-release result: PASS (2026-11-07)

Patch 0056 corrected the three verifier mismatches behind the v0.54 refusals. One single-claim gate
under `campaign_v055_source_identity_release_authorization`:
[gpu-native-release-20261107f.json](gpu-native-release-20261107f.json) **PASS**, including the
mandatory native release (first on hardware). Both sandboxes terminated; H100 back to 4 MiB.
Reservations **$128.676667** (envelopes, not billed spend). Next: Gate A.

