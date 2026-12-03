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
HTTP_STREAM_SOURCE = Path("apps/fixtures/http-stream/server.py")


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


def write_http_stream_fixture(output: Path, echo: dict, websocket: dict) -> dict:
    """Pack the streaming command on the same pinned Python image as WebSocket echo."""
    spec = {
        **{key: value for key, value in echo.items() if key != "artifacts"},
        "name": "w0-http-stream",
        "protocol": "http_stream",
        "path": "/v1/generate",
        "command": ["python", "-u", "-c", (ROOT / HTTP_STREAM_SOURCE).read_text()],
    }
    workload = {
        "sessions": 1,
        "concurrency": 1,
        "session_seconds": 3,
        "dial_timeout_s": 30,
        "probe": {
            "request": {"text": '{"prompt":"w0-echo-tag"}'},
            "first_media": {"text_contains": "token"},
            "max_gap_ms": 2000,
        },
    }
    fixture = {
        **websocket,
        "spec": "http_stream-spec.json",
        "workload": "http_stream-workload.json",
    }
    for field, data in (("spec", spec), ("workload", workload)):
        (output / fixture[field]).write_text(json.dumps(data, indent=2) + "\n")
    return fixture


def rebuild(base: Path, output: Path) -> dict:
    """Reuse verified CPU fixture bytes and rebuild both executables from current sources."""
    release = json.loads((base / "release.json").read_text())
    transports = set(release["fixtures"])
    if transports - {"http_stream"} != {"websocket", "webrtc"}:
        raise ValueError("CPU release rebuild requires the WebSocket and WebRTC fixtures")
    binaries = [release["files"][name] for name in ("cli", "agent")]
    if (
        len(set(binaries)) != 2
        or not set(binaries) <= release["artifacts"].keys()
        or any(
            Path(name).is_absolute() or ".." in Path(name).parts for name in release["artifacts"]
        )
    ):
        raise ValueError("CPU release has invalid artifact paths")
    output.mkdir(mode=0o700, parents=True)
    try:
        for name, expected in release["artifacts"].items():
            if name in binaries:
                continue
            source, destination = base / name, output / name
            if digest(source) != expected:
                raise ValueError(f"fixture digest changed: {name}")
            destination.parent.mkdir(parents=True, exist_ok=True)
            shutil.copyfile(source, destination)

        def run(*args, env=None):
            subprocess.run(args, cwd=ROOT, env=env, check=True, timeout=240)

        sources = release_sources()
        build_console(run)
        host = {**os.environ, "GOOS": "", "GOARCH": "", "CGO_ENABLED": "0"}
        linux = {**host, "GOOS": "linux", "GOARCH": "amd64"}
        for name in binaries:
            (output / name).parent.mkdir(parents=True, exist_ok=True)
        run(*go_build(output / binaries[0], "./cmd/sema-app"), env=host)
        run(*go_build(output / binaries[1], "./cmd/sema-app", CONSOLE_TAG), env=linux)
        websocket = release["fixtures"]["websocket"]
        echo = json.loads((output / websocket["spec"]).read_text())
        fixture = write_http_stream_fixture(output, echo, websocket)
        release["fixtures"]["http_stream"] = fixture
        for key in ("spec", "workload"):
            release["artifacts"][fixture[key]] = digest(output / fixture[key])
        for fixture in release["fixtures"].values():
            run(str(output / binaries[0]), "validate", "--spec", str(output / fixture["spec"]))
        if release_sources() != sources:
            raise ValueError("source changed while rebuilding the CPU release")
        release["source_provenance"] = sources
        for name in binaries:
            release["artifacts"][name] = digest(output / name)
        (output / "release.json").write_text(json.dumps(release, indent=2) + "\n")
        return release
    except BaseException:
        shutil.rmtree(output)
        raise


def release_sources():
    """Local source pins for the Go programs and embedded web console."""
    go = (
        path
        for directory in ("cmd/sema-app", "pkg", "console")
        for path in (ROOT / directory).glob("*.go" if directory == "console" else "**/*.go")
        if not path.name.endswith("_test.go")
    )
    sources = [
        ROOT / name
        for name in (
            "go.mod",
            "go.sum",
            "console/package.json",
            "console/package-lock.json",
            "console/index.html",
            "console/tsconfig.json",
            "console/vite.config.ts",
        )
    ]
    for directory in ("console/src", "console/public"):
        sources.extend(path for path in (ROOT / directory).rglob("*") if path.is_file())
    return {str(path.relative_to(ROOT)): digest(path) for path in sorted([*sources, *go])}


def pack(output: Path, rds_ca: Path, *, tag_prefix: str) -> dict:
    """Build exact Linux images, both CLIs, and the CPU workload templates."""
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
    sources = release_sources()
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
    websocket = fixtures["websocket"]
    fixtures["http_stream"] = write_http_stream_fixture(output, echo, websocket)
    run(
        str(output / "sema-cli"),
        "validate",
        "--spec",
        str(output / fixtures["http_stream"]["spec"]),
    )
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
    if release_sources() != sources:
        raise ValueError("source changed while building the staging release")
    release = {
        "files": files,
        "fixtures": fixtures,
        "artifacts": {path: digest(output / path) for path in sorted(pinned)},
        "source_provenance": sources,
    }
    write("release.json", release)
    shutil.rmtree(work)
    return release


def main():
    """Build and fingerprint W0's local artifacts in a fresh directory."""
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--out", type=Path, required=True)
    inputs = parser.add_mutually_exclusive_group(required=True)
    inputs.add_argument("--rds-ca", type=Path)
    inputs.add_argument("--reuse-fixtures-from", type=Path)
    parser.add_argument("--tag-prefix", default="sema-w0-local")
    args = parser.parse_args()
    if args.reuse_fixtures_from:
        rebuild(args.reuse_fixtures_from.resolve(), args.out.resolve())
    else:
        pack(args.out.resolve(), args.rds_ca.resolve(), tag_prefix=args.tag_prefix)


if __name__ == "__main__":
    main()
