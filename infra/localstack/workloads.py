"""Workloads for the local stack (Plan 20).

Each drives the platform through the real CLI and fills the run's outcome, including the time
window the report measures.
"""

import json
import re
import subprocess
import threading
import time
from datetime import UTC, datetime

ECHO_TAG = "local-echo-tag"


class ProcessSampler(threading.Thread):
    """Samples platform processes and Docker containers every two seconds.

    Containers are sampled with docker stats: cAdvisor under Docker Desktop reports no
    container names. Worker app containers carry the semaphore.agent label.
    """

    def __init__(self, stack):
        """Prepare to sample the stack's processes and containers."""
        super().__init__(daemon=True)
        self.stack, self.samples, self.containers = stack, [], []
        self.stopped = threading.Event()

    def run(self):
        """Sample until stopped."""
        while not self.stopped.wait(2):
            self.sample_processes()
            self.sample_containers()

    def sample_processes(self):
        """Record CPU and resident memory of each running platform process."""
        pids = {str(p.pid): n for n, p in self.stack.processes.items() if p.poll() is None}
        if not pids:
            return
        out = subprocess.run(
            ["ps", "-o", "pid=,rss=,%cpu=", "-p", ",".join(pids)],
            capture_output=True,
            text=True,
            check=False,
        ).stdout
        at = time.time()
        for line in out.splitlines():
            pid, rss, cpu = line.split()
            self.samples.append(
                {"at": at, "process": pids[pid], "rss_kib": int(rss), "cpu_percent": float(cpu)}
            )

    def sample_containers(self):
        """Record CPU and memory of this run's containers and every worker app container."""
        ids = set()
        for label in (f"com.docker.compose.project={self.stack.project}", "semaphore.agent"):
            listed = subprocess.run(
                ["docker", "ps", "-q", "--filter", f"label={label}"],
                capture_output=True,
                text=True,
                check=False,
            ).stdout
            ids.update(listed.split())
        if not ids:
            return
        out = subprocess.run(
            ["docker", "stats", "--no-stream", "--format", "{{json .}}", *sorted(ids)],
            capture_output=True,
            text=True,
            check=False,
        ).stdout
        at = time.time()
        for line in out.splitlines():
            row = json.loads(line)
            used = row.get("MemUsage", "0B / 0B").split("/")[0].strip()
            self.containers.append(
                {
                    "at": at,
                    "name": row.get("Name", "?"),
                    "cpu_percent": float(row.get("CPUPerc", "0%").rstrip("%") or 0),
                    "mem_mib": mebibytes(used),
                }
            )


def mebibytes(text):
    """Convert a docker stats size such as 12.5MiB or 1.2GiB to MiB."""
    units = {
        "B": 1 / 2**20,
        "KiB": 1 / 1024,
        "kB": 1 / 1024,
        "MiB": 1,
        "MB": 1,
        "GiB": 1024,
        "GB": 1024,
    }
    for unit in sorted(units, key=len, reverse=True):
        if text.endswith(unit):
            return round(float(text[: -len(unit)]) * units[unit], 2)
    return 0.0


def sign_in_and_create_org(stack):
    """The tester signs in through Auth0 in a separate Chrome profile that trusts the test CA."""
    stack.log_step = time.time()
    print("\nSign in through Auth0 in the Chrome window that opens.\n", flush=True)
    subprocess.run(
        [str(stack.bin), "auth", "login", "--origin", stack.origin],
        cwd=stack.dir,
        env=stack.cli_env(),
        check=True,
        timeout=320,
    )
    return stack.api("org", "create", "--name", stack.run_id)["id"]


def publish_echo(stack, name):
    """Load the echo fixture image and publish it to the local registry."""
    from stack import ASSETS, PORTS

    loaded = subprocess.run(
        ["docker", "image", "load", "--input", str(ASSETS / "websocket.tar")],
        capture_output=True,
        text=True,
        check=True,
    ).stdout
    images = re.findall(r"^Loaded image: (.+)$", loaded, re.M)
    if len(images) != 1:
        raise RuntimeError(f"fixture archive loaded {images}")
    target = f"127.0.0.1:{PORTS['registry']}/local/{name}:{stack.run_id}"
    subprocess.run(["docker", "image", "tag", images[0], target], check=True)
    proof = stack.dir / f"{name}-image-proof.json"
    published = json.loads(
        stack.cli("image", "publish", "--tag", target, "--proof-out", str(proof))
    )
    return proof, published["image"]


def deploy(stack, org, name, warm, max_replicas, recycle=None):
    """Publish, upload, deploy, prepare and wait for the warm floor."""
    from stack import ASSETS

    proof, image = publish_echo(stack, name)
    spec = json.loads((ASSETS / "websocket-spec.json").read_text())
    spec.update(name=name, image=image)
    if recycle:
        spec["recycle"] = recycle
    spec["scaling"] = {"min_warm": warm, "max_replicas": max_replicas}
    spec_path = stack.dir / f"{name}-spec.json"
    spec_path.write_text(json.dumps(spec))
    uploaded = json.loads(
        stack.cli(
            "artifact",
            "upload",
            "--org",
            org,
            "--spec",
            str(spec_path),
            "--source",
            str(ASSETS / "bundle"),
        )
    )
    deployed_at = time.time()
    deployment = stack.api(
        "app",
        "deploy",
        "--org",
        org,
        "--spec",
        str(spec_path),
        "--image-proof",
        str(proof),
        "--artifact",
        uploaded["artifact_id"],
    )
    revision = deployment["active_revision_id"]
    stack.prepare(org, name, revision)
    status = wait_slots(stack, org, name, warm, timeout=600)
    return {
        "revision": revision,
        "deployed_at": deployed_at,
        "ready_at": time.time(),
        "deploy_to_ready_s": round(time.time() - deployed_at, 2),
        "status": status,
    }


def wait_slots(stack, org, app, slots, timeout):
    """Wait until the app has the available slots, failing on worker failures."""
    deadline = time.monotonic() + timeout
    while True:
        status = stack.api("app", "status", "--org", org, "--name", app)
        failures = status.get("runtime", {}).get("recent_failures") or []
        if failures:
            raise RuntimeError(f"{app} reported worker failures: {failures[:3]}")
        if status.get("available_slots", 0) >= slots:
            return status
        if time.monotonic() > deadline:
            raise TimeoutError(f"{app} did not reach {slots} available slots in {timeout}s")
        time.sleep(2)


def steady(stack, outcome, recycle=None):
    """Run short WebSocket sessions two at a time on one warm worker that must scale to two.

    Each worker recycles after every session.

    Fills outcome in place, so a failure part way still reports what ran.
    """
    from stack import log

    sampler = ProcessSampler(stack)
    sampler.start()
    outcome.update(status="running", steps={})
    try:
        org = sign_in_and_create_org(stack)
        app = "steady"
        log("deploying the echo app: one warm local worker, up to two")
        outcome["steps"]["deploy"] = deploy(
            stack, org, app, warm=1, max_replicas=2, recycle=recycle
        )
        log(f"first worker serving {outcome['steps']['deploy']['deploy_to_ready_s']}s after deploy")
        mint = stack.api(
            "org-key",
            "create",
            "--org",
            org,
            "--app",
            app,
            "--name",
            "steady-mint",
            "--scopes",
            "sessions:mint",
        )["token"]
        read = stack.api(
            "org-key",
            "create",
            "--org",
            org,
            "--app",
            app,
            "--name",
            "steady-usage",
            "--scopes",
            "usage:read",
        )["token"]
        workload = {
            "sessions": 30,
            "concurrency": 2,
            "session_seconds": 8,
            "dial_timeout_s": 60,
            "probe": {
                "cadence_ms": 250,
                "max_gap_ms": 1000,
                "media": [{"text": ECHO_TAG}],
                "first_media": {"text_contains": ECHO_TAG},
                "echo_timing": True,
            },
            "app": app,
            "org": org,
            "transport": "websocket",
            "gateway_url": f"wss://{stack.origin.removeprefix('https://')}/v1/apps/{app}/sessions",
        }
        workload_path, report_path = (
            stack.dir / "steady-workload.json",
            stack.dir / "steady-load.json",
        )
        workload_path.write_text(json.dumps(workload))
        start = datetime.now(UTC)
        outcome["window"] = {"start": start.isoformat()}
        log("running 30 sessions, two at a time")
        stack.cli(
            "load",
            "--workload",
            str(workload_path),
            "--out",
            str(report_path),
            "--settle",
            "45s",
            env=stack.cli_env(SEMA_API_KEY=read, SEMA_LOAD_SESSION_KEY=mint),
            timeout=1800,
        )
        end = datetime.now(UTC)
        outcome["window"]["end"] = end.isoformat()
        outcome["load_report"] = str(report_path)

        def stamp(moment):
            return moment.astimezone(UTC).isoformat(timespec="seconds").replace("+00:00", "Z")

        outcome["usage"] = stack.api(
            "app", "usage", "--org", org, "--name", app, "--from", stamp(start), "--to", stamp(end)
        )
        outcome["final_status"] = stack.api("app", "status", "--org", org, "--name", app)
        outcome["status"] = "complete"
    finally:
        sampler.stopped.set()
        sampler.join()
        outcome["process_samples"] = sampler.samples
        outcome["container_samples"] = sampler.containers


def steady_reuse(stack, outcome):
    """Run the steady workload with the app kept warm between sessions (ADR-089)."""
    outcome["recycle"] = "reuse"
    steady(stack, outcome, recycle="reuse")


WORKLOADS = {"steady": steady, "steady-reuse": steady_reuse}
