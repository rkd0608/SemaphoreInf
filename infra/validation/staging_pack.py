"""Build the local W0 release artifacts without applying or contacting AWS services."""

import argparse
import json
import os
import shutil
import subprocess
from pathlib import Path

from ec2_run import ROOT
from staging_boot import digest

CONSOLE_TAG = "console"
# The staging analytics host's ClickHouse (ADR-101): the linux/amd64 manifest of
# clickhouse/clickhouse-server:24.8-alpine (24.8.14.39), the version the local stack runs.
CLICKHOUSE_IMAGE = (
    "clickhouse/clickhouse-server@sha256:"
    "0aed39f1983c18b4d20c9f2a19dff772e97bab13bc00b8639570950f2c4bfef3"
)
CLICKHOUSE_TAG = "sema-staging/clickhouse:24.8"


def go_build(target: Path, package: str, tags: str = "") -> list[str]:
    """The exact go build command for one release binary."""
    command = ["go", "build", "-trimpath", "-buildvcs=false"]
    if tags:
        command += ["-tags", tags]
    return [*command, "-o", str(target), package]


def build_console(run) -> None:
    """Build console/dist, installing its locked dependencies first when they are missing."""
    console = ROOT / "console"
    if not (console / "node_modules").is_dir():
        run("npm", "ci", "--prefix", str(console))
    run("npm", "run", "build", "--prefix", str(console))
    if not (console / "dist/index.html").is_file():
        raise RuntimeError("console build produced no console/dist/index.html")


def pack(output: Path, rds_ca: Path, *, tag_prefix: str) -> dict:
    """Build exact Linux images, both CLIs, and the two workload templates."""
    output.mkdir(mode=0o700, parents=True)
    work = output / "build"
    work.mkdir()

    def run(*args, env=None):
        subprocess.run(args, cwd=ROOT, env=env, check=True, timeout=240)

    def write(name, data):
        (output / name).write_text(json.dumps(data, indent=2) + "\n")
        return name

    host = {**os.environ, "GOOS": "", "GOARCH": "", "CGO_ENABLED": "0"}
    linux = {**host, "GOOS": "linux", "GOARCH": "amd64"}
    build_console(run)
    for name, package, flags, tags in (
        ("sema-cli", "./cmd/sema-app", host, ""),
        # The API serves the console on its origin (ADR-096).
        ("sema-linux", "./cmd/sema-app", linux, CONSOLE_TAG),
        ("build/webrtc-media", "./apps/fixtures/webrtc-media", linux, ""),
    ):
        run(*go_build(output / name, package, tags), env=flags)
    shutil.copyfile(rds_ca, output / "rds-ca.pem")
    echo = json.loads((ROOT / "apps/examples/echo.json").read_text())
    # The echo spec contains the fixture's complete source as the Python -c argument.
    media_dockerfile = work / "Dockerfile.media"
    media_dockerfile.write_text("FROM scratch\nCOPY webrtc-media /webrtc-media\n")
    media = {
        **echo,
        "image": echo["image"],
        "command": ["/webrtc-media"],
        "port": 8080,
        "path": "/signal",
        "protocol": "webrtc",
        "webrtc": {"ice_udp_port": 40000},
        "env": ["PORT=8080"],
    }
    fixture_dir = output / "bundle"
    fixture_dir.mkdir()
    artifact = fixture_dir / "fixture.txt"
    artifact.write_text("SemaphoreInf W0 opaque artifact fixture\n")
    manifest = {
        "mount_path": "/semaphore/artifacts",
        "files": [
            {
                "path": artifact.name,
                "size": artifact.stat().st_size,
                "sha256": f"sha256:{digest(artifact)}",
            }
        ],
    }
    fixtures = {}
    for transport, spec in (("websocket", echo), ("webrtc", media)):
        tag = f"{tag_prefix}/{transport}:w0"
        dockerfile = work / ("Dockerfile.echo" if transport == "websocket" else "Dockerfile.media")
        if transport == "websocket":
            dockerfile.write_text(f"FROM {echo['image']}\n")
        run(
            "docker",
            "build",
            "--platform",
            "linux/amd64",
            "-f",
            str(dockerfile),
            "-t",
            tag,
            str(work),
        )
        archive = f"{transport}.tar"
        run("docker", "image", "save", "--output", str(output / archive), tag)
        spec.update(
            {
                "name": f"w0-{transport}",
                "sessions_per_replica": 1,
                "session": {"idle_timeout_s": 30, "max_duration_s": 120},
                "scaling": {"min_warm": 1, "max_replicas": 1},
                "recycle": "restart_after_session",
                "artifacts": manifest,
            }
        )
        spec_file = write(f"{transport}-spec.json", spec)
        run(str(output / "sema-cli"), "validate", "--spec", str(output / spec_file))
        probe = {
            "cadence_ms": 250,
            "max_gap_ms": 1000,
            "media": [{"text": "blue"}, {"text": "red"}]
            if transport == "webrtc"
            else [{"text": "w0-echo-tag"}],
        }
        if transport == "websocket":
            probe["first_media"] = {"text_contains": "w0-echo-tag"}
            probe["echo_timing"] = True
        workload = write(
            f"{transport}-workload.json",
            {
                "sessions": 1,
                "concurrency": 1,
                "session_seconds": 8,
                "dial_timeout_s": 30,
                "probe": probe,
            },
        )
        fixtures[transport] = {
            "image_archive": archive,
            "local_image": tag,
            "spec": spec_file,
            "workload": workload,
            "artifact_source": "bundle",
        }
    run("docker", "pull", "--quiet", "--platform", "linux/amd64", CLICKHOUSE_IMAGE)
    run("docker", "tag", CLICKHOUSE_IMAGE, CLICKHOUSE_TAG)
    run("docker", "image", "save", "--output", str(output / "clickhouse.tar"), CLICKHOUSE_TAG)
    files = {
        "cli": "sema-cli",
        "agent": "sema-linux",
        "rds_ca": "rds-ca.pem",
        "clickhouse": "clickhouse.tar",
    }
    pinned = set(files.values()) | {"bundle/fixture.txt"}
    for fixture in fixtures.values():
        pinned.update(fixture[key] for key in ("image_archive", "spec", "workload"))
    release = {
        "files": files,
        "fixtures": fixtures,
        "artifacts": {path: digest(output / path) for path in sorted(pinned)},
    }
    write("release.json", release)
    shutil.rmtree(work)
    return release


def main():
    """Build and fingerprint W0's local artifacts in a fresh directory."""
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--out", type=Path, required=True)
    parser.add_argument("--rds-ca", type=Path, required=True)
    parser.add_argument("--tag-prefix", default="sema-w0-local")
    args = parser.parse_args()
    pack(args.out.resolve(), args.rds_ca.resolve(), tag_prefix=args.tag_prefix)


if __name__ == "__main__":
    main()
