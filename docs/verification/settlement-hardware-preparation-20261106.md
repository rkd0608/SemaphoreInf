# Settlement hardware verification preparation — 2026-11-06

**Final outcome:** [failed hardware result and locally reproduced binding correction](settlement-hardware-result-20261106.md).
Both containers terminated; no retry. The run below is complete, superseding its running status.

The user requested hardware verification of the new settlement provider, then continued local work.
The useful experiment is one loaded H100 session: actual CUDA pending owner → keep-pause/host
settlement → read-only Stage0/KV/request capture → resident resume → completed new audio, confirmed
simulated playback and advancing native counters in the same identity/lease/turn epoch.
No full recovery or native session-release claim follows from this narrow test.

## Prepared and verified locally

The new `--settlement-capture` mode uses an atomic single claim under a separate authorization,
preserving all previous reservations and the earlier continuation's no-further-attempt rule. Limits
are CPU240/GPU600, with CPU210/GPU540 outer execution and automatic container termination. The agent
announced a $1.30 additional reserved-compute cap; the actual maximum envelope is $1.266667.
The recorded ceiling is now $56.176661. Existing reservations remain **$54.876661** because the claim
has not executed. If admitted, the reserved total would become $56.143328. These are conservative
compute reservations; actual billing and build/storage/egress remain unverified.

Conservative CPU $1.50/hour and H100-including-host $7/hour envelopes exceed the configured 4-core,
32GiB Sandbox host plus H100 rates checked against [Modal pricing](https://modal.com/pricing) on
2026-11-06. Rates observed: CPU $0.00003942/core/second, memory $0.00000667/GiB/second,
H100 $0.001097/second. Historical reservations are not recomputed or refunded.

The exact-image CPU canary now executes whole installed native host bookkeeping/private generator
semantics, native MessagePack receipt encoding/validation and poisoned-barrier refusal. A positive
canary report is mandatory before GPU allocation. Local harness tests verify single-claim/source/
profile/budget binding, CPU-first scheduling, missing-canary refusal, cleanup, explicit settlement
before capture and real CUDA-owner/drain evidence. **164 local validation tests pass in 4.21s**;
Ruff lint/format and diff checks pass. The previously verified engine suite remains 1,100 CPU tests;
no production engine source changed in this harness preparation.

The validation wrapper requires the loaded Stage0 inventory to contain a native deferred owner,
a `torch.cuda.streams.Event` and int64 `[1,3]` host samples before settlement. A successful empty-owner
no-op cannot count. It separately requires the pending owner to be absent afterward. The receipt must
match the paused operation/generation/lease/frontier. Capture failure stops before resume; missing
completed audio, playback confirmation or native advancement fails the experiment.

## Approval and execution update

Automatic execution review initially rejected the source-upload action before process creation: the updated
**88-file private runtime/test bundle** needs direct approval for transfer to the user's existing
Modal app **`semaphoreinf-gpu-validation`**, even though the earlier bundle's upload had been approved.
The blocked command did not request credentials, consume a claim, contact Modal or create containers.
The [offline plan](gpu-settlement-capture-plan-20261106.json) records the exact bundle fingerprint,
manifest/profile pins and proposed limits. No actual-image CPU or hardware result exists for this
new mode at that checkpoint. The plan is not a passing test report.

The user subsequently explicitly approved this updated bundle/destination; automatic review accepted
that approval. The bundle still matched the saved plan. The single claim executed, bringing retained
reservations to **$56.143328** under **$56.176661**. Exact-image CPU preparation passed and its container
confirmed termination. Instrumentation, actual native serialized playback/append counters and the
native settlement canary passed in **25.516 seconds**. The one H100 attempt is running; no GPU
settlement/capture/continuation pass is claimed until the
[actual final report](gpu-settlement-capture-20261106.json) completes. No retry or full Wave-2
qualification is authorized by this record.
