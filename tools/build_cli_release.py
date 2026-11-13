#!/usr/bin/env python3
"""Build the four versioned sema-app binaries and a SHA-256 manifest."""

import argparse
import hashlib
import os
import re
import subprocess
import tempfile
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
TARGETS = (("darwin", "amd64"), ("darwin", "arm64"), ("linux", "amd64"), ("linux", "arm64"))
VERSION_PATTERN = re.compile(
    r"v(?:0|[1-9][0-9]*)\.(?:0|[1-9][0-9]*)\.(?:0|[1-9][0-9]*)"
    r"(?:-([A-Za-z0-9-]+(?:\.[A-Za-z0-9-]+)*))?"
    r"(?:\+[A-Za-z0-9-]+(?:\.[A-Za-z0-9-]+)*)?"
)


def release_version(raw: str) -> str:
    """Validate the version before using it in filenames or linker arguments."""
    match = VERSION_PATTERN.fullmatch(raw)
    if match is not None:
        prerelease = (match[1] or "").split(".")
        if not any(part.isdecimal() and len(part) > 1 and part[0] == "0" for part in prerelease):
            return raw
    raise argparse.ArgumentTypeError("expected a version such as v0.1.0 or v0.1.0-rc.1")


def build_release(version: str, output: Path) -> Path:
    """Publish the local directory after all binaries and checksums are ready."""
    destination = output / version
    if os.path.lexists(destination):
        raise FileExistsError(f"release output already exists: {destination}")
    output.mkdir(parents=True, exist_ok=True)
    compiler = re.search(r"^go ([0-9]+\.[0-9]+\.[0-9]+)$", (ROOT / "go.mod").read_text(), re.M)
    if compiler is None:
        raise ValueError("go.mod must name an exact Go compiler version for releases")
    env = os.environ | {
        "CGO_ENABLED": "0",
        "GOAMD64": "v1",
        "GOARM64": "v8.0",
        "GOENV": "off",
        "GOEXPERIMENT": "",
        "GOFLAGS": "",
        "GOTOOLCHAIN": f"go{compiler[1]}",
        "GOWORK": "off",
    }
    with tempfile.TemporaryDirectory(prefix=".sema-app-release-", dir=output) as scratch:
        staging = Path(scratch) / version
        staging.mkdir()
        checksums = []
        for target_os, arch in TARGETS:
            name = f"sema-app-{version}-{target_os}-{arch}"
            binary = staging / name
            subprocess.run(
                [
                    "go",
                    "build",
                    "-mod=readonly",
                    "-trimpath",
                    "-buildvcs=false",
                    "-ldflags",
                    f"-s -w -buildid= -X main.cliVersion={version}",
                    "-o",
                    str(binary),
                    "./cmd/sema-app",
                ],
                cwd=ROOT,
                env=env | {"GOOS": target_os, "GOARCH": arch},
                check=True,
            )
            binary.chmod(0o755)
            with binary.open("rb") as content:
                digest = hashlib.file_digest(content, "sha256").hexdigest()
            checksums.append(f"{digest}  {name}\n")
        (staging / "SHA256SUMS").write_text("".join(checksums), encoding="ascii")
        if os.path.lexists(destination):
            raise FileExistsError(f"release output already exists: {destination}")
        staging.rename(destination)
    return destination


def main() -> None:
    """Build a release for the supplied version."""
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("version", type=release_version)
    parser.add_argument(
        "--output", type=Path, default=ROOT / "dist", help="release parent directory"
    )
    args = parser.parse_args()
    try:
        release = build_release(args.version, args.output.resolve())
    except (OSError, ValueError, subprocess.CalledProcessError) as exc:
        parser.exit(1, f"sema-app release build failed: {exc}\n")
    print(release)


if __name__ == "__main__":
    main()
