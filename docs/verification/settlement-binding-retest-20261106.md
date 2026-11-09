# Corrected native-binding hardware test — 2026-11-06

The user explicitly requested another hardware check of the corrected code, asked whether L4 would
work, approved H100 if needed, and prohibited workarounds. The configured test remains H100 80GB,
BF16, one session, V1/TP1/PP1/DP1, eager, with the same pinned image/model/deployment and unchanged
production source candidate **v0.28 / 29 patches / 56 files**.

## Hardware choice

[NVIDIA lists L4 memory as 24GB](https://www.nvidia.com/en-us/data-center/l4/).
The source-matched full-model deployment previously recorded 54,073–60,083 MiB of assigned-device
memory in [the paired-control failure report](gpu-resume-comparison-20261106c.json), roughly
52.8–58.7 GiB. An L4 can run smaller weights-free component tests, but it cannot fit this tested
deployment unchanged. This experiment uses the existing H100 profile; no quantization, CPU offload,
reduced context, alternate hardware class or relaxed acceptance is introduced.

## Fresh authorization and unchanged safeguards

`settlement_binding_retest_authorization` is a distinct pinned authorization and atomic single claim.
The CLI selects it explicitly; the earlier consumed authorization and failed raw report remain
unchanged. No historical envelope is refunded or reused. CPU preparation has a 240-second lifetime;
only a passing exact-image native settlement canary permits one H100 with a 600-second lifetime.
Outer execution remains CPU210/GPU540, with owned process/container cleanup. No automatic retry.

The announced additional reservation cap is $1.30. The actual conservative maximum envelope is
$1.266667, bringing cumulative reservations to **$57.409995** under **$57.443328**. These are compute
reservations, not verified billed spend. Source upload uses the approved allowlisted runtime/test
bundle in the user's existing Modal workspace; automatic review accepted the explicit current
hardware request and source-transfer justification. Credentials remain transient in process memory.

All **167 local harness tests** pass in 4.17s. Source verification checks the unchanged 29-patch/
56-file candidate. Existing engine CPU evidence remains 1,105 passing tests; no engine code changed
for the new authorization. The uploaded bundle contains 89 files and has SHA256
`08673ee0c0050d05fbd0592d8c8eea6ba9f5634a0f75e8425a416342e0966a63`.
Manifest SHA256: `2139c0222253225f9419cec375298b2d8efc436f843ce4e1557baf9d70430e72`.

## Final result: fail, preserved unchanged

The new claim has executed. Exact-image CPU preparation passed, including the corrected whole-native
row-binding canary; instrumentation/canary elapsed 28.333s. CPU container termination is confirmed.
The H100 model started in **200.217 seconds**. Real history/reconnect checks and a preparatory turn
passed: six chunks, **251,520 fresh audio bytes**, two naturally completed responses and confirmed
simulated playback. All-stage keep-pause acknowledged native input sequence 7, turn epoch 1 and
accepted output sequence 34. The next inspection/settlement operation failed with
`stage0_capture_model_work_pending`.

The [immutable invocation report](gpu-settlement-capture-20261106b.json) has SHA256
`0a011f62be413e20fbce7acc22874dfbe11b4c9fd93560545ee93c0e3861419d`.
The native traceback locates refusal at `settle_worker`'s **initial** `check()` (line 92 in the tested
source), before append-binding verification, device synchronization or host mutation. Thus the
corrected row binding passed the exact-image CPU canary but was **not reached on the loaded model**.
There is no settlement/capture or post-resume audio pass from this run.

The initial check allows the known deferred-sample owner, but still requires idle model execution,
`current_turn_ended`, absent staged prefill and an empty declared prefetch owner. Its grouped error
does not identify which of those predicates failed; the report does not establish a specific root
cause. Do not infer that the model-turn latch alone failed or that waiting longer would resolve it.
The next bounded diagnostic must distinguish these exact worker conditions without clearing state,
forcing a latch, hiding an owner, adding extra input or weakening the final capture requirement.

The engine process group stopped. Before/after monitoring verified the same assigned UUID and
**4 MiB before / 4 MiB after**. Both CPU and GPU containers confirmed termination. Native session
release remains explicitly unverified. The failed report is preserved; no workaround, hardware
substitution or additional attempt occurred. The new authorization is consumed; reservations remain
**$57.409995** under **$57.443328**, not verified billed spend.
The test still requires a real CUDA pending owner before settlement, confirmed draining, all three
strict component captures, resident resume, completed fresh audio, confirmed simulated playback and
advancing native counters in the same identity/epoch. Any uncertainty stops before further mutation.
These requirements were not passed. Complete recovery, native release, concurrency and Wave-2
closeout remain open. Source candidate v0.28 and qualification flags are unchanged by this run.
