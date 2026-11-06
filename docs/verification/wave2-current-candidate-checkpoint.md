# Current-candidate verification checkpoint

Latest same-date [A10 component and H100 resident-baseline evidence](cheap-gpu-and-resident-baseline-20261106.md):
real CUDA component checks pass on synthetic KV/callback fixtures. The full-model H100 baseline
passes serving/history and native pause/resume ACKs, then times out on its post-resume turn. That
baseline does not invoke capture; it is not a checkpoint-recovery pass. All containers terminated,
no retry occurred, and productive resident continuation remains unproved. The strict-capture
attempts and their deferred-host-sample blocker are retained below as distinct earlier evidence.

2026-11-06. The user requested hardware evidence for the substantial implemented work before
finishing the remaining recovery providers, then a final end-to-end Wave-2 qualification. This
changes the immediate work order. It does not lower the full [run contract](wave2-run-contract.md)
or promote engine capabilities. The latest tested GPU candidate is patch 27 / v0.26. The latest
hardware result reaches the actual worker capture guard and exposes deferred host-sample work.
No component export, state restoration or resident continuation pass is claimed.

## Local evidence

- All **1,057 engine CPU checks** passed in 88.28 seconds with local shared memory/sockets enabled.
  The first restricted run could not create those OS resources; that was not treated as a code failure
  or silently skipped. Patch/file replay and both owner inventories also passed.
- All **64 adapter/runner/benchmark checks** passed, plus Go race tests and local conformance.
  Conformance uses a deterministic fixture and explicitly skips its GPU variants.
- Go race tests were rerun uncached with a separate disposable PostgreSQL 17 database and loopback
  S3/KMS emulator. The separate-process control-plane/agent test was then run with built binaries
  and passed; it had explicitly skipped in the first broad invocation without those binaries.
  This is local integration evidence, not real GPU end-to-end platform proof or AWS qualification.
- **59 validation-harness checks** passed after the GPU harness corrections, including a fresh
  interpreter importing the actual job/probe/protocol/runner paths. Repo-wide Ruff, Go vet and
  whitespace checks passed. New harness changes do not change the engine patch series. A later
  [CPU-only Modal bridge check](gpu-checkpoint-bridge-cpu-20261106.json) passed with real FastAPI/HTTP,
  the installed native exception type and a declared collaborator engine. It verifies the bridge,
  not model execution. The container terminated; its conservative reservation was $0.05.

[Compact verification results](wave2-checkpoint-cpu-20261106.json) preserve commands, scopes and log
hashes alongside these test counts. No GPU qualification is inferred from those counts.

The [case inventory](wave2-checkpoint-test-map-20261106.json) preserves all 1,057 exact case IDs
across 32 test files, file hashes, CPU outcomes and related hardware scenarios. A related scenario
does not mean that every isolated negative case has executed against CUDA. Unmapped GPU coverage
remains explicit. Log hashes identify the local evidence; raw local console logs live in `/tmp`.

## Hardware checkpoint

The [launcher](../../infra/validation/checkpoint.py) is separate from the blocked full-seal launcher.
It transfers only verified runtime patches and allowlisted application/test sources. Both CPU and GPU
containers verify 43 candidate runtime files and 36 reviewed dependency/profile files before imports.
The explicit frozen single-session deploy, source/manifest/model revisions, bundle and separate
validation instrumentation hashes are recorded. A loopback-only, token-protected bridge calls the
real private native controls; the diagnostic wrapper reaches actual native capture utilities without
replacing their guards or inventing session owners. This is an instrumented experimental image,
not a qualified production image.

The intended one-session scenario is:

1. Prepare pinned weights/decoder, source hashes and actual harness imports on CPU.
2. Verify H100 identity and start the exact patched MiniCPM deployment, with a 600-second startup bound.
3. Generate real audio through SidecarRunner and the native WebSocket, confirm a simulated playback
   frontier, reconnect the same session, inspect terminal public heard-history and reject late ACK
   expansion. The authority used by this probe is explicitly a local test authority.
4. Reject a stale native lease, query and pause at the implemented idle-turn boundary, inspect real
   worker/scheduler owners and capture Stage0, AR KV and request/RNG components. Capture refusals
   fail the scenario; missing components never become an empty successful checkpoint.
5. Resume that same resident session and require new model audio following another explicit input turn.
6. Preserve the native close outcome. Unknown release remains unverified and cannot seal Wave 2 or
   free production admission. Terminate the engine process group and owned Modal container regardless.

CPU preparation and GPU container lifetimes are each capped at 20 minutes, with four CPU cores and
32 GiB host RAM, one H100, no GPU upgrade, no automated compute retry and final reports rather than
JSONL progress records. The conservative compute reservation is $2.833333 per attempt; actual billing
is not verified. Approval and reservations are retained in [the ledger](gpu-budget.json).

### Attempt evidence

[First checkpoint](gpu-checkpoint-20261106.json): CPU source/decoder preflight passed. A local network
connection failure occurred before allocation; the same reservation was continued with network access.
The GPU container then failed before model loading because the new job imported the protocol-dependent
probe before bootstrapping application paths. Both containers were terminated. This is a harness bug,
not model inference evidence. The correction bootstraps paths in both phases and imports the job/probe/
protocol in a fresh interpreter during CPU preflight. A dedicated regression check passes.

[Corrected checkpoint](gpu-checkpoint-20261106b.json): explicitly approved as one further attempt.
The exact patched MiniCPM server started on a real H100 80GB in **298.374 seconds**. It emitted
**136,320 audio bytes in three chunks**, reconnected the same native session in **17.018 ms**, verified
the stored public heard-prefix against engine-declared marks, and verified that a late ACK did not
expand that stored history. These are short functional observations with simulated playback, not SLO,
private model-input context, acoustic alignment or soak evidence. A native running-state query passed.

The run then failed because the test bridge assumed a rejected native control returned a result,
whereas the actual API raises `DuplexSessionError`. Its deliberately invalid generation became HTTP500
and stopped the scenario before pause/capture/resident-resume. Generation zero reached input validation,
not the positive stale-generation branch. The bridge now preserves typed rejections, uses a positive
noncurrent generation, and requires `stale_generation`. Local regressions and the real CPU HTTP/native
exception canary pass; corrected native GPU controls are **not yet retested**. The new CPU canary runs
in preparation before any future GPU allocation. No automatic further GPU retry occurred.

Both corrected-attempt containers terminated. Native whole-session release remained unconfirmed,
as expected while its independent verifier is absent; container cleanup is a different receipt. Sparse
GPU samples peaked at **58,490 MiB** during this short test, not a per-session admission measurement.
The scenario's overall status remains **fail**. Its separate assessment preserves the observed subset;
the original error/events remain in the report. Nothing here closes Wave 2.

Across historical and new attempts, conservative reservations total **$34.383330** against the
**$35.20** approved allowance. These are retained maximum envelopes, **not actual billed spend**.
Another H100 attempt cannot fit in the remaining reserved allowance; it requires a new bounded approval.

### Remaining-control attempt and initialized-context correction

The user explicitly approved another $2.10 allowance ($37.30 cumulative) for one remaining-control
attempt. [Its final report](gpu-checkpoint-20261106c.json) records v0.24 startup in **244.306 seconds**,
**134,400 real audio bytes**, same-session reconnect, public heard-history and late-ACK checks, native
running query and **positive noncurrent-generation refusal**. The bridge correctly returned
`stale_generation`; its previous exception-handling bug did not recur.

Pause refused with `failed_precondition: session_policy_owners_not_idle`. Capture, inventory,
resident resume and post-resume audio were not run. The GPU was torn down: observed memory returned
from a sparse peak of 58,950 MiB to the **4 MiB** pre-load level, the engine process group stopped,
and both owned containers terminated. This is teardown evidence, not the missing per-session native
release verifier. The overall checkpoint remains **fail**.

Source diagnosis established a definite guard bug: accepted input sets `context_locked` permanently
to prevent later instruction changes, but our idle barrier classified that latch as active work.
[ADR-052](../adr/0052-initialized-context-idle-barrier.md) records the correction and limitations.
Patch 26 preserves the latch/instruction policy while removing it from the activity check. Every
other busy-owner, authority and native device guard is retained. The regression executes the actual
pinned append method followed by barrier pause/resume: accepted input failed before the fix and passes
afterward, with the latch still set. Existing busy-owner cases now use initialized context.

**1,059 full engine CPU checks pass in 92.16 seconds**, including patch replay and owner inventories;
41 focused barrier/control cases and all 59 validation checks pass. Repo and changed native-source
lint pass. [The v0.25 case inventory](wave2-checkpoint-test-map-v025-20261106.json) keeps every new
candidate's hardware status untested. Owner counts, deployment policy and capability flags are unchanged.
All 26 patches/54 files reproduce. No v0.25 GPU run or automatic retry was started.

Conservative reservations are now **$37.216663** against the **$37.30** allowance, not verified billed
spend. The [next offline plan](gpu-checkpoint-next-plan-20261106.json) is blocked by the remaining
allowance. The next hardware task is to retest the corrected barrier/capture/continuation path; the
separate concurrent-session checkpoint and full closeout remain pending.

### v0.25 pause retest and capture-workload correction

The user subsequently approved the same one-attempt H100 envelope for the corrected guard. The
[v0.25 report](gpu-checkpoint-20261106d.json) records startup in **223.253 seconds**, **134,400 real
audio bytes**, same-session reconnect, public heard-history/late-ACK checks, native running query
and positive stale-generation rejection. **All three native stages acknowledged keep-pause**;
the prior initialized-context refusal did not recur.

The following inventory request refused `state_inventory_unavailable: No stage owners are registered`.
The acknowledged pause frontier was input sequence **0**, turn epoch **1**. The history scenario had
explicitly cancelled the old response, advancing its epoch and retiring those stage-owner records.
Source review confirms this is intentional cancellation behavior. An acknowledged pause on that
post-cancel epoch is not evidence of retaining and continuing model state. No component capture,
native resume or post-resume audio occurred; the overall checkpoint remains **fail**.

The validation sequence is corrected locally: after history verification, submit another explicit
turn of the pinned speech stimulus in the **same** persistent session; require its fresh response/audio
and normal completion; inspect actual live stage owners before pausing; and reject a paused receipt
with a zero input frontier. After capture/resume, require a new response ID and audio, excluding queued
audio from earlier responses. No owner is fabricated and the engine's empty-owner refusal is preserved.
This changes the harness, not engine source, deployment policy or capability flags.

**66 validation checks pass**, including naturally completed versus cancelled/failed turn boundaries,
old-audio refusal, missing-owner gating before pause, zero-frontier refusal and operation ordering.
Repo lint/whitespace checks pass. The 1,059 engine CPU result remains the last full source regression
result; unchanged engine code was not needlessly retested for the harness edit. The revised workload
has **not** been run against the GPU and could expose further integration limitations.

The engine process group and both Modal containers terminated. GPU usage returned from a sparse
58,951-MiB observation to its **4-MiB** pre-load observation; native per-session release remains
unverified. Reservations now total **$40.049996**, against the approved **$40.05** cumulative ceiling,
not verified billed spend. No further GPU retry started. Retained-state capture/continuation,
concurrent sessions and final Wave-2 qualification remain open. The offline next plan records that
another attempt exceeds the current allowance.

### Authorized autonomous continuation: three finite H100 attempts

The user asked the agent to finish fixes and run GPU tests without waiting for further routine
confirmation in this session. The agent announced a finite **$9 additional reserved-compute cap**,
at most three H100 attempts, CPU preflight before GPU, 20-minute GPU lifetimes and cleanup. This
superseded the earlier one-attempt restriction for this continuation only. It did not authorize a
full seal/hour or unlimited retries. The three attempts are complete:

| Attempt | Concrete new evidence | Stop reason / correction |
|---|---|---|
| [e](gpu-checkpoint-20261106e.json), v0.25 | Same native session accepted six real speech chunks and completed two fresh responses; query/history/generation checks passed. | Live CachedRequestState inventory exceeded metadata budget while expanding scalar token sequences. [Patch 27](../adr/0053-bounded-scalar-inventory.md) reduces metadata without exposing values, bypassing unknown owners or raising the metadata cap. |
| [f](gpu-checkpoint-20261106f.json), v0.26 | Live inventories for stages 0/1/2 and keep-pause at input sequence 7 passed; the scalar diagnostic fix worked on actual model state. | A callable in the test binding RPC was correctly refused by native default serialization. The harness now uses a fixed named method with primitive arguments, a separately fingerprinted worker hook and a CPU native codec/wrapper canary; generic pickle fallback stays disabled. |
| [g](gpu-checkpoint-20261106g.json), v0.26 | CPU native transport canary passed; the same session completed fresh turns, all-stage inventories succeeded, native keep-pause acknowledged input sequence 8, and the real native → worker component route was reached. | Real capture refused `stage0_capture_model_work_pending`: an actual deferred host-sample owner/event remains. No component bytes, native resume or post-resume audio proof followed. |

The last run started in **257.29 seconds**. Paused Stage0 scheduler diagnostics observed zero in-flight
tokens/placeholders/streaming updates and 14 exclusive page references, while model inventory still
held `_MiniCPMO45PendingSamples` with a CUDA event and host `[1,3]` sample tensor. Scheduler/device
pause is not a complete model-host commit boundary. [The explicit settlement workplan](deferred-host-sample-settlement.md)
details this definite missing provider and the uncertainty/resume guards it requires. Neither clearing
the pending pointer nor invoking native commit blindly inside read-only capture is an accepted fix.
Native commit clears its pointer before event waiting, so a failed first call can make a blind second
call look empty/successful without having applied the update.

All **1,072 full engine CPU tests** pass in 92.87 seconds; all 27 patches/54 files reproduce and owner
counts stay unchanged. **70 validation checks** pass. Five new focused CPU diagnostics of the actual
native commit method pass separately, including real CPU generator rewind and event-failure ambiguity;
they do not qualify an unimplemented settlement provider. The [v0.26 case inventory](wave2-checkpoint-test-map-v026-20261106.json)
records these scopes without relabeling isolated CPU cases as individual GPU passes.

All engines and owned containers terminated; final observed GPU usage returned to the **4 MiB** starting
level for each run. Per-session native release remains unverified. Retained compute envelopes used
**$8.499999 of the $9 continuation cap**; all historical/current reservations sum to **$48.549995**
against **$49.05**, not verified billed spend. The cap is reached and no further GPU attempt was
started. The next implementation is the selected-path native quiesce settlement provider, followed by
capture/continuation hardware validation. Multi-session serving tests and the final Wave-2 contract,
including all-stage restoration and the continuous hour, remain pending.

## Multiple persistent sessions: next separate checkpoint

The user also requested multiple persistent sessions on 2026-11-06. Run **two concurrent sessions
first**, then consider four only after actual memory and headroom measurements. Keep the current
single-session hardware attempt unchanged: its native pause/capture guards require exclusive engine
ownership. Shared-engine pause/restore/cleanup cannot be inferred from ordinary concurrent serving.

Before hardware allocation, freeze a separate concurrent-serving profile: session capacity, stage
sequence/batch limits and scheduling policy must be explicit, with identical model/precision pins.
Changing a public session cap alone does not establish effective worker capacity. Native typed config,
startup and runtime limits must agree. Compare against the single-session baseline and predeclare
latency/cadence acceptance limits before interpreting performance as qualified.

| Scenario | Required observations |
|---|---|
| Simultaneous useful output | Both sessions receive paced real inputs and recurring nonempty model audio; separate IDs, cursors and response/ACK ledgers. |
| Alternating idle/active sessions | A quiet resident session survives while another generates, then produces useful output on its next turn. |
| Reconnect one session | Stable native identity and coherent replay/frontiers; the other session continues without replacement or a global restart. |
| History and authority isolation | Distinct histories and heard frontiers; cross-session/stale resume identities refuse. Public projection checks alone do not prove private model-context isolation. |
| Slow consumer/backpressure | Observe the declared bounded behavior and continuing progress of the other session. Streaming pause is not claimed by the current idle-turn barrier. |
| Close one session | Other sessions keep generating. Record real per-session cleanup receipts; never infer capacity reuse from a disconnected socket. |
| Capacity and memory | Observe shared model memory, incremental per-session GPU/host use, allocator peaks, cadence and tail latency at 1 and 2 sessions; reject excess admission safely. Only then consider 4. |

Existing local concurrency/fencing/tenant-resume-cap tests are useful contract evidence. None is a
hardware density proof. This plan allocates no further GPU and does not reuse the current attempt's
approval for a new profile/run. Any new attempt needs a concrete bounded compute plan within an
approved allowance.

## Work remaining for the final Wave-2 run

The hardware checkpoint tests the implemented serving/control path. It does not exercise an integrated
inactive KV target/parked installation, process-RNG activation, Thinker/audio-stage device restoration,
or coordinated all-stage checkpoint restoration, because those public/native paths are still incomplete.
Those helper CPU tests remain hardware-unqualified. Complete the selected all-stage lifecycle, independent
whole-session absence verification, private next-input heard-context proof, measured resource/admission
profiles and required corruption/stale-owner/recovery fault scenarios. Then run the configuration-bound
end-to-end acceptance matrix and one uninterrupted useful-output session of at least 3,600 seconds.
The [closeout checklist](wave2-closeout-checklist.md) remains the final acceptance map.
