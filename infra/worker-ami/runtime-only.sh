#!/bin/sh
# Run the reviewed CPU recipe using a temporary pinned preflight binary.
# The caller must supply AGENT_SOURCE and AGENT_SHA256 and point PROVISION_SCRIPT
# at provision.sh. Use only on a disposable builder without an instance profile.
set -eu
: "${AGENT_SOURCE:?missing preflight binary}"
: "${AGENT_SHA256:?missing preflight digest}"
: "${PROVISION_SCRIPT:?missing CPU recipe}"
test -z "${WORKER_GPU:-}${WORKER_GPU_PROFILE:-}${ECR_REGISTRY:-}"
sh "$PROVISION_SCRIPT"
systemctl stop docker.socket docker.service containerd.service
rm -f /opt/semaphore/sema-app
# This marker is only created after the same isolation probe workers run.
install -m 0444 /dev/null /opt/semaphore/runtime-v1
cloud-init clean --logs --machine-id
rm -f /etc/ssh/ssh_host_* /var/lib/systemd/random-seed
