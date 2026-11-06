# Cheap CUDA components followed by a full-model resident baseline

2026-11-06. The user requested cheaper-GPU checks followed by another H100 model run for the
implemented Wave-2 work. The agent announced a **$3 additional reserved-compute cap**: one A10
attempt ($0.15 envelope), then one H100 baseline ($2.833333) only if the cheaper gate passed.
There are no automated allocation retries or hardware upgrades. Actual billing is unverified.

## A10: passed

[Final source-attested report](cuda-components-a10-20261106.json). Engine extension remains
`semaphore-session-state-v0.26-experimental`; production runtime source and the frozen single-session
profile did not change. CPU and CUDA phase attestations match. CPU preparation took **17.658s**;
the real NVIDIA A10 CUDA phase took **17.578s**. Both containers terminated.

The gate imports complete installed vLLM/vLLM-Omni model and codec modules, rather than extracting AST
methods. It uses Torch **2.13.0+cu130**, vLLM/vLLM-Omni **0.32.0**, Transformers **5.19.0** and the
43-file runtime overlay with reviewed dependency hashes. It executes:

- Actual native KV view/stride creation and the implemented AR KV export/restore codec across
  LBHNC, BLNHC, LHBNC (FP32) and LBNHC (BF16), with two synthetic layers and out-of-order physical
  pages. Only seven committed rows export; uncommitted rows and spare pages remain NaN. Restored
  host spare capacity is zero. Detached target device storage continues the attention operation
  with matching outputs, without aliasing the source. Digest corruption and committed NaN refuse.
- Real FP32/BF16 pinned host/device copies for strided tensor views on a non-default CUDA stream.
- Native deferred-sample commit with an actual CUDA event, private CUDA generator and the native
  Philox-offset rewind. Raw, boundary-rewind and capped cases pass; a foreign session does not
  mutate the pending batch, repeated commit does not duplicate callbacks, and saved bindings restore.
- Actual native MessagePack/WorkerWrapper named RPC with a collaborator worker; insecure callable
  serialization remains disabled.

This is **component evidence on synthetic pages and callback state**, not a loaded model, native
allocator activation, full state restore, model-quality or scheduling proof. The quiescence/authority
collaborators do not establish a real checkpoint boundary. Peak Torch-allocated memory after resetting
the statistic for the small copy/commit section was **8,521,728 bytes**; it is not whole-container or
model/admission memory, nor a peak across the preceding KV section.

## H100: failed resident continuation

[Final report](gpu-resident-baseline-20261106.json). The real H100 80GB started the model in
**221.255s**. It produced **134,400 audio bytes** during the initial serving/history test and
**263,040 bytes** across two fresh naturally completed responses before pause. Same-session reconnect,
public stored heard-prefix/late-ACK behavior and positive stale-generation refusal passed.

Native keep-pause succeeded at input sequence **8**, turn epoch **1**, accepted model-output sequence
**35**. Read-only worker and scheduler inventories were obtained for all three stages. Native resume
returned `ok=true` and `phase=running` for the same operation/state generation. The
[retained engine log](gpu-resident-baseline-20261106-engine.log) confirms `PAUSED_ALL` then `UNPAUSED`
on all three stage schedulers.

The **post-resume turn timed out after its 60-second bound**, with no affirmative fresh-audio receipt.
The full probe lasted **69.817s** and remains **fail**. This does not establish a specific CUDA fault,
lease bug, scheduler defect or model-policy cause. The original probe did not retain enough failed-turn
progress to distinguish blocked input from accepted input without a fresh response. No failure was
relabelled as success, and no second H100 attempt was launched.

Native release was unverified (`native_worker_and_transfer_absence_unconfirmed`). The engine process
group stopped; H100 memory returned from the final **59,506 MiB** observation to **4 MiB**, equal to
the pre-load observation. Both H100-attempt containers terminated. An independent service listing
after log retrieval reported no active validation containers. These are container/process cleanup
observations, not the missing native per-session release verifier or a measured admission profile.

The separate `--resident-baseline` scenario requires a completed source/profile-matched cheap GPU
report via `--component-evidence`. It verifies CPU preparation and cleanup, all four KV cases and
the three CUDA commit cases before budget reservation for H100. The selected evidence is fingerprinted
in the model-run report. A changed source, failed case or uncertain cleanup refuses before allocation.

The baseline exercises the existing full MiniCPM-o 4.5 model with the frozen one-session eager profile:
real runner/WebSocket audio, public heard-history and late-ACK behavior, same-session reconnect,
positive stale-generation rejection, fresh naturally completed turns, all-stage owner inventories,
native initialized keep-pause, resident resume and new subsequent response/audio.

It deliberately **does not invoke component capture**. The default strict checkpoint scenario still
requires affirmative Stage0/KV/request captures and still fails when any capture fails. The baseline
records `component_capture_status=not_exercised`; it refuses if capture was unexpectedly invoked.
This tests already implemented resident serving while the known
[host-sample settlement provider](deferred-host-sample-settlement.md) remains missing. It does not
turn an expected capture refusal into a passing recovery test or allow resume after uncertain capture.

CPU/GPU containers each have a 20-minute hard lifetime. Model startup is bounded to ten minutes,
the probe to five minutes, and the engine process group and containers are always torn down. Native
per-session resource release remains independently unverified; container teardown cannot replace it.
The raw H100 report remains the authority for the failed outcome.

## Limits and next work

These cases do not GPU-qualify every existing CPU test or inactive optional engine mode. State codecs,
transport, generators and real serving are covered only at the stated boundaries. All-stage
checkpoint restore/activation, settlement failure reconciliation, independent release, private next-input
heard context, measured admission profiles, concurrent persistent sessions, the continuous hour and
full Wave-2 closeout remain open. No engine manifest capability flag or production image is promoted.

Local harness regression checks before H100: **84 passed**, including baseline/strict-capture separation,
source-matched cheap-GPU gating, failed-case/cleanup refusal and existing timeout/cleanup/budget guards.
After the timeout, failed-turn diagnostics now retain input chunks/commit, input sequence, wait phase,
fresh/completed response counts and audio byte count in the final report, without raw media/text or
JSONL progress files. Two new CPU cases distinguish blocked append from output starvation; **86 harness
checks** pass. These diagnostic changes have **not** been GPU-retested and are not a continuation fix.
Ruff/format and diff checks pass. Production engine code is unchanged; its last full CPU suite remains
1,072 passes, with five additional deferred-commit diagnostics recorded separately.

Next bounded diagnosis: replay control/input/attachment state transitions on the actual native CPU
runtime where possible, retaining proof of input acceptance and frontier advancement. Do not assume
the resume ACK proves productive scheduling. A future model experiment should compare an unpaused
second question against the same input after keep-pause, with bounded read-only post-turn diagnostics,
to distinguish stimulus/model-policy behavior from a pause-specific stall. CPU fixtures cannot settle
the model's GPU inference/response decision. Settlement-provider implementation remains independently
required before a checkpoint-capture attempt.

The two attempts retained **$2.983333** of the announced **$3** additional compute envelope.
Cumulative reservations are **$51.633328** against **$51.649995**. Both one-attempt limits are used;
there is no remaining authorized retry in this sequence. These are maximum reservations, not verified
billed spend; historical preparation/storage charges remain outside verified billing evidence.
