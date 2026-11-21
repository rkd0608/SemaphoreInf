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

## Update 2026-11-21: artifacts chosen and toolkit install corrected

With the user's permission the two artifacts were downloaded and pinned in
`infra/worker-ami/gpu/artifacts.json` (copies in the ignored `dist/nvidia-artifacts/`):

- Driver `NVIDIA-Linux-x86_64-575.57.08.run` from download.nvidia.com, SHA-256
  `2aa701dac180a7b20a6e578cccd901ded8d44e57d60580f08f9d28dd1fffc6f2`, equal to the
  `.sha256sum` NVIDIA publishes beside it. It is the generic x86_64 Linux driver at the profiles'
  pinned version and supports both the L4 (Ada) and the A10G (Ampere).
- Toolkit `nvidia-container-toolkit_1.18.0_rpm_x86_64.tar.gz` from the v1.18.0 GitHub release,
  SHA-256 `adc2ef9c14605039654b9bc22f40545ef6e83465621d5192fb4ec69ceb9f6916`, equal to the release
  asset digest and its checksums file. The RPM build matches the Amazon Linux 2023 (dnf) AMI.

The release tarball holds RPM packages, not a filesystem tree, so the earlier `tar -xzf ... -C /`
would have left `nvidia-ctk` uninstalled. `provision.sh` now unpacks into a temporary directory
and installs exactly `libnvidia-container1`, `libnvidia-container-tools`,
`nvidia-container-toolkit-base` and `nvidia-container-toolkit` with dnf; run against the real
tarball it selects exactly those four packages.
