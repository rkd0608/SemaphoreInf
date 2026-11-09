"""Prove provider-style container entry locally, without cloud APIs, GPUs or Docker-in-Docker."""

import argparse
import hashlib
import json
import os
import secrets
import subprocess
import tempfile
from pathlib import Path
from uuid import uuid4

ROOT = Path(__file__).resolve().parents[2]


def run(*args, env=None, timeout=60):
    """Run a bounded local command; credentials are passed only via environment."""
    return subprocess.run(
        args, cwd=ROOT, env=env, capture_output=True, text=True, check=True, timeout=timeout
    ).stdout.strip()


def prove(output):
    """Build and exercise container entry inside a verified cached CPU image."""
    spec = json.loads((ROOT / "apps/examples/echo.json").read_text())
    spec["scaling"]["max_replicas"] = 1
    if spec["gpu"]["count"]:
        raise ValueError("local_entry_proof_is_cpu_only")
    run_id = uuid4().hex
    name = "sema-entry-" + run_id
    image = json.loads(run("docker", "image", "inspect", spec["image"]))[0]
    if spec["image"] not in image["RepoDigests"]:
        raise RuntimeError("cached_image_digest_not_verified")
    report = {
        "run_id": run_id,
        "scope": "actual_cpu_container_entry_not_gpu_or_provider_proof",
        "status": "fail",
        "image": spec["image"],
        "image_id": image["Id"],
        "architecture": image["Architecture"],
        "cloud_contacted": False,
        "gpu_used": False,
    }
    container = None
    entry = None
    with tempfile.TemporaryDirectory(prefix="sema-entry-") as temp:
        folder = Path(temp)
        spec_path = folder / "app.json"
        spec_path.write_text(json.dumps(spec))
        manifest = json.loads(
            run("go", "run", "./cmd/sema-app", "validate", "--spec", str(spec_path))
        )
        binary = folder / "sema-app"
        run(
            "go",
            "build",
            "-trimpath",
            "-o",
            str(binary),
            "./cmd/sema-app",
            env={
                **os.environ,
                "GOOS": "linux",
                "GOARCH": image["Architecture"],
                "CGO_ENABLED": "0",
            },
            timeout=180,
        )
        report.update(
            spec_sha256=manifest["spec_sha256"],
            binary_sha256=hashlib.sha256(binary.read_bytes()).hexdigest(),
        )
        env = {
            **os.environ,
            "SEMA_APP_CONTROL_TOKEN": secrets.token_hex(32),
            "SEMA_APP_SESSION_TOKEN": secrets.token_hex(32),
        }
        log = folder / "entry.log"
        try:
            # Record the intended unique name before creation; reconcile it on ambiguous failure.
            container = name
            container = run(
                "docker",
                "create",
                "--pull=never",
                "--name",
                name,
                "--label",
                "semaphore.replica=" + name,
                "--entrypoint",
                "sleep",
                spec["image"],
                "infinity",
            )
            report["container_id"] = container
            output.write_text(json.dumps(report, indent=2) + "\n")
            print(json.dumps({"run_id": run_id, "container_id": container}), flush=True)
            actual = json.loads(run("docker", "inspect", container))[0]
            if actual["Config"]["Image"] != spec["image"] or actual["Image"] != image["Id"]:
                raise RuntimeError("outer_container_image_mismatch")
            report["outer_image_verified"] = True
            receipt = folder / "receipt.json"
            receipt.write_text(
                json.dumps(
                    {
                        "run_id": run_id,
                        "container_id": container,
                        "image": spec["image"],
                        "spec_sha256": manifest["spec_sha256"],
                    }
                )
            )
            run("docker", "start", container)
            for source, target in (
                (binary, "sema-app"),
                (spec_path, "app.json"),
                (receipt, "receipt.json"),
                (ROOT / "infra/validation/app_entry_probe.py", "probe.py"),
            ):
                run("docker", "cp", str(source), container + ":/tmp/" + target)
            run("docker", "exec", container, "chmod", "755", "/tmp/sema-app")
            with log.open("w") as stream:
                entry = subprocess.Popen(
                    [
                        "docker",
                        "exec",
                        "--env",
                        "SEMA_APP_CONTROL_TOKEN",
                        "--env",
                        "SEMA_APP_SESSION_TOKEN",
                        container,
                        "sh",
                        "-c",
                        'echo $$ > /tmp/sema-entry.pid; exec "$@"',
                        "entry",
                        "/tmp/sema-app",
                        "contained-gateway",
                        "--spec",
                        "/tmp/app.json",
                        "--container-receipt",
                        "/tmp/receipt.json",
                        "--tenant",
                        "cpu-proof",
                        "--usage-log",
                        "/tmp/usage.jsonl",
                    ],
                    env=env,
                    stdout=stream,
                    stderr=stream,
                )
                result = json.loads(
                    run(
                        "docker",
                        "exec",
                        "--env",
                        "SEMA_APP_CONTROL_TOKEN",
                        "--env",
                        "SEMA_APP_SESSION_TOKEN",
                        container,
                        "python",
                        "/tmp/probe.py",
                        env=env,
                        timeout=100,
                    )
                )
                report["gateway"] = result
                run(
                    "docker",
                    "exec",
                    container,
                    "python",
                    "-c",
                    "import os,signal;from pathlib import Path;"
                    "pid=int(Path('/tmp/sema-entry.pid').read_text());"
                    "assert pid>1;os.kill(pid,signal.SIGTERM)",
                )
                report["entry_exit_code"] = entry.wait(timeout=45)
            if report["entry_exit_code"] != 0:
                raise RuntimeError("entry_shutdown_failed")
            report["outer_alive_after_entry_shutdown"] = (
                run("docker", "inspect", "--format", "{{.State.Running}}", container) == "true"
            )
            stopped = run(
                "docker",
                "exec",
                container,
                "python",
                "-c",
                "import socket;s=socket.socket();s.settimeout(1);"
                "print(s.connect_ex(('127.0.0.1',8765))!=0)",
            )
            if stopped != "True":
                raise RuntimeError("app_still_serving_after_entry_shutdown")
            report["app_stopped_before_outer_termination"] = True
            report["status"] = "pass"
        except Exception as exc:
            report.update(error_type=type(exc).__name__, error=str(exc))
            if isinstance(exc, subprocess.CalledProcessError):
                report["command_stderr_tail"] = exc.stderr[-4000:]
            if log.exists():
                report["entry_log_tail"] = log.read_text()[-4000:]
        finally:
            if container:
                try:
                    run("docker", "rm", "--force", container)
                    report["container_removed"] = not run(
                        "docker",
                        "ps",
                        "--all",
                        "--filter",
                        "name=^/" + name + "$",
                        "--format",
                        "{{.ID}}",
                    )
                    if not report["container_removed"]:
                        raise RuntimeError("outer_container_removal_unconfirmed")
                except Exception as exc:
                    report.update(
                        status="fail", cleanup_error=type(exc).__name__, container_removed=False
                    )
            if entry is not None:
                try:
                    entry.wait(timeout=15)
                except subprocess.TimeoutExpired:
                    entry.terminate()
                    entry.wait(timeout=5)
            output.write_text(json.dumps(report, indent=2) + "\n")
    return report


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--output", type=Path, required=True)
    args = parser.parse_args()
    result = prove(args.output)
    print(
        json.dumps(
            {
                key: result.get(key)
                for key in ("status", "container_removed", "cloud_contacted", "gpu_used")
            }
        )
    )
    raise SystemExit(0 if result["status"] == "pass" else 1)
