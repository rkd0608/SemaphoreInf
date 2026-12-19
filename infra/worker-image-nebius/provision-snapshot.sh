#!/bin/bash
# GPU snapshot spike additions to the R595 worker bake (ADR-127, ADR-153 track C1).
# REVIEWED RECIPE, NOT RUN. Run it on the build VM after provision-r7-gpu.sh, only for a bake
# the user approved, and only with WORKER_SNAPSHOT=1. It adds CRIU with its CUDA plugin, the
# optional cuda-checkpoint binary, a separate runc state root and the local snapshot store.
# Normal app containers are unchanged: they still start through Docker with userns-remap.
set -euo pipefail
umask 022
[ "${WORKER_SNAPSHOT:-0}" = 1 ] || { echo 'WORKER_SNAPSHOT=1 is not set; nothing to do'; exit 0; }
work=${R7_BUILD_ROOT:-/tmp/r7-build}
store=${SNAPSHOT_STORE:-/var/lib/semafore-snapshot}
export DEBIAN_FRONTEND=noninteractive
cd "$work"

# 1. Host preconditions NVIDIA Snapshot documents: kernel >= 5.13, cgroup v2, and a kernel
#    driver >= 580 (R575 cannot run the r580+ CUDA plugin backend or GPU migration).
kernel=$(uname -r)
python3 - "$kernel" <<'PY'
import re, sys
major, minor = map(int, re.match(r'(\d+)\.(\d+)', sys.argv[1]).groups())
if (major, minor) < (5, 13):
    raise SystemExit(f'kernel {sys.argv[1]} is older than 5.13')
PY
[ "$(stat -fc %T /sys/fs/cgroup)" = cgroup2fs ] || { echo 'snapshot restore needs cgroup v2' >&2; exit 1; }
driver=$(nvidia-smi --query-gpu=driver_version --format=csv,noheader | head -1)
[ "${driver%%.*}" -ge 580 ] || { echo "driver $driver is older than R580; bake the R595 image first" >&2; exit 1; }

# 2. Pinned artifacts. fetch_artifacts.py refuses unpinned entries, so this step cannot run
#    until artifacts-snapshot.json carries a reviewed sha256 and size for each file.
python3 - <<'PY'
import hashlib, json
from pathlib import Path
for key, entry in json.load(open('snapshot-manifest.json')).items():
    if key == 'cuda_checkpoint' and not Path(entry['file']).exists():
        continue  # optional: only GPU mode "manual" uses it
    p = Path(entry['file'])
    if len(entry.get('sha256', '')) != 64 or p.stat().st_size != entry['size'] or \
            hashlib.file_digest(p.open('rb'), 'sha256').hexdigest() != entry['sha256']:
        raise SystemExit(f'snapshot artifact {key} does not match its pin')
PY

# 3. CRIU 4.3.1 from the pinned source with the CUDA plugin. The PPA build (4.3-1ppa2.24.04)
#    is not known to ship cuda_plugin.so, so the bake builds it. Build jobs are capped.
apt-get install -y --no-install-recommends build-essential pkg-config \
  libprotobuf-dev libprotobuf-c-dev protobuf-c-compiler protobuf-compiler python3-protobuf \
  libnl-3-dev libnet1-dev libcap-dev libaio-dev libgnutls28-dev libbsd-dev libnftables-dev uuid-dev
mkdir -p criu-src
tar -xzf criu-4.3.1.tar.gz -C criu-src --strip-components=1
jobs=$(( $(nproc) < 8 ? $(nproc) : 8 ))
# Target names follow NVIDIA Snapshot's agent Dockerfile (install-cuda_plugin); confirm on the
# first bake and record the result.
make -C criu-src -j"$jobs" criu cuda_plugin
make -C criu-src PREFIX=/usr install-criu install-cuda_plugin
criu --version | grep -q 'Version: 4.3.1' || { echo 'CRIU 4.3.1 did not install' >&2; exit 1; }
ls /usr/lib/criu/cuda_plugin.so >/dev/null || { echo 'CRIU CUDA plugin missing from /usr/lib/criu' >&2; exit 1; }
criu check || { echo 'criu check failed on this kernel' >&2; exit 1; }

# 4. cuda-checkpoint (optional, GPU mode "manual").
if [ -f cuda-checkpoint ]; then
  install -m 0755 cuda-checkpoint /usr/local/bin/cuda-checkpoint
  cuda-checkpoint --help >/dev/null
fi

# 5. runc: the Docker static archive installed /usr/bin/runc. The snapshot path keeps its own
#    state root so Docker and the snapshot spike never manage the same container.
runc --version
install -d -m 0700 /run/semafore-snapshot "$store" "$store/store" "$store/containers" "$store/criu-work" "$store/logs"

# 6. CRIU defaults for runc. The spike writes its own config through the bundle annotation;
#    this file only makes the host default safe for anything else that runs runc checkpoint.
install -d -m 0755 /etc/criu
cat > /etc/criu/runc.conf <<'CONF'
# Semafore snapshot spike: never keep client TCP connections across a restore.
tcp-close
CONF

# 7. Clean the build-only pieces. The CRIU build tree and sources are not part of the image.
rm -rf criu-src criu-4.3.1.tar.gz cuda-checkpoint
apt-get purge -y protobuf-compiler protobuf-c-compiler
apt-get autoremove -y
apt-get clean
echo "snapshot additions installed: criu $(criu --version | head -1), driver $driver, store $store"
