#!/bin/sh
# Trusted bake only: refuse a different kernel or package set before provisioning.
set -eu
[ "$(id -u)" -eq 0 ]
[ "$(uname -sm)" = 'Linux x86_64' ]
[ "$#" -eq 1 ]
python3 - "$1" <<'PY'
import hashlib, json, pathlib, subprocess, sys
m = json.loads(pathlib.Path(sys.argv[1]).read_bytes())
kernel = subprocess.check_output(['uname', '-r'], text=True).strip()
if kernel != m['kernel_release']:
    raise SystemExit('base kernel release differs from the frozen pin')
if hashlib.sha256(pathlib.Path('/boot/vmlinuz-' + kernel).read_bytes()).hexdigest() != m['kernel_sha256']:
    raise SystemExit('base kernel bytes differ from the frozen pin')
packages = subprocess.check_output(['dpkg-query', '-W', '-f=${binary:Package}\t${Version}\n'])
canonical = b''.join(line + b'\n' for line in sorted(packages.splitlines()))
if hashlib.sha256(canonical).hexdigest() != m['packages_sha256']:
    raise SystemExit('base distribution package set differs from the frozen pin')
PY
