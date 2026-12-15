"""Plan 31 M0 voice: the Haru fixture as a supplement to an already frozen, retained stack.

The M0 packet was frozen before the Haru image existed, so its plan has no "haru" fixture and
the kept stack is bound to that plan. Like the HTTP-stream supplement (pin_pilot_inputs), the
Haru fixture is pinned separately: one directory holding the GPU spec, the bundle (pinned
Haru-4B weights and the synthetic voice clip) and a manifest of every file's digest. The suite
verifies every byte against that manifest before it deploys, and records the manifest's digest
in the result, so the evidence names exactly what ran.

    python infra/validation/haru_supplement.py --dir DIR --image REPO@sha256:... [--gpu-type H100]

builds DIR/haru-spec.json and DIR/haru-supplement.json around DIR/bundles/haru (filled first
with r7_pack.download_model and r7_pack.write_voice).
"""

import argparse
import hashlib
import json
import re
from pathlib import Path

import r7_pack

MANIFEST = "haru-supplement.json"
SPEC = "haru-spec.json"
BUNDLE = "bundles/haru"
PINNED_IMAGE = re.compile(r"[a-z0-9./_-]+@sha256:[0-9a-f]{64}")


def digest(path):
    h = hashlib.sha256()
    with Path(path).open("rb") as handle:
        for block in iter(lambda: handle.read(1 << 20), b""):
            h.update(block)
    return h.hexdigest()


def bundle_files(bundle):
    return {
        str(path.relative_to(bundle)): digest(path)
        for path in sorted(bundle.rglob("*"))
        if path.is_file()
    }


def build(directory, image, gpu_type="H100"):
    """Write the Haru spec and the supplement manifest for an already filled bundle."""
    directory = Path(directory)
    bundle = directory / BUNDLE
    if not PINNED_IMAGE.fullmatch(image or ""):
        raise ValueError("the Haru image must be digest-pinned")
    if not (bundle / "voice.wav").is_file() or not (bundle / "model").is_dir():
        raise ValueError("the Haru bundle needs model/ and voice.wav before it is pinned")
    common = {
        "gpu": {"type": gpu_type, "count": 1},
        "sessions_per_replica": 1,
        "session": {"idle_timeout_s": 120, "max_duration_s": 180},
        "scaling": {"min_warm": 1, "max_replicas": 1},
        "recycle": "restart_after_session",
        "placement": {"providers": ["nebius"], "gpu_types": [gpu_type]},
    }
    spec = {**r7_pack.haru_spec(common), "image": image, "artifacts": r7_pack.manifest(bundle)}
    (directory / SPEC).write_text(json.dumps(spec, indent=2) + "\n")
    manifest = {
        "fixture": "haru",
        "remote_image": image,
        "model": r7_pack.MODELS["haru"]["model"],
        "revision": r7_pack.MODELS["haru"]["revision"],
        "spec": SPEC,
        "spec_sha256": digest(directory / SPEC),
        "artifact_source": BUNDLE,
        "files": bundle_files(bundle),
    }
    (directory / MANIFEST).write_text(json.dumps(manifest, indent=2) + "\n")
    return manifest


def load(directory):
    """Verify every pinned byte and return the fixture entry the staging target publishes."""
    directory = Path(directory).resolve()
    manifest_path = directory / MANIFEST
    manifest = json.loads(manifest_path.read_text())
    if manifest.get("fixture") != "haru" or not PINNED_IMAGE.fullmatch(
        manifest.get("remote_image") or ""
    ):
        raise ValueError("the Haru supplement must pin one digest-addressed image")
    spec = directory / manifest["spec"]
    if digest(spec) != manifest["spec_sha256"]:
        raise ValueError("the Haru spec differs from its supplement manifest")
    if json.loads(spec.read_text()).get("image") != manifest["remote_image"]:
        raise ValueError("the Haru spec and supplement name different images")
    bundle = (directory / manifest["artifact_source"]).resolve()
    if not bundle.is_relative_to(directory) or bundle_files(bundle) != manifest["files"]:
        raise ValueError("the Haru bundle differs from its supplement manifest")
    fixture = {
        "remote_image": manifest["remote_image"],
        "spec": str(spec),
        "artifact_dir": str(bundle),
    }
    pins = {
        "fixture": "haru",
        "manifest_sha256": digest(manifest_path),
        "remote_image": manifest["remote_image"],
        "spec_sha256": manifest["spec_sha256"],
        "files": len(manifest["files"]),
    }
    return fixture, pins


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--dir", type=Path, required=True)
    parser.add_argument("--image", required=True)
    parser.add_argument("--gpu-type", choices=("L40S", "H100"), default="H100")
    args = parser.parse_args()
    manifest = build(args.dir, args.image, args.gpu_type)
    print(json.dumps({k: v for k, v in manifest.items() if k != "files"}, indent=2))


if __name__ == "__main__":
    main()
