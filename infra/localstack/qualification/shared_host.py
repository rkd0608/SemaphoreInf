#!/usr/bin/env python3
"""Opt-in local CPU rehearsal. Uses a disposable nested daemon, never a cloud host.

Run from this checkout with its current CODEX_THREAD_ID. Requires local Docker
privilege, 3 GiB free disk, and permission to pull the three pinned fixture images.
The outer container has no network during execution, host socket, credentials, or checkout mounts.
"""

from __future__ import annotations

import datetime
import json
import os
import shutil
import subprocess
import sys
import tempfile
import time
from pathlib import Path

ROOT = Path(__file__).resolve().parents[3]
sys.path.insert(0, str(ROOT / "tools"))
import agent_harness as harness  # noqa: E402

DIND = "docker@sha256:ff6bd2b68a433ad63bb88db1db2087d0e6d1a5a913b3ca42dfe3cb3bd6475881"
HELPER = "python@sha256:b95327ce1439e687237841b0210677aeadd62d55a060a5f6bcb9c15bf6251dd3"
POSTGRES = "postgres@sha256:1eff563f6c868b9b433566e9f3cf6e5c79fbd3b95bf70ec7277d376cdbfc50d7"


def main() -> int:
    """Run one registered rehearsal and retain failures with cleanup readback."""
    writer = os.environ["CODEX_THREAD_ID"]
    out = Path(tempfile.mkdtemp(prefix="sema-warm-host-"))
    job, name, volume = out.name, out.name, out.name + "-data"
    with harness.locked(ROOT) as control:
        if control["owner"] != writer:
            raise RuntimeError("rehearsal requires checkout ownership")
        path = harness.local_path(ROOT, harness.STATE)
        state = json.loads(path.read_text())
        state["active_resources"].append(
            {
                "id": job,
                "kind": "local",
                "owner": writer,
                "identifier": str(out),
                "deadline": (
                    datetime.datetime.now(datetime.UTC) + datetime.timedelta(minutes=20)
                ).isoformat(),
                "cleanup": (
                    "Wait for compiled rehearsal; remove only this owner-labelled nested "
                    "daemon and its data volume; verify absence and settle exact job. "
                    "No desktop configuration change or cloud operation."
                ),
            }
        )
        state["safe_to_handoff"] = False
        harness.atomic(path, json.dumps(state, indent=2) + "\n")
    print(f"Rehearsal evidence: {out}", flush=True)
    code = 1
    with (out / "runner.log").open("w") as log:

        def run(args: list[str], *, timeout: int = 300, env=None, capture=False):
            log.write("COMMAND " + repr(args) + "\n")
            log.flush()
            result = subprocess.run(
                args,
                cwd=ROOT,
                env=env,
                stdout=subprocess.PIPE if capture else log,
                stderr=log,
                timeout=timeout,
                check=True,
            )
            return result.stdout.decode() if capture else None

        def inner(*args: str, **kwargs):
            return run(["docker", "exec", name, *args], **kwargs)

        try:
            if shutil.disk_usage(ROOT).free < 3 << 30:
                raise RuntimeError("less than 3 GiB local disk free; no rehearsal started")
            # Pin the daemon's native architecture; workload/helper stay linux/amd64.
            run(["docker", "pull", DIND])
            arch = run(
                ["docker", "image", "inspect", DIND, "--format", "{{.Architecture}}"], capture=True
            ).strip()
            env = os.environ.copy()
            env.update(GOOS="linux", GOARCH=arch, CGO_ENABLED="0")
            env.setdefault("GOCACHE", "/tmp/sema-artifact32-go-cache")
            # The root sema-app and model assets are never touched.
            run(["go", "test", "-c", "-o", str(out / "rehearsal.test"), "./cmd/sema-app"], env=env)
            run(["docker", "volume", "create", "--label", "sema.test-owner=" + writer, volume])
            # Keep the pinned DinD init/cgroup delegation. Explicit dockerd arguments
            # select only its Unix socket, without the entrypoint's default TCP listener.
            run(
                [
                    "docker",
                    "run",
                    "-d",
                    "--privileged",
                    "--network=bridge",
                    "--name",
                    name,
                    "--label",
                    "sema.test-owner=" + writer,
                    "-v",
                    volume + ":/var/lib/docker",
                    DIND,
                    "dockerd",
                    "--host=unix:///var/run/docker.sock",
                    "--userns-remap=default",
                    "--storage-driver=overlay2",
                ]
            )
            for _ in range(45):
                result = subprocess.run(
                    ["docker", "exec", name, "docker", "info"], stdout=log, stderr=log, timeout=10
                )
                if result.returncode == 0:
                    break
                time.sleep(1)
            else:
                raise RuntimeError("isolated daemon did not start")
            inner("docker", "pull", "--platform", "linux/amd64", HELPER)
            inner("docker", "pull", POSTGRES)
            run(["docker", "network", "disconnect", "bridge", name])
            inner(
                "mkdir",
                "-p",
                "/repo/cmd/sema-app",
                "/repo/apps/examples",
                "/repo/apps/starters/websocket",
                "/repo/infra",
                "/evidence",
            )
            for source, target in [
                (out / "rehearsal.test", "/proof.test"),
                (ROOT / "infra/migrations", "/repo/infra/"),
                (ROOT / "apps/examples/echo.json", "/repo/apps/examples/echo.json"),
                (
                    ROOT / "apps/starters/websocket/image-proof.json",
                    "/repo/apps/starters/websocket/image-proof.json",
                ),
            ]:
                run(["docker", "cp", str(source), name + ":" + target])
            inner(
                "docker",
                "run",
                "-d",
                "--name",
                "rehearsal-pg",
                "-p",
                "127.0.0.1:25432:5432",
                "-e",
                "POSTGRES_HOST_AUTH_METHOD=trust",
                "-e",
                "POSTGRES_USER=sematest",
                POSTGRES,
            )
            for _ in range(30):
                result = subprocess.run(
                    [
                        "docker",
                        "exec",
                        name,
                        "docker",
                        "exec",
                        "rehearsal-pg",
                        "pg_isready",
                        "-U",
                        "sematest",
                    ],
                    stdout=log,
                    stderr=log,
                    timeout=10,
                )
                if result.returncode == 0:
                    break
                time.sleep(1)
            else:
                raise RuntimeError("private PostgreSQL did not start")
            inner(
                "sh",
                "-ec",
                (
                    "cd /repo/cmd/sema-app; "
                    "SEMA_TEST_PG='postgresql://sematest@127.0.0.1:25432/postgres?sslmode=disable' "
                    "SEMA_SHARED_HOST_REHEARSAL=1 SEMA_HARNESS_OUT=/evidence "
                    "/proof.test -test.v -test.timeout=4m "
                    "-test.run='^TestLinuxSharedHostSuccessiveAllocations$'"
                ),
                timeout=270,
            )
            run(["docker", "cp", name + ":/evidence/.", str(out)])
            code = 0
        except (subprocess.SubprocessError, RuntimeError) as exc:
            print(f"Rehearsal failed: {exc}", flush=True)
        finally:
            subprocess.run(
                ["docker", "logs", name],
                stdout=(out / "daemon.log").open("w"),
                stderr=subprocess.STDOUT,
                timeout=30,
            )
            clean = True
            for kind, target in [("container", name), ("volume", volume)]:
                result = subprocess.run(
                    ["docker", kind, "inspect", target], capture_output=True, text=True, timeout=15
                )
                if result.returncode == 0:
                    obj = json.loads(result.stdout)[0]
                    labels = (obj.get("Config", {}) if kind == "container" else obj).get(
                        "Labels", {}
                    )
                    if labels.get("sema.test-owner") != writer:
                        clean = False
                        continue
                    result = subprocess.run(
                        ["docker", kind, "rm"] + (["-f"] if kind == "container" else []) + [target],
                        stdout=log,
                        stderr=log,
                        timeout=60,
                    )
                    if result.returncode:
                        clean = False
                elif "no such" not in result.stderr.lower():
                    clean = False
                result = subprocess.run(
                    ["docker", kind, "inspect", target], capture_output=True, text=True, timeout=15
                )
                if result.returncode == 0 or "no such" not in result.stderr.lower():
                    clean = False
            if clean:
                subprocess.run(
                    [
                        "python3",
                        "tools/agent_harness.py",
                        "settle-local",
                        "--job",
                        job,
                        "--session",
                        writer,
                    ],
                    cwd=ROOT,
                    check=True,
                )
            else:
                code = 90
            (out / "exit-code").write_text(str(code) + "\n")
    print(f"Result {code}: {out}", flush=True)
    return code


if __name__ == "__main__":
    sys.exit(main())
