"""Apply or verify the exact private engine patch series offline, without building an image."""

import argparse
import hashlib
import json
import subprocess
import tempfile
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]


def safe_path(value: str) -> Path:
    """Keep reviewed source and patch paths relative to their declared root."""
    path = Path(value)
    if path.is_absolute() or ".." in path.parts or not path.parts or path.parts[0] == ".git":
        raise ValueError("invalid_engine_manifest_path")
    return path


def verify_files(source: Path, manifest: dict) -> None:
    """Verify every candidate file without treating the fingerprints as runtime attestation."""
    for item in manifest["files"]:
        path = source / safe_path(item["path"])
        if path.is_symlink() or not path.is_file():
            raise ValueError("engine_candidate_file_missing_or_symlink:" + item["path"])
        if hashlib.sha256(path.read_bytes()).hexdigest() != item["patched_sha256"]:
            raise ValueError("engine_candidate_file_changed:" + item["path"])


def prepare(source: Path, *, apply: bool = False, vllm_source: Path | None = None) -> dict:
    """Refuse dirty/unrelated work; validate the whole series before modifying a clean checkout."""
    manifest = json.loads((ROOT / "engine/manifest.json").read_text())
    if vllm_source is not None:
        dependency = manifest["reviewed_vllm_dependency"]
        dependency_head = subprocess.check_output(
            ["git", "-C", str(vllm_source), "rev-parse", "HEAD"], text=True
        ).strip()
        if dependency_head != dependency["commit"]:
            raise ValueError("reviewed_vllm_revision_mismatch")
        for relative, digest in dependency["files"].items():
            path = vllm_source / safe_path(relative)
            if path.is_symlink() or hashlib.sha256(path.read_bytes()).hexdigest() != digest:
                raise ValueError("reviewed_vllm_source_changed:" + relative)
    source = source.resolve()
    top = subprocess.check_output(
        ["git", "-C", str(source), "rev-parse", "--show-toplevel"], text=True
    ).strip()
    if Path(top).resolve() != source:
        raise ValueError("engine_source_must_be_checkout_root")
    head = subprocess.check_output(
        ["git", "-C", str(source), "rev-parse", "HEAD"], text=True
    ).strip()
    if head != manifest["base_commit"]:
        raise ValueError("engine_base_commit_mismatch")
    patches = []
    for item in manifest["patches"]:
        path = ROOT / "engine" / safe_path(item["path"])
        if hashlib.sha256(path.read_bytes()).hexdigest() != item["sha256"]:
            raise ValueError("engine_patch_digest_mismatch")
        patches.append(path)
    allowed = {item["path"] for item in manifest["files"]}
    status = subprocess.check_output(
        ["git", "-C", str(source), "status", "--porcelain", "-z", "--untracked-files=all"]
    ).decode()
    entries = [entry for entry in status.split("\0") if entry]
    if any(
        entry[:2] not in {" M", "??", " A", "A "} or entry[3:] not in allowed for entry in entries
    ):
        raise ValueError("engine_checkout_contains_unrelated_changes")
    if apply and not entries:
        with tempfile.TemporaryDirectory(prefix="semaphore-engine-patches-") as scratch:
            tree = Path(scratch)
            for item in manifest["files"]:
                if item["base_sha256"] is None:
                    continue
                path = safe_path(item["path"])
                data = subprocess.check_output(["git", "-C", str(source), "show", f"{head}:{path}"])
                if hashlib.sha256(data).hexdigest() != item["base_sha256"]:
                    raise ValueError("engine_base_file_digest_mismatch")
                (tree / path).parent.mkdir(parents=True, exist_ok=True)
                (tree / path).write_bytes(data)
            for patch in patches:
                subprocess.run(["git", "apply", "--check", str(patch)], cwd=tree, check=True)
                subprocess.run(["git", "apply", str(patch)], cwd=tree, check=True)
            verify_files(tree, manifest)
        for patch in patches:
            subprocess.run(["git", "-C", str(source), "apply", str(patch)], check=True)
    verify_files(source, manifest)
    return {
        "base_commit": head,
        "patches_verified": len(patches),
        "files_verified": len(allowed),
        "candidate_image": manifest["candidate_image"],
        "gpu_contacted": False,
        "runtime_qualified": False,
        "reviewed_vllm_source_verified": vllm_source is not None,
    }


def main() -> None:
    """Check an existing candidate, or apply the full reviewed series to a clean pinned checkout."""
    parser = argparse.ArgumentParser()
    parser.add_argument("--source", type=Path, required=True)
    parser.add_argument("--apply", action="store_true")
    parser.add_argument("--vllm-source", type=Path)
    args = parser.parse_args()
    print(
        json.dumps(prepare(args.source, apply=args.apply, vllm_source=args.vllm_source), indent=2)
    )


if __name__ == "__main__":
    main()
