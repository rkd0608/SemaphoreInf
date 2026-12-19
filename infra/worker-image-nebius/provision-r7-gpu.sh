#!/bin/bash
# One clean Ubuntu builder: install the frozen runtime, then attest the actual L40S.
set -euo pipefail
umask 022
work=${R7_BUILD_ROOT:-/tmp/r7-build}
export DEBIAN_FRONTEND=noninteractive
cd "$work"
python3 - <<'PY'
import hashlib,json,time,urllib.request
from pathlib import Path
for artifact in json.load(open('manifest.json')).values():
    p=Path(artifact['file'])
    if not p.exists():
        started=time.monotonic()
        size=0
        temporary=p.with_suffix(p.suffix+'.part')
        with urllib.request.urlopen(artifact['url'],timeout=60) as response, temporary.open('xb') as output:
            while chunk:=response.read(1024*1024):
                size+=len(chunk)
                if size>artifact['size'] or time.monotonic()-started>900:
                    raise SystemExit('runtime download exceeded its size/time bound')
                output.write(chunk)
        temporary.rename(p)
    if p.stat().st_size != artifact['size'] or hashlib.file_digest(p.open('rb'),'sha256').hexdigest()!=artifact['sha256']:
        raise SystemExit('frozen runtime artifact mismatch')
PY
apt-get update
# pigz: dockerd decompresses layers with `unpigz` whenever it is on its PATH (ADR-150 item 3),
# several times faster than Go's single-threaded gzip on a many-core GPU host.
apt-get install -y --no-install-recommends ca-certificates build-essential dkms \
  "linux-headers-$(uname -r)" uidmap iptables kmod pigz
command -v unpigz >/dev/null || { echo 'pigz did not provide unpigz' >&2; exit 1; }
# The driverless base avoids replacing an in-use driver with a different version.
if command -v nvidia-smi >/dev/null; then
  echo 'R7 clean builder unexpectedly contains an NVIDIA driver' >&2
  exit 1
fi
# The driver is the manifest's pinned installer, and it must be the profile's exact version
# (the worker preflight refuses any other at every boot). Open kernel modules: NVIDIA's
# supported module type for Hopper since R560, and the only one for Blackwell.
driver_info=$(python3 - <<'PY'
import json, re
driver = json.load(open('manifest.json'))['driver']['file']
match = re.fullmatch(r'NVIDIA-Linux-x86_64-([0-9]{3}\.[0-9]{1,3}(?:\.[0-9]{1,3})?)\.run', driver)
if not match:
    raise SystemExit('driver artifact is not an NVIDIA Linux x86_64 installer')
profile = json.load(open('gpu-profile.json'))
print(driver, match.group(1), profile['driver_version'], profile.get('gpu_count') or 1)
PY
)
read -r driver_file driver_version profile_driver gpu_count <<<"$driver_info"
[ -n "$driver_version" ] && [ "$driver_version" = "$profile_driver" ] || { echo "driver $driver_version differs from the GPU profile's $profile_driver" >&2; exit 1; }
sh "./$driver_file" --silent --dkms --kernel-module-type=open
modprobe nvidia
grep -q 'Open Kernel Module' /proc/driver/nvidia/version || { echo 'the open NVIDIA kernel module is not loaded' >&2; exit 1; }
nvidia-smi --query-gpu=uuid,name,memory.total,driver_version --format=csv,noheader,nounits
# The driver's own CUDA maximum must equal the recorded one for its branch
# (infra/worker-ami/gpu/driver-cuda.json); the catalog declares that value as cuda.driver_max.
if [ -f driver-cuda.json ]; then
  reported=$(nvidia-smi | sed -n 's/.*CUDA Version: *\([0-9][0-9]*\.[0-9][0-9]*\).*/\1/p' | head -1)
  expected=$(python3 -c "import json,sys; print(json.load(open('driver-cuda.json'))['branches'][sys.argv[1].split('.')[0]])" "$driver_version")
  [ -n "$reported" ] && [ "$reported" = "$expected" ] ||
    { echo "driver $driver_version reports CUDA ${reported:-none}, recorded maximum is $expected" >&2; exit 1; }
  echo "driver $driver_version CUDA maximum $reported"
fi
# A GPU set (Plan 38) on NVSwitch needs the fabric manager of exactly the driver's version, and
# NSCQ for its switch telemetry; both come from the manifest, never from a moving apt source.
if [ "$gpu_count" -gt 1 ]; then
  for part in fabricmanager nscq; do
    deb=$(python3 -c "import json,sys; print(json.load(open('manifest.json'))[sys.argv[1]]['file'])" "$part") ||
      { echo "a multi-GPU image needs the pinned $part package" >&2; exit 1; }
    [ "$(dpkg-deb -f "$deb" Version)" = "$driver_version-1ubuntu1" ] ||
      { echo "$part version does not match driver $driver_version" >&2; exit 1; }
    debs+=("./$deb")
  done
  apt-get install -y --no-install-recommends "${debs[@]}"
  systemctl enable --now nvidia-fabricmanager.service
fi

mkdir -p docker-static toolkit-deb
tar -xzf docker-28.3.0.tgz -C docker-static
install -m 0755 docker-static/docker/* /usr/bin/
tar -xzf nvidia-container-toolkit_1.18.0_deb_amd64.tar.gz -C toolkit-deb
# The frozen NVIDIA archive also ships dev, dbg and operator-extension packages;
# install only the four runtime packages and refuse anything unrecognised.
packages=()
while IFS= read -r package; do
  name=$(dpkg-deb -f "$package" Package)
  case $name in
    libnvidia-container1|libnvidia-container-tools|nvidia-container-toolkit-base|nvidia-container-toolkit)
      [ "$(dpkg-deb -f "$package" Version)" = '1.18.0-1' ] || { echo 'frozen NVIDIA package version mismatch' >&2; exit 1; }
      packages+=("$package") ;;
    libnvidia-container-dev|libnvidia-container1-dbg|nvidia-container-toolkit-operator-extensions) ;;
    *) echo "unexpected frozen NVIDIA package: $name" >&2; exit 1 ;;
  esac
done < <(find "$work/toolkit-deb" -name '*.deb' -type f | sort)
[ "${#packages[@]}" -eq 4 ] || { echo 'expected four frozen NVIDIA packages' >&2; exit 1; }
apt-get install -y --no-install-recommends "${packages[@]}"
install -d -m 0755 /etc/docker /etc/cdi /opt/semaphore
# Hardening (ADR-069) plus six parallel layer downloads (Docker's default is three). The
# toolkit merges its nvidia runtime into this file below, keeping every key.
cat > /etc/docker/daemon.json <<'JSON'
{"userns-remap":"default","no-new-privileges":true,"features":{"cdi":true},"max-concurrent-downloads":6}
JSON
nvidia-ctk runtime configure --runtime=docker
cat > /etc/systemd/system/docker.service <<'UNIT'
[Unit]
Description=Docker daemon for the pinned Semaphore worker
After=network-online.target semaphore-cdi.service
Wants=network-online.target
Requires=semaphore-cdi.service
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
install -m 0755 sema-linux /opt/semaphore/sema-app
install -m 0644 gpu-profile.json /opt/semaphore/gpu-profile.json
systemctl daemon-reload
systemctl enable --now semaphore-cdi.service docker.service
docker pull --platform linux/amd64 python@sha256:b95327ce1439e687237841b0210677aeadd62d55a060a5f6bcb9c15bf6251dd3
# Pre-pull digest-pinned runtimes: by default the catalog engine images for this GPU type and
# driver (nebius_gpu_bake.py, engine_prepull.py; ADR-150 item 3), optionally fixture runtimes
# (Plan-23 Phase 2). Docker keeps layers by content digest, so a worker's later pull of an app
# built on the same engine, or of the same manifest from the placement mirror, reuses them and
# fetches only the app's own layers, the manifest and the config. Tags are refused.
for ref in ${R7_PREPULL_IMAGES:-}; do
  if [[ ! "$ref" =~ ^[a-z0-9][a-z0-9./_-]*@sha256:[0-9a-f]{64}$ ]]; then
    echo 'R7 prepull image is not digest-pinned' >&2
    exit 1
  fi
  timeout 1800 docker pull --platform linux/amd64 "$ref"
  docker image inspect "$ref" >/dev/null
done
grep -q '"max-concurrent-downloads": *6' /etc/docker/daemon.json &&
  grep -q '"userns-remap": *"default"' /etc/docker/daemon.json ||
  { echo 'docker daemon.json lost its download or hardening settings' >&2; exit 1; }
df -h /
/opt/semaphore/sema-app worker-preflight --gpu-profile /opt/semaphore/gpu-profile.json
apt-get clean
