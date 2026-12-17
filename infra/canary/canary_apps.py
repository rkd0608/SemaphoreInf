"""Build each reference app's project the way a customer does: `sema-app init`, then edit app.json.

`cpu` is the echo starter (WebSocket on a CPU worker). `gpu-8b` is the vLLM starter on one H100
with real-size weights imported from Hugging Face at a pinned commit (artifact-source.json), so
the API prepares them and the worker downloads them like any customer's.
"""

from __future__ import annotations

import hashlib
import json
import urllib.parse
import urllib.request
from collections.abc import Callable
from pathlib import Path

from canary_cli import CanaryRefused, SemaCli
from canary_config import HF_COMMIT, HF_REPOSITORY, AppConfig

MOUNT_PATH = "/semaphore/artifacts/model"


def merged(base: dict, overrides: dict) -> dict:
    """A copy of base with overrides applied (nested objects merged, everything else replaced)."""
    result = dict(base)
    for key, value in overrides.items():
        if isinstance(value, dict) and isinstance(result.get(key), dict):
            result[key] = merged(result[key], value)
        else:
            result[key] = value
    return result


def prepare(cli: SemaCli, app: AppConfig, parent: Path) -> Path:
    """Scaffold the app's project under parent and return its directory."""
    if app.template == "llm" and not app.weights_pinned:
        raise CanaryRefused(f"{app.key}: weights are not pinned; run `canary.py pin-weights` first")
    project = cli.init(app.template, app.name, parent, gpu=app.gpu_type)
    spec_path = project / "app.json"
    spec = json.loads(spec_path.read_text())
    if spec.get("name") != app.name:
        raise CanaryRefused(f"sema-app init wrote app name {spec.get('name')!r}, not {app.name!r}")
    spec = merged(spec, app.spec_overrides)
    if app.engine:
        # ADR-147: the project names the engine; the CLI resolves its pinned image and proof.
        spec.pop("image", None)
        spec = {"engine": app.engine, **spec}
    if app.template == "echo" and app.build == "inline":
        # No build: run the starter's server from the pinned base image.
        spec["command"] = ["python", "-u", "-c", (project / "server.py").read_text()]
        (project / "Dockerfile").unlink(missing_ok=True)
    if app.template == "llm":
        spec["artifacts"] = {
            "mount_path": spec.get("artifacts", {}).get("mount_path", MOUNT_PATH),
            "files": [
                {"path": f.path, "size": f.size, "sha256": f.sha256} for f in app.weight_files
            ],
        }
        source = {"huggingface": {"repository": app.hf_repository, "revision": app.hf_revision}}
        (project / "artifact-source.json").write_text(json.dumps(source, indent=2) + "\n")
    if app.gpu_count:
        spec["gpu"] = {"type": app.gpu_type, "count": app.gpu_count}
    scaling = spec.get("scaling", {})
    if scaling.get("max_replicas", 1) != 1 or scaling.get("min_warm", 0) > 1:
        raise CanaryRefused(f"{app.key}: the starter asks for more than one replica")
    spec_path.write_text(json.dumps(spec, indent=2) + "\n")
    cli.validate(spec_path)
    return project


# -- pinning Hugging Face weights ----------------------------------------------------------------

Opener = Callable[..., object]
WEIGHT_SUFFIXES = (".safetensors", ".json", ".txt", ".model", ".jinja")


def pin_weights(
    repository: str, revision: str, opener: Opener = urllib.request.urlopen
) -> list[dict]:
    """Size and SHA-256 of every serving file at a commit (Hub API; small files are hashed)."""
    if not HF_REPOSITORY.match(repository) or not HF_COMMIT.match(revision):
        raise ValueError("need owner/repository and a full 40-character commit")
    api = f"https://huggingface.co/api/models/{repository}/tree/{revision}?recursive=true"
    with opener(api, timeout=60) as response:
        entries = json.loads(response.read())
    files = []
    for entry in entries:
        path = entry.get("path", "")
        if (
            entry.get("type") != "file"
            or not path.endswith(WEIGHT_SUFFIXES)
            or path.startswith(".")
        ):
            continue
        lfs = entry.get("lfs") or {}
        if lfs.get("oid"):
            files.append({"path": path, "size": int(lfs["size"]), "sha256": lfs["oid"]})
            continue
        url = f"https://huggingface.co/{repository}/resolve/{revision}/{urllib.parse.quote(path)}"
        with opener(url, timeout=120) as response:
            data = response.read(64 << 20)
        files.append({"path": path, "size": len(data), "sha256": hashlib.sha256(data).hexdigest()})
    if not any(f["path"].endswith(".safetensors") for f in files):
        raise ValueError("the commit has no .safetensors weights")
    return sorted(files, key=lambda f: f["path"])
