# R7 — GPU workers on AWS and Nebius (plan, 2026-11-22)

## Local workflow evidence (2026-11-23 UTC)

The [artifact-free worker and streaming report](../verification/artifact-free-workers-20261123.md)
records real local steady, rollout, tenant and HTTP-streaming checks across runs, with
verified cleanup. The final HTTP run is 6/6 successful with 12 body reads each and matched
usage. Earlier apparent HTTP passes were false positives and remain explicitly rejected.
The dedicated staging streaming edge rule is now implemented with proposer review and
explicit user source-edit approval; Terraform validates offline. A new exact release
freeze and real ALB/GPU qualification under fresh approval remain required. No paid run.

## Local-first correction (2026-11-23 UTC)

Run 4 passed fleet startup, then the frozen CLI rejected the echo image's unqualified
`python@` reference before deployment. The reference now names the same digest under
`docker.io/library/python`; all three fixture specs and image imports pass locally.
The suite now runs image preflight before infrastructure creation and retains its proofs.
See the [diagnosis and verification](../verification/r7-local-first-20261123.md).
Local stack startup/cleanup passed; full interactive customer-journey rehearsal and R7
GPU checks remain open. Do not reuse historical packets or launch a paid retry without
a newly frozen plan and explicit approval.

## Current preparation (2026-11-23 UTC)

The artifact-backed Nebius-only GPU path, fixture packs, executable GPU-01..04 checks
and operator launcher are implemented and locally verified. The first bake failed
during SCP upload, with verified empty temporary-resource cleanup. The corrected bake
and R7 are ready for one explicit operator command after the new agent claims ownership;
no successful hardware preflight or R7 qualification yet. The user now asks for commands
and handoff, deferring optional fixes. [Current evidence and commands](../verification/r7-preparation-and-bake-20261123.md).
This supersedes the historical assessment below. AWS GPU qualification remains separate.

## Historical launch assessment (2026-11-22, successor takeover)

**Not ready to launch.** The older same-day statements below about unimplemented GPU
and HTTP-streaming paths are superseded by the [local hosted-GPU report](../verification/local-hosted-gpu-path-20261122.md)
and [local HTTP-streaming report](../verification/local-http-streaming-20261122.md).
Those implementations exist; GPU evidence is simulated and the interactive streaming
rehearsal is still open. The remaining order is: forced-Nebius R6 qualification under
fresh approval; local L40S catalog/capacity/freeze, executable GPU-01..04 checks and
pinned fixture/model packs; local rehearsal; final agent/fixture freeze; separately
approved image bake with real-device preflight and cleanup; separately approved
Nebius-first R7. The [bake draft](22-r7-image-bake-plan.md) must pin a new R7 agent,
the exact base image and cost envelope. The older R6 agent pin is insufficient.
AWS GPU qualification remains pending its quota gate; this assessment did not reread
live quotas or launch cloud resources. See [the queue](../agent-queue.md) for bounded work.

R7 is the seventh row of the [run matrix](22-real-environment-run-matrix.md): GPU-01..04 on an
approved AWS L4/A10G worker, then a Nebius L40S worker. It closes P22-B2 (AWS GPU image and
profile) and the L40S half of P22-B3. Each paid step needs fresh explicit approval.

| Row | Check | Gate |
|---|---|---|
| GPU-01 | Preflight on the GPU worker | driver, toolkit and CDI name the exact device; profile matches the catalog |
| GPU-02 | Session on a GPU worker | first output/turn recorded; GPU use and memory sampled (ADR-107) |
| GPU-03 | Recycle baseline | after session-end recycle, GPU memory returns to the idle baseline |
| GPU-04 | GPU load comparison | client and gateway timings agree within the stated error (A4) |

## What exists (read 2026-11-22)

- **AWS bootstrap (ADR-113):** `infra/worker-ami/provision.sh` `WORKER_GPU=l4|a10g` with pinned
  driver `575.57.08` and container toolkit `1.18.0` (`infra/worker-ami/gpu/artifacts.json`),
  baked profiles `gpu/{l4,a10g}.json` that `worker-preflight` verifies; catalog examples
  `infra/provider-catalog/aws-gpu-{l4,a10g}.json` (`g6.xlarge` $0.8058/h, `g5.xlarge` $1.006/h).
- **Nebius image recipe:** `infra/worker-image-nebius/` with the `ubuntu24.04-cuda12` base for GPU,
  toolkit, `nvidia` runtime and a boot-time CDI unit. Tested in a simulated host only.
- **Measurements:** agents sample GPU use and memory every 10 s (ADR-107); recycle with a
  GPU-baseline check (CORE-05d) is built and has never run on a GPU.
- **Placement copies:** R6 proved the Nebius store and registry path (probe
  `nebius-copy-probe-20261122-175846`).

## Facts read today (read-only)

- **AWS us-east-1: "Running On-Demand G and VT instances" quota is 0 vCPU**, and no increase was
  ever requested. `g6.xlarge` and `g5.xlarge` (4 vCPU each) are offered in us-east-1a/b/c/d/f.
  Nothing on AWS can start until this is raised. Ask for **8 vCPU** (one worker plus a recycle or
  replacement worker).
- **Nebius eu-north1** (`project-e00grpdppr00rfn67esey8`): L40S platforms `gpu-l40s-a` (smallest
  preset `1gpu-8vcpu-32gb`) and `gpu-l40s-d` (`1gpu-16vcpu-96gb` and up). The console showed 8
  each of L40S, H100 and H200 (R6 plan). The CLI's quota listing carries no limit values, so
  limits must be read in the console. Open question: whether a GPU VM's vCPUs count against
  `compute.instance.non-gpu.vcpu` (0 in eu-north1); the name says no, unverified.
- **eu-north1 already has** the registry `semaphore-workers` (`registry-e00pte19fe1b9448k3`,
  ACTIVE) and the versioned bucket `nebius-controller-artifacts`, so L40S workers get a local
  registry and store with no new Nebius resource.

## Decisions needed

1. **AWS GPU quota request** (G and VT, us-east-1, 0 → 8 vCPU). An account change, so yours to
   approve or file; it can take hours to days, so it should go in first.
2. **AWS GPU type:** L4 (`g6.xlarge`, cheaper, newer) or A10G (`g5.xlarge`). Recommend **L4**.
3. **GPU fixture app.** Both examples (`moshi`, `qwen3_omni`) are set to H100, and Moshi's pinned
   image is in a Modal-built registry that AWS and Nebius workers may not reach. Recommend two
   fixtures: a tiny pinned CUDA app (allocates and frees a known amount of GPU memory per session,
   answers a turn) for GPU-01/03/04, and a small real voice model on a public, pinned image for
   GPU-02's first output on 24 GB (L4) and 48 GB (L40S).
4. **L40S shape:** `gpu-l40s-a` `1gpu-8vcpu-32gb` (smallest). Recommended.

## Build order (after R6 finishes; no harness edits while R6 is live)

1. **One pack for R7.** Both worker images bake the agent's SHA-256, so build the pack first,
   then both images from it (R6 showed a new pack otherwise forces a new image).
2. **Scripted image builds** (the Nebius CPU image was built by hand): an AWS GPU AMI bake
   (`provision.sh WORKER_GPU=l4` on a GPU builder, since preflight needs the device) and a
   Nebius L40S image from the recipe. Each as its own small approved run, with teardown proof.
3. **Harness:** an `r7` row in `staging_suite.py`, GPU workloads for GPU-01..04, the GPU catalog
   profiles (AWS L4 placement plus Nebius L40S placement with the eu-north1 registry and store),
   and judgement from the GPU samples and recycle records. Rehearse locally with simulated GPU
   agents first.
4. **Freeze and run:** AWS L4 first, then Nebius L40S, per the matrix.

## Rough cost (not frozen)

`g6.xlarge` $0.8058/h; staging control plane as R4–R6 (about 1.5 h). L40S on-demand pricing to be
read from the Nebius console before freezing. Image builds are one GPU VM each for well under an
hour.

## Decision (user, 2026-11-22): Nebius L40S first; AWS GPU pending quota

R7 runs GPU-01..04 on the Nebius L40S placement now instead of waiting for AWS. The AWS half is
recorded as **pending quota**: request `a524dafc3384493195e54fc4d3ba5637dXm80WC0` (us-east-1,
"Running On-Demand G and VT instances", 0 → 8 vCPU) filed 2026-11-22 18:22 UTC, status PENDING.
The control plane, gateways and clients stay on AWS staging as in R6; only the GPU worker is on
Nebius (eu-north1, registry `semaphore-workers` and bucket `nebius-controller-artifacts`, both
local to it).

What the Nebius run proves for the platform: GPU preflight against the exact device, a real
session's first output with GPU use and memory sampled, GPU memory back to baseline after
recycle, client vs gateway timings, plus the cross-cloud path (AWS control plane and gateways to
a Nebius GPU, copies into the GPU's own region). What it leaves open until the AWS run: the
ADR-113 AMI bake (driver and toolkit on Amazon Linux), the g6/L4 profile and an AWS-vs-Nebius GPU
comparison. The matrix row stays partial until both halves pass.

Revised order: one R7 pack → scripted Nebius L40S image build from it (approved, small) → `r7`
harness row and GPU workloads with a local simulated-GPU rehearsal → freeze → Nebius L40S run →
AWS AMI bake and L4 run when the quota is granted.

## Fixtures (user chose the recommended pair, 2026-11-22)

**1. GPU echo** (`apps/fixtures/gpu-echo/server.py`, built, tested). The echo fixture plus real
GPU work through the CUDA driver API (`libcuda.so.1`, injected by the NVIDIA container runtime,
so it runs on the same pinned `python` image as echo, with no CUDA toolkit). At start it opens
the first device; each websocket session allocates and writes `SESSION_GPU_MIB` (default 1024)
of device memory, holds it for the session and frees it at the end; `/gpu` reports device name,
total, free and held memory. `/health` fails without a usable GPU (unless
`GPU_FIXTURE_OPTIONAL=1` for local rehearsals). Echo replies are unchanged, so the existing
first-output and timing probes apply. It serves GPU-01 (the device the app sees matches the
catalog and preflight), GPU-03 (a known per-session amount that must leave after recycle) and
GPU-04 (deterministic echo timings on a GPU worker). Tests (`test_server.py`, a fake CUDA
library compiled for the test): memory rises by exactly one session's amount while a session is
open, echo works, memory returns to idle after close, and health refuses without a GPU.

**2. Speaches** (real model for GPU-02). `ghcr.io/speaches-ai/speaches` CUDA build pinned at
`sha256:bd2ca473ada8cf2b4e0fd48cc4b5ba5622e42c55b6a2ddee4d03c5dfb7be9973` (linux/amd64 manifest of
`latest-cuda`, index `sha256:6ec12ebf890a17e0d4b242a8ba9e0eb1fb836e60e8a3c857aea9838d541579ac`,
read 2026-11-22). Open source, OpenAI-compatible realtime **websocket** API at `/v1/realtime`
(transcription intent), faster-whisper speech-to-text. The client streams the pinned PCM16
24 kHz fixture `infra/validation/fixtures/s5_moshi_speech.pcm.gz`; first output is the first
transcription delta. Weights (a small faster-whisper model, e.g.
`Systran/faster-distil-whisper-small.en`) ship as the revision's artifact bundle with the
Hugging Face cache pointed at the mount and offline mode on, so the run also proves weights
copied to the GPU's region (P22-B4). To confirm when wiring it: health path, exact env names
for cache/offline, and the realtime event that carries the first text.

Wiring still to do after R6 (harness files): pack entries for both images (Speaches is several
GB; the Mac has ~15 GiB free, so save it compressed or push it straight to the platform
registry instead of a tar), GPU specs with `gpu: {type: L40S, count: 1}`, the realtime client
probe, and GPU-01..04 judgement.

## Finding (2026-11-22): HTTP streaming is promised but refused

The user asked for a third, deliberately different model to test the black-box claim. Checking
the contract first: ADR-056 lists WebSocket, WebRTC signalling **and HTTP streaming**, and
`appspec` accepts `"protocol": "http_stream"`, but the platform refuses it at runtime:
`pkg/directory/appdir/gateway.go:146` returns `ErrUnsupportedProtocol`,
`provider_capabilities.go:89` refuses placement ("unsupported prepared worker transport"), and
no worker, load client or harness code implements it. So the base tier today supports any model
that speaks WebSocket or WebRTC, not HTTP-streaming servers, which covers most LLM servers
(vLLM, SGLang, TGI, Ollama: OpenAI-compatible SSE), most TTS servers (Kokoro-FastAPI) and
Triton's HTTP API. Either the claim narrows or the transport gets built; a third model on
WebSocket would pass but prove little.

## Readiness review (2026-11-22, Codex; R6 live)

[Source-backed readiness review](../verification/r7-readiness-20261122.md) confirms AWS
us-east-1 G/VT quota 0 and request status CASE_OPENED; Nebius eu-north1 L40S quota 8,
usage 0, read in the console. The offered small shape is 1gpu-8vcpu-32gb. No custom
worker image exists in that eu-north1 project. Registry/bucket are active.

The earlier build order understates core work: both provider adapters and prepared slot
readiness explicitly refuse GPU revisions; prepared-worker has no GPU layout and runs
CPU-only preflight; artifact/secret loading also rejects GPU revisions. Implement and test
this hosted GPU path before freezing the final agent pack and baking its GPU image.
R7 catalog/freeze/workloads and both packed fixture specs/model bundle still need wiring.
Current local free disk is about 5.3 GiB, not the earlier 15 GiB. No R7 runtime changes or
GPU launches were made during R6.

## Closeout handoff (2026-11-22)

R6 cleanup is verified; its qualification remains partial. The user's follow-up asks for
the HTTP-streaming gap and build work to be carried into the handoff. See
[the ordered R6/R7/HTTP handoff](../context/HANDOFF_2026-11-22_R6_R7.md) for local fixes,
GPU-path prerequisites, CORE-03f/B7 transport acceptance, final pack/image order and
remaining model pins. HTTP support is still unimplemented; no R7 GPU build/run started.
