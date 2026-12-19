# Nebius prepared-worker image

The boot image a Nebius catalog profile pins as `image_id` (P22-B3; GPU variant P22-B2). The
launcher (`pkg/provider/nebiusprov`) boots it with a script that verifies the agent digest again,
writes the allocation's launch credential to tmpfs and starts `prepared-worker --enroll-self
--identity nebius`. It has not been built: building needs an approved run and the project's
service account key.

## What `provision.sh` does

Run as root on a temporary build VM in the worker project:

| Base public image (family) | Use | Extra inputs |
|---|---|---|
| `ubuntu24.04-driverless` | CPU workers | — |
| `ubuntu24.04-cuda12` | GPU workers (L40S, H100); ships the NVIDIA driver | `NVIDIA_TOOLKIT_VERSION`, `WORKER_GPU_PROFILE` |

- Verifies the uploaded `sema-app` linux/amd64 binary against `AGENT_SHA256` and installs it at
  `/opt/semaphore/sema-app` (the profile's `agent_path` and `agent_sha256`).
- Installs Docker with `userns-remap`, daemon-wide `no-new-privileges` and CDI (ADR-069).
- GPU images: installs the pinned NVIDIA container toolkit, registers the `nvidia` runtime (app
  containers use `--gpus`) and adds `semaphore-cdi.service`, which regenerates
  `/etc/cdi/nvidia.yaml` at every boot before Docker, because GPU UUIDs differ per VM (the
  preflight requests one GPU by UUID through CDI).
- Installs `pigz` (Docker decompresses with `unpigz` when it is on the PATH) and sets Docker's
  `max-concurrent-downloads` to 6 beside the hardening keys (ADR-150 item 3).
- Pre-pulls the pinned helper image and any digest-pinned `PREPULL_IMAGES` (tags are refused),
  then runs `sema-app worker-preflight` (with `--gpu-profile` on GPU images), the same gate a
  booted worker runs.
- Removes SSH keys, the toolkit package source, the uploaded binary and cloud-init state. It
  writes no credential.

## Building (operator, approved run only)

1. Create a build VM in the project from the base image ID (resolve it once with
   `nebius compute image get-latest-by-family --parent-id project-e00public-images
   --image-family <family>` and record the ID; never build from a family name), on the worker
   subnet, with a temporary SSH key.
2. Copy the release `sema-app` binary, `provision.sh` and, for GPU images, the GPU profile JSON;
   run `sudo AGENT_SOURCE=... AGENT_SHA256=... [NVIDIA_TOOLKIT_VERSION=... WORKER_GPU_PROFILE=...]
   sh provision.sh`.
3. Stop the VM, then `nebius compute image create --parent-id <project> --source-disk-id
   <boot disk> --name sema-worker-<agent digest prefix> --cpu-architecture AMD64`.
4. Delete the build VM and disk. Put the new image ID and agent digest in the catalog profile
   and the run packet.

## Network

Workers carry only the worker security group: inbound the ingress port (and the ICE UDP port for
WebRTC apps) from the gateways only; outbound HTTPS to the control plane, the artifact store and
the image registry. No SSH.

## Local verification

`go test ./pkg/agent -run NebiusWorkerImage` checks the pins, hardening and absence of credential
material; with `SEMA_TEST_DOCKER=1` it provisions a simulated host (CPU and GPU) in the pinned
helper image with stubbed system tools, checks the daemon configuration, order (Docker, helper
pull, preflight), the CDI unit and cleanup, and that an unverified agent stops the build.

## GPU image variants and the R595 driver (ADR-148)

`images.json` lists every GPU image variant a placement can boot: its Nebius image ID, the GPU
profile it was baked from (path and SHA-256), the CUDA its driver supports and its artifact
manifest. `h100-r575` (driver 575.57.08, CUDA 12.9) is the image serving today. `h100-r595`
(driver 595.112.13, CUDA 13.2, open kernel modules, fabric manager and NSCQ) is `pending_bake`.

- `provision-r7-gpu.sh` installs whatever driver the manifest and profile agree on, with
  `--kernel-module-type=open`. It checks that `nvidia-smi` reports the CUDA version
  `infra/worker-ami/gpu/driver-cuda.json` gives for that driver, and installs fabric manager
  and NSCQ for multi-GPU profiles.
- The bake installs `pigz`, refuses to continue without `unpigz`, and sets
  `max-concurrent-downloads` to 6; the nvidia runtime is merged into the same `daemon.json`.
- A bake plan without a `prepull_images` key pre-pulls the catalog engine images for its GPU type
  whose CUDA the profile's driver supports (`infra/validation/engine_prepull.py`, read from
  `pkg/engines/catalog.json`, which the plan must then pin in `files`). For `h100-r595` that is
  vLLM 0.35 (CUDA 13.2) and vLLM 0.10 (CUDA 12.8); `"prepull_images": []` opts out. App images
  built on these engines then fetch only their own layers (11 MB for the measured vLLM app).
- `fetch_artifacts.py` downloads and verifies a variant's pinned artifacts into a new
  directory. Its `manifest.json` is a byte copy of the pinned source, which the bake checks.
- `infra/validation/nebius_gpu_bake.py` refuses a plan whose profile, manifest, driver or CUDA
  maximum disagree with the variant, before anything is created.
- `infra/deploy/semafore_deploy.py fleet-image` switches a placement between variants. It
  moves the image ID, profile digest and catalog `cuda` fact together. It is a dry run unless
  `--apply` is passed.

The rollout order, exact commands and costs are in ADR-148. Nothing there has been run.

## GPU snapshot additions (ADR-127, ADR-153 track C1) — reviewed, not run

`provision-snapshot.sh` is an opt-in step after `provision-r7-gpu.sh` for the R595 image only
(`WORKER_SNAPSHOT=1`). It refuses a kernel older than 5.13, cgroup v1 and a driver older than
R580, then builds CRIU 4.3.1 with its CUDA plugin from the pinned source, installs the optional
`cuda-checkpoint` binary, creates the snapshot store under `/var/lib/semafore-snapshot` and a
runc state root apart from Docker's. Its inputs are in `artifacts-snapshot.json`, which is
deliberately unpinned: `fetch_artifacts.py` refuses it until one approved download records
each file's SHA-256 and size. App containers keep starting through Docker with userns-remap;
only the `sema-snapshot-spike` runner uses the snapshot path. Requirements and open questions
are in `docs/verification/coldstart-c1-snapshot-desk-study.md`.

With `WORKER_SNAPSHOT_RUNSC=1` the same script also installs gVisor `release-20261214.0` (runsc
with nvproxy, from the `gvisor` entry in `artifacts-snapshot.json`, unpinned until an approved
download) and registers it with Docker as runtime `runsc`, for customer GPU containers on shared
hosts and their snapshots (ADR-153 and ADR-127 Amended, 2026-12-18). It requires
`cuda-checkpoint`. It registers runsc with `--nvproxy-driver-version=595.112.07` on the fleet's
595.112.13, which nvproxy does not list yet. It runs 595.112.07 natively, and refuses any other
driver unless `RUNSC_NVPROXY_DRIVER_OVERRIDE=1` is set (ADR-148, user 2026-12-18: "Keep .13").
