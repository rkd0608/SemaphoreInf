"""Start a CodeBuild build of a curated engine image (ADR-146).

Usage (AWS credentials from the environment, e.g. AWS_PROFILE=w0-run):

    python3 infra/engines/codebuild.py vllm-0.32-cu129 \
        --repository 014498623375.dkr.ecr.eu-north-1.amazonaws.com/prod-sema/ORG/APP \
        --tag v0.32.0-cu129-tc0.16.0-2

The image directory's tracked files at HEAD (uncommitted changes are refused) are sent inside the
build request as a gzip tarball with its SHA-256, so no source bucket is needed; the commit is
stamped on the image as a label. The hash only guards transport: whoever may call StartBuild on
this project controls the buildspec and source, and so can push to the role's repositories.
Prints the build ID; follow it in the CodeBuild console or with
`aws codebuild batch-get-builds`.
"""

from __future__ import annotations

import argparse
import base64
import gzip
import hashlib
import io
import json
import re
import subprocess
import tarfile
from pathlib import Path

HERE = Path(__file__).resolve().parent
PROJECT = "semafore-engine-images"
BASE_IMAGE = re.compile(r"^FROM (\S+@sha256:[0-9a-f]{64})$", re.MULTILINE)


def git(*args: str) -> str:
    """Run git in this directory and return its output."""
    out = subprocess.run(["git", *args], cwd=HERE, capture_output=True, text=True, check=True)
    return out.stdout


def committed_files(image_dir: Path) -> tuple[str, list[Path]]:
    """The commit and its tracked files for the build; refuses uncommitted changes."""
    paths = [str(image_dir), str(HERE / "buildspec.yml")]
    if git("status", "--porcelain", "--", *paths).strip():
        raise SystemExit("commit the image directory and buildspec first: builds use a commit")
    tracked = git("ls-files", "--full-name", "--", str(image_dir)).split()
    files = [HERE.parent.parent / name for name in tracked]
    return git("rev-parse", "HEAD").strip(), sorted(files)


def source_tarball(files: list[Path]) -> bytes:
    """A deterministic tarball of tracked files: sorted names, zeroed owners and times."""
    raw = io.BytesIO()
    with tarfile.open(fileobj=raw, mode="w") as tar:
        for path in files:
            info = tar.gettarinfo(str(path), arcname=str(path.relative_to(HERE)))
            info.uid = info.gid = 0
            info.uname = info.gname = ""
            info.mtime = 0
            with path.open("rb") as handle:
                tar.addfile(info, handle)
    return gzip.compress(raw.getvalue(), mtime=0)


def main() -> None:
    """Start the build and print its ID."""
    parser = argparse.ArgumentParser()
    parser.add_argument("image_dir")
    parser.add_argument("--repository", required=True)
    parser.add_argument("--tag", required=True)
    args = parser.parse_args()

    image_dir = HERE / args.image_dir
    match = BASE_IMAGE.search((image_dir / "Dockerfile").read_text())
    if not match:
        raise SystemExit("the Dockerfile must start FROM an image pinned by digest")
    commit, files = committed_files(image_dir)
    tgz = source_tarball(files)
    env = {
        "GIT_COMMIT": commit,
        "IMAGE_DIR": args.image_dir,
        "REPOSITORY": args.repository,
        "TAG": args.tag,
        "BASE_IMAGE": match.group(1),
        "SOURCE_TGZ_B64": base64.b64encode(tgz).decode(),
        "SOURCE_TGZ_SHA256": hashlib.sha256(tgz).hexdigest(),
    }
    request = {
        "projectName": PROJECT,
        "sourceTypeOverride": "NO_SOURCE",
        "buildspecOverride": (HERE / "buildspec.yml").read_text(),
        "environmentVariablesOverride": [
            {"name": k, "value": v, "type": "PLAINTEXT"} for k, v in env.items()
        ],
    }
    run = subprocess.run(
        ["aws", "codebuild", "start-build", "--cli-input-json", json.dumps(request)],
        capture_output=True, text=True,
    )
    if run.returncode != 0:
        raise SystemExit(f"start-build failed: {run.stderr.strip()}")
    build = json.loads(run.stdout)["build"]
    result = {"build_id": build["id"], "commit": commit, "source_sha256": env["SOURCE_TGZ_SHA256"]}
    print(json.dumps(result))


if __name__ == "__main__":
    main()
