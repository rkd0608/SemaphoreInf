# Proving productive resident resume

2026-11-06. User direction: continue diagnosis and explain how post-resume will be confirmed.
The [previous H100 baseline](gpu-resident-baseline-20261106.json) remains **fail**: native resume
acknowledged but its follow-up turn timed out. This work prepares a better bounded comparison;
it does not claim that continuation is fixed or allocate another GPU.

## Findings from local source and replay

1. The fresh-turn helper acknowledged native delivery/journal events but did not simulate playback
   or require playback confirmation for those new responses. The initial history experiment did
   handle playback separately. Native `helpers.assistant_playback_active`/`response_in_progress`
   treat uncommitted audio as playback in ACK-only mode. This is a definite test-coverage gap,
   **not proof that it caused the H100 timeout**; auto-response and overlap decisions need their own
   evidence. Do not disable the product's heard-only policy to make the test pass.
2. `DedicatedTurnBarrier.result().frontier` is the saved pause boundary. It stays archived after
   resume. A full-module replay of the hash-verified native `quiesce.py` confirms that advancing
   the watermark callback does not update this saved dictionary. Reading it repeatedly cannot
   establish live input/output progress. This observation is separate from a device/scheduler test.
3. The saved H100 log shows all three schedulers paused and unpaused; the native lease identity
   in those receipts remained consistent. A specific lease, CUDA or scheduler root cause is still
   unestablished. The old timeout did not preserve enough follow-up-turn observations to settle it.

## Implemented probe corrections

[`resume_evidence.py`](../../infra/validation/resume_evidence.py) supplies an explicit simulated test
consumer. Each fresh response's PCM16 bytes and engine-declared cumulative duration are validated;
the consumer sends a separate nontruncating playback ACK and requires the matching engine confirmation.
Delivery ACK alone, future/foreign/truncated playback confirmation, all-silent audio, malformed PCM,
regressing duration and old response IDs cannot establish success. This is simulated consumption,
not acoustic playback, speech-quality assessment or private model-input heard-context proof.

The follow-up turn now requires natural completion in addition to fresh audio and confirmed test
playback. Its final metadata preserves input chunks/commit, wait phase, response/audio counts and
playback frontiers without raw media or text. A failed turn triggers only a bounded read-only query;
it does not manufacture an idle boundary by cancellation, another pause or extra input.

The disposable validation postlude installs a separate successful-query wrapper on the native session
manager. It rechecks the native lease and reports `validation_live_progress`: current input/turn/model-
output counters, phase/generation, pending appends/mailbox/tasks and playback backlog. It does not
overwrite the saved frontier, mutate native controls, claim a coherent device checkpoint or add a
production API. Missing/failed observations refuse continuation evidence rather than becoming zeros.
Validation instrumentation is fingerprinted independently of the unchanged engine runtime overlay.

## Bounded control versus treatment

The offline `checkpoint --resident-comparison --component-evidence <successful-A10-report>` plan now
prepares two arms in one H100 allocation, with CPU preparation before any GPU:

| Arm | Procedure | Interpretation |
|---|---|---|
| Unpaused control | Fresh engine; same pinned model/profile, history prelude, input sequence, completed response and confirmed simulated playback; follow-up question without pause | Establish that this workload supports another response under the same normal serving policy |
| Resident treatment | Another fresh engine; identical sequence, with native keep-pause/resume inserted before the follow-up question | Isolate the pause/resume change from model/input/history differences as far as this finite functional experiment allows |

The second arm starts only if the first passes, its entire engine process group has stopped and
observed device memory equals that process's starting value on the same GPU. No native session
release is inferred from this process boundary. Each arm uses unique report/log IDs; control evidence
survives treatment failure. There is no automatic retry of a failed arm. The model is loaded twice;
the design avoids reusing uncertain live state, not the cost of the second model load.

Both arms must show the same session/lease/turn epoch within that arm, advancing live native input,
input-turn and accepted model-output counters, a fresh naturally completed response, nonzero valid
audio, confirmed simulated playback and no unexplained errors. Native release remains explicitly
unverified until its independent verifier exists. The control arm never reports a pause/resume pass.
Identical audio waveforms are not required from a stochastic model; semantic/context quality remains
a separate acceptance requirement.

| Control | Treatment | Conclusion |
|---|---|---|
| Fail | Not run | No evidence of a pause-specific failure; investigate the workload/protocol/normal serving path first |
| Pass | Fail | Investigate the pause/resume path using the retained input, output, playback and ownership observations |
| Pass | Pass | First functional resident-continuation result for this exact candidate/profile/workload; not universal correctness or Wave-2 closeout |

GPU container lifetime stays 1,200 seconds, with 300-second startup and 220-second subprocess limits
per arm, a 200-second internal probe limit, process-group cleanup and a 1,140-second outer exec bound.
CPU preparation remains separately bounded to 1,200 seconds. The existing conservative combined
compute envelope is $2.833333; **this document grants no new allowance and no paired GPU run occurred**.

After a first passing pair, repeat at least three pause/resume cycles in the same session and run the
declared stale/duplicate-control/disconnect fault cases before claiming reliable resident continuation.
That repeated-cycle qualification is **not yet wired into this first-pair driver**. Context preservation,
all-stage checkpoint restore/activation, release, memory profiles, concurrency and the continuous-hour
requirements remain separate Wave-2 gates. No finite test proves every possible edge case.

## Validation and current gate

**111 local harness checks** pass, including new control/strict/resident separation, playback receipts,
live versus saved frontiers, source-module barrier replay, unchanged session identity, failed query
observations, first-arm failure/cleanup refusal and retained evidence on second-arm exceptions. Ruff,
format and diff checks pass. Production engine code and capability flags are unchanged.

One [exact-image CPU canary](post-resume-cpu-canary-20261106.json), with no GPU or model weights,
verified runtime source hashes, the real HTTP/native-error bridge and fresh harness imports, then
**timed out after 30 seconds importing the full native orchestrator**. The 60-second CPU container
terminated. That failure remains recorded; it was not changed to a pass and was not retried.
Future canaries retain a traceback sampled at 25 seconds to diagnose the import wait, while preserving
the same timeout. That improved trace capture has only local regression evidence so far.

The paired GPU test is **not ready to launch until the exact-image instrumentation canary passes**.
The next task is diagnosing this import wait on CPU, then executing the bounded control/treatment
experiment under a fresh explicit compute envelope. Do not skip the CPU gate or enlarge timeouts
without understanding the wait. The H100 timeout's underlying cause remains unresolved.

The CPU canary retained $0.01 inside the unused part of the previous $3 cap: $2.993333 for that
sequence plus this follow-up, **$51.643328 cumulative reservations** against $51.649995. Actual billing
is unverified. No additional GPU allocation, model download, production image promotion or commit
occurred in this diagnostic step.
