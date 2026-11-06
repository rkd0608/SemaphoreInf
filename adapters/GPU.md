# GPU qualification gate

Current 2026-11-04 prerequisite: all paid launcher modes are blocked because the pinned image lacks
an explicit successful resource-release contract. A terminal alone can follow failed cleanup.
[Experimental extension and evidence](../docs/verification/engine-release-extension.md).
The [engine/platform build plan](../docs/plan/09-engine-and-platform-scale.md) puts complete state
operations and runnable probes before GPU qualification. No new run allowance is authorized.

The local G1-G7 suite uses a fake engine. It cannot qualify a model, GPU memory reservations, real
checkpoint export, lossless pause, latency or restore-cost accuracy. `--require-gpu` deliberately
fails while those proofs are absent. A fixture file alone is not accepted as evidence.

The real sidecar binding targets the documented vLLM-Omni v0.32.0 duplex contract:
https://docs.vllm.ai/projects/vllm-omni/en/v0.32.0/serving/realtime_duplex_api/

Deployment must supply an immutable engine image digest/revision and a pinned model weights revision;
MiniCPM-o 4.5 is the first planned model. No unmeasured ModelProfile is advertised as packable.

To qualify the real model:
1. Provision the founder-approved GPU host and engine image/model revision; record both in the report.
2. Open a duplex session through `SidecarRunner` with `playback_commit_policy=ack_only`; capture
   negotiated capabilities, real audio duration metadata and playback acknowledgments.
3. Run the 60-minute stability/latency/memory soak and reconnect/engine-eviction scenarios.
4. Implement explicit engine-specific export/restore and reversible-pause hooks if supported; prove
   G2/G4/G5/G6 with actual state, corruptions, memory pressure and crash-during-write injection.
   The generic duplex wire has no generic checkpoint export; interruption is not a lossless pause.
5. Measure checkpoint/restore/cold-start costs (G7), then generate the measured ModelProfile.
6. Add a GPU execution job and require all applicable groups. Unsupported capabilities must remain
   reason-coded and non-packable; do not relabel skipped tests as passing.

Local files are NVMe staging, not a managed encrypted object store. Tenant KMS/object-store upload,
provider deployment, WebRTC media and GPU CI are outstanding production qualification work.


A real-engine H100 smoke now passes for the pinned MiniCPM-o revision. See
[the evidence](../docs/verification/gpu-validation-status.md). It verifies audio, engine-resident
resume and truncating playback-ack signaling. It does not complete G1-G7 GPU qualification;
final history reconstruction (`history_committed=false`), soak stability, pause/checkpoint hooks
and packing measurements remain unverified.


Attempt 5 now proves the public stored-item prefix at an engine-declared boundary and shows that a
late full ACK cannot restore its unheard suffix. Private model KV context/acoustic word alignment
remain unverified. The one-hour soak aborted at 91.467 seconds because the reference-voice workload
did not produce recurring output. The harness now uses upstream's response-required question and
turn protocol, verified locally but not GPU-retested. No pause/export support was fabricated;
[the current gate report](../docs/verification/wave2-gpu-qualification-plan.md) lists remaining blockers.


The corrected attempt 6 sustained recurring output through a 23-minute checkpoint (439 audio chunks)
but was interrupted by sandbox shutdown. No one-hour pass or admission profile was produced. All
containers are stopped; the initial shutdown cause is unresolved. [Attempt-6 evidence](../docs/verification/gpu-attempt-06.md).
