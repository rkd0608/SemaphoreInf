# R7 readiness review, 2026-11-22

Read-only review while R6 s5-20261122-2030-94ab is live. No runtime/harness source
edits, tests against live resources, quota changes, GPU builds or GPU launches.

## Quota and existing assets

- AWS account 014498623375, us-east-1: GetServiceQuota ec2/L-DB2E81BA reports
  "Running On-Demand G and VT instances", Value 0.0. Existing request
  a524dafc3384493195e54fc4d3ba5637dXm80WC0 asks for 8.0 and now has status
  CASE_OPENED (last updated 2026-11-22). This finding is scoped to us-east-1,
  not all AWS Regions. AWS MCP itself returned invalid/expired credentials;
  these reads used the separate verified local w0-console credential bridge.
- Nebius console https://console.nebius.com/limits, Compute filtered by l40s:
  compute.instance.gpu.l40s, eu-north1, usage 0, quota 8. This numeric limit
  was read from the console; the CLI all-page allowance list omits limit values.
- Project project-e00grpdppr00rfn67esey8/default-project-eu-north1 is ACTIVE.
  All-page Compute platform listing offers gpu-l40s-a, preset 1gpu-8vcpu-32gb
  (1 GPU, 8 vCPU, 32 GiB RAM, 48 GB GPU memory); gpu-l40s-d is also offered.
  Quota/catalog do not reserve hardware; available capacity still needs checking.
- Project's full custom-image list has no entries: no baked L40S worker image.
  Registry registry-e00pte19fe1b9448k3 is ACTIVE; bucket
  nebius-controller-artifacts is ACTIVE, NOT_SUSPENDED, versioning ENABLED.
- Local filesystem has about 5.3 GiB available at review. The old plan's 15 GiB
  note is stale. Do not download/export multi-GB model images without a storage plan.

## Existing foundations versus missing execution path

| Area | Implemented foundation | Missing before R7 |
|---|---|---|
| Hosted GPU placement | GPU type/count profile fields and matching | Both EC2 and Nebius CheckPreparedPlacement explicitly reject nonzero GPU revisions |
| Slot admission | Prepared enrollment/artifact epoch checks | worker_readiness.go explicitly rejects GPU revisions before slots are admitted |
| Agent execution | Generic AppReplica GPU device assignment, sampling and recycle supervisor | prepared_worker passes nil GPU inventory and an empty slotPlan; GPU UUID layout/attestation must be wired into the hosted path |
| Weights and secrets | Exact-image artifact/runtime-secret loaders | app_replica.go restricts artifacts and runtime secrets to CPU revisions; Speaches weights cannot use that path unchanged |
| Runtime preflight | Exact Docker/driver/toolkit/GPU/CDI checker | prepared-worker currently invokes verifyWorkerRuntime with nil profile; pin and enforce L40S runtime checks at each worker boot |
| Image | GPU-capable Ubuntu/NVIDIA provisioning recipe with CDI-at-boot | No L40S profile or qualified image; pin actual base, Docker, driver and toolkit versions, persist profile, and verify real-device preflight |
| Staging catalog | R6 multi-provider copies, registry/bucket, per-run keys/groups | staging_nebius.nebius_worker_profile hardcodes gpu count 0; add L40S profile/placement/region without coupling it to a required AWS GPU worker |
| Capacity/freeze | CPU W0/W1 and old H100 W2/W3 capacity model | Current GPU capacity branch only accepts p5.4xlarge; no R7 freeze mode for Nebius L40S-only workers with AWS CPU control plane |
| Suite | MC workloads/R6 and existing timing/telemetry plumbing | No r7 row or executable GPU-01..04 judgement/reconciliation |
| Fixture pack | CPU echo/WebRTC pack and two transport validation | GPU echo has server/tests only; no packed GPU spec. Speaches lacks packed spec, pinned model revision/file manifest, offline bundle and protocol probe |

Specific source anchors: pkg/provider/nebiusprov/launcher.go CheckPreparedPlacement;
pkg/provider/ec2prov/launcher.go CheckPreparedPlacement;
pkg/directory/appdir/worker_readiness.go GPU.Count guard;
cmd/sema-app/prepared_worker.go verifyWorkerRuntime(nil) and runAgent(nil,...[]slotPlan{{}});
pkg/agent/app_replica.go runtime-secret/artifact GPU guards;
infra/validation/staging_nebius.py nebius_worker_profile;
infra/validation/staging_capacity.py resolve;
infra/localstack/staging_suite.py ROWS;
infra/validation/staging_pack.py pack.

Do not merely remove CPU guards. Implement and test exact device allocation, GPU runtime
attestation, bundle/secret isolation and lifecycle reconciliation, then admit that qualified path.

GPU echo has fake-CUDA tests demonstrating per-session memory allocation/free and no-GPU
health refusal; these are not real GPU qualification. Its one-time write/held allocation is
useful for memory/recycle gates, not sustained inference-utilization claims.

Speaches is the chosen real STT fixture. Current upstream docs confirm transcription-only
WebSocket mode at /v1/realtime using intent=transcription and a transcription model parameter:
https://speaches.ai/usage/realtime-api/ . Verify health, events and offline-cache behavior
against the already pinned image digest; current docs do not prove that particular image.
Pin the chosen faster-whisper model revision and every bundle file; test a real transcription
output and epoch-bound copy to the eu-north1 store. No live fixture run was performed here.

## Recommended build order after R6 settles

1. Implement the single-GPU hosted path and regression tests: exact UUID binding, GPU-aware
   preflight/admission, artifact and secret support, stop/recycle/baseline and cleanup.
2. Wire R7 catalog, capacity/freeze and GPU-01..04 workloads. Package GPU echo and the pinned
   Speaches/model bundle. Rehearse locally with explicitly simulated GPU evidence.
3. Freeze final agent/fixture pack once these agent changes settle; do not bake first and
   change the binary afterward. Resolve disk-space limits without touching live R6 assets.
4. Pin L40S runtime profile and exact CUDA base; perform a separately approved bounded L40S
   image bake from that pack. Require real-device preflight and verified builder cleanup.
5. Freeze/run Nebius-first R7 with AWS CPU control plane. Test first useful output, device
   evidence, return to idle baseline across repeated recycles, and client/gateway timing.
   Ensure sample windows account for the agent's 10-second GPU sampling cadence.
6. Keep the AWS GPU half pending the quota grant, then bake/qualify its distinct AWS image.

L40S suggested shape remains gpu-l40s-a/1gpu-8vcpu-32gb; selecting it is not a launch.
The subsequent user review requested HTTP-streaming gap analysis and build preparation for
the handoff. The gateway and placement still reject http_stream; GPU echo and Speaches do
not qualify it. See docs/context/HANDOFF_2026-11-22_R6_R7.md for CORE-03f/B7 implementation
and acceptance work. Exact third-model/runtime pins remain open; no transport was built here.

No R7 code was changed during the live R6 run. This report supersedes the older plan's
"only images and harness wiring remain" implication with the concrete hosted-GPU blockers.
