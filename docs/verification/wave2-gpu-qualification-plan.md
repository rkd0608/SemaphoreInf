# Wave-2 GPU qualification — attempt 5 and remaining gates

**Result: public stored-item history passed; the one-hour soak aborted early. Full qualification
is incomplete. All containers are stopped, and no retry is scheduled.**

[Attempt 5](gpu-attempt-05.json) used the approved single H100 attempt. CPU preflight imported the
complete probe and passed cumulative-playback/history canaries before GPU allocation. Engine/model
pins stayed unchanged. Engine startup took **369.360 seconds**; the full launcher ran **521.509 seconds**.
[Engine log](gpu-engine-startup-05.log).

## What passed on the real engine

The probe acknowledged the first **840 ms** of a **2,840 ms** generated response, reconnected in
**15.934 ms over loopback**, truncated unheard output and waited for cancellation to finish. It
retrieved the correct cancelled assistant item. The expected and actual retained prefixes were
both **20 characters**, with matching SHA-256 digests; **33 characters of unheard suffix** were
excluded. After a late full playback ACK, a second retrieval preserved the same prefix.

This is a proof of the **public stored item at an engine-declared boundary**. It does not prove the
private model KV context or acoustic word alignment. The pinned data plane can synthesize fallback
alignment marks using duration proportions. Those limits remain explicitly false in the report.
[Pinned data-plane implementation](https://github.com/vllm-project/vllm-omni/blob/5917730a4b02aedb44d374173cdc1b10484ccd52/vllm_omni/model_executor/models/minicpmo_4_5/duplex/data_plane.py).

The runner's cumulative-duration correction was used in this run: 800/1,800/2,800 ms map to a
2,800 ms response, not 5,400 ms. Replayed journal events are deduplicated before new platform output.
[Pinned model-channel cursor](https://github.com/vllm-project/vllm-omni/blob/5917730a4b02aedb44d374173cdc1b10484ccd52/vllm_omni/engine/duplex/session/model_channel.py).

## Why the soak did not pass

One native engine session received **92 paced input chunks**. Maximum input gap was **1.184 seconds**.
It generated only three initial audio chunks, then exceeded the 90-second output gap limit. The
probe stopped at **91.467 seconds** with `no_recurring_audio`; it did not bill an idle hour or mark
an idle socket as a pass. This is failure to exercise the required recurring workload, not proof
that the engine crashed or leaked. No engine failure was reported in the probe.

The workload used the model's reference-speaker clip as repeated input. That was a poor choice for
a response-required workload. Upstream's own regression driver uses a separately hashed
`response_required_16k.wav`, deterministic sampling and explicit final input commits.
[Pinned upstream helper](https://github.com/vllm-project/vllm-omni/blob/5917730a4b02aedb44d374173cdc1b10484ccd52/tests/e2e/online_serving/helpers/minicpmo_4_5_duplex.py),
[pinned turn driver](https://github.com/vllm-project/vllm-omni/blob/5917730a4b02aedb44d374173cdc1b10484ccd52/tests/e2e/online_serving/helpers/minicpmo_realtime_duplex_scenarios.py).

The harness is now corrected locally: CPU preparation downloads that immutable public question
fixture, verifies its SHA-256 and mono 16 kHz PCM16 format, and pads its final partial second without
truncating words. The continuous session uses temperature zero, no seeded greeting, and a final
commit after each spoken question. [Local stimulus preflight](soak-stimulus-preflight.json) verified
the real 5.469-second file; wire regressions check the turn protocol. **These workload changes have
not been rerun on GPU.** A future run must still last 3,600 seconds with one session, recurring output,
paced input, five-second memory samples and bounded memory growth after warmup.

## Measured observations, not an admission profile

Nineteen GPU samples from the short failed soak recorded whole-device memory p50
**57,876,152,320 bytes** and p95/max **57,880,346,624 bytes**. These include engine preallocation and
cover only about 91 seconds. [Observation profile](gpu-attempt-05-observations.json) remains
`admission_eligible=false`, `packable=false`, with per-session reservation and checkpoint costs null.
These values cannot qualify a per-session p95 curve or an hour-long memory plateau.

## Remaining full qualification gates

| Gate | Status | Required work |
|---|---|---|
| Stored-item heard prefix and late-ACK behavior | Passed on H100 | Preserve the evidence; retain scope limits |
| Private model heard context | Unverified | Context/state inspection or independent exact evidence |
| Continuous one-hour session | Failed early | Run corrected response-required workload after new approval |
| Per-session memory profile | Unmeasured | Allocator instrumentation across context/workload drivers |
| Reversible generation pause | Unsupported by current binding | Engine quiesce/barrier/resume extension and real continuation proof |
| Full checkpoint export/import | Unsupported by current binding | Complete multi-stage state extension and real restore/corruption/crash tests |
| Checkpoint/restore cost profile | Unknown | Measure actual implemented operations against cold/recompute costs |

[Capability audit](gpu-engine-capability-audit.json) records the current binding's actual limits.
The pinned plugin has no generic pause or export/import methods. `supports_model_internal_state`
is not a state export contract. `Sidecar.pause()` and `Sidecar.checkpoint()` refuse unsupported
operations, and conformance `--require-gpu` still fails. Full state work is specified in
[ADR-016](../adr/0016-engine-session-state-qualification.md); it has not been implemented.

## Budget and execution controls

The user approved one attempt with up to **$10 additional compute**, raising the allowance to
**$19.20**. It reserved **$9.833333**. Cumulative reservations are **$18.833331**, not verified billed
spend. The full reservation is retained even though the attempt stopped early. Automatic cleanup
and an independent app-scoped empty-container listing were verified. No retry is authorized.

The launcher enforces both the command-line ceiling and recorded approval. An offline preview:

```sh
infra/validation/.venv/bin/python infra/validation/run.py \
  --gpu-qualification --plan-only --budget-usd 19.20
```

At the current ledger it reports a new envelope of $9.833333 and a cumulative $28.666664, exceeding
approval. It makes no cloud calls. A paid attempt uses one H100 with an 80-minute hard lifetime,
600-second startup limit, 90-second history gate, one-hour soak, no retries or scaling, and cleanup
in `finally`. CPU preparation is limited to 1,200 seconds; stale cached reports cannot pass the
per-invocation ID check. A failed probe process exit cannot become passing evidence.

[Modal pricing](https://modal.com/pricing), checked 2026-11-04, lists H100 at $0.001097/second,
Sandbox CPU at $0.00003942/core/second and RAM at $0.00000667/GiB/second. Four physical cores and
32 GiB cost about $1.34/hour before GPU. The launcher reserves **$1.50/hour for CPU preparation**
and **$7/hour for the GPU container**. Historical $1/hour CPU envelopes are preserved as estimates,
not retroactively asserted as verified bills. Build, storage, egress and unrelated charges are
outside this compute envelope.

All **67 local Python tests** and Ruff checks pass after the workload correction. The corrected
question fixture and its source pin were added after attempt 5; they are not retroactive evidence
for that run. No new source upload or paid run occurred while correcting it.
