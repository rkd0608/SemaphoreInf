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
set -eu
umask 022
helper='python@sha256:b95327ce1439e687237841b0210677aeadd62d55a060a5f6bcb9c15bf6251dd3'

case "${AGENT_SHA256:-}" in
  *[!0-9a-f]* | '') echo 'AGENT_SHA256 must be 64 lowercase hex characters' >&2; exit 1 ;;
esac
[ "${#AGENT_SHA256}" -eq 64 ] || { echo 'AGENT_SHA256 must be 64 characters' >&2; exit 1; }
echo "$AGENT_SHA256  $AGENT_SOURCE" | sha256sum -c - >/dev/null

# Container runtime and the tools the boot script uses (curl, sha256sum, mkfifo, timeout).
dnf -y install docker
if [ -n "${ECR_REGISTRY:-}" ]; then
  printf '%s\n' "$ECR_REGISTRY" | grep -Eq '^[0-9]{12}\.dkr\.ecr\.[a-z]{2}-[a-z]+-[0-9]+\.amazonaws\.com$' ||
    { echo 'invalid ECR_REGISTRY hostname' >&2; exit 1; }
  dnf -y install amazon-ecr-credential-helper
fi
# CORE-02c (ADR-069): app containers run with root remapped to an unprivileged host user, and
# no process in any container may gain privileges. Set before the daemon first starts, so every
# image and volume lives under the remapped root.
install -d -m 0755 /etc/docker
cat > /etc/docker/daemon.json <<'JSON'
{
  "userns-remap": "default",
  "no-new-privileges": true
}
JSON
systemctl enable docker
systemctl start docker
# Fail the build unless the daemon remaps users and container root is not host root.
docker info --format '{{json .SecurityOptions}}' | grep -q 'name=userns'

# The trusted agent, verified again at every boot by the user data.
install -d -m 0755 /opt/semaphore
install -m 0755 -o root -g root "$AGENT_SOURCE" /opt/semaphore/sema-app
rm -f "$AGENT_SOURCE"

# Pre-pull the pinned helper image (secret seeding and the egress forwarder) so a worker with
# default-deny egress never needs a registry for platform containers.
docker pull --platform linux/amd64 "$helper"

# App containers run under an init process (docker create --init). Fail the build if this
# runtime cannot provide one.
docker run --rm --init --network none --platform linux/amd64 "$helper" true
host_root=$(docker run --rm --network none --platform linux/amd64 "$helper" sh -c 'cat /proc/self/uid_map' | awk 'NR==1 {print $2}')
[ -n "$host_root" ] && [ "$host_root" != 0 ] || { echo 'container root maps to host root' >&2; exit 1; }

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
