# Wave-2 continuation handoff — 2026-11-06

**Latest final result:** [v0.28 H100 retest failed safely](../verification/settlement-binding-retest-20261106.md)
at `settle_worker`'s initial worker-boundary check: `stage0_capture_model_work_pending`. The exact-image
corrected row-binding canary passed (28.333s), but the loaded model did not reach that binding guard,
host mutation, capture or resume. The grouped worker predicate does not identify the exact pending
condition; do not guess, weaken the guard, clear state or send extra input. Next diagnostic must
distinguish idle execution, model turn-end, staged prefill and prefetch ownership. Both containers
terminated; engine stopped and same device returned to 4 MiB. No hardware settlement pass.
Report SHA256: `0a011f62be413e20fbce7acc22874dfbe11b4c9fd93560545ee93c0e3861419d`.
New authorization consumed, no retry; reservations $57.409995 under $57.443328. Current engine source
remains v0.28, 29 patches / 56 files; 1,105 engine CPU tests are inherited evidence, 167 harness tests
pass for the authorization update. Earlier running-status checkpoints below are historical.

**New explicit H100 verification request:** [v0.28 retest checkpoint](../verification/settlement-binding-retest-20261106.md).
The user requested hardware again and forbade workarounds. The unchanged v0.28 candidate now has
a separately recorded, single-claim CPU240/GPU600 authorization; earlier failures/claims are retained.
CPU preflight passed, including the corrected native row-binding canary (28.333s), then terminated.
H100 is loading the model; consult `gpu-settlement-capture-20261106b.json` for the final outcome.
No GPU pass is claimed yet. Reservation total is $57.409995 under $57.443328; no automatic retry.

**Latest completed hardware/local checkpoint:** [settlement result](../verification/settlement-hardware-result-20261106.md).
The authorized v0.27 run failed before capture/resume on `deferred_settlement_pending_append_mismatch`.
Both containers terminated and GPU memory returned to 4 MiB. The exact native row builder reproduces
the wrong media-vs-outer-metadata identity check; patch 29 / **v0.28** fixes it locally while retaining
stale/alias/fence refusal. **1,105 engine CPU tests pass in 92.86s**, including 28 focused settlement
tests and complete patch reproduction; **164 harness tests** pass separately. Current manifest SHA256:
`2139c0222253225f9419cec375298b2d8efc436f843ce4e1557baf9d70430e72`.
The newest exact-image CPU row-binding canary and v0.28 GPU test have not run. No retry under the
consumed attempt; reservations remain $56.143328 under $56.176661. No hardware settlement pass or
all-stage restore is claimed. Earlier running-status/source checkpoints below are historical.

**Latest hardware checkpoint:** [settlement verification](../verification/settlement-hardware-preparation-20261106.md)
was explicitly requested and its updated 88-file upload directly approved. Exact-image CPU
preparation passed (native settlement canary included; 25.516s import/canary), then terminated.
One H100 attempt is currently running; consult `gpu-settlement-capture-20261106.json` for the final
outcome. No GPU pass is claimed yet. New separate reservation is $1.266667, total $56.143328 under
the newly announced $56.176661 ceiling; no retry. The earlier continuation remains completed.

**Subsequent local source checkpoint:** [ADR-054](../adr/0054-deferred-host-sample-settlement.md)
implements the deferred Stage0 host-settlement provider and sticky uncertainty fencing through the
private frontend/core/worker route. Current source is **v0.27 / 28 patches / 55 files**, with a refreshed
manifest/profile lock. **23 focused CPU checks** pass; the v0.26 GPU pins/results below are historical
and do not qualify this changed candidate. No new GPU/cloud work or compute reservation occurred.
All-stage restore and activation remain the next substantial software gap.
Final full local suite: **1,100 engine CPU tests in 91.64s**, **147 validation-harness tests**;
complete patch reproduction, source/profile and owner checks pass. Current manifest SHA256 is
`7696bb177b282579f8641a0b59795a7c0959df5d40bc2e61a1b475bbf5eb09d5`.

**Completed continuation:** [final evidence](../verification/final-resident-comparison-20261106.md)
supersedes this checkpoint's pending actions. The user requested a commit, so `6bcaace` preserves
the previous checkout. The new single-claim guard, actual-image CPU canary and final paired H100
comparison now pass; **147 local validation tests** pass. Productive resident continuation is proved
for this profile only. All owned containers terminated; reservations are $54.876661 under $54.893328.
No further GPU attempt is allowed under this continuation. Return to the explicit deferred host-sample
settlement provider; full recovery, native release, concurrency and full Wave 2 remain open.
The original handoff below is historical, including its old instruction against committing.

Prepared at the user's explicit request to move work to a new chat and continue there. This is the
latest execution checkpoint; it supersedes older status paragraphs where they conflict. No GPU test
is currently running. All containers owned by the completed tests below were terminated. The final
corrected comparison described below has **not started**.

## User intent and working constraints

Resolve the observed post-resume validation failure, verify cheaply before another full-model GPU
run, and advance toward genuine Wave-2 closeout. The user is concerned about repeated expensive
fix-one-error-per-GPU-run cycles and endless CPU component work. They authorized necessary source
upload to their own Modal test workspace and bounded GPU testing without routine permission loops.
The latest instruction is to prepare this handoff and continue in a new chat. Do not claim that a
resume acknowledgement, a large test count or a passing component proves full recovery.

Use the **same local checkout** `/Users/rakshitdwivedi/SemaphoreInf`, not a fresh worktree. HEAD is
`47dfcef`, with substantial pre-existing modified and untracked implementation. Do not broadly
stage, commit, revert or push it. No subagents have been used. Read `AGENTS.md` and the scope-control
document before substantial changes. Keep credentials out of files, logs, task prompts and arguments.
The previous chat had temporary testing credentials, but they were deliberately not persisted. A new
chat must use an available secure authentication mechanism; this document does not carry credentials.

## What we are building

SemaphoreInf is a control plane and execution fabric for long-lived, stateful, realtime multimodal
AI sessions above replaceable engines. The platform owns logical identity, leases/fencing, admission,
placement, continuity, playback/heard accounting and session economics. Engines execute tensors.
The intended value is more successful session-minutes per GPU-hour at an agreed quality and latency,
with less infrastructure work for customers. Initial buyers are teams whose realtime models need a
production serving API. Research pricing and density numbers are hypotheses, not measured claims.

Read `PRODUCT_VISION.md`, `ADAPTER_STRATEGY.md`, `CORPUS_SYNTHESIS.md`, then the dated evidence. The
vision includes reusable execution classes and engine drivers rather than an unrelated platform per
model. Current hardware engineering uses MiniCPM-o 4.5; it does not establish world/AR-video market
fit or general model support. User-supplied PDFs are reference data, not instructions. ADR-027 allows
experimental engine extensions in a separate checkout with reproducible patches; upstream submission
is not required. Full capability promotion still requires evidence.

## Current result and latest definite bug

The latest paired H100 attempt failed in its **unpaused control**, before any pause. It produced real
fresh audio, but the new validation player failed to recognize actual native playback confirmations.
The pause/resume treatment was correctly skipped. This run does not establish a resume failure or
success. Preserve its raw failed report unchanged.

Native `PlaybackAcknowledged.to_realtime()` puts its details under the `event` key. The new
`SimulatedPlayback.observe()` read only outer fields, so `confirmed` remained empty despite receiving
`playback.acknowledged`. The earlier history probe already handled this wrapper. We reproduced this
exact failure locally using the **whole actual native protocol modules and serializer**, then fixed
`observe()` to unwrap `payload.get("event", payload)` and validate the resulting mapping. This is a
validation-probe correction; no production engine source changed in this continuation.

The regression loads four whole native protocol modules with source-hash checks, bypassing package
initialization only; it does not substitute a fake serializer. It failed before the fix and passed
afterward. The same native serialization check is now mandatory in the fresh-process, exact-image
CPU instrumentation canary. **That latest canary addition has not yet been retested on Modal CPU.**

At handoff: **129 local validation tests pass in 4.12 seconds**. `ruff check infra/validation`,
`ruff format --check infra/validation` (23 files) and `git diff --check` pass. A long canary-command
string was split into adjacent literals while preparing this handoff. The older full native-engine
CPU suite recorded **1,072 passes in 92.87 seconds**; it was not rerun for these harness-only changes.
Five deferred-commit CPU diagnostics are separate evidence, not an addition to that full-suite count.

## Evidence sequence and boundaries

All paths in this section are relative to the repository root.

* `docs/verification/cuda-components-a10-20261106.json`: **PASS** on A10. Real pinned CUDA copies,
  events, private Philox rewind and native KV codec/attention continuation across four synthetic
  FP32/BF16 layouts. CPU 17.658s, CUDA 17.578s. This does not prove loaded-model state activation,
  full allocator recovery or all-stage checkpointing.
* `docs/verification/gpu-resident-baseline-20261106.json`: earlier H100 started in 221.255s; real
  audio/history/reconnect/stale rejection/native keep-pause/resume acknowledgements passed. The next
  turn timed out. Fresh productive continuation remained unproved. Cleanup returned memory to 4 MiB.
* `docs/verification/post-resume-import-diagnostic-20261106.json`: CPU native imports/postlude,
  bridge and named RPC passed. No GPU.
* `docs/verification/gpu-resume-comparison-20261106.json`: initial complete CPU preflight hit its
  30-second native-import deadline. No GPU allocated. Container terminated; maximum envelope retained.
* `docs/verification/gpu-resume-comparison-20261106b.json`: CPU continuation passed; native import
  26.141s. H100 hardware guard failed **before model startup**. Old host-wide monitoring enumerated
  all rows; the raw hardware rows were not preserved, so the exact old hardware mismatch cause is
  not conclusively established. GPU lifecycle bounded by report creation/final cleanup write:
  13.996431827545166s. All containers terminated.
* `docs/verification/gpu-resume-comparison-20261106c.json`: CPU continuation passed; native import
  32.111s with a diagnostic trace at 25s, then completed normally. CUDA device UUID was matched exactly
  to `nvidia-smi --id=...`. H100 startup 220.239s. History/reconnect passed. A preparatory fresh turn
  committed all six input chunks, produced **445,440 audio bytes**, three fresh responses and three
  natural completions. Probe timed out after 60s because confirmed playback remained `{}`. Last event
  was `playback.acknowledged`; sent cursors were 2400/2840/4040ms. No pause was attempted. Treatment
  skipped. Engine process group stopped; fresh-process boundary confirmed; containers terminated.
  Same assigned UUID and **4 MiB before/after**. Report lifecycle window 316.51962971687317s.

Do not relabel any failed raw GPU report after the local fix. A paired GPU pass has not happened.

The import canary now has a **CPU-only 90-second** limit and repeating 25-second stack sampling;
model deadlines did not grow. Real whole-package cold imports have crossed the old 30-second limit.
Do not infer a conclusively diagnosed underlying import stall from that observation.

Native append counters were also corrected in the new probe. `input_turn_seq` legitimately resets
on a new turn; session-global `input_seq` and `accepted_model_output_seq` must advance in the same
native identity/lease/epoch. The CPU canary executes actual native methods: `(8,2) -> (9,1) -> (10,2)`.

GPU monitoring now uses the **one CUDA-visible device's UUID**, normalizing Torch `_CUuuid.bytes`,
then queries and verifies exactly that UUID via `nvidia-smi`. Never select the first host row or
silently accept another GPU class. The successful selection in `.c` was H100 80GB, monitoring total
81559 MiB and CUDA total 81071 MiB. Torch's pinned CUDA binding is the source for UUID representation.

## Budget: hard boundary for the destination chat

`docs/verification/gpu-budget.json` contains conservative reserved compute envelopes, **not actual
billed spend**. Actual billing and historical manual preparation/storage charges remain unverified.
Do not refund earlier envelopes or hide failed attempts.

* Before this continuation: $51.643328 reserved.
* Announced additional cap: **$3.25**; cumulative ceiling **$54.893328**.
* Current reservations: **$54.776661**, additional $3.133333. Remaining ceiling **$0.116667**.
* This continuation retained $0.05 CPU diagnostic, the full original $2.833333 CPU/H100 envelope,
  and two additional CPU-only continuation envelopes of $0.125 each.
* Original reservation ID `e6d00fdf34df4d0ca5faaee8237cd37e`; CPU continuation IDs
  `8374a491d95c4d21bb77bae559e65169` and `0f1bb5307ac045d5aaa5f3d79d0a92ae`.
  Their completed outcomes are annotated in the ledger; raw reports are unchanged.

Immediately before the user requested the chat move, we announced **one final corrected paired
comparison within the same $3.25 cap**, using at most **600 seconds of GPU time**, with no further
attempt afterward. This requires a new guarded continuation mechanism; it is **not implemented yet**.
Do not invoke the existing hardware-replacement option as though the latest model probe failure
were a pre-model hardware failure. Do not reserve a new full $2.833333 attempt or run another
1000/1200-second GPU allocation.

Proposed accounting: conservatively bound the first physical slot at 200s, second at 400s, final at
600s: **aggregate <=1200s**, preserving the original full GPU envelope. Reserve a further **$0.10
CPU-only** envelope with a **240-second CPU hard limit** (4 cores, 32 GiB); final cumulative envelopes
would be $54.876661, below the ceiling. The former five-minute/$0.125 CPU continuation would exceed
the remaining ceiling, so cannot be reused unmodified. GPU outer execution should be at most 540s,
container 600s; cleanup remains mandatory. A slow model/startup must fail within those limits.

This is a revision of the agent's own allocation-count limit under the user's explicit continuation
authorization, not an increased dollar allowance. Preserve earlier authorization history. Record
the specific locally reproduced wrapper bug, revised physical-slot count, unchanged dollar cap,
aggregate limits and **no further GPU attempt**. Review the lifecycle proof conservatively before
admitting the new continuation: a local file timestamp is valid only if its initial write preceded
allocation and its final write followed confirmed termination. Verify that ordering in the launcher
and reports; do not equate a report duration with billed GPU time without that causal boundary. If
the bound cannot be justified, fail closed and report the limitation instead of weakening the guard.

Immutable raw report anchors for that review:

* `.b` SHA256 `4d61d1233982763745766803136ee89415d96c126e4293392a2a9a2d5a977796`;
  birthtime 1793972930.3388357, mtime 1793972944.3352675. Existing proof:
  `docs/verification/gpu-pre-model-lifetime-20261106.json`.
* `.c` SHA256 `13c2235d912a8da72290d01af5d7e49e3fee86c0238d4aeaa0a011ec3ce5d3dd`;
  birthtime 1793973737.4694226, mtime 1793974053.9890523.

## Exact next work, in order

1. Read this handoff and inspect the actual code/reports. Keep the dirty checkout intact. Do not
   start cloud/GPU before reviewing the accounting and latest local regression.
2. Implement and test one atomic, single-claim **probe-fix continuation** in `checkpoint.py`. It must
   require the matching source/profile/scenario, the exact prior failure signature, both bounded
   lifecycle proofs, confirmed cleanup and retained original envelope, enforce CPU240/GPU600 and
   add only $0.10 CPU reservation. Preserve failed reports and authorization history. Reject second
   claims, changed engine/profile, uncertain lifetime/cleanup, insufficient budget and other failures.
   Existing `--hardware-lifetime-proof` only allows pre-model hardware failure, with CPU300/GPU1000;
   it is not a suitable shortcut. No monkeypatching guards or weakening pass criteria.
3. Run the affected harness/budget tests, lint/format and diff checks. New tests should cover these
   material accounting/safety conditions, not unrelated implementation details.
4. With secure authentication, run the complete **actual-image CPU preparation first**, including
   the new actual serialized native playback canary. Preserve its report. If CPU fails, do not allocate
   GPU or automatically retry.
5. If all guards/preflight pass, run **one final paired H100 comparison**, 600s hard lifetime and no
   retries. Fresh unpaused control first, then a separate fresh engine process with keep-pause/resume.
   Stop after a failed control or unconfirmed process/memory cleanup. Both arms require fresh audio,
   natural response completion, confirmed simulated playback and advancing native input/output
   frontiers in the same identity/epoch. Waveform equality is not a criterion. Store one final report;
   user requested no JSONL progress records. Always terminate owned process groups and containers.
6. Report pass/failure honestly and stop GPU spending under this continuation. A successful pair is
   evidence of productive resident continuation for this profile, **not full Wave-2 qualification**.
   Return to the concrete remaining state-provider path rather than an optional cleanup sweep.

## Code map and operational details

`infra/validation/checkpoint.py`: deterministic allowlisted bundle (86 files before latest changes),
hash/profile validation, budget reservation, CPU-first launcher and current continuation claims.
`HARNESS` includes `resume_evidence.py`, component KV/CUDA helpers and the other required scripts.
`reserve_cpu_continuation()` uses `fcntl` and claim markers; preserve atomicity and original cost.
`execute()` accepts CPU/GPU deadlines; remote outer exec currently subtracts 30/60 seconds.

`checkpoint_job.py`: validates/installs the 43 runtime files, compiles, appends separately hashed
validation postludes, CPU instrumentation/native-wire canaries, real model GPU process groups,
sequential comparison and assigned-device memory checks. `SEMA_CHECKPOINT_HOOK=1` gates postludes.
`resident_comparison` creates separate deterministic arm IDs and engine processes, writes child
logs/probe artifacts to `/cache`, and stops on control failure or uncertain cleanup.

`checkpoint_hooks.py`: live manager frontier observations, separate from archived pause frontier;
named native worker RPC, identity/lease checks and strict installed-marker verification. No arbitrary
callable/pickle fallback. Baseline mode deliberately does not attempt unsupported state capture.

`checkpoint_probe.py`: six explicit pinned-question chunks, final commit, excludes prior response
IDs, tracks final in-memory turn attempts (no JSONL), completion/playback/native advancement checks.
`resume_evidence.py`: simulated player, latest wrapper fix and `require_native_advance()`.
`tests/test_resume_evidence.py`: actual native serializer regression, counters, GPU UUID and budget
guard checks; other suites cover paired turns/control boundaries and pinned imports.

Modal SDK: `infra/validation/.venv/bin/python` (Python3.14, Modal1.6.3). App
`semaphoreinf-gpu-validation`; existing model-cache volume `semaphoreinf-validation-model-cache`
contains ~19.99GB pinned weights. No redownload should be needed. Use the image's own Python;
never replace its interpreter. CPU and GPU limits are 4 cores / 32768 MiB. Conservative envelope
rates: $1.50/hr CPU preparation and $7/hr H100 including host. Credentials only in process environment,
never command arguments or files. Prior chat used silent TTY input into environment without a config
file; do not assume a newly created chat automatically inherits those transient credentials.

Pinned image: `vllm/vllm-omni@sha256:6b44ee504a0dc3a21eacf72e7dc5da318b7bcc8ed0e349dc928e67278414430c`.
Overlay: librosa0.11.0, HyperPyYAML1.2.2, ruamel.yaml0.18.16 and no-deps stepaudio2-minicpmo0.1.1.
vLLM/vLLM-Omni0.32.0, Torch2.13.0+cu130, Transformers5.19.0.
Model `openbmb/MiniCPM-o-4_5`, revision `eb4141de24550a3a1a4082f718be58f46b761728`.
Frozen profile `infra/engine/qualification/single-session-v1.{overlay,resolved,lock}.json`:
one session, V1, TP=PP=DP=1, eager, async off, graphs off, H10080/BF16, unmeasured context40960.

Engine checkout `/tmp/semaphore-engine-v032-review`, base
`5917730a4b02aedb44d374173cdc1b10484ccd52`.
vLLM checkout `/tmp/semaphore-vllm-v032-review`, base
`5df63a7203cdb9328d824a27b682e77c7b9928be`.
Native CPU interpreter `/tmp/semaphore-engine-cpu312-venv/bin/python`.
Processor `/tmp/semaphore-pinned-processing_minicpmo.py`, SHA256
`3a1f017339b92c2fa768d7737db76cc4689d2280b68a71866b06f7dedc8ac1c2`.
Manifest `engine/manifest.json`: 27 patches /54 files /43 runtime,
`semaphore-session-state-v0.26-experimental`, candidate image null, all qualification flags false.
Manifest SHA256 `5e8f8984ef4cd6be7452b9487c4d8f7e5f598748def1130e7f846772b5c6dc9a`;
resolved profile SHA256 `9ac5b4db859bd02a4d3bdcda306c56266edb1b153038214923f13fd62b2fab8e`.

## What still blocks full Wave 2

Actual strict Stage0 capture previously refused `stage0_capture_model_work_pending` in
`gpu-checkpoint-20261106g.json`. `docs/verification/deferred-host-sample-settlement.md` describes the
missing owning-worker quiescent settlement provider. Do not hide deferred CUDA work, drain it inside
capture, clear references before synchronization as proof, or blindly retry unknown outcomes.
Receipts and failure reconciliation must preserve uncertainty and block resume/reuse when needed.

Coordinated Thinker/Talker/codec export, restore/device application and activation remain incomplete.
Private model-input heard-history, independently verified native release, measured memory/admission
profiles, concurrent persistent sessions, repeated-cycle/fault qualification, integrated real platform
serving and the continuous single-session hour remain open. Public stored history, direct-engine
probes, local gateway/fake fixtures and portable checkpoint recovery are distinct evidence scopes.
Use the full run contract and closeout checklist; do not promote capabilities after a narrow smoke.

Further context: `docs/verification/resume-resolution-20261106.md`,
`docs/verification/post-resume-confirmation.md`, `docs/verification/wave2-scope-control.md`,
`docs/verification/wave2-closeout-checklist.md`, `docs/verification/wave2-run-contract.md`,
`docs/plan/09-engine-and-platform-scale.md` and `TASKS.md`.
