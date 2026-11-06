#!/usr/bin/env bash
# Explicit opt-in: the first build may download a large pinned Linux/CUDA image.
set -euo pipefail
validation_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
component_context="$(mktemp -d "${TMPDIR:-/tmp}/semaphore-native-cpu.XXXXXX")"
trap 'rm -rf "$component_context"' EXIT
cd "$validation_root"
infra/validation/.venv/bin/python - "$component_context" "${SEMA_ENGINE_SOURCE:-/tmp/semaphore-engine-v032-review}" <<'PY'
import sys
from pathlib import Path
from infra.validation.checkpoint import build_bundle
payload, evidence = build_bundle(Path(sys.argv[2]))
(Path(sys.argv[1]) / "bundle.zip").write_bytes(payload)
print("Allowlisted local CPU bundle:", evidence["bundle_sha256"])
PY
cp infra/validation/Dockerfile.native-cpu "$component_context/Dockerfile"
docker build --platform linux/amd64 -t semaphore-native-cpu "$component_context"
docker run --platform linux/amd64 --rm --network none --cpus 2 --memory 8g semaphore-native-cpu
