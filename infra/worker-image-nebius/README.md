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
- Pre-pulls the pinned helper image, then runs `sema-app worker-preflight` (with
  `--gpu-profile` on GPU images), the same gate a booted worker runs.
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
