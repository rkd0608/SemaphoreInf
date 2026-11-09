"""Operator setup for a human's unaided CPU quickstart test; never deploys the app."""

import argparse
import fcntl
import json
import os
import secrets
import signal
import socket
import subprocess
import tempfile
import urllib.request
from pathlib import Path
from uuid import uuid4

from infra.validation import app_run
from infra.validation.s3_job import free_port, wait

ROOT = Path(__file__).resolve().parents[2]
# S3.1 observation: the test shell looked like any other prompt, so the tester could not tell
# whether they had left it; cleanup only starts when this exact shell exits.
SHELL_PROMPT = "[sema-onboarding] %~ %# "


def customer_env(env, bindir, apiport, gatewayport, key):
    """Customer shell environment: CLI on PATH, tenant settings, no operator secrets."""
    customer = {k: v for k, v in env.items() if not k.startswith("SEMA_")}
    customer.update(
        PATH=str(bindir) + os.pathsep + env.get("PATH", ""),
        SEMA_API_URL=f"http://127.0.0.1:{apiport}",
        SEMA_API_KEY=key,
        SEMA_GATEWAY_URL=f"ws://127.0.0.1:{gatewayport}",
        HISTFILE="/dev/null",
        PS1=SHELL_PROMPT,
    )
    return customer


def provision(binary, pg_bin, operator_check=False):
    """Provide isolated services and a customer shell; clean up on shell exit."""
    if os.geteuid() == 0:
        raise ValueError("run_as_the_local_desktop_user")
    binary = binary.resolve()
    # Access the existing local daemon, but never create/alter the user's Docker setup.
    subprocess.run(
        ["docker", "info", "--format", "{{.ServerVersion}}"],
        check=True,
        stdout=subprocess.DEVNULL,
        stderr=subprocess.DEVNULL,
        timeout=15,
    )
    identity = "s3-outsider-" + uuid4().hex[:12]
    registry = ROOT / "docs/context/CONTINUATION_STATE.json"
    owner = os.environ.get("CODEX_THREAD_ID", "s3-independent-tester")
    app_run.registry_update(registry, identity, "local-cpu-onboarding", owner, 7200)
    children, logs = [], []
    pg_started = False
    cleanup = True
    with tempfile.TemporaryDirectory(prefix="sema-outsider-") as temporary:
        base = Path(temporary)
        pgdata = base / "pg"
        pgport, apiport, gatewayport, appport = [free_port() for _ in range(4)]
        env = {k: v for k, v in os.environ.items() if not k.startswith(("MODAL_", "SEMA_"))}
        env.update(
            SEMA_APP_DSN=f"postgres://postgres@127.0.0.1:{pgport}/postgres?sslmode=disable",
            SEMA_APP_ADMIN_TOKEN=secrets.token_hex(32),
        )

        def record_local():
            with registry.open("r+") as file:
                fcntl.flock(file, fcntl.LOCK_EX)
                state = json.load(file)
                row = next(
                    row for row in state["active_resources"] if row.get("run_id") == identity
                )
                row.update(
                    local_process_groups=[child.pid for child in children],
                    postgres_data_dir=str(pgdata),
                    docker_agent_label=identity,
                    cleanup="Stop only these process groups; pg_ctl -D the recorded "
                    "data directory -m fast -w stop; remove only containers labelled "
                    "semaphore.agent=" + identity + "; verify none remain before resolving.",
                )
                file.seek(0)
                file.truncate()
                json.dump(state, file, indent=2)
                file.write("\n")
                file.flush()
                os.fsync(file.fileno())

        record_local()

        def pg(command, *args):
            return subprocess.check_output(
                [str(pg_bin / command), *args], text=True, stderr=subprocess.DEVNULL, timeout=75
            )

        def spawn(role, args):
            log = (base / (role + ".log")).open("w+")
            logs.append(log)
            child = subprocess.Popen(
                [str(binary), *args],
                cwd=ROOT,
                env=env,
                stdout=log,
                stderr=log,
                start_new_session=True,
            )
            children.append(child)
            record_local()
            return child

        def tenant():
            request = urllib.request.Request(
                f"http://127.0.0.1:{apiport}/v1/tenants",
                data=json.dumps({"tenant": identity}).encode(),
                headers={
                    "Authorization": "Bearer " + env["SEMA_APP_ADMIN_TOKEN"],
                    "Content-Type": "application/json",
                },
            )
            with urllib.request.urlopen(request, timeout=5) as response:
                return json.load(response)["data"]["key"]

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
            subprocess.run(
                [str(binary), "migrate"],
                cwd=ROOT,
                env=env,
                capture_output=True,
                check=True,
                timeout=30,
            )
            spawn("api", ["api", "--listen", f"127.0.0.1:{apiport}"])
            key = wait(tenant)
            agent = spawn(
                "agent", ["agent", "--id", identity, "--base-port", str(appport), "--slots", "1"]
            )
            gateway = spawn(
                "gateway",
                [
                    "durable-gateway",
                    "--id",
                    identity + "-gateway",
                    "--listen",
                    f"127.0.0.1:{gatewayport}",
                ],
            )

            def available():
                with socket.create_connection(("127.0.0.1", gatewayport), timeout=1):
                    return agent.poll() is None and gateway.poll() is None

            wait(available)
            bindir = base / "bin"
            bindir.mkdir()
            (bindir / "sema-app").symlink_to(binary)
            customer = customer_env(env, bindir, apiport, gatewayport, key)
            if operator_check:
                result = subprocess.run(
                    [str(binary), "app", "list"],
                    env=customer,
                    capture_output=True,
                    check=True,
                    timeout=15,
                )
                if json.loads(result.stdout)["data"]:
                    raise ValueError("operator_setup_must_not_deploy_apps")
                print("Operator setup PASS: isolated services and tenant CLI; no app deployed.")
            else:
                print("CPU onboarding environment ready. No app has been deployed.")
                print("Read docs/quickstart.md. CLI and tenant environment are already supplied.")
                print("SEMA_API_URL=" + customer["SEMA_API_URL"])
                print("SEMA_GATEWAY_URL=" + customer["SEMA_GATEWAY_URL"])
                print("Tenant key is in this shell's environment; it is not printed or saved.")
                print(
                    "You are now in the onboarding shell: its prompt starts with [sema-onboarding]."
                )
                print(
                    "When finished, type `exit` at that prompt (not in another tab) to stop and "
                    "remove this environment. Session limit: 2 hours."
                )
                subprocess.run(
                    ["/bin/zsh", "-f"], cwd=ROOT, env=customer, timeout=7200, check=False
                )
        finally:
            for child in reversed(children):
                if child.poll() is None:
                    os.killpg(child.pid, signal.SIGTERM)
                try:
                    child.wait(timeout=40)
                except subprocess.TimeoutExpired:
                    os.killpg(child.pid, signal.SIGKILL)
                    child.wait(timeout=5)
                    cleanup = False
                if child.returncode != 0:
                    cleanup = False
            # Only reap containers with this exact unique agent label, even after an agent failure.
            try:
                ids = subprocess.check_output(
                    [
                        "docker",
                        "ps",
                        "-aq",
                        "--no-trunc",
                        "--filter",
                        "label=semaphore.agent=" + identity,
                    ],
                    text=True,
                    timeout=15,
                ).split()
                for container in ids:
                    subprocess.run(
                        ["docker", "rm", "-f", container],
                        check=True,
                        capture_output=True,
                        timeout=30,
                    )
                remaining = subprocess.check_output(
                    ["docker", "ps", "-aq", "--filter", "label=semaphore.agent=" + identity],
                    text=True,
                    timeout=15,
                ).strip()
                cleanup = cleanup and not remaining
            except (subprocess.SubprocessError, OSError):
                cleanup = False
            if pg_started:
                try:
                    pg("pg_ctl", "-D", str(pgdata), "-m", "fast", "-w", "stop")
                except subprocess.SubprocessError:
                    cleanup = False
            for log in logs:
                log.close()
            if cleanup:
                app_run.registry_update(
                    registry, identity, "local-cpu-onboarding", owner, 7200, resolved=True
                )
                print("Owned CPU onboarding environment stopped and removed.")
            else:
                raise RuntimeError(
                    "onboarding_cleanup_uncertain_check_registered_resource:" + identity
                )


def main():
    """Provision operator prerequisites only, leaving every customer step to the tester."""
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--binary", type=Path, default=Path("/tmp/sema-s3-native"))
    parser.add_argument("--pg-bin", type=Path, default=Path("/opt/homebrew/opt/postgresql@17/bin"))
    parser.add_argument("--operator-check", action="store_true")
    args = parser.parse_args()
    provision(**vars(args))


if __name__ == "__main__":
    main()
