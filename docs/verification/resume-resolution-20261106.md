# CPU preflight corrections and one paired H100 comparison

**Subsequent completed result:** the [final corrected pair](final-resident-comparison-20261106.md)
passed actual-image CPU serialization and both H100 arms, including fresh completed post-resume audio,
confirmed simulated playback and native counter advancement. All owned containers terminated.
147 local validation tests pass; reservations are $54.876661 under $54.893328. No further GPU attempt
is admitted by this continuation. Full recovery and native release remain open. This supersedes
the pending-run statements below while preserving their failed reports and authorization history.

**Latest handoff update:** [the continuation checkpoint](../context/HANDOFF_2026-11-06_POST_RESUME.md)
records the subsequent failed unpaused control, actual native playback-wrapper regression and local
fix. The control produced fresh completed audio; the probe missed nested acknowledgements, so the
treatment never ran. **129 local validation tests**, lint, format and diff checks pass. The updated
exact-image CPU canary and corrected GPU pair are pending. All completed containers terminated.
Reservations are $54.776661 against $54.893328, not verified billed spend. The handoff specifies a
proposed final CPU240/GPU600 continuation guard; it is not implemented or launched. No resume or
full Wave-2 qualification pass is claimed. Earlier counts and budget snapshots below are historical.

**Controlled pre-model adjustment:** the first H100 slot stopped at the hardware check before model
startup. Its report-creation-to-final-cleanup window is **13.996 seconds**, preserved with the report
hash in [lifetime evidence](gpu-pre-model-lifetime-20261106.json). The old monitoring code queried all
enumerated devices and required one row; the failed report did not retain the rows, so a host-wide
enumeration is a hypothesis, not an established cause. Monitoring now derives the single CUDA-visible
device's UUID using the pinned Torch API and queries that exact UUID with `nvidia-smi --id`. Multiple
CUDA-visible devices, missing/mismatched UUIDs or wrong hardware refuse; no arbitrary first-row fallback
is permitted. A mismatch now retains hardware evidence. The Torch UUID representation is checked against
the [pinned upstream implementation](https://github.com/pytorch/pytorch/blob/v2.13.0/torch/csrc/cuda/Module.cpp).

The agent explicitly revised its own one-allocation guard to permit **one pre-model replacement**, while
keeping the same $3.25 cap and original 1,200-second aggregate GPU envelope: conservatively account
**200 seconds** for the failed slot and hard-limit the replacement to **1,000 seconds**. The previous
slot terminated and never started the model; the replacement has no further replacement allowance.
This is not a new 20-minute GPU envelope, a refunded reservation or verified billed spend. An extra
$0.125 CPU envelope covers its five-minute preflight. The replacement's report is
[gpu-resume-comparison-20261106c.json](gpu-resume-comparison-20261106c.json).

The replacement CPU preflight passed, including actual native append-counter semantics. Its full
orchestrator import took **32.111 seconds**, exceeding the old 30-second deadline but completing within
90 seconds. It emitted the diagnostic stack sample. This confirms that the old deadline can reject
a valid cold import; it does not prove all cold-start variance or the earlier GPU timeout is solved.
**128 local harness checks** pass, including UUID selection/refusal and one-claim lifetime-budget guards.
The paired model result below must be read from the final report; a preflight pass is not serving proof.

2026-11-06. The user explicitly requested resolving the CPU gate and running GPU validation, noting
that substantial isolated Wave-2 work had exposed integration failures one at a time. The agent
announced a finite **$3.25 additional compute envelope**, bounded CPU diagnostics and **one H100
allocation**, with no GPU allocation retry. This is resident-continuation validation, not full Wave-2
qualification or permission to publish/promote a production image.

## Before allocating GPU

The [first traced CPU diagnostic](post-resume-import-diagnostic-20261106.json) passed the actual
orchestrator/postlude import, HTTP/native-error bridge, fresh-process harness and named RPC. Its
container terminated. This did not reproduce the prior 30-second import timeout.

The first [complete preflight](gpu-resume-comparison-20261106.json) then hit that same import limit.
Its retained trace was in cold dependency loading through vLLM configuration/reasoning, MCP and
OpenAI SDK imports; it did not establish a network request or native generation deadlock. This
preflight container terminated **before any GPU allocation**. The full failed report and original
compute reservation remain retained.

The CPU-only import allowance is now **90 seconds**, with stack sampling every 25 seconds and
retained partial traces on timeout. The model/GPU deadlines did not grow. The corrected complete
preflight passed in the [continued report](gpu-resume-comparison-20261106b.json): its native import
completed in **26.141 seconds**, and the actual manager query instrumentation installed. Startup
variance is observed; a specific underlying cold-import stall has not been conclusively diagnosed.
No incomplete import or missing module is treated as a pass.

Source review also found a false assumption in the new liveness check: native `input_turn_seq` counts
within a turn and can reset on the next turn. `input_seq` is the monotonic session input counter within
the same epoch. The probe now requires increasing `input_seq` and `accepted_model_output_seq`, stable
session/lease/turn epoch and a valid positive per-turn sequence; it does not require that per-turn
sequence to increase across turns. The full native CPU canary executes real `DuplexEngineSession`
prepare/commit append methods on a minimal constructed owner: `(8,2)` advances to `(9,1)` for a new
turn, then `(10,2)` on another append in that turn. This is a counter-method fixture, not model serving.

**119 local harness checks** pass, including legitimate per-turn resets, stopped input/output,
playback confirmation, control/treatment separation and budget/cleanup continuation guards. Ruff,
format and diff checks pass. Production engine source/profile hashes, the 27-patch v0.26 candidate
and all capability flags remain unchanged. The last full engine CPU suite was not rerun.

## The paired experiment

The continuation uses the [previously prepared comparison](post-resume-confirmation.md): one fresh
unpaused control process, then a new engine process for native keep-pause/resume, on one H100.
Both receive the same pinned question sequence, real MiniCPM-o 4.5 model/profile, history/reconnect
prelude, completed fresh responses and explicit simulated playback confirmations. Each arm must
show new input and model-output progress in the same native identity/epoch, not just a resume ACK.
The second arm is skipped after a failed first arm or unconfirmed process/memory cleanup. Model
sampling is stochastic; waveform equality is not a pass criterion. Audio/context quality and exact
state export/restore remain separate acceptance gates.

The H100 report is authoritative for the result; the CPU preflight pass alone is not continuation
proof. The GPU allocation has a 1,200-second hard lifetime, per-arm 300-second model-start and
220-second subprocess bounds, a 200-second internal probe deadline and a 1,140-second outer exec
bound. Owned process groups and containers are torn down on failure and success.

## Cost and preservation

The H100 reservation was created before the first CPU preflight, and GPU was never allocated on
that failed path. The continuation atomically claims that unused GPU authorization **once**. It
requires a single failed/terminated CPU preflight, matching engine/profile/scenario, an unchanged
original full reservation and sufficient approved budget. Any previous GPU phase, uncertain cleanup,
changed engine or second claim refuses before cloud access. The failed report is embedded and its
file preserved. No old compute envelope is released or represented as verified billed spend.

An extra **$0.125 CPU-only envelope** covers the continued five-minute preflight, while keeping the
whole original $2.833333 CPU/GPU envelope. Together with the $0.05 diagnostic, this continuation
retains **$3.008333** within the $3.25 cap. Cumulative reservations are **$54.651661** against
**$54.893328**. Actual billing and historical storage/preparation charges remain unverified.

Full checkpoint capture is not exercised. The settlement provider, all-stage restore/activation,
private next-input heard context, independent native release, measured admission profiles,
concurrent persistent sessions and the continuous-hour gate remain open. A first passing pair does
not replace repeated-cycle/fault qualification or close Wave 2.
