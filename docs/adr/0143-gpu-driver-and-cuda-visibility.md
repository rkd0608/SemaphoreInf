# ADR-143: Show each GPU worker's driver and CUDA version

- **Status:** Accepted 2026-12-16 (cold-start speed task). Extends ADR-107 (GPU samples).

## Context

Nebius GPU workers boot from the public `ubuntu24.04-cuda12` family
(`infra/worker-image-nebius/README.md`), whose driver supports CUDA 12 at most. The R7 L40S
builder (`provision-r7-gpu.sh`) installs driver 575.57.08, also a CUDA 12 driver. On
2026-12-16 an app pinned `vllm/vllm-openai:v0.35.0`, built for CUDA 13.2, with
`VLLM_ENABLE_CUDA_COMPATIBILITY=0`. It crash-looped on an H100 with
`reason: process_exited` and nothing said why: neither the app nor the operator could see the
worker's driver.

## Decision

1. Each GPU sample carries `driver_version` and `cuda_version` (the newest CUDA the driver
   supports), read once per worker process from `nvidia-smi -q` and attached to every reading
   (`pkg/agent/gpu.go`). Older agents omit them; the directory accepts only dotted numeric
   versions.
2. The worker read (`GET /v1/orgs/{org}/workers/{worker}`, `gpu.gpus[]`) returns them, and the
   console's worker page shows a "CUDA (driver maximum)" tile with the driver version.
3. The app's own crash output now reaches its startup failure report (see
   `docs/operations/failure-lookup.md`), so the CUDA error message itself is visible as well.

## Moving GPU workers to a CUDA 13 driver (not done; needs an approved image build)

- CUDA 13.x needs a driver from the R580 branch or newer. NVIDIA's release notes give CUDA
  13.0's minimum Linux driver as 580.65.06. Check the exact minimum for the CUDA minor the target
  images use (13.2 here) in NVIDIA's CUDA toolkit release notes before choosing a driver.
- New drivers run older CUDA apps, so one image with an R580+ driver serves both CUDA 12 and
  CUDA 13 apps.
- Path A: if Nebius publishes a CUDA 13 public image family, resolve its image ID once, then run
  `provision.sh` on it unchanged (it requires only that `nvidia-smi` exists). Not checked: list
  `project-e00public-images` families during the approved run.
- Path B (the R7 path): boot from `ubuntu24.04-driverless`, and in `provision-r7-gpu.sh`
  replace `NVIDIA-Linux-x86_64-575.57.08.run` with a pinned R580+ installer. Record its size and
  sha256 in the frozen runtime manifest, and keep the container toolkit at a version that
  supports that driver.
- Then build the image (operator, approved run), put the new `image_id` in the GPU catalog
  profiles for `prod-nebius-h100` and stage, roll stage first, and confirm on the worker page
  that `cuda_version` reads 13.x before rolling prod.
- Until then, a CUDA 13 image needs NVIDIA's forward-compatibility libraries. They work only on
  datacenter GPUs such as the H100. That is what `VLLM_ENABLE_CUDA_COMPATIBILITY=1` asks vLLM to
  use; whether the vLLM image ships the right `cuda-compat` package is unverified.

**Update 2026-12-17:** ADR-148 takes Path B with driver 595.112.13 (R595, CUDA 13.2). The image
is prepared but not built, and its rollout needs approval.

## Later

Refuse or warn at deploy when an image's CUDA version (its `CUDA_VERSION` environment or NVIDIA
labels in the verified image config) is newer than the placement's driver supports. The worker
data this ADR adds is the input such a check needs.
