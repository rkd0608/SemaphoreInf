# GPU validation status — 2026-11-04

Model: **openbmb/MiniCPM-o-4_5**, weights revision
`eb4141de24550a3a1a4082f718be58f46b761728`. Engine image/commit pins are in
[the deployment manifest](../../infra/validation/pins.json).

**Real-engine smoke passed. All test containers are stopped; no further GPU runs are scheduled.**

[Attempt 3](gpu-attempt-03.json) on one NVIDIA H100 80GB HBM3 produced **136,320 bytes of real
PCM audio in three chunks**, with first audio at **4.509 seconds**. The same engine session
resumed in **19.834 ms over loopback**. Playback acknowledgment committed **840 ms** of a
**2,840 ms generated** response, and the engine acknowledged the same bound with `truncate=true`
after reconnect. The observed engine-ready startup time was **391.471 seconds**.

A local regression test replays the captured acknowledgment and rejects forged playback offsets
and unrelated response IDs.

This is a correctness smoke, not an SLO pass: the player is simulated, directory authority is mocked,
network timings exclude the public internet, and engine `history_committed=false` means final history
reconstruction remains unverified. No soak, GPU crash recovery or multi-session economics is claimed.

## Evidence and fixes

1. [Attempt 1](gpu-attempt-01.json): thinker/talker loaded on H100; Code2Wav failed on
   `HyperPyYAML==1.2.2` with `ruamel.yaml==0.19.1` (`Loader.max_depth` missing).
   Fixed by pinning `ruamel.yaml==0.18.16`; an actual CPU YAML loader canary passes.
2. [Attempt 2](gpu-attempt-02.json): passed the YAML loader; Code2Wav failed resolving
   `cosyvoice2.flow.flow.CausalMaskedDiffWithXvec`. The vocoder wheel packages this under
   `stepaudio2.cosyvoice2`, while the model's flow.yaml uses the legacy namespace.
3. A CPU-only follow-up caught a second import trap: exposing the entire vocoder directory
   shadows its own package with its `stepaudio2.py` module. The deployment now bridges only
   the `cosyvoice2` and `flashcosyvoice` namespace directories, without altering model weights
   or engine source. [CPU evidence](gpu-decoder-preflight.json) confirms **all four classes
   referenced by the actual decoder YAML resolve successfully**.

The image retains its original Python interpreter and includes pinned vocoder dependencies.
Approximately 20 GB of pinned weights remain cached; GPU time is not used for downloads.
The probe requires audio, reconnect and a truncating playback acknowledgment; it does not
qualify a model from startup success alone. No 60-minute soak has run.

## Cost and authorization

The user explicitly approved uploading runner/adapter/generated-protocol/probe sources. Only
those source directories and the three validation payload files were uploaded. Credentials
were supplied to in-memory clients and were not stored in the repository or Modal config files.

Automatic approval review rejected a third GPU attempt under the existing $5 test limit,
because earlier conservative reservation envelopes plus another attempt exceed that limit.
No third GPU was launched under the original allowance. The user then explicitly approved one
additional bounded test, which passed. A cumulative local budget ledger now rejects repeated runs before
cloud authentication; failed attempts retain their full reservation until billing is verified.

[The ledger](gpu-budget.json) is a **reserved compute envelope, not an invoice**. Actual billed
usage has not been verified, and initial manual preparation/storage charges are not certified
by this ledger. Another managed attempt reserves approximately $2.09 for CPU preparation plus
one H100 container with a 15-minute lifetime, 10-minute startup deadline and 90-second probe.
The user explicitly approved one more test and a $7.10 cumulative compute allowance.
The launcher reserved and completed that one additional attempt. Cumulative managed compute
reservations total approximately **$6.92 against the $7.10 allowance**; these are not actual billed
charges. Cleanup completed, the active GPU list is empty, and no automatic retries are enabled.

## Locally prepared follow-up — 2026-11-04

No further GPU run has been made. The smoke probe now waits for response completion and retrieves
the matching finalized history item after truncation. It explicitly cancels outstanding generation
and bounds finalization to 30 seconds inside the existing 90-second probe. The exact pinned engine
contract requires both terminal output and playback settlement; `history_committed=false` alone
cannot establish whether a later empty or truncated item was finalized. Inspection records transcript
length, not transcript content, and does not certify exact heard-prefix alignment.

An optional lifecycle endurance mode repeats the workload for an hour and then tests two sessions
at once, with an 80-minute H100 container ceiling. It is not a single-session context soak or an
economics benchmark. Both follow-ups remain unrun. Fourteen local validation tests and lint pass.
The next recommended step is another short history probe, requiring a new allowance of at most
$2.10 (cumulative allowance $9.20). Preparing the harness and previewing its budget used no cloud
compute and did not change the reservation ledger.


## Approved history attempt 4 — 2026-11-04

[Attempt 4](gpu-attempt-04.json) used the approved single additional H100 test. CPU preparation
passed. The engine became healthy after **521.690 seconds**. The probe emitted **134,400 bytes
(2.80 seconds) of PCM**, first audio at **25.819 seconds**, resumed in **16.742 ms over loopback**,
and acknowledged truncation to **800 ms** of the **2,800 ms** generated response. The response
terminated and the engine answered **30 history-item retrievals**, but the probe did not accept
their item state within its 30-second finalization window. Overall status remains **fail**.

Local investigation found an error in the probe: it deliberately cancels outstanding generation,
then accepts only `completed` items. The exact pinned engine projects a cancellation terminal with
`status="cancelled"` into both response and item. That is a valid terminal state for inspection.
The probe now accepts `completed` or `cancelled`, rejects in-progress/failed/unrelated items, and
retains item identity/status/role for every retrieval. A regression exercises both terminal cases
through the real runner and an in-memory engine wire. **This correction was not rerun on GPU.**
Attempt 4 did not retain the retrieved item payloads, so the cancellation-state explanation is
supported by source inspection, not captured proof of those returned item states. We cannot
retroactively mark the test as passing or qualify the history prefix.

Pinned implementation: [terminal event projection](https://github.com/vllm-project/vllm-omni/blob/5917730a4b02aedb44d374173cdc1b10484ccd52/vllm_omni/engine/duplex/realtime_events.py)
(`audio.cancelled` projects `cancelled`; retrieval reads stored projected items).
[Engine log](gpu-engine-startup-04.log) and the failed report are retained. All owned containers
were terminated; an independent app-scoped listing returned no active containers. No retry or
endurance test was launched. Reservations are now approximately **$9.00 of the approved $9.20**,
not actual billed spend. Local validation after the correction: **47 Python tests pass** and
validation lint/format pass. The next GPU run still requires a separate explicit allowance.


## Recovery regression follow-up — 2026-11-04

The local probe additionally rejects an otherwise valid retrieved item received before the
matching `response.done`, and records whether each reply arrived after that terminal event.
Regression fixtures deliberately deliver a premature history reply before cancellation completes.
Both completed and cancelled terminal paths pass locally; failed/in-progress/wrong-item replies
are rejected. There are now 16 validation checks and 51 Python tests across the local suites.
No GPU rerun was performed, and the failed attempt 4 evidence and budget ledger remain unchanged.


## Qualification preparation and cumulative-playback correction — 2026-11-04

No additional cloud allocation or source upload occurred. The real runner now treats engine audio
duration as a cumulative response cursor and deduplicates journal replay. Summing the old cursor
values could over-ack later chunks; the first-chunk ACK in the preserved smoke artifacts was
unaffected. The fix and stricter late-ACK/history-boundary tests pass locally, not yet on GPU.

A true one-hour **single-session** probe is prepared, distinct from repeated lifecycle endurance.
It requires paced input, recurring real output and bounded memory/cadence, with early abort after a
failed history gate. CPU preflight checks probe imports and contract fixtures first. Cached reports
must match the current invocation. A CLI ceiling cannot exceed the recorded budget approval.

The new plan reserves approximately **$9.84 additional compute**, proposing a **$10 allowance increase
to $19.20 total** for one H100 with an 80-minute hard lifetime and no retries. Approval is pending.
The CPU rate reserve was corrected to $1.50/hour after checking current Sandbox rates; historical
reservations are preserved as estimates, not verified bills. All 66 local Python tests pass.
[The executable plan](wave2-gpu-qualification-plan.md) separates executable baseline gates from
full-state hooks that the pinned sidecar cannot provide. Full GPU qualification remains blocked.


## Attempt 5 — stored-item proof passed, soak stopped early

The user approved one H100 attempt with up to $10 additional compute, raising the allowance to
$19.20. [Attempt 5](gpu-attempt-05.json) passed the public stored-item heard-prefix proof and late-ACK
check: the same 20-character prefix remained, with 33 unheard characters excluded, at an 840 ms
playback frontier. Engine startup was 369.360 seconds, first audio 15.608 seconds, and resident
reconnect 15.934 ms over loopback. This does not certify private model context or acoustic alignment.

The continuous session received 92 input chunks but produced only three initial audio chunks;
it stopped at 91.467 seconds after 90 seconds without recurring output. Thus **no one-hour soak
pass** is claimed. Device memory observations from this short interval are retained but not admitted
as per-session reservations. The reference-voice stimulus was inappropriate for a response-required
workload; the harness now follows the pinned upstream question fixture/explicit turn protocol,
verified locally but not GPU-retested. All 67 Python tests and lint pass after that correction.

All containers were stopped and an independent listing returned empty. No retry ran. Cumulative
reservations are $18.833331 of the $19.20 approved allowance, not verified actual billed spend.
Full pause/checkpoint support remains absent from this binding. [Detailed result, corrected workload
and remaining gates](wave2-gpu-qualification-plan.md), [engine capability audit](gpu-engine-capability-audit.json).


## Attempt 6 — corrected workload active, interrupted before the hour

The user approved one corrected H100 run with up to $10 additional compute, raising the allowance
to $29.20. CPU preflight verified the upstream question fixture and the engine became healthy in
339.374 seconds. The history gate passed before the soak started. The last consumed checkpoint
was 1,383 seconds / 439 audio chunks on the continuous session, then the launcher received
`ConflictError: Modal Sandbox is shutting down.` No one-hour pass is claimed.

All containers are stopped. Retained provider status after cleanup says termination was requested;
it does not establish the initial cause, and exit 137 alone cannot identify OOM/timeout/preemption.
The current final probe report was unavailable; stale attempt-5 cache data was not accepted. Local
failure-context and host-RAM diagnostic guards now pass regressions, without another cloud run.
All 71 Python tests and lint pass. No JSONL progress recorder remains. Reservations are $28.666664
of $29.20 approved, not actual billing. No retry ran or is scheduled.
[Detailed evidence and limits](gpu-attempt-06.md).
