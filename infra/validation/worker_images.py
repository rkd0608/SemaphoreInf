"""GPU worker image variants and the CUDA each one's driver supports (ADR-146).

A Nebius GPU placement boots one image (``image_id``) whose baked GPU profile pins the exact
NVIDIA driver; the worker preflight refuses any other driver at every boot. The catalog's
``cuda.driver_max`` for that placement is therefore a function of the profile, and this module
is the one place that derives it: from the profile's ``gpu_profile_sha256`` to the repository
profile file, to its ``driver_version``, to the branch's CUDA maximum in
``infra/worker-ami/gpu/driver-cuda.json`` (mirrored by ``pkg/appspec.DriverCUDA``).

Any disagreement (an unknown profile digest, a driver branch with no recorded maximum, a
declared ``driver_max`` that differs) raises ``WorkerImageMismatch`` so the catalog build, the
release and the image bake all fail instead of publishing a wrong fact.
"""

from __future__ import annotations

import hashlib
import json
import re
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
DRIVER_CUDA_PATH = ROOT / "infra/worker-ami/gpu/driver-cuda.json"
IMAGES_PATH = ROOT / "infra/worker-image-nebius/images.json"
GPU_PROFILES = ROOT / "infra/worker-ami/gpu"
DRIVER_VERSION = re.compile(r"([0-9]{3})\.[0-9]{1,3}(?:\.[0-9]{1,3})?")
CUDA_VERSION = re.compile(r"[0-9]{1,3}\.[0-9]{1,3}")
IMAGE_ID = re.compile(r"computeimage-[a-z0-9]{6,40}")
VARIANT_NAME = re.compile(r"[a-z0-9][a-z0-9-]{1,40}")


class WorkerImageMismatch(ValueError):
    """A worker image's driver and the CUDA maximum declared for it disagree."""


def driver_cuda_table(path: Path = DRIVER_CUDA_PATH) -> dict[str, str]:
    """Driver branch ("595") to the newest CUDA it supports ("13.2")."""
    branches = json.loads(path.read_text())["branches"]
    if not branches or not all(
        re.fullmatch(r"[0-9]{3}", b) and CUDA_VERSION.fullmatch(v) for b, v in branches.items()
    ):
        raise WorkerImageMismatch("driver-cuda.json is malformed")
    return dict(branches)


def driver_cuda_max(driver: str, table: dict[str, str] | None = None) -> str:
    """The CUDA maximum of an exact driver version such as "575.57.08"."""
    match = DRIVER_VERSION.fullmatch(driver or "")
    if not match:
        raise WorkerImageMismatch(f"invalid NVIDIA driver version {driver!r}")
    table = driver_cuda_table() if table is None else table
    if match.group(1) not in table:
        raise WorkerImageMismatch(
            f"driver branch R{match.group(1)} has no recorded CUDA maximum in driver-cuda.json"
        )
    return table[match.group(1)]


def sha256_file(path: Path) -> str:
    return hashlib.sha256(path.read_bytes()).hexdigest()


def profiles_by_sha(directory: Path = GPU_PROFILES) -> dict[str, dict]:
    """Every repository GPU runtime profile, keyed by the SHA-256 the catalog pins."""
    out = {}
    for path in sorted(directory.glob("*.json")):
        data = json.loads(path.read_text())
        if isinstance(data, dict) and "driver_version" in data:
            out[sha256_file(path)] = {**data, "_path": str(path.relative_to(ROOT))}
    return out


def profile_cuda_max(profile_sha256: str, profiles: dict[str, dict] | None = None) -> str:
    """The CUDA maximum of the driver a pinned GPU profile requires."""
    profiles = profiles_by_sha() if profiles is None else profiles
    profile = profiles.get(profile_sha256)
    if profile is None:
        raise WorkerImageMismatch(
            f"GPU profile sha256 {profile_sha256} is not a repository profile "
            "(infra/worker-ami/gpu); its driver, and so its CUDA maximum, is unknown"
        )
    return driver_cuda_max(profile["driver_version"])


def placement_cuda(config: dict, declared: dict | None = None) -> dict | None:
    """The ``cuda`` block a catalog profile with this config must carry, or None for CPU.

    ``declared`` is the profile's current ``cuda`` block, if any; it must agree. A forward-
    compatible major is kept only when the operator declared it (ADR-145).
    """
    gpu = config.get("gpu") or {}
    if not gpu.get("count"):
        if declared:
            raise WorkerImageMismatch("a CPU placement declares a CUDA driver fact")
        return None
    sha = config.get("gpu_profile_sha256")
    if not sha:
        if declared:
            raise WorkerImageMismatch("a GPU placement without a pinned profile declares CUDA")
        return None  # unknown driver: never refuses (ADR-145)
    profiles = profiles_by_sha()
    if sha not in profiles and not declared:
        # A profile this checkout does not hold (a test fixture, an older bake): its driver is
        # unknown, so no fact is declared and the preflight never refuses on it (ADR-145).
        return None
    expected = profile_cuda_max(sha, profiles)
    block = {"driver_max": expected}
    if declared:
        if declared.get("driver_max") != expected:
            raise WorkerImageMismatch(
                f"catalog declares cuda.driver_max {declared.get('driver_max')!r} but the "
                f"image's pinned driver supports CUDA {expected}"
            )
        if declared.get("forward_compatible_major"):
            block["forward_compatible_major"] = declared["forward_compatible_major"]
    return block


def load_images(path: Path = IMAGES_PATH) -> dict[str, dict]:
    """The image variants, each checked against its profile and the driver table."""
    images = json.loads(path.read_text())["images"]
    for name, image in images.items():
        check_variant(name, image)
    return images


def check_variant(name: str, image: dict) -> None:
    """A variant's profile digest, driver and declared CUDA maximum must all agree."""
    if not VARIANT_NAME.fullmatch(name):
        raise WorkerImageMismatch(f"invalid worker image name {name!r}")
    profile_path = ROOT / image["gpu_profile"]
    if sha256_file(profile_path) != image["gpu_profile_sha256"]:
        raise WorkerImageMismatch(f"{name}: gpu_profile_sha256 does not match {profile_path}")
    profile = json.loads(profile_path.read_text())
    if profile["gpu_type"] != image["gpu_type"]:
        raise WorkerImageMismatch(f"{name}: GPU type differs from its profile")
    if driver_cuda_max(profile["driver_version"]) != image["cuda_driver_max"]:
        raise WorkerImageMismatch(
            f"{name}: cuda_driver_max {image['cuda_driver_max']} differs from driver "
            f"{profile['driver_version']}'s recorded maximum"
        )
    if image["status"] not in ("pending_bake", "baked", "serving", "retired"):
        raise WorkerImageMismatch(f"{name}: unknown status {image['status']!r}")
    if image["status"] != "pending_bake" and not IMAGE_ID.fullmatch(image["image_id"]):
        raise WorkerImageMismatch(f"{name}: a baked image needs its Nebius image ID")
    source = image.get("manifest_source")
    if source:
        manifest = json.loads((ROOT / source).read_text())
        installer = manifest["driver"]["file"]
        if installer != f"NVIDIA-Linux-x86_64-{profile['driver_version']}.run":
            raise WorkerImageMismatch(f"{name}: manifest driver {installer} differs from profile")


def select_image(config: dict, name: str, images: dict[str, dict] | None = None) -> dict:
    """A copy of a Nebius placement config booting image variant ``name``.

    The image ID, profile digest (and with it the driver the preflight demands) and the CUDA
    fact change together; nothing else in the config moves. Running workers keep the VM they
    booted, so a switch affects only workers created after it.
    """
    images = load_images() if images is None else images
    if name not in images:
        raise WorkerImageMismatch(f"unknown worker image {name!r}")
    image = images[name]
    if image["status"] in ("pending_bake", "retired"):
        raise WorkerImageMismatch(f"worker image {name} is {image['status']}; it cannot boot workers")
    gpu = config.get("gpu") or {}
    if gpu.get("type") != image["gpu_type"]:
        raise WorkerImageMismatch(f"worker image {name} is for {image['gpu_type']}, not {gpu.get('type')}")
    # A multi-GPU worker (an NVSwitch machine) needs an image baked for that many GPUs: only
    # such a profile gets fabric manager and NSCQ (provision-r7-gpu.sh).
    baked_for = int(json.loads((ROOT / image["gpu_profile"]).read_text()).get("gpu_count") or 1)
    if int(gpu.get("count") or 1) > baked_for:
        raise WorkerImageMismatch(
            f"worker image {name} is baked for {baked_for} GPU(s) per worker without fabric manager; "
            f"this placement has {gpu.get('count')} GPUs per worker and needs a multi-GPU variant")
    return {
        **config,
        "image_id": image["image_id"],
        "gpu_profile_sha256": image["gpu_profile_sha256"],
    }
