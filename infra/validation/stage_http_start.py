"""Measure one deterministic HTTP response on stage. A cold probe can rent a CPU worker.

Supply non-sensitive fixture files. The report omits bodies, credentials and CLI diagnostics.
No deployment, teardown or retry. Use an isolated app to avoid concurrent demand.
"""

import argparse
import json
import os
import subprocess
import tempfile
import time
from pathlib import Path


def check_start(data, state):
    """Reject mixed startup states and unsupported profiles before sending traffic."""
    spec = data["spec_summary"]
    if spec["protocol"] != "http_stream" or spec["gpu"]["count"] != 0:
        raise ValueError("expected a CPU HTTP app")
    if data["active_revision_id"] != data["desired_revision_id"] or data["open_sessions"]:
        raise ValueError("revision changing or busy")
    if state == "cold":
        runtime = data["runtime"]
        if (
            data["available_slots"]
            or spec["min_warm"]
            or data["ready_replicas"]
            or data["starting_replicas"]
            or runtime["allocations"]
            or runtime["replicas"]
            or runtime["allocations_truncated"]
            or runtime["replicas_truncated"]
            or runtime["cleanup_pending_allocations"]
        ):
            raise ValueError("expected zero replicas and allocations")
    elif not data["available_slots"]:
        raise ValueError("expected a serving app")


def main():
    """Send one fixture and report times through its last expected byte."""
    parser = argparse.ArgumentParser(description=__doc__)
    for arg in ("cli", "org", "app", "path", "body", "expected", "content-type"):
        parser.add_argument("--" + arg, required=True)
    parser.add_argument("--state", choices=["cold", "serving"], required=True)
    args = parser.parse_args()
    cli = str(Path(args.cli).resolve(strict=True))
    body = Path(args.body).resolve(strict=True)
    expected = Path(args.expected).read_bytes()
    if not expected or not body.stat().st_size:
        parser.error("use nonempty POST and response fixtures")
    env = dict(os.environ, SEMA_API_URL="https://api.stage.semafore.app")
    env.pop("SEMA_GATEWAY_URL", None)
    with tempfile.TemporaryDirectory() as cwd:

        def status():
            result = subprocess.run(
                [cli, "app", "status", "--org", args.org, "--name", args.app, "--output", "json"],
                cwd=cwd,
                env=env,
                capture_output=True,
                timeout=20,
                check=True,
            )
            return json.loads(result.stdout)["data"]

        before = status()
        check_start(before, args.state)
        cmd = [
            cli,
            "connect",
            "--org",
            args.org,
            "--app",
            args.app,
            "--path",
            args.path,
            "--body",
            "@" + str(body),
            "--content-type",
            args.content_type,
            "--timeout",
            "5m",
        ]
        start = time.monotonic()
        with subprocess.Popen(
            cmd, cwd=cwd, env=env, stdout=subprocess.PIPE, stderr=subprocess.DEVNULL
        ) as proc:
            first = proc.stdout.read(1)
            first_s = time.monotonic() - start
            answer = first + proc.stdout.read(len(expected) - 1)
            elapsed = time.monotonic() - start
            extra = proc.stdout.read(1)
            proc.stdout.close()
            code = proc.wait()
        after = status()
    revision = before["active_revision_id"]
    allocations = after["runtime"]["allocations"]
    valid = (
        code == 0 and not extra and answer == expected and after["active_revision_id"] == revision
    )
    if args.state == "cold":
        valid = (
            valid
            and len(allocations) == 1
            and allocations[0]["revision_id"] == revision
            and not after["runtime"]["allocations_truncated"]
            and before["runtime"]["recent_failures"] == after["runtime"]["recent_failures"]
        )
    print(
        json.dumps(
            {
                "state": args.state,
                "revision": revision,
                "valid": valid,
                "exit_code": code,
                "first_byte_s": first_s if first else None,
                "response_s": elapsed,
                "allocations": allocations,
            }
        )
    )
    return 0 if valid else 1


if __name__ == "__main__":
    raise SystemExit(main())
