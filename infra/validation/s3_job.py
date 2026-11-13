"""Single-container S3 proof job; identical orchestration for local CPU rehearsal."""

import argparse
import asyncio
import json
import os
import secrets
import shutil
import signal
import socket
import subprocess
import tempfile
import time
import urllib.request
from pathlib import Path

from infra.validation import app_entry_probe, moshi_probe


def wait(check, seconds=60):
    """Bound polling without hiding a failed acceptance check."""
    end = time.monotonic() + seconds
    while True:
        try:
            value = check()
            if value:
                return value
        except (OSError, ValueError):
            pass
        if time.monotonic() >= end:
            raise TimeoutError("s3_check_deadline")
        time.sleep(0.2)


def free_port():
    """Select a loopback port for this isolated database/API."""
    with socket.socket() as sock:
        sock.bind(("127.0.0.1", 0))
        return sock.getsockname()[1]


def run(
    binary,
    spec_path,
    migrations,
    *,
    cpu,
    container_id,
    run_id,
    workdir,
    pg_bin,
    pilot_fixture=None,
    pilot_fixture_sha256=None,
):
    """Deploy through the API, verify sessions and usage, and settle owned resources."""
    if (pilot_fixture is None) != (pilot_fixture_sha256 is None):
        raise ValueError("s5_fixture_and_digest_required")
    if pilot_fixture is not None:
        from infra.validation import s5_moshi

        pilot_pcm = s5_moshi.read_fixture(pilot_fixture, pilot_fixture_sha256)
    spec = json.loads(spec_path.read_text())
    binary = str(binary.resolve())
    validation = json.loads(subprocess.check_output([binary, "validate", "--spec", str(spec_path)]))
    report = {
        "status": "fail",
        "run_id": run_id,
        "container_id": container_id,
        "cpu_only": cpu,
        "spec_sha256": validation["spec_sha256"],
        "sessions": [],
    }
    children = []
    logs = []
    pg_started = False
    with tempfile.TemporaryDirectory(prefix="sema-s3-") as temporary:
        base = Path(temporary)
        pgdata = base / "pg"
        pgport, apiport = free_port(), free_port()
        # PostgreSQL refuses root; sandbox images use the package's postgres account.
        prefix = ["runuser", "-u", "postgres", "--"] if os.geteuid() == 0 else []
        if prefix:
            shutil.chown(base, user="postgres", group="postgres")

        def pg(command, *args):
            return subprocess.check_output(
                [*prefix, str(pg_bin / command), *args], stderr=subprocess.DEVNULL, text=True
            )

        env = {k: v for k, v in os.environ.items() if not k.startswith(("MODAL_", "SEMA_"))}
        env.update(
            SEMA_APP_DSN=f"postgres://postgres@127.0.0.1:{pgport}/postgres?sslmode=disable",
            SEMA_APP_ADMIN_TOKEN=secrets.token_hex(32),
        )

        def spawn(role, args):
            log = (base / (role + ".log")).open("w+")
            logs.append(log)
            process = subprocess.Popen(
                [binary, *args],
                cwd=workdir,
                env=env,
                stdout=log,
                stderr=log,
                start_new_session=True,
            )
            children.append(process)

        def api(method, path, token, body=None):
            request = urllib.request.Request(
                f"http://127.0.0.1:{apiport}" + path,
                data=json.dumps(body).encode() if body is not None else None,
                headers={"Authorization": "Bearer " + token, "Content-Type": "application/json"},
                method=method,
            )
            with urllib.request.urlopen(request, timeout=5) as response:
                return json.load(response)["data"]

        def sql(query):
            return pg(
                "psql",
                "-h",
                "127.0.0.1",
                "-p",
                str(pgport),
                "-U",
                "postgres",
                "-d",
                "postgres",
                "-Atc",
                query,
            ).strip()

        def retire():
            api("DELETE", "/v1/apps/" + spec["name"], key)
            wait(lambda: sql("SELECT count(*) FROM app_replicas WHERE state <> 'removed'") == "0")
            if sql("SELECT count(*) FROM app_sessions WHERE state <> 'ended'") != "0":
                raise ValueError("open_sessions_after_retirement")
            try:
                with socket.create_connection(("127.0.0.1", spec["port"]), timeout=1):
                    raise ValueError("model_listener_survived_retirement")
            except OSError:
                pass
            report.update(retired=True, model_listener_stopped=True)

        try:
            pg("initdb", "-D", str(pgdata), "-U", "postgres", "-A", "trust", "--no-locale")
            pg(
                "pg_ctl",
                "-D",
                str(pgdata),
                "-l",
                str(base / "postgres.log"),
                "-o",
                f"-h 127.0.0.1 -p {pgport} -k {base}",
                "-w",
                "start",
            )
            pg_started = True
            report["stage"] = "migrate_deploy"
            subprocess.run(
                [binary, "migrate", "--migrations", ",".join(str(p.resolve()) for p in migrations)],
                env=env,
                check=True,
                capture_output=True,
                timeout=30,
            )
            spawn("api", ["api", "--listen", f"127.0.0.1:{apiport}"])
            key = wait(
                lambda: api(
                    "POST", "/v1/tenants", env["SEMA_APP_ADMIN_TOKEN"], {"tenant": "s3-proof"}
                )
            )["key"]
            deployed = api("PUT", "/v1/apps/" + spec["name"], key, {"spec": spec})
            if deployed["spec_sha256"] != validation["spec_sha256"]:
                raise ValueError("deployment_receipt_mismatch")
            receipt = base / "receipt.json"
            receipt.write_text(
                json.dumps(
                    {
                        "run_id": run_id,
                        "container_id": container_id,
                        "image": spec["image"],
                        "spec_sha256": validation["spec_sha256"],
                    }
                )
            )
            agent = ["agent", "--id", "s3-agent", "--container-receipt", str(receipt)]
            if not cpu:
                agent += ["--slot-gpus", "0", "--gpu-type", "H100"]
            spawn("agent", agent)
            gateway = ["durable-gateway", "--id", "s3-gateway", "--listen", "127.0.0.1:8080"]
            if pilot_fixture is not None:
                gateway += ["--queue-timeout", f"{s5_moshi.QUEUE_SECONDS}s"]
            spawn("gateway", gateway)

            def ready(generation):
                return (
                    sql(
                        "SELECT count(*) FROM app_replicas "
                        f"WHERE state='ready' AND generation={generation}"
                    )
                    == "1"
                )

            timeout = spec["health"]["startup_timeout_s"] + 90
            if pilot_fixture is not None:
                report.update(app=spec["name"], fixture_sha256=pilot_fixture_sha256)

                def run_session(*, saturation):
                    return asyncio.run(
                        s5_moshi.session(
                            "ws://127.0.0.1:8080" + deployed["session_path"],
                            {"Authorization": "Bearer " + key},
                            moshi_probe.SphnCodec(),
                            pilot_pcm,
                            saturation=saturation,
                        )
                    )

                try:
                    report["stage"] = "initial_model_readiness"
                    wait(lambda: ready(1), s5_moshi.STARTUP_SECONDS)
                    s5_moshi.run_rehearsal(
                        report,
                        run_session,
                        ready,
                        wait,
                        sql,
                        lambda: api("GET", "/v1/usage/sessions", key),
                    )
                finally:
                    try:
                        retire()
                    except Exception as exc:
                        report["retirement_error_type"] = type(exc).__name__
                if not report.get("retired"):
                    raise ValueError("s5_retirement_unconfirmed")
                report.update(
                    status="pass",
                    restart_after_each_session=True,
                    gpu_baseline_checked_by_agent=not cpu,
                )
                return report

            report["stage"] = "initial_model_readiness"
            wait(lambda: ready(1), timeout)
            for generation in (1, 2):
                report["stage"] = f"session_{generation}"
                if cpu:
                    # Standard-library client verifies exact text and binary payloads.
                    old = os.environ.get("SEMA_APP_SESSION_TOKEN")
                    os.environ["SEMA_APP_SESSION_TOKEN"] = key
                    try:
                        app_entry_probe.echo()
                    finally:
                        if old is None:
                            os.environ.pop("SEMA_APP_SESSION_TOKEN", None)
                        else:
                            os.environ["SEMA_APP_SESSION_TOKEN"] = old
                    session = {"status": "pass", "opaque_text_binary": True}
                else:
                    session = asyncio.run(
                        moshi_probe.duplex_session(
                            "ws://127.0.0.1:8080" + deployed["session_path"],
                            {"Authorization": "Bearer " + key},
                            moshi_probe.SphnCodec(),
                            seconds=20,
                        )
                    )
                    # Output text is model content, unnecessary in retained evidence.
                    session.pop("text", None)
                report["sessions"].append(session)
                if session["status"] != "pass":
                    raise ValueError("duplex_session_failed")
                report["stage"] = f"recycle_{generation}"
                wait(lambda generation=generation: ready(generation + 1), timeout)
                wait(
                    lambda generation=generation: (
                        sql("SELECT count(*) FROM app_usage") == str(generation)
                    )
                )
            report["usage"] = api("GET", "/v1/usage", key)
            if len(report["usage"]) != 1 or report["usage"][0]["sessions"] != 2:
                raise ValueError("usage_mismatch")
            report["session_generations"] = sql(
                "SELECT string_agg(generation::text, ',' ORDER BY generation) FROM app_sessions"
            )
            if report["session_generations"] != "1,2":
                raise ValueError("session_generation_mismatch")
            retire()
            report.update(
                status="pass",
                restart_after_each_session=True,
                gpu_baseline_checked_by_agent=not cpu,
            )
        except Exception as exc:
            report["error_type"] = type(exc).__name__
            if (
                pilot_fixture is not None
                and isinstance(exc, ValueError)
                and str(exc).startswith("s5_")
            ):
                report["failure"] = str(exc)
        finally:
            cleanup = True
            for child in reversed(children):
                if child.poll() is not None:
                    report["status"] = "fail"
                else:
                    os.killpg(child.pid, signal.SIGTERM)
                try:
                    child.wait(timeout=40)
                except subprocess.TimeoutExpired:
                    os.killpg(child.pid, signal.SIGKILL)
                    child.wait(timeout=5)
                    cleanup = False
                if child.returncode != 0:
                    cleanup = False
            if pg_started:
                try:
                    pg("pg_ctl", "-D", str(pgdata), "-m", "fast", "-w", "stop")
                except subprocess.CalledProcessError:
                    cleanup = False
            for log in logs:
                log.close()
            report["inner_cleanup_confirmed"] = cleanup
            if not cleanup:
                report["status"] = "fail"
    return report


def main():
    """Run inside the harness image, or locally without contacting Modal."""
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--binary", type=Path, required=True)
    parser.add_argument("--spec", type=Path, required=True)
    parser.add_argument("--migrations", type=Path, nargs="+", required=True)
    parser.add_argument("--pilot-fixture", type=Path)
    parser.add_argument("--pilot-fixture-sha256")
    parser.add_argument("--cpu", action="store_true")
    parser.add_argument("--container-id", required=True)
    parser.add_argument("--run-id", required=True)
    parser.add_argument("--workdir", type=Path, required=True)
    parser.add_argument("--pg-bin", type=Path, required=True)
    parser.add_argument("--output", type=Path, required=True)
    args = vars(parser.parse_args())
    output = args.pop("output")
    args["spec_path"] = args.pop("spec")
    report = run(**args)
    output.write_text(json.dumps(report, indent=2) + "\n")
    raise SystemExit(0 if report["status"] == "pass" else 1)


if __name__ == "__main__":
    main()
