#!/bin/bash
# GPU snapshot spike additions to the R595 worker bake (ADR-127, ADR-153 track C1).
# REVIEWED RECIPE, NOT RUN. Run it on the build VM after provision-r7-gpu.sh, only for a bake
# the user approved, and only with WORKER_SNAPSHOT=1. It adds CRIU with its CUDA plugin, the
# optional cuda-checkpoint binary, a separate runc state root and the local snapshot store.
# With WORKER_SNAPSHOT_RUNSC=1 it also installs gVisor (runsc with nvproxy) and registers it
# with Docker as runtime "runsc" for customer GPU containers on shared hosts (ADR-131; ADR-153
# and ADR-127 Amended, 2026-12-18); cuda-checkpoint is then required, because gVisor runs it
# inside the sandbox. Normal app containers are unchanged: they still start through Docker
# with userns-remap and the default runtime unless the agent asks for the sandbox runtime.
set -euo pipefail
umask 022
[ "${WORKER_SNAPSHOT:-0}" = 1 ] || { echo 'WORKER_SNAPSHOT=1 is not set; nothing to do'; exit 0; }
runsc_wanted=${WORKER_SNAPSHOT_RUNSC:-0}
# nvproxy driver policy (user 2026-12-18, "Keep .13"; ADR-148 pin unchanged): the fleet's
# 595.112.13 fixes CVE-2026-65152 (NVIDIA bulletin 5950) but nvproxy lists only 595.112.07, so
# runsc is registered with --nvproxy-driver-version=595.112.07 on it (the driver ABI headers do
# not differ between the two). 595.112.07 runs natively. Any other driver is refused unless
# RUNSC_NVPROXY_DRIVER_OVERRIDE=1, with RUNSC_NVPROXY_DRIVER_VERSION as the ABI to force.
runsc_override=${RUNSC_NVPROXY_DRIVER_OVERRIDE:-0}
runsc_override_abi=${RUNSC_NVPROXY_DRIVER_VERSION:-}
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
[[ "$driver" =~ ^[0-9]{3}\.[0-9]{1,3}(\.[0-9]{1,3})?$ ]] || { echo "driver version '$driver' is not a version number" >&2; exit 1; }
if [ -n "$runsc_override_abi" ] && ! [[ "$runsc_override_abi" =~ ^[0-9]{3}\.[0-9]{1,3}(\.[0-9]{1,3})?$ ]]; then
  echo "RUNSC_NVPROXY_DRIVER_VERSION '$runsc_override_abi' is not a driver version" >&2; exit 1
fi
[ "${driver%%.*}" -ge 580 ] || { echo "driver $driver is older than R580; bake the R595 image first" >&2; exit 1; }

# 2. Pinned artifacts. fetch_artifacts.py refuses unpinned entries, so this step cannot run
#    until artifacts-snapshot.json carries a reviewed sha256 and size for each file.
python3 - "$runsc_wanted" <<'PY'
import hashlib, json, sys
from pathlib import Path
runsc = sys.argv[1] == '1'
manifest = json.load(open('snapshot-manifest.json'))
missing = {'criu', 'gvisor'} - manifest.keys()
if missing:
    raise SystemExit(f'snapshot-manifest.json has no entry for {", ".join(sorted(missing))}')
for key, entry in manifest.items():
    if key == 'gvisor' and not runsc:
        continue  # only WORKER_SNAPSHOT_RUNSC=1 installs gVisor
    if key == 'cuda_checkpoint' and not runsc and not Path(entry['file']).exists():
        continue  # optional for runc: only GPU mode "manual" uses it; runsc always needs it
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
criu --version | grep 'Version: 4.3.1' >/dev/null || { echo 'CRIU 4.3.1 did not install' >&2; exit 1; }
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

# 7. gVisor (opt-in). The release tarball holds runsc, containerd-shim-runsc-v1 and the
#    gvisor-bin/ sidecars runsc looks for next to itself, so all three stay together.
if [ "$runsc_wanted" = 1 ]; then
  [ -x /usr/local/bin/cuda-checkpoint ] || { echo 'runsc snapshots need cuda-checkpoint (gVisor runs it in the sandbox)' >&2; exit 1; }
  apt-get install -y --no-install-recommends zstd apparmor
  tar --zstd -xf gvisor.tar.zstd -C /usr/local/bin runsc containerd-shim-runsc-v1 gvisor-bin
  chmod 0755 /usr/local/bin/runsc /usr/local/bin/containerd-shim-runsc-v1
  runsc --version | grep 'release-20261214.0' >/dev/null || { echo 'runsc release-20261214.0 did not install' >&2; exit 1; }
  # The nvproxy ABI follows the driver policy above; restore reuses the ABI saved in the image.
  case "$driver" in
    595.112.13) abi_args=(--nvproxy-driver-version=595.112.07) ;;
    595.112.07) abi_args=() ;;
    *)
      if [ "$runsc_override" != 1 ]; then
        echo "driver $driver is not approved for nvproxy (595.112.13 on the 595.112.07 ABI, or 595.112.07); set RUNSC_NVPROXY_DRIVER_OVERRIDE=1 to admit it" >&2
        exit 1
      fi
      echo "WARNING: operator override admits driver $driver for nvproxy (ABI ${runsc_override_abi:-native})" >&2
      abi_args=(${runsc_override_abi:+"--nvproxy-driver-version=$runsc_override_abi"})
      ;;
  esac
  abi=${abi_args[0]:-}
  abi=${abi#--nvproxy-driver-version=}
  runsc nvproxy list-supported-drivers | grep -x "${abi:-$driver}" >/dev/null || {
    echo "nvproxy at this gVisor release does not list ABI ${abi:-$driver}" >&2; exit 1; }
  # Registers runtime "runsc" in /etc/docker/daemon.json beside the existing settings.
  runsc install --runtime=runsc -- --nvproxy=true --platform=systrap "${abi_args[@]}"
  systemctl restart docker
  docker info --format '{{json .Runtimes}}' | grep '"runsc"' >/dev/null || { echo 'docker did not register runsc' >&2; exit 1; }
  install -d -m 0700 "$store/runsc" "$store/apparmor"
  aa-status --enabled || { echo 'AppArmor is not enabled; the option E profile cannot load' >&2; exit 1; }
fi

# 8. Clean the build-only pieces. The CRIU build tree and sources are not part of the image.
rm -rf criu-src criu-4.3.1.tar.gz cuda-checkpoint gvisor.tar.zstd
apt-get purge -y protobuf-compiler protobuf-c-compiler
apt-get autoremove -y
apt-get clean
echo "snapshot additions installed: criu $(criu --version | head -1), driver $driver, store $store, runsc $([ "$runsc_wanted" = 1 ] && echo "$(runsc --version | head -1), nvproxy ABI ${abi:-$driver}" || echo none)"
