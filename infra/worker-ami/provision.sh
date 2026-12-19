#!/bin/sh
# SemaphoreInf prepared-worker AMI provisioning (Amazon Linux 2023, x86_64).
# Run once by the image builder as root on a temporary build instance. It installs the pinned
# trusted agent, the container runtime and the pinned helper image. It writes no credential,
# token, key or secret into the image, and leaves no SSH access configured.
#
# Inputs (environment, set by the builder; none of them is a secret):
#   AGENT_SOURCE   path of the uploaded sema-app linux/amd64 binary on the build instance
#   AGENT_SHA256   expected SHA-256 of that binary (64 lowercase hex)
#   ECR_REGISTRY   optional regional staging registry (hostname only)
#   WORKER_GPU     optional l4, a10g or h100: install the pinned driver and container toolkit
#   NVIDIA_DRIVER_SOURCE / NVIDIA_DRIVER_SHA256   pinned NVIDIA .run installer and its digest
#   NVIDIA_TOOLKIT_SOURCE / NVIDIA_TOOLKIT_SHA256 pinned toolkit tarball and its digest
#   GPU_PROFILE_SOURCE pinned GPU runtime profile (infra/worker-ami/gpu/<name>.json)
#   DOCKER_SOURCE / DOCKER_SHA256 GPU only: frozen Docker static archive and digest
#   WORKER_GPU_PROFILE optional path to an already-installed pinned GPU profile
#   PREPULL_IMAGES optional space-separated repository@sha256:<digest> refs to bake in: the GPU
#                  profile's list in infra/worker-ami/prepull-images.json (generated from the
#                  engine catalog by infra/validation/engine_prepull.py); tags are refused
set -eu
umask 022
helper='python@sha256:b95327ce1439e687237841b0210677aeadd62d55a060a5f6bcb9c15bf6251dd3'

case "${AGENT_SHA256:-}" in
  *[!0-9a-f]* | '') echo 'AGENT_SHA256 must be 64 lowercase hex characters' >&2; exit 1 ;;
esac
[ "${#AGENT_SHA256}" -eq 64 ] || { echo 'AGENT_SHA256 must be 64 characters' >&2; exit 1; }
echo "$AGENT_SHA256  $AGENT_SOURCE" | sha256sum -c - >/dev/null

# Validate the GPU selection and the pre-pull references before any installation.
case "${WORKER_GPU:-}" in ""|l4|a10g|h100) ;; *) echo "invalid WORKER_GPU" >&2; exit 1;; esac
for ref in ${PREPULL_IMAGES:-}; do
  printf '%s\n' "$ref" | grep -Eq '^[a-z0-9][a-z0-9./_-]*@sha256:[0-9a-f]{64}$' ||
    { echo "prepull image is not digest-pinned: $ref" >&2; exit 1; }
done

# Container runtime and the tools the boot script uses (curl, sha256sum, mkfifo, timeout).
# pigz: dockerd decompresses layers with `unpigz` whenever it is on its PATH (ADR-150 item 3).
if [ -z "${WORKER_GPU:-}" ]; then
  dnf -y install docker pigz
else
  : "${DOCKER_SOURCE:?GPU workers require the frozen Docker static archive}"
  : "${DOCKER_SHA256:?GPU workers require its SHA-256}"
  case "$DOCKER_SHA256" in *[!0-9a-f]*|'') echo 'invalid Docker digest' >&2; exit 1;; esac
  [ "${#DOCKER_SHA256}" -eq 64 ] || exit 1
  echo "$DOCKER_SHA256  $DOCKER_SOURCE" | sha256sum -c - >/dev/null
  dnf -y install ca-certificates curl iptables shadow-utils pigz
  docker_dir=$(mktemp -d)
  tar -xzf "$DOCKER_SOURCE" -C "$docker_dir"
  install -m 0755 "$docker_dir"/docker/* /usr/bin/
  rm -rf "$docker_dir"
  cat > /etc/systemd/system/docker.service <<'UNIT'
[Unit]
Description=Docker daemon for the pinned Semafore worker
After=network-online.target
Wants=network-online.target
[Service]
Type=notify
ExecStart=/usr/bin/dockerd
Restart=on-failure
Delegate=yes
KillMode=process
LimitNOFILE=1048576
TasksMax=infinity
[Install]
WantedBy=multi-user.target
UNIT
  systemctl daemon-reload
fi
if [ -n "${ECR_REGISTRY:-}" ]; then
  printf '%s\n' "$ECR_REGISTRY" | grep -Eq '^[0-9]{12}\.dkr\.ecr\.[a-z]{2}-[a-z]+-[0-9]+\.amazonaws\.com$' ||
    { echo 'invalid ECR_REGISTRY hostname' >&2; exit 1; }
  dnf -y install amazon-ecr-credential-helper
fi
# CORE-02c (ADR-069): app containers run with root remapped to an unprivileged host user, and
# no process in any container may gain privileges. Set before the daemon first starts, so every
# image and volume lives under the remapped root. Six parallel layer downloads instead of
# Docker's three (ADR-150 item 3). GPU images add CDI; the toolkit later merges its runtime
# into this file and keeps every key.
command -v unpigz >/dev/null || { echo 'pigz did not provide unpigz' >&2; exit 1; }
install -d -m 0755 /etc/docker
if [ -z "${WORKER_GPU:-}" ]; then
  cat > /etc/docker/daemon.json <<'JSON'
{
  "userns-remap": "default",
  "no-new-privileges": true,
  "max-concurrent-downloads": 6
}
JSON
else
  cat > /etc/docker/daemon.json <<'JSON'
{
  "userns-remap": "default",
  "no-new-privileges": true,
  "features": { "cdi": true },
  "max-concurrent-downloads": 6
}
JSON
fi
systemctl enable docker
systemctl start docker

# The trusted agent, verified again at every boot by the user data.
install -d -m 0755 /opt/semaphore
install -m 0755 -o root -g root "$AGENT_SOURCE" /opt/semaphore/sema-app
rm -f "$AGENT_SOURCE"

# GPU worker: install exactly the pinned driver and container toolkit, generate CDI, and keep the
# profile the preflight will verify. The caller supplies both artifacts with their digests; this
# script never downloads a moving "latest" and refuses any missing pin.
if [ -n "${WORKER_GPU:-}" ]; then
  case "$WORKER_GPU" in
    l4|a10g|h100) ;;
    *) echo 'WORKER_GPU must be l4, a10g or h100' >&2; exit 1 ;;
  esac
  for required in NVIDIA_DRIVER_SOURCE NVIDIA_DRIVER_SHA256 NVIDIA_TOOLKIT_SOURCE NVIDIA_TOOLKIT_SHA256 GPU_PROFILE_SOURCE; do
    eval "value=\${$required:-}"
    [ -n "$value" ] || { echo "$required is required for a GPU worker" >&2; exit 1; }
  done
  case "$NVIDIA_DRIVER_SHA256$NVIDIA_TOOLKIT_SHA256" in
    *[!0-9a-f]*) echo 'GPU artifact digests must be lowercase hex' >&2; exit 1 ;;
  esac
  echo "$NVIDIA_DRIVER_SHA256  $NVIDIA_DRIVER_SOURCE" | sha256sum -c - >/dev/null
  echo "$NVIDIA_TOOLKIT_SHA256  $NVIDIA_TOOLKIT_SOURCE" | sha256sum -c - >/dev/null
  dnf -y install gcc make dkms "kernel-devel-$(uname -r)" "kernel-headers-$(uname -r)"
  sh "$NVIDIA_DRIVER_SOURCE" --silent --dkms
  modprobe nvidia
  # The toolkit release tarball holds RPM packages, not a filesystem tree: install exactly the
  # four runtime packages from the verified tarball (no debug, devel, static or operator parts).
  toolkit_dir=$(mktemp -d)
  tar -xzf "$NVIDIA_TOOLKIT_SOURCE" -C "$toolkit_dir"
  toolkit_rpms=''
  for package in libnvidia-container1 libnvidia-container-tools nvidia-container-toolkit-base nvidia-container-toolkit; do
    set -- "$toolkit_dir"/release-*/packages/centos7/x86_64/"$package"-[0-9]*.x86_64.rpm
    [ "$#" -eq 1 ] && [ -f "$1" ] || { echo "toolkit tarball lacks exactly one $package package" >&2; exit 1; }
    toolkit_rpms="$toolkit_rpms $1"
  done
  # shellcheck disable=SC2086 # the list is four verified paths without spaces
  dnf -y install $toolkit_rpms
  rm -rf "$toolkit_dir"
  nvidia-ctk runtime configure --runtime=docker
  install -d -m 0755 /etc/cdi
  nvidia-ctk cdi generate --output=/etc/cdi/nvidia.yaml
  # A baked CDI file carries the builder's GPU UUID. Regenerate before Docker on every
  # worker boot; each host must expose its own independently discovered device.
  cat > /etc/systemd/system/semaphore-cdi.service <<'UNIT'
[Unit]
Description=Regenerate CDI for this worker's exact GPU
Before=docker.service
After=systemd-modules-load.service
[Service]
Type=oneshot
ExecStartPre=/sbin/modprobe nvidia
ExecStart=/usr/bin/nvidia-ctk cdi generate --output=/etc/cdi/nvidia.yaml
RemainAfterExit=yes
[Install]
WantedBy=multi-user.target
UNIT
  install -d -m 0755 /etc/systemd/system/docker.service.d
  cat > /etc/systemd/system/docker.service.d/cdi.conf <<'UNIT'
[Unit]
Requires=semaphore-cdi.service
After=semaphore-cdi.service
UNIT
  systemctl daemon-reload
  systemctl enable semaphore-cdi.service
  install -d -m 0755 /etc/semaphore
  install -m 0644 "$GPU_PROFILE_SOURCE" /etc/semaphore/gpu-profile.json
  WORKER_GPU_PROFILE=/etc/semaphore/gpu-profile.json
  rm -f "$NVIDIA_DRIVER_SOURCE" "$NVIDIA_TOOLKIT_SOURCE" "$DOCKER_SOURCE"
fi

# Pre-pull the pinned helper image (secret seeding and the egress forwarder) so a worker with
# default-deny egress never needs a registry for platform containers.
docker pull --platform linux/amd64 "$helper"
# Catalog engine base images: an app built on one then fetches only its own layers.
for ref in ${PREPULL_IMAGES:-}; do
  timeout 1800 docker pull --platform linux/amd64 "$ref"
  docker image inspect "$ref" >/dev/null
done

# Use the same runtime gate as a booted worker. A GPU image can supply its pinned
# profile after the image builder has installed the matching driver and toolkit.
if [ -n "${WORKER_GPU_PROFILE:-}" ]; then
  /opt/semaphore/sema-app worker-preflight --gpu-profile "$WORKER_GPU_PROFILE"
else
  /opt/semaphore/sema-app worker-preflight
fi

# Systems Manager carries the enrollment relay; it must run on the worker.
systemctl enable amazon-ssm-agent

# No interactive access, and nothing from the build host survives in the image.
rm -f /root/.ssh/authorized_keys /home/*/.ssh/authorized_keys
rm -rf /root/.aws /root/.docker /var/lib/cloud/instances/* /tmp/* /var/tmp/*
if [ -n "${ECR_REGISTRY:-}" ]; then
  install -d -m 0700 /root/.docker
  (umask 077; printf '{"credHelpers":{"%s":"ecr-login"}}\n' "$ECR_REGISTRY" >/root/.docker/config.json)
fi
cloud-init clean --logs || true
