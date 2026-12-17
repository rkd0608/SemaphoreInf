"""Fetch a worker image's pinned bake artifacts into a new directory and verify every byte.

    python3 infra/worker-image-nebius/fetch_artifacts.py \
        --source infra/worker-image-nebius/artifacts-r595.json \
        --out dist/r7-image-artifacts-r595 [--reuse dist/r7-image-artifacts-a]

Each entry's file is copied from --reuse when a file of that name there has the pinned size and
SHA-256, else downloaded over HTTPS from its pinned URL. A size or digest mismatch removes the
file and fails. The manifest the bake reads (manifest.json) is a byte copy of --source, which
the bake checks (ADR-146). Nothing is written outside --out, which must not exist yet.
"""

from __future__ import annotations

import argparse
import hashlib
import json
import re
import shutil
import sys
import urllib.request
from pathlib import Path
from typing import Callable

FILE_NAME = re.compile(r"^[A-Za-z0-9][A-Za-z0-9._+-]{0,120}$")
CHUNK = 1 << 20


class ArtifactError(RuntimeError):
    pass


def digest(path: Path) -> str:
    hasher = hashlib.sha256()
    with path.open("rb") as handle:
        for block in iter(lambda: handle.read(CHUNK), b""):
            hasher.update(block)
    return hasher.hexdigest()


def entries(source: dict) -> list[dict]:
    out = []
    for key, entry in source.items():
        if not isinstance(entry, dict):
            continue
        name, url = entry.get("file", ""), entry.get("url", "")
        if not FILE_NAME.match(name) or not url.startswith("https://"):
            raise ArtifactError(f"{key}: needs a plain file name and an https URL")
        if not re.fullmatch(r"[0-9a-f]{64}", entry.get("sha256", "")) or int(entry.get("size", 0)) <= 0:
            raise ArtifactError(f"{key}: needs a pinned sha256 and size")
        out.append(entry)
    if not out:
        raise ArtifactError("the source names no artifacts")
    return out


def _download(url: str, target: Path, limit: int) -> None:
    with urllib.request.urlopen(url, timeout=120) as response, target.open("wb") as handle:
        copied = 0
        for block in iter(lambda: response.read(CHUNK), b""):
            copied += len(block)
            if copied > limit:
                raise ArtifactError(f"{url} is larger than its pinned size")
            handle.write(block)


def fetch(
    source_path: Path,
    out: Path,
    reuse: Path | None = None,
    download: Callable[[str, Path, int], None] = _download,
) -> list[dict]:
    raw = source_path.read_bytes()
    pinned = entries(json.loads(raw))
    out.mkdir(parents=True, exist_ok=False)
    report = []
    for entry in pinned:
        name, size, sha = entry["file"], int(entry["size"]), entry["sha256"]
        target = out / name
        candidate = reuse / name if reuse else None
        how = "downloaded"
        if candidate and candidate.is_file() and candidate.stat().st_size == size and digest(candidate) == sha:
            shutil.copyfile(candidate, target)
            how = "reused"
        else:
            try:
                download(entry["url"], target, size)
            except BaseException:
                target.unlink(missing_ok=True)  # never leave a partial file behind
                raise
        if target.stat().st_size != size or digest(target) != sha:
            target.unlink()
            raise ArtifactError(f"{name}: size or SHA-256 differs from the pin")
        report.append({"file": name, "size": size, "sha256": sha, "how": how})
    (out / "manifest.json").write_bytes(raw)
    return report


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("--source", type=Path, required=True)
    parser.add_argument("--out", type=Path, required=True)
    parser.add_argument("--reuse", type=Path)
    args = parser.parse_args(argv)
    try:
        report = fetch(args.source, args.out, args.reuse)
    except (ArtifactError, OSError) as error:
        print(f"fetch failed: {error}", file=sys.stderr)
        return 1
    json.dump(report, sys.stdout, indent=2)
    print()
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
