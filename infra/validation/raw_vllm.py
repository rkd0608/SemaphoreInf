"""The raw vLLM baseline for plan-23 Phase 2: same image, command and weights, no platform.

raw_container.py (mode "vllm") boots one GPU VM from the baked worker image (driver, Docker
and the pre-pulled vLLM runtime), fetches the pinned weights onto it with per-file SHA-256
checks, and runs the platform's exact LLM command (llm_fixture.COMMAND) under Docker with
TLS flags added for its public port. The worker's Docker remaps user namespaces, so every
file the container reads lives in a world-readable HOST_ROOT, not a home directory.
"""

from __future__ import annotations

import ipaddress
import json
import math
import re
import shlex

import llm_fixture

RAW_PORT = 8765  # bench_client.py admits the client's NAT on this one port
DISK_GIB = 120  # the pre-pull bake's disk (nebius_gpu_bake.PREPULL_DISK_GIB)
HOST_ROOT = "/srv/raw-llm"
MODEL_FILES = "model-files.json"
CONTAINER = "raw-llm"
HEALTH_ATTEMPTS = 180  # x 5 s: the vLLM load and warm-up bound
FETCH_TIMEOUT_S = 1800
PINNED_IMAGE = re.compile(r"[a-z0-9][a-z0-9./_-]*@sha256:[0-9a-f]{64}")
REPO = re.compile(r"[A-Za-z0-9_-][A-Za-z0-9_.-]*/[A-Za-z0-9_-][A-Za-z0-9_.-]*")
REVISION = re.compile(r"[0-9a-f]{40}")
FILE_PATH = re.compile(r"[A-Za-z0-9_-][A-Za-z0-9_.-]*(/[A-Za-z0-9_-][A-Za-z0-9_.-]*)*")
SHA256 = re.compile(r"[0-9a-f]{64}")
# The platform app container's profile (pkg/agent/container_profile.go, app_replica.go):
# an init process, no new privileges, Docker's default capabilities minus these five.
DROPPED_CAPABILITIES = ("NET_RAW", "MKNOD", "AUDIT_WRITE", "SETFCAP", "SYS_CHROOT")
# Its default one-slot limits (cmd/sema-app/container_limits.go: no --slot-* flags are set
# on the bench workers): the host less the agent's reserve, PIDs 4096, shm a quarter of
# memory capped at 16 GiB. Run on the raw VM against its own `docker info`.
LIMITS_PY = """
import math, sys
ncpu, host_mb = int(sys.argv[1]), int(sys.argv[2]) >> 20
cpus = math.floor((ncpu - 0.25) * 100) / 100
memory = host_mb - 512
shm = min(memory // 4, 16384)
print(f"--cpus {cpus:g} --memory {memory}m --memory-swap {memory}m", end=" ")
print(f"--pids-limit 4096 --shm-size {shm}m")
"""


def platform_limits(ncpu: int, mem_bytes: int) -> str:
    """The flags LIMITS_PY prints for a host, for tests and the plan record."""
    host_mb = mem_bytes >> 20
    cpus = math.floor((ncpu - 0.25) * 100) / 100
    memory = host_mb - 512
    shm = min(memory // 4, 16384)
    return (
        f"--cpus {cpus:g} --memory {memory}m --memory-swap {memory}m "
        f"--pids-limit 4096 --shm-size {shm}m"
    )


def model_files(manifest: dict) -> list[dict]:
    """The LLM bundle's files from the frozen model manifest, refusing anything unpinned."""
    files = manifest["files"]["http_llm"]
    for item in files:
        path = item.get("path", "")
        if (
            not FILE_PATH.fullmatch(path)
            or ".." in path.split("/")
            or not isinstance(item.get("size"), int)
            or item["size"] <= 0
            or not SHA256.fullmatch(str(item.get("sha256", "")))
        ):
            raise ValueError(f"unpinned or unsafe model file entry: {path!r}")
    return files


def fetch_weights_command(repo: str, revision: str) -> str:
    """Download every manifest file at the pinned revision and verify its size and SHA-256."""
    if not REPO.fullmatch(repo) or ".." in repo or not REVISION.fullmatch(revision):
        raise ValueError("the raw vLLM weights need a pinned repository and 40-hex revision")
    base = f"https://huggingface.co/{repo}/resolve/{revision}/"
    target = f"{HOST_ROOT}/artifacts/model"
    script = f"""
import hashlib, json, os, time, urllib.request
from pathlib import Path
base, target, started = {base!r}, Path({target!r}), time.monotonic()
for item in json.load(open({MODEL_FILES!r})):
    path = target / item["path"]
    path.parent.mkdir(parents=True, exist_ok=True)
    digest, size = hashlib.sha256(), 0
    response = urllib.request.urlopen(base + item["path"], timeout=60)
    with response, open(path, "xb") as out:
        while chunk := response.read(1 << 20):
            size += len(chunk)
            if size > item["size"] or time.monotonic() - started > {FETCH_TIMEOUT_S}:
                raise SystemExit("weights download exceeded its size or time bound")
            digest.update(chunk)
            out.write(chunk)
    if size != item["size"] or digest.hexdigest() != item["sha256"]:
        raise SystemExit("weights file does not match the frozen manifest: " + item["path"])
    os.chmod(path, 0o644)
print("weights verified")
"""
    return (
        f"set -eu; sudo install -d -m 0755 {HOST_ROOT} {HOST_ROOT}/artifacts {target} "
        f"{HOST_ROOT}/tls; "
        f"sudo env -i PATH=/usr/bin:/bin python3 -I - <<'PY'\n{script}PY\n"
        f"sudo find {HOST_ROOT}/artifacts -type d -exec chmod 0755 {{}} +"
    )


def start_command(host: str, image: str) -> str:
    """Start the platform's LLM command and container profile with TLS, then smoke-check it.

    A certificate for exactly host's IP, a fail-fast health wait, then one streamed request
    that must carry exactly the token count.
    """
    address = ipaddress.ip_address(host)
    if not PINNED_IMAGE.fullmatch(image):
        raise ValueError("the raw vLLM image must be digest-pinned")
    head = [
        "sudo",
        "docker",
        "run",
        "-d",
        "--init",
        "--name",
        CONTAINER,
        "--security-opt",
        "no-new-privileges=true",
    ]
    for capability in DROPPED_CAPABILITIES:
        head += ["--cap-drop", capability]
    head += [
        "--gpus",
        "all",
        "--publish",
        f"{RAW_PORT}:{llm_fixture.SERVE_PORT}",
        "--mount",
        f"type=bind,source={HOST_ROOT}/artifacts,target={llm_fixture.MODEL_MOUNT},readonly",
        "--mount",
        f"type=bind,source={HOST_ROOT}/tls,target=/tls,readonly",
    ]
    for env in llm_fixture.ENV:
        head += ["--env", env]
    tail = ["--entrypoint", llm_fixture.COMMAND[0], image, *llm_fixture.COMMAND[1:]]
    tail += ["--ssl-keyfile", "/tls/key.pem", "--ssl-certfile", "/tls/cert.pem"]
    tls = f"{HOST_ROOT}/tls"
    url = f"https://127.0.0.1:{RAW_PORT}"
    events = llm_fixture.BENCH_MAX_TOKENS + 1  # every token, then [DONE]
    request = shlex.quote(json.dumps(llm_fixture.BENCH_REQUEST))
    return (
        "set -eu; "
        f"sudo openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -days 7 "
        f"-subj /CN={address} -addext subjectAltName=IP:{address} "
        f"-keyout {tls}/key.pem -out {tls}/cert.pem; "
        # Deliberately world-readable: the userns-remapped container user is not root on the
        # host. The certificate is throwaway (one IP, seven days, one benchmark VM).
        f"sudo chmod 0644 {tls}/key.pem {tls}/cert.pem; cp {tls}/cert.pem cert.pem; "
        f"LIMITS=$(python3 -I -c {shlex.quote(LIMITS_PY)} "
        "$(sudo docker info --format '{{.NCPU}} {{.MemTotal}}')); "
        'echo "limits: $LIMITS"; '
        # $LIMITS splits into its flags on purpose.
        f"{shlex.join(head)} $LIMITS {shlex.join(tail)}; "
        "healthy=; "
        f"for _ in $(seq 1 {HEALTH_ATTEMPTS}); do "
        f"if [ \"$(sudo docker inspect -f '{{{{.State.Running}}}}' {CONTAINER})\" != true ]; "
        "then break; fi; "
        f"if curl -fsk -m 5 {url}/health >/dev/null; then healthy=1; break; fi; "
        "sleep 5; done; "
        f'if [ -z "$healthy" ]; then sudo docker logs --tail 80 {CONTAINER} >&2; exit 1; fi; '
        f"count=$(curl -sfk -N -m 120 -H 'Content-Type: application/json' --data-binary {request} "
        f"{url}/v1/completions | grep -c '^data: '); "
        f'echo "smoke events: $count"; '
        f'if [ "$count" -eq {events} ]; then echo healthy; else exit 1; fi'
    )


def endpoint(host: str) -> str:
    """The direct arm's streaming URL (pkg/loadtest direct_stream_url)."""
    return f"https://{ipaddress.ip_address(host)}:{RAW_PORT}/v1/completions"


def validate_plan(plan: dict, models: dict, bake_receipt: dict) -> None:
    """Bind a vllm-mode plan to the baked worker image and to the fixture's exact pins."""
    llm = models["http_llm"]
    prepulled = bake_receipt.get("prepulled_images") or {}
    if (
        bake_receipt.get("status") != "pass"
        or plan.get("source_image") != (bake_receipt.get("preflight") or {}).get("image_id")
        or plan.get("disk_gib") != DISK_GIB
        or plan.get("vllm_image") != llm["image"]
        or plan.get("model") != llm["model"]
        or plan.get("revision") != llm["revision"]
        or llm["image"] not in prepulled
    ):
        raise ValueError(
            "a raw vLLM plan must use the passed pre-pull bake image and the fixture's pins"
        )
