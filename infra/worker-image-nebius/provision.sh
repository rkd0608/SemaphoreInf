#!/bin/sh
# SemaphoreInf prepared-worker image provisioning for Nebius (Ubuntu 24.04, x86_64).
# Run once as root on a temporary build VM booted from a pinned Nebius public image:
#   CPU workers: ubuntu24.04-driverless       GPU workers: ubuntu24.04-cuda12 (driver included)
# It installs the pinned trusted agent, Docker with user-namespace remapping, the pinned helper
# image and, for GPU images, the NVIDIA container toolkit with a CDI spec regenerated at every
# boot. It writes no credential, token, key or secret, and leaves no SSH access configured. The
# boot script the Nebius launcher renders (pkg/provider/nebiusprov) verifies the agent again.
#
# Inputs (environment, set by the builder; none of them is a secret):
#   AGENT_SOURCE        path of the uploaded sema-app linux/amd64 binary on the build VM
#   AGENT_SHA256        expected SHA-256 of that binary (64 lowercase hex)
#   NVIDIA_TOOLKIT_VERSION  GPU images only: exact nvidia-container-toolkit package version
#   WORKER_GPU_PROFILE  GPU images only: pinned GPU profile JSON for worker-preflight
#   PREPULL_IMAGES      optional space-separated repository@sha256:<digest> refs to bake in,
#                       normally the catalog engine images for the GPU profile
#                       (infra/validation/engine_prepull.py <profile>); tags are refused
set -eu
umask 022
helper='python@sha256:b95327ce1439e687237841b0210677aeadd62d55a060a5f6bcb9c15bf6251dd3'
toolkit_repo='https://nvidia.github.io/libnvidia-container'

for ref in ${PREPULL_IMAGES:-}; do
  printf '%s\n' "$ref" | grep -Eq '^[a-z0-9][a-z0-9./_-]*@sha256:[0-9a-f]{64}$' ||
    { echo "prepull image is not digest-pinned: $ref" >&2; exit 1; }
done
case "${AGENT_SHA256:-}" in
  *[!0-9a-f]* | '') echo 'AGENT_SHA256 must be 64 lowercase hex characters' >&2; exit 1 ;;
esac
[ "${#AGENT_SHA256}" -eq 64 ] || { echo 'AGENT_SHA256 must be 64 characters' >&2; exit 1; }
echo "$AGENT_SHA256  $AGENT_SOURCE" | sha256sum -c - >/dev/null
gpu=0
if [ -n "${WORKER_GPU_PROFILE:-}" ] || [ -n "${NVIDIA_TOOLKIT_VERSION:-}" ]; then
  [ -n "${WORKER_GPU_PROFILE:-}" ] && [ -f "$WORKER_GPU_PROFILE" ] ||
    { echo 'a GPU image needs WORKER_GPU_PROFILE (a file) and NVIDIA_TOOLKIT_VERSION' >&2; exit 1; }
  printf '%s\n' "${NVIDIA_TOOLKIT_VERSION:-}" | grep -Eq '^[0-9]+\.[0-9]+\.[0-9]+(-[0-9]+)?$' ||
    { echo 'NVIDIA_TOOLKIT_VERSION must be an exact package version' >&2; exit 1; }
  command -v nvidia-smi >/dev/null || { echo 'GPU images start from a base with the NVIDIA driver' >&2; exit 1; }
  gpu=1
fi

export DEBIAN_FRONTEND=noninteractive
apt-get update
# pigz: dockerd decompresses layers with `unpigz` whenever it is on its PATH (ADR-150 item 3).
apt-get install -y --no-install-recommends docker.io ca-certificates curl gnupg pigz
command -v unpigz >/dev/null || echo 'warning: unpigz is missing; Docker falls back to gzip' >&2
# CORE-02c (ADR-069): app containers run with root remapped to an unprivileged host user, and
# no process in any container may gain privileges. Written before the daemon's first start here,
# so every image and volume lives under the remapped root. CDI lets the preflight request one
# exact GPU by UUID. Six parallel layer downloads instead of Docker's three (ADR-150 item 3).
install -d -m 0755 /etc/docker
cat > /etc/docker/daemon.json <<'JSON'
{
  "userns-remap": "default",
  "no-new-privileges": true,
  "features": { "cdi": true },
  "max-concurrent-downloads": 6
}
JSON

if [ "$gpu" = 1 ]; then
  # The toolkit registers the nvidia runtime for `--gpus` and generates CDI specs. Its version is
  # pinned; the repository key is installed only for apt and the repo is removed afterwards.
  install -d -m 0755 /usr/share/keyrings
  curl -fsSL "$toolkit_repo/gpgkey" | gpg --dearmor -o /usr/share/keyrings/nvidia-container-toolkit.gpg
  printf 'deb [signed-by=/usr/share/keyrings/nvidia-container-toolkit.gpg] %s/stable/deb/$(ARCH) /\n' "$toolkit_repo" \
    > /etc/apt/sources.list.d/nvidia-container-toolkit.list
  apt-get update
  apt-get install -y --no-install-recommends \
    "nvidia-container-toolkit=$NVIDIA_TOOLKIT_VERSION" "nvidia-container-toolkit-base=$NVIDIA_TOOLKIT_VERSION"
  nvidia-ctk runtime configure --runtime=docker
  # GPU UUIDs differ on every VM, so the CDI spec is regenerated at boot, before Docker.
  cat > /etc/systemd/system/semaphore-cdi.service <<'UNIT'
[Unit]
Description=Generate the NVIDIA CDI spec for this VM's GPUs
Before=docker.service
After=systemd-modules-load.service

[Service]
Type=oneshot
ExecStart=/usr/bin/nvidia-ctk cdi generate --output=/etc/cdi/nvidia.yaml

[Install]
WantedBy=multi-user.target
UNIT
  install -d -m 0755 /etc/cdi
  nvidia-ctk cdi generate --output=/etc/cdi/nvidia.yaml
  systemctl enable semaphore-cdi.service
fi
systemctl enable docker
systemctl restart docker

# The trusted agent, verified again at every boot by the launcher's user data.
install -d -m 0755 /opt/semaphore
install -m 0755 -o root -g root "$AGENT_SOURCE" /opt/semaphore/sema-app
rm -f "$AGENT_SOURCE"

# Pre-pull the pinned helper image (secret seeding and the egress forwarder) so a worker with
# default-deny egress never needs a registry for platform containers.
docker pull --platform linux/amd64 "$helper"
# Catalog engine base images: an app built on one then fetches only its own layers.
for ref in ${PREPULL_IMAGES:-}; do
  timeout 1800 docker pull --platform linux/amd64 "$ref"
  docker image inspect "$ref" >/dev/null
done

# The same runtime gate a booted worker runs before enrolling.
if [ "$gpu" = 1 ]; then
  /opt/semaphore/sema-app worker-preflight --gpu-profile "$WORKER_GPU_PROFILE"
else
  /opt/semaphore/sema-app worker-preflight
fi

# No interactive access, no build-time package sources, nothing from the build VM survives.
rm -f /etc/apt/sources.list.d/nvidia-container-toolkit.list
rm -f /root/.ssh/authorized_keys /home/*/.ssh/authorized_keys
rm -rf /root/.docker /root/.config/nebius /var/lib/cloud/instances/* /tmp/* /var/tmp/*
apt-get clean
cloud-init clean --logs || true
