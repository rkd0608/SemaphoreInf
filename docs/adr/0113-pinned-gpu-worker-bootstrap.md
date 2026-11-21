# ADR-113 Pinned GPU worker bootstrap

Status: accepted 2026-11-21 for CORE-02b/c, PROV-05 and P22-B2 (offline half).

## Context

The CPU worker AMI already pins the agent, Docker, userns-remap and a preflight. A GPU worker
needs the NVIDIA driver, the container toolkit and CDI, but the image builder has no trustworthy
way to fetch a moving "latest" driver, and this machine cannot validate a package repository.
The worker must also prove the exact device, driver and toolkit at boot.

## Decision

- The GPU build is driven by `WORKER_GPU=l4|a10g` and **operator-supplied artifacts**:
  the NVIDIA driver `.run` installer and the container-toolkit tarball, each with a required
  lowercase SHA-256. Missing pins fail the build; nothing is downloaded by the script.
- The build installs kernel headers, the driver with DKMS, the toolkit, configures Docker's
  NVIDIA runtime, generates CDI at `/etc/cdi/nvidia.yaml`, and bakes the pinned profile at
  `/etc/semaphore/gpu-profile.json`.
- The existing `worker-preflight --gpu-profile` verifies Docker, driver, toolkit, GPU model and
  memory, and that the exact host device is exposed through CDI. A drift fails the build/boot.
- `infra/worker-ami/gpu/l4.json` and `a10g.json` are the pinned profiles (driver 575.57.08,
  toolkit 1.18.0, Docker 28.3.0; L4/A10G ≥ 23 GiB). The AMI ID and launch-template version stay
  in the EC2 catalog profile and are reviewed under CORE-06a before any paid run.

## Consequences

- The image recipe is reproducible offline and carries no credential; the actual bake needs the
  pinned artifacts and one approved build.
- A driver or toolkit change is a new profile and a new image, never a silent upgrade.
- The live half (one approved GPU run) remains the evidence for CORE-02b/c and P22-B2.
