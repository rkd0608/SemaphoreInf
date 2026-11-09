"""Modal provider for the allocator's exec protocol (ADR-059, S4.5).

Usage: ``python -m infra.validation.modal_provider create|list|terminate`` with one JSON request
on stdin and one JSON reply on stdout. Configuration (no secrets) comes from the JSON file named
by SEMA_MODAL_PROVIDER_CONFIG; Modal credentials only from process environment.

Each allocation is one GPU sandbox running a contained agent. ``name`` and ``tags`` are set in
the create call itself, so a created sandbox always carries its allocation identity. Its tunnel
URL is returned as the replica endpoint. A failed create is reported as definite only when the
named sandbox is provably absent; otherwise it is ambiguous and never retried by the allocator.
"""

import hashlib
import io
import json
import os
import subprocess
import sys
import tarfile
import tempfile
from pathlib import Path

CLUSTER_TAG = "semaphore.cluster"
ALLOCATION_TAG = "semaphore.allocation"


def _modal():
    import modal

    return modal


def load_config():
    """Operator configuration; refuses anything that looks like a credential."""
    path = os.environ.get("SEMA_MODAL_PROVIDER_CONFIG", "")
    if not path:
        raise ValueError("SEMA_MODAL_PROVIDER_CONFIG is required")
    config = json.loads(Path(path).read_text())
    if any("token" in key.lower() or "secret" in key.lower() for key in config):
        raise ValueError("provider config must not contain credentials")
    for key in ("app_name", "control_url", "agent_binary", "region"):
        if not config.get(key):
            raise ValueError("provider config missing " + key)
    config.setdefault("images", {})  # only needed for modal-dockerfile build contexts
    return config


def context_archive(image_ref, images):
    """Verify a pinned Dockerfile build context and extract it. Returns (dir, workdir)."""
    entry = images.get(image_ref)
    if entry is None:
        raise ValueError("image not configured: " + image_ref)
    digest = image_ref.rsplit("@sha256:", 1)[1]
    data = subprocess.run(
        ["git", "-C", entry["repo"], "archive", "--format=tar", entry["commit"], entry["subdir"]],
        capture_output=True,
        check=True,
        timeout=120,
    ).stdout
    if hashlib.sha256(data).hexdigest() != digest:
        raise ValueError("build context does not match the pinned image digest")
    root = Path(tempfile.mkdtemp(prefix="sema-context-"))
    with tarfile.open(fileobj=io.BytesIO(data)) as archive:
        archive.extractall(root, filter="data")
    return root / entry["subdir"], entry.get("workdir")


def build_image(modal, spec, config):
    """The customer's image, plus our agent binary as a harness layer (executable)."""
    ref = spec["image"]
    workdir = None
    entry = config["images"].get(ref, {})
    if entry.get("image_id"):
        # Built once by the launcher from the verified pinned context, agent layer included.
        return modal.Image.from_id(entry["image_id"]), entry.get("workdir")
    if ref.startswith("modal-dockerfile/"):
        context, workdir = context_archive(ref, config["images"])
        image = modal.Image.from_dockerfile(context / "Dockerfile", context_dir=context)
    else:
        image = modal.Image.from_registry(ref)
    image = image.add_local_file(config["agent_binary"], "/sema-app", copy=True)
    return image.run_commands("chmod 755 /sema-app"), workdir


def agent_args(req, spec, config):
    """Contained-agent command: one slot matching the spec's GPU request exactly."""
    args = [
        "/sema-app", "agent",
        "--control-url", config["control_url"],
        "--id", req["allocation_id"],
        "--advertise-host", "127.0.0.1",
        "--container-receipt", "env:SEMA_CONTAINER_RECEIPT",
        "--ttl", config.get("agent_ttl", "10s"),
    ]  # fmt: skip
    gpu = spec.get("gpu", {})
    if gpu.get("count", 0) > 0:
        ids = ",".join(str(i) for i in range(gpu["count"]))
        args += ["--slot-gpus", ids, "--gpu-type", gpu["type"]]
    else:
        args += ["--slots", "1"]
    return args


def gpu_request(gpu):
    """Modal GPU string for the spec's request ("H100", "H100:2"), or None for CPU."""
    if gpu.get("count", 0) < 1:
        return None
    return gpu["type"] if gpu["count"] == 1 else f"{gpu['type']}:{gpu['count']}"


def create(req, config):
    """Create one tagged sandbox; report definite failure only when provably absent."""
    modal = _modal()
    spec = req["spec"]
    receipt = json.dumps(
        {
            "run_id": req["allocation_id"],
            "container_id": req["allocation_id"],
            "image": spec["image"],
            "spec_sha256": req["spec_sha256"],
        }
    )
    try:
        image, workdir = build_image(modal, spec, config)
        app = modal.App.lookup(config["app_name"], create_if_missing=True)
    except Exception as error:
        return {"ok": False, "not_created": True, "error": "prepare: " + type(error).__name__}
    gpu = spec.get("gpu", {})
    # A shared per-app cache volume: replicas reuse dependencies and weights instead of each
    # downloading gigabytes at start (S4.5 attempt 1 finding). The model's image is unchanged.
    cache = config.get("cache") or {}
    volumes, env = {}, None
    if cache:
        volumes = {cache["mount"]: modal.Volume.from_name(cache["volume"])}
        env = dict(cache.get("env", {}))
    try:
        sandbox = modal.Sandbox.create(
            *agent_args(req, spec, config),
            app=app,
            name=req["allocation_id"],
            tags={CLUSTER_TAG: req["cluster"], ALLOCATION_TAG: req["allocation_id"]},
            image=image,
            secrets=[
                modal.Secret.from_dict(
                    {"SEMA_AGENT_TOKEN": req["agent_token"], "SEMA_CONTAINER_RECEIPT": receipt}
                )
            ],
            gpu=f"{gpu['type']}:{gpu['count']}"
            if gpu.get("count", 0) > 1
            else gpu.get("type") or None,
            region=config["region"],
            encrypted_ports=[spec["port"]],
            timeout=int(config.get("sandbox_timeout_s", 3600)),
            workdir=workdir,
            volumes=volumes,
            env=env,
        )
        endpoint = sandbox.tunnels()[spec["port"]].url
        return {"ok": True, "ref": sandbox.object_id, "endpoint": endpoint}
    except Exception as error:
        return {
            "ok": False,
            "not_created": absent(modal, config, req["allocation_id"]),
            "error": type(error).__name__,
        }


def absent(modal, config, name):
    """True only when the named sandbox provably does not exist in any state."""
    try:
        modal.Sandbox.from_name(config["app_name"], name, include_terminated=True)
    except modal.exception.NotFoundError:
        return True
    except Exception:
        return False
    return False


def list_resources(req, config):
    """Every sandbox tagged with this cluster, running or not."""
    modal = _modal()
    app = modal.App.lookup(config["app_name"], create_if_missing=True)
    resources = []
    for sandbox in modal.Sandbox.list(app_id=app.app_id, tags={CLUSTER_TAG: req["cluster"]}):
        tags = sandbox.get_tags()
        resources.append(
            {
                "allocation_id": tags.get(ALLOCATION_TAG, ""),
                "ref": sandbox.object_id,
                "running": sandbox.poll() is None,
            }
        )
    return {"ok": True, "resources": resources}


def terminate(req, _config):
    """Idempotent: an already-gone sandbox is success."""
    modal = _modal()
    try:
        modal.Sandbox.from_id(req["ref"]).terminate()
    except modal.exception.NotFoundError:
        pass
    return {"ok": True}


def main(argv):
    """Run one protocol operation; replies never include request secrets."""
    op = argv[1] if len(argv) > 1 else ""
    handlers = {"create": create, "list": list_resources, "terminate": terminate}
    try:
        req = json.loads(sys.stdin.read())
        reply = handlers[op](req, load_config())
    except Exception as error:
        reply = {"ok": False, "error": f"{op}: {type(error).__name__}"}
    sys.stdout.write(json.dumps(reply) + "\n")
    return 0 if reply.get("ok") else 1


if __name__ == "__main__":
    raise SystemExit(main(sys.argv))
