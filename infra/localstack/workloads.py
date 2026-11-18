"""Workloads for the local stack (Plan 20).

A suite signs in once and runs workloads in order. Each workload deploys its own echo app,
drives sessions through the real CLI, and writes its own report into a subdirectory of the
run. Its app is then suspended and its workers confirmed gone, so the next workload starts
from an empty fleet. A failed workload is recorded and the suite continues.
"""

import itertools
import json
import os
import re
import subprocess
import sys
import threading
import time
from datetime import UTC, datetime
from pathlib import Path

ECHO_TAG = "local-echo-tag"
SUITE = [
    "cold-start",
    "ramp",
    "burst",
    "churn",
    "long-sessions",
    "rollout",
    "tenants",
    "webrtc-steady",
    "webrtc-burst",
]


class ProcessSampler(threading.Thread):
    """Samples platform processes, Docker containers and PostgreSQL every two seconds.

    Containers are sampled with docker stats: cAdvisor under Docker Desktop reports no
    container names. Worker app containers carry the semaphore.agent label.
    """

    def __init__(self, stack):
        """Prepare to sample the stack's processes, containers and database."""
        super().__init__(daemon=True)
        self.stack, self.samples, self.containers, self.postgres = stack, [], [], []
        self.stopped = threading.Event()

    def run(self):
        """Sample until stopped."""
        while not self.stopped.wait(2):
            self.sample_processes()
            self.sample_containers()
            self.sample_postgres()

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

    def sample_postgres(self):
        """Record the platform's database connections, active queries and lock waits."""
        query = (
            "SELECT count(*), count(*) FILTER (WHERE state='active'), "
            "count(*) FILTER (WHERE wait_event_type='Lock') "
            "FROM pg_stat_activity WHERE datname='sema'"
        )
        result = subprocess.run(
            [
                "docker",
                "exec",
                f"{self.stack.project}-postgres-1",
                "psql",
                "-U",
                "sema",
                "-d",
                "sema",
                "-At",
                "-F",
                ",",
                "-c",
                query,
            ],
            capture_output=True,
            text=True,
            check=False,
        )
        parts = result.stdout.strip().split(",")
        if result.returncode == 0 and len(parts) == 3:
            total, active, waiting = (int(p) for p in parts)
            self.postgres.append(
                {"at": time.time(), "connections": total, "active": active, "lock_waits": waiting}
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


def utc_stamp(moment):
    """Format a time as the CLI's RFC 3339 UTC form ending in Z."""
    return moment.astimezone(UTC).isoformat(timespec="seconds").replace("+00:00", "Z")


class Suite:
    """One signed-in tester and organization shared by every workload in a run."""

    def __init__(self, stack):
        """Prepare a suite for the stack; sign-in happens on first use."""
        self.stack, self.org, self.images = stack, None, {}

    def organization(self):
        """Sign in through Auth0 once, in a Chrome profile trusting the test CA."""
        if self.org is None:
            print("\nSign in through Auth0 in the Chrome window that opens.\n", flush=True)
            subprocess.run(
                [str(self.stack.bin), "auth", "login", "--origin", self.stack.origin],
                cwd=self.stack.dir,
                env=self.stack.cli_env(),
                check=True,
                timeout=320,
            )
            self.org = self.stack.api("org", "create", "--name", self.stack.run_id)["id"]
        return self.org

    def extra_organization(self, label):
        """Create another organization for the signed-in tester (a second tenant)."""
        self.organization()
        return self.stack.api("org", "create", "--name", f"{self.stack.run_id}-{label}")["id"]

    def publish(self, kind="websocket"):
        """Publish a fixture image once per kind; every workload's app of that kind reuses it."""
        if kind not in self.images:
            from stack import ASSETS, PORTS

            loaded = subprocess.run(
                ["docker", "image", "load", "--input", str(ASSETS / f"{kind}.tar")],
                capture_output=True,
                text=True,
                check=True,
            ).stdout
            images = re.findall(r"^Loaded image: (.+)$", loaded, re.M)
            if len(images) != 1:
                raise RuntimeError(f"fixture archive loaded {images}")
            target = f"127.0.0.1:{PORTS['registry']}/local/{kind}:{self.stack.run_id}"
            subprocess.run(["docker", "image", "tag", images[0], target], check=True)
            proof = self.stack.dir / f"{kind}-image-proof.json"
            published = json.loads(
                self.stack.cli("image", "publish", "--tag", target, "--proof-out", str(proof))
            )
            self.images[kind] = (proof, published["image"])
        return self.images[kind]


class Run:
    """One workload's app, keys, load runs and timing window."""

    def __init__(self, suite, name, outcome, *, org=None, app=None):
        """Bind the workload to the suite, an organization and its output directory."""
        self.suite, self.stack, self.name, self.outcome = suite, suite.stack, name, outcome
        self.dir = self.stack.dir / name
        self.dir.mkdir(exist_ok=True)
        self.app = app or re.sub(r"[^a-z0-9]", "", name)[:20] or "app"
        self.keys, self._org = {}, org
        self.kind = "websocket"

    @property
    def org(self):
        """The run's organization: the suite's own unless another was given."""
        return self._org or self.suite.organization()

    def spec(
        self,
        *,
        warm,
        max_replicas,
        sessions_per_replica=1,
        max_duration_s=None,
        env=(),
        startup_timeout_s=None,
    ):
        """Write an echo app spec for this run and return its path."""
        from stack import ASSETS

        _, image = self.suite.publish(self.kind)
        spec = json.loads((ASSETS / f"{self.kind}-spec.json").read_text())
        spec.update(name=self.app, image=image, recycle="reuse")
        spec["sessions_per_replica"] = sessions_per_replica
        spec["scaling"] = {"min_warm": warm, "max_replicas": max_replicas}
        spec["env"] = [*spec.get("env", []), *env]
        if max_duration_s:
            spec["session"]["max_duration_s"] = max_duration_s
        if startup_timeout_s:
            spec["health"]["startup_timeout_s"] = startup_timeout_s
        suffix = "-".join(e.split("=", 1)[1] for e in env) if env else ""
        spec_path = self.dir / (f"spec-{suffix}.json" if suffix else "spec.json")
        spec_path.write_text(json.dumps(spec))
        return spec_path

    def deploy(
        self,
        *,
        warm,
        max_replicas,
        sessions_per_replica=1,
        max_duration_s=None,
        startup_timeout_s=None,
        wait=True,
    ):
        """Publish, upload, deploy, prepare and, unless told not to, wait for the warm floor."""
        from stack import ASSETS

        org = self.org
        proof, _ = self.suite.publish(self.kind)
        spec_path = self.spec(
            warm=warm,
            max_replicas=max_replicas,
            sessions_per_replica=sessions_per_replica,
            max_duration_s=max_duration_s,
            startup_timeout_s=startup_timeout_s,
        )
        uploaded = json.loads(
            self.stack.cli(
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
        deployment = self.stack.api(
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
        self.stack.prepare(org, self.app, revision)
        if wait:
            self.wait_slots(warm * sessions_per_replica, timeout=600)
        self.outcome["steps"]["deploy"] = {
            "revision": revision,
            "artifact_id": uploaded["artifact_id"],
            "deploy_to_ready_s": round(time.time() - deployed_at, 2),
        }
        for scope in ("sessions:mint", "usage:read"):
            self.keys[scope] = self.stack.api(
                "org-key",
                "create",
                "--org",
                org,
                "--app",
                self.app,
                "--name",
                f"{self.app}-{scope.split(':')[0]}",
                "--scopes",
                scope,
            )["token"]

    def status(self):
        """Return the app's runtime status."""
        return self.stack.api("app", "status", "--org", self.org, "--name", self.app)

    def wait_slots(self, slots, timeout):
        """Wait until the app has the available slots, failing on worker failures."""
        deadline = time.monotonic() + timeout
        while True:
            status = self.status()
            runtime = status.get("runtime") or {}
            # Failures of earlier revisions are history; only the serving revision's matter.
            active = status.get("active_revision_id")
            failures = [
                f for f in runtime.get("recent_failures") or [] if f.get("revision") == active
            ]
            if failures:
                raise RuntimeError(f"{self.app} reported worker failures: {failures[:3]}")
            blocked = runtime.get("placement_blocked")
            if blocked:
                raise RuntimeError(f"{self.app} cannot be placed: {blocked['reason']}")
            if status.get("available_slots", 0) >= slots:
                return status
            if time.monotonic() > deadline:
                raise TimeoutError(f"{self.app} did not reach {slots} slots in {timeout}s")
            time.sleep(2)

    def allocations(self):
        """Return the app's live worker allocations."""
        return (self.status().get("runtime") or {}).get("allocations") or []

    def load(
        self,
        label,
        *,
        sessions,
        concurrency,
        session_seconds,
        dial_timeout_s,
        report_unclean=False,
        **extra,
    ):
        """Run one load phase through the gateway and return its client report path.

        With report_unclean, a usage reconciliation the load generator flags is recorded rather
        than raised, so a fault workload reports its billing effect with its other checks.
        """
        from stack import log

        if self.kind == "webrtc":
            # The media fixture switches its video between red and blue on data-channel
            # commands; the browser decodes frames and reports the color changes.
            probe = {
                "cadence_ms": 1000,
                "max_gap_ms": 2000,
                "media": [{"text": "red"}, {"text": "blue"}],
            }
            gateway = self.stack.origin
        else:
            probe = {
                "cadence_ms": 250,
                "max_gap_ms": 1000,
                "media": [{"text": ECHO_TAG}],
                "first_media": {"text_contains": ECHO_TAG},
                "echo_timing": True,
            }
            gateway = (
                f"wss://{self.stack.origin.removeprefix('https://')}/v1/apps/{self.app}/sessions"
            )
        workload = {
            "sessions": sessions,
            "concurrency": concurrency,
            "session_seconds": session_seconds,
            "dial_timeout_s": dial_timeout_s,
            "probe": probe,
            "app": self.app,
            "org": self.org,
            "transport": self.kind,
            "gateway_url": gateway,
            **extra,
        }
        workload_path, report_path = self.dir / f"{label}-workload.json", self.dir / f"{label}.json"
        workload_path.write_text(json.dumps(workload))
        log(f"{self.name}: {sessions} sessions, {concurrency} at a time ({label})")
        browser = ["--browser", str(self.stack.load_browser())] if self.kind == "webrtc" else []
        try:
            self.stack.cli(
                "load",
                "--workload",
                str(workload_path),
                "--out",
                str(report_path),
                "--settle",
                "45s",
                *browser,
                env=self.stack.cli_env(
                    SEMA_API_KEY=self.keys["usage:read"],
                    SEMA_LOAD_SESSION_KEY=self.keys["sessions:mint"],
                ),
                timeout=3600,
            )
        except RuntimeError as error:
            if not (
                report_unclean and "usage reconciliation" in str(error) and report_path.exists()
            ):
                raise
            self.outcome.setdefault("load_errors", []).append(str(error)[-300:])
        self.outcome.setdefault("load_reports", []).append(str(report_path))
        self.outcome.setdefault("load_labels", []).append(label)
        return report_path

    def begin(self):
        """Start the measured window."""
        self.outcome["window"] = {"start": datetime.now(UTC).isoformat()}

    def end(self):
        """Close the measured window and record usage over it, when the run has an app."""
        end = datetime.now(UTC)
        self.outcome["window"]["end"] = end.isoformat()
        if "deploy" not in self.outcome.get("steps", {}):
            return
        start = datetime.fromisoformat(self.outcome["window"]["start"])
        self.outcome["usage"] = self.stack.api(
            "app",
            "usage",
            "--org",
            self.org,
            "--name",
            self.app,
            "--from",
            utc_stamp(start),
            "--to",
            utc_stamp(end),
        )

    def release(self):
        """Suspend the app and wait until its workers are gone."""
        if self.suite.org is None or "deploy" not in self.outcome.get("steps", {}):
            return
        self.stack.api("app", "suspend", "--org", self.org, "--name", self.app)
        started, deadline = time.monotonic(), time.monotonic() + 300
        while self.allocations():
            if time.monotonic() > deadline:
                raise TimeoutError(f"{self.app} workers still live 300 s after suspend")
            time.sleep(2)
        self.outcome["steps"]["suspend_to_released_s"] = round(time.monotonic() - started, 1)


# -- workloads ------------------------------------------------------------------------------


def steady(run):
    """Run 30 short sessions two at a time on one warm worker that must scale to two."""
    run.deploy(warm=1, max_replicas=2)
    run.begin()
    run.load("load", sessions=30, concurrency=2, session_seconds=8, dial_timeout_s=60)
    run.end()


def cold_start(run):
    """From zero workers, time one session's wait for a worker to launch, enroll and start."""
    run.deploy(warm=0, max_replicas=1)
    run.begin()
    run.load("load", sessions=1, concurrency=1, session_seconds=5, dial_timeout_s=300)
    run.end()
    allocations = run.allocations()
    if allocations:
        run.outcome["worker"] = run.stack.operator(
            "GET", f"/v1/worker-enrollment/{allocations[0]['allocation_id']}/status"
        )


def ramp(run):
    """Random arrivals averaging about four concurrent sessions, against a cap of four."""
    run.deploy(warm=1, max_replicas=4)
    run.begin()
    run.load(
        "load",
        sessions=24,
        concurrency=16,
        session_seconds=10,
        dial_timeout_s=180,
        arrival_interval_ms=2500,
        profile={"seed": 20, "arrival": "poisson"},
    )
    run.end()


def burst(run):
    """Twelve sessions at once against one warm worker and a cap of four, then scale-down."""
    run.deploy(warm=1, max_replicas=4)
    run.begin()
    run.load(
        "load",
        sessions=12,
        concurrency=12,
        session_seconds=10,
        dial_timeout_s=180,
        arrival_interval_ms=1000,
        profile={"seed": 12, "arrival": "burst", "burst_size": 12},
    )
    run.end()
    peak = len(run.allocations())
    started, deadline = time.monotonic(), time.monotonic() + 600
    while len(run.allocations()) > 1 and time.monotonic() < deadline:
        time.sleep(5)
    remaining = len(run.allocations())
    run.outcome["steps"]["scale_down"] = {
        "workers_after_load": peak,
        "workers_after_wait": remaining,
        "seconds_to_warm_floor": round(time.monotonic() - started, 1) if remaining <= 1 else None,
    }


def churn(run):
    """Two hundred one-second sessions, eight at a time, on two workers of four slots."""
    run.deploy(warm=2, max_replicas=2, sessions_per_replica=4)
    run.begin()
    run.load("load", sessions=200, concurrency=8, session_seconds=1, dial_timeout_s=60)
    run.end()


def long_sessions(run):
    """Eight three-minute sessions held together on two workers of four slots."""
    run.deploy(warm=2, max_replicas=2, sessions_per_replica=4, max_duration_s=600)
    run.begin()
    run.load("load", sessions=8, concurrency=8, session_seconds=180, dial_timeout_s=60)
    run.end()


class Background(threading.Thread):
    """Runs one load phase alongside platform actions and keeps its error."""

    def __init__(self, action):
        """Prepare to run action in the background."""
        super().__init__(daemon=True)
        self.action, self.error = action, None

    def run(self):
        """Run the action, recording any failure."""
        try:
            self.action()
        except Exception as error:
            self.error = error

    def finish(self):
        """Wait for the action and raise its failure, if any."""
        self.join()
        if self.error is not None:
            raise self.error


def promote(run, operation, timeout=300):
    """Promote a staged candidate as soon as it is ready; return seconds waited."""
    started, deadline = time.monotonic(), time.monotonic() + timeout
    while True:
        try:
            run.stack.api(
                "deployment",
                "promote",
                "--org",
                run.org,
                "--app",
                run.app,
                "--operation",
                operation,
            )
            return round(time.monotonic() - started, 2)
        except RuntimeError as error:
            if time.monotonic() > deadline:
                raise TimeoutError(f"candidate {operation} not promotable in {timeout}s") from error
            status = run.stack.api(
                "deployment", "status", "--org", run.org, "--app", run.app, "--operation", operation
            )
            if status.get("startup_failure"):
                raise RuntimeError(
                    f"candidate failed to start: {status['startup_failure']}"
                ) from error
            time.sleep(1)


def sessions_by_revision(usage):
    """Count the window's sessions by the revision that served them."""
    counts = {}
    for row in (usage or {}).get("sessions", []):
        counts[row.get("revision_id", "")] = counts.get(row.get("revision_id", ""), 0) + 1
    return counts


def rollout(run):
    """Stage, promote and roll back a revision while sessions keep arriving."""
    run.deploy(warm=1, max_replicas=2)
    steps = run.outcome["steps"]
    original = steps["deploy"]["revision"]
    proof, _ = run.suite.publish()
    run.begin()
    loader = Background(
        lambda: run.load("load", sessions=40, concurrency=2, session_seconds=6, dial_timeout_s=180)
    )
    loader.start()
    time.sleep(20)
    staged_at = time.monotonic()
    staged = run.stack.api(
        "deployment",
        "stage",
        "--org",
        run.org,
        "--spec",
        str(run.spec(warm=1, max_replicas=2, env=("ROLLOUT=v2",))),
        "--image-proof",
        str(proof),
        "--artifact",
        steps["deploy"]["artifact_id"],
        "--idempotency-key",
        f"{run.stack.run_id}-{run.app}-v2",
    )
    run.stack.prepare(run.org, run.app, staged["revision_id"])
    waited = promote(run, staged["id"])
    steps["promote"] = {
        "revision": staged["revision_id"],
        "stage_to_promoted_s": round(time.monotonic() - staged_at, 2),
        "promote_wait_s": waited,
    }
    time.sleep(20)
    rolled_at = time.monotonic()
    back = run.stack.api(
        "deployment",
        "rollback",
        "--org",
        run.org,
        "--app",
        run.app,
        "--revision",
        original,
        "--idempotency-key",
        f"{run.stack.run_id}-{run.app}-rollback",
    )
    run.stack.prepare(run.org, run.app, back["revision_id"])
    waited = promote(run, back["id"])
    steps["rollback"] = {
        "revision": back["revision_id"],
        "stage_to_promoted_s": round(time.monotonic() - rolled_at, 2),
        "promote_wait_s": waited,
    }
    loader.finish()
    run.end()
    run.outcome["sessions_by_revision"] = sessions_by_revision(run.outcome.get("usage"))


def tenants(run):
    """Measure tenant B's sessions alone, then while tenant A bursts on the same cluster."""
    from stack import log

    second = {"steps": {}}
    run.outcome["tenant_b"] = second
    b = Run(run.suite, run.name, second, org=run.suite.extra_organization("b"), app="tenantb")
    try:
        run.deploy(warm=1, max_replicas=4)
        b.deploy(warm=1, max_replicas=2)
        steady_b = {"sessions": 15, "concurrency": 1, "session_seconds": 4, "dial_timeout_s": 180}
        run.begin()
        log("tenant B alone")
        b.load("b-alone", **steady_b)
        burst_a = Background(
            lambda: run.load(
                "a-burst",
                sessions=16,
                concurrency=16,
                session_seconds=8,
                dial_timeout_s=240,
                arrival_interval_ms=1000,
                profile={"seed": 16, "arrival": "burst", "burst_size": 16},
            )
        )
        burst_a.start()
        time.sleep(2)
        log("tenant B while tenant A bursts")
        b.load("b-during-a-burst", **steady_b)
        burst_a.finish()
        run.end()
        run.outcome["peak_workers_a"] = len(run.allocations())
        for key in ("load_reports", "load_labels"):
            run.outcome.setdefault(key, []).extend(second.get(key, []))
    finally:
        b.release()


def webrtc_steady(run):
    """Browser WebRTC sessions through the TURN relay: 12 sessions, two at a time."""
    run.kind = "webrtc"
    run.deploy(warm=1, max_replicas=2)
    run.begin()
    run.load("load", sessions=12, concurrency=2, session_seconds=10, dial_timeout_s=120)
    run.end()


def webrtc_burst(run):
    """Six browser WebRTC sessions at once against one warm worker and a cap of three."""
    run.kind = "webrtc"
    run.deploy(warm=1, max_replicas=3)
    run.begin()
    run.load(
        "load",
        sessions=6,
        concurrency=6,
        session_seconds=10,
        dial_timeout_s=180,
        arrival_interval_ms=1000,
        profile={"seed": 6, "arrival": "burst", "burst_size": 6},
    )
    run.end()


def console(run):
    """Serve the web console on the API's origin, check it, and open it for sign-in.

    Seeds an app with settled sessions, checks same-origin serving and security headers, runs
    the console's live API contract tests with organization service keys, then opens the
    console in the test Chrome profile and waits for the tester (Plan 19, CONSOLE-02).
    """
    import ssl
    import urllib.request

    from stack import ROOT, log

    run.deploy(warm=1, max_replicas=1)
    run.begin()
    run.load("load", sessions=10, concurrency=1, session_seconds=3, dial_timeout_s=60)
    run.end()
    context = ssl.create_default_context(cafile=str(run.stack.tls / "ca.pem"))

    def fetch(path):
        request = urllib.request.Request(run.stack.origin + path)
        try:
            with urllib.request.urlopen(request, timeout=10, context=context) as response:
                return response.status, dict(response.headers), response.read(400)
        except urllib.error.HTTPError as error:
            return error.code, dict(error.headers), error.read(400)

    checks = {}
    status, headers, body = fetch("/")
    checks["root"] = {
        "status": status,
        "html": b"Semaphore Console" in body,
        "csp": headers.get("Content-Security-Policy", ""),
        "frame_options": headers.get("X-Frame-Options", ""),
    }
    status, _, body = fetch(f"/orgs/{run.org}/apps/{run.app}")
    checks["client_route"] = {"status": status, "entry_page": b"Semaphore Console" in body}
    status, headers, _ = fetch("/v1/auth/session")
    checks["api_without_session"] = {"status": status, "type": headers.get("Content-Type", "")}
    run.outcome["checks"] = checks

    def key(org, name, scopes):
        return run.stack.api("org-key", "create", "--org", org, "--name", name, "--scopes", scopes)[
            "token"
        ]

    # Organization-wide keys cannot carry the app-bound session scopes.
    every = "apps:read,logs:read,usage:read,deploy:write,secrets:bind"
    outsider_org = run.suite.extra_organization("outsider")
    env = {
        **{k: v for k, v in os.environ.items() if not k.startswith(("SEMA_", "AWS_"))},
        "SEMA_LIVE_API_URL": run.stack.origin,
        "SEMA_LIVE_ORG": run.org,
        "SEMA_LIVE_APP": run.app,
        "SEMA_LIVE_TOKEN": key(run.org, "console-all", every),
        "SEMA_LIVE_VIEWER_TOKEN": key(run.org, "console-viewer", "apps:read,logs:read,usage:read"),
        "SEMA_LIVE_OUTSIDER_TOKEN": key(outsider_org, "console-outsider", every),
        "NODE_EXTRA_CA_CERTS": str(run.stack.tls / "ca.pem"),
    }
    log("console: live API contract tests")
    result = subprocess.run(
        [
            "npx",
            "vitest",
            "run",
            "dev/live-contract.test.ts",
            "--reporter=json",
            f"--outputFile={run.dir / 'live-contract.json'}",
        ],
        cwd=ROOT / "console",
        env=env,
        capture_output=True,
        text=True,
        timeout=600,
        check=False,
    )
    summary = json.loads((run.dir / "live-contract.json").read_text())
    run.outcome["live_contract"] = {
        "passed": summary.get("numPassedTests"),
        "failed": summary.get("numFailedTests"),
        "skipped": summary.get("numPendingTests"),
        "failures": [
            {"name": t["fullName"], "message": (t.get("failureMessages") or [""])[0][:300]}
            for f in summary.get("testResults", [])
            for t in f.get("assertionResults", [])
            if t.get("status") == "failed"
        ],
        "exit": result.returncode,
    }
    # Chrome's own diagnostics go to a log, so the prompt below stays visible.
    with (run.dir / "chrome.log").open("ab") as chrome_log:
        subprocess.Popen(
            [str(run.stack.cli_env()["BROWSER"]), run.stack.origin + "/"],
            stdout=chrome_log,
            stderr=subprocess.STDOUT,
        )
    print(
        "\nThe console is open in the test Chrome profile. Sign in, browse the pages, then"
        "\npress Enter here to finish (or wait 15 minutes).\n",
        flush=True,
    )
    import select

    started = time.monotonic()
    ready, _, _ = select.select([sys.stdin], [], [], 900)
    if ready:
        sys.stdin.readline()
    run.outcome["manual_review_s"] = round(time.monotonic() - started, 1)


class Journey:
    """Named checks of one organization journey; a failed step is recorded, not raised."""

    def __init__(self, run):
        """Record checks into the run's outcome."""
        self.run, self.checks = run, {}
        run.outcome["checks"] = self.checks

    def check(self, name, action, *, refused=False):
        """Run action; record whether it succeeded or, when refused is set, was refused."""
        from stack import log

        try:
            result = action()
            ok, detail = not refused, None
        except Exception as error:
            result, ok = None, refused
            detail = str(error)[-240:]
        self.checks[name] = {"pass": ok, "expected": "refused" if refused else "allowed"}
        if detail:
            self.checks[name]["detail"] = detail
        log(f"  {'PASS' if ok else 'FAIL'} {name}")
        return result

    def expect(self, name, condition, detail=None):
        """Record a plain condition."""
        from stack import log

        self.checks[name] = {"pass": bool(condition), "expected": "true"}
        if detail is not None:
            self.checks[name]["detail"] = detail
        log(f"  {'PASS' if condition else 'FAIL'} {name}")


def second_person(stack):
    """Sign in the second test user in their own CLI profile and Chrome profile."""
    email = (
        os.environ.get("SEMA_LOCAL_SECOND_EMAIL")
        or input("Second Auth0 test user's verified email: ").strip()
    )
    if not email:
        raise RuntimeError("the team journey needs a second Auth0 test user")
    env = stack.cli_env(profile="second")
    print("\nA second Chrome window opens. Sign in there as the SECOND test user.\n", flush=True)
    subprocess.run(
        [str(stack.bin), "auth", "login", "--origin", stack.origin],
        cwd=stack.dir,
        env=env,
        check=True,
        timeout=320,
    )
    return email, env


def team(run):
    """Invitations, roles, ownership transfer, removal, keys, quotas, audit and archive.

    Two people: the signed-in tester (owner) and a second Auth0 test user. Every step runs
    through the real CLI as the right person and records whether it was allowed or refused.
    """
    stack, j = run.stack, Journey(run)
    org = run.org
    run.deploy(warm=1, max_replicas=1)
    run.begin()
    email, b = second_person(stack)
    who = j.check(
        "second person signs in",
        lambda: json.loads(stack.cli("whoami", "--output", "json", env=b)),
    )
    run.outcome["second_subject"] = (who or {}).get("subject")

    # Invitation and roles.
    invite = j.check(
        "owner invites the second person as viewer",
        lambda: stack.api("invite", "create", "--org", org, "--email", email, "--role", "viewer"),
    )
    j.check(
        "second person cannot read the organization before joining",
        lambda: stack.api("app", "status", "--org", org, "--name", run.app, env=b),
        refused=True,
    )
    if invite:
        j.check(
            "second person redeems the invitation",
            lambda: stack.api(
                "invite", "redeem", "--org", org, env={**b, "SEMA_INVITE_TOKEN": invite["token"]}
            ),
        )
        j.check(
            "the invitation cannot be redeemed twice",
            lambda: stack.api(
                "invite", "redeem", "--org", org, env={**b, "SEMA_INVITE_TOKEN": invite["token"]}
            ),
            refused=True,
        )
    members = (
        j.check("owner lists members", lambda: stack.api("org", "members", "--org", org)) or []
    )
    if isinstance(members, dict):
        members = next((v for v in members.values() if isinstance(v, list)), [])
    rows = members
    second = next((m for m in rows if m.get("email") == email), {})
    subject = second.get("subject", "")
    j.expect("the second person is a viewer", second.get("role") == "viewer", second.get("role"))
    j.check(
        "viewer reads the app",
        lambda: stack.api("app", "status", "--org", org, "--name", run.app, env=b),
    )
    j.check(
        "viewer cannot create a key",
        lambda: stack.api(
            "org-key",
            "create",
            "--org",
            org,
            "--name",
            "viewer-key",
            "--scopes",
            "apps:read",
            env=b,
        ),
        refused=True,
    )
    j.check(
        "viewer cannot suspend the app",
        lambda: stack.api("app", "suspend", "--org", org, "--name", run.app, env=b),
        refused=True,
    )
    j.check(
        "owner makes the second person an admin",
        lambda: stack.api(
            "org", "member-role", "--org", org, "--subject", subject, "--role", "admin"
        ),
    )
    j.check(
        "admin creates a key",
        lambda: stack.api(
            "org-key", "create", "--org", org, "--name", "admin-key", "--scopes", "apps:read", env=b
        ),
    )
    j.check(
        "admin cannot transfer ownership",
        lambda: stack.api("org", "transfer-ownership", "--org", org, "--subject", subject, env=b),
        refused=True,
    )

    # Ownership transfer and back, then removal.
    j.check(
        "owner transfers ownership to the second person",
        lambda: stack.api("org", "transfer-ownership", "--org", org, "--subject", subject),
    )
    mine = json.loads(stack.cli("whoami", "--output", "json"))
    j.check(
        "new owner transfers it back",
        lambda: stack.api(
            "org", "transfer-ownership", "--org", org, "--subject", mine["subject"], env=b
        ),
    )
    j.check(
        "owner removes the second person",
        lambda: stack.api("org", "member-remove", "--org", org, "--subject", subject),
    )
    j.check(
        "removed person can no longer read the app",
        lambda: stack.api("app", "status", "--org", org, "--name", run.app, env=b),
        refused=True,
    )

    # Service keys: use, then revoke.
    key = j.check(
        "owner creates a read-only key",
        lambda: stack.api(
            "org-key", "create", "--org", org, "--name", "ro", "--scopes", "apps:read"
        ),
    )
    if key:
        with_key = stack.cli_env(SEMA_API_KEY=key["token"])
        j.check(
            "the key reads the app",
            lambda: stack.api("app", "status", "--org", org, "--name", run.app, env=with_key),
        )
        j.check(
            "the read-only key cannot suspend the app",
            lambda: stack.api("app", "suspend", "--org", org, "--name", run.app, env=with_key),
            refused=True,
        )
        j.check(
            "owner revokes the key",
            lambda: stack.api("org-key", "revoke", "--org", org, "--key", key["id"]),
        )
        j.check(
            "the revoked key is refused",
            lambda: stack.api("app", "status", "--org", org, "--name", run.app, env=with_key),
            refused=True,
        )

    # Session quota: one held session at a time for this app.
    j.check(
        "operator limits the app to one held session",
        lambda: stack.operator(
            "PUT", f"/v1/operator/orgs/{org}/session-limits", {"app": run.app, "max_held": 1}
        ),
    )
    report = run.load("quota", sessions=4, concurrency=2, session_seconds=4, dial_timeout_s=120)
    sessions = json.loads(report.read_text())["sessions"]

    def admitted(row):
        return row.get("admitted_at") or row.get("upgraded_at") or ""

    ordered = sorted(sessions, key=lambda row: row.get("requested_at", ""))
    in_order = all(admitted(a) <= admitted(b) for a, b in itertools.pairwise(ordered))
    j.expect(
        "quota: every session served, in arrival order",
        all(row["outcome"] == "ok" for row in sessions) and in_order,
        {
            "outcomes": [row["outcome"] for row in ordered],
            "queue_ms": [round(row.get("queue_wait_ms") or 0) for row in ordered],
            "retries": [row.get("capacity_retries", 0) for row in ordered],
        },
    )

    # Audit.
    audit = j.check("owner reads the audit log", lambda: stack.api("org", "audit", "--org", org))
    if isinstance(audit, dict):
        audit = next((v for v in audit.values() if isinstance(v, list)), [])
    entries = audit or []
    actions = sorted({e.get("action", "") for e in entries})
    run.outcome["audit_actions"] = actions
    j.expect("the audit log records the journey", len(actions) >= 5, actions)

    # Archive a separate organization with a live worker.
    third = run.suite.extra_organization("archive")
    archived = Run(run.suite, run.name, {"steps": {}}, org=third, app="toarchive")
    archived.deploy(warm=1, max_replicas=1)
    started = time.monotonic()
    j.check("owner archives an organization", lambda: stack.api("org", "archive", "--org", third))
    deadline = time.monotonic() + 300
    status = {}
    while time.monotonic() < deadline:
        status = stack.api("org", "archive-status", "--org", third)
        if status.get("archived_at"):
            break
        time.sleep(2)
    j.expect(
        "the archive completes after its worker is released",
        bool(status.get("archived_at")),
        {"seconds": round(time.monotonic() - started, 1)},
    )
    run.outcome["steps"]["archive_s"] = round(time.monotonic() - started, 1)
    j.check(
        "the archived organization refuses new work",
        lambda: archived.deploy(warm=1, max_replicas=1),
        refused=True,
    )
    run.end()
    failed = [name for name, c in j.checks.items() if not c["pass"]]
    run.outcome["failed_checks"] = failed


# -- fault workloads (Plan 20 phase 4) ------------------------------------------------------

FAULT_LOAD = {
    "sessions": 40,
    "concurrency": 4,
    "session_seconds": 6,
    "dial_timeout_s": 180,
    "report_unclean": True,
}


def kill_worker(stack, allocation):
    """Lose a local worker at once, as a VM that dies takes its agent and app with it."""
    subprocess.run(
        ["pkill", "-9", "-f", f"prepared-worker --allocation {allocation} "], check=False
    )
    ids = subprocess.run(
        ["docker", "ps", "-aq", "--filter", f"label=semaphore.agent={allocation}"],
        capture_output=True,
        text=True,
        check=False,
    ).stdout.split()
    if ids:
        subprocess.run(["docker", "rm", "-f", *ids], capture_output=True, check=False)


def ready_replicas(run):
    """Count the app's ready replicas."""
    replicas = (run.status().get("runtime") or {}).get("replicas") or []
    return sum(1 for r in replicas if r.get("phase") == "ready")


def settle_checks(run, j, fault_at, expected=None, recovered_at=None):
    """Shared after-fault checks: sessions accounted for, no stuck state, no duplicates."""
    report = json.loads(Path(run.outcome["load_reports"][0]).read_text())
    sessions = report["sessions"]
    run.outcome["fault_sessions"] = classify(sessions, fault_at, recovered_at)
    usage = report.get("usage") or {}
    billing = {
        k: usage.get(k)
        for k in ("missing", "duplicate", "unattributed", "unexpected_connected")
        if usage.get(k)
    }
    j.expect(
        "usage matches the sessions clients saw (none billed unseen, none missing)",
        not billing,
        billing or None,
    )
    j.expect(
        "every session ended with an outcome",
        len(sessions) == (expected or FAULT_LOAD["sessions"]),
    )
    deadline = time.monotonic() + 120
    while time.monotonic() < deadline:
        open_sessions = int(
            run.stack.sql("SELECT count(*) FROM app_sessions WHERE state<>'ended'")[0][0]
        )
        held = int(
            run.stack.sql(
                "SELECT COALESCE(sum(held),0) FROM app_replicas "
                "WHERE state NOT IN ('lost','removed')"
            )[0][0]
        )
        if open_sessions == 0 and held == 0:
            break
        time.sleep(2)
    j.expect("no session is left open", open_sessions == 0, open_sessions)
    j.expect("no slot is left held", held == 0, held)
    duplicates = int(
        run.stack.sql(
            "SELECT count(*) FROM (SELECT provider_ref FROM app_allocations "
            "WHERE provider_ref IS NOT NULL AND state IN ('running','terminating') "
            "GROUP BY provider_ref HAVING count(*)>1) d"
        )[0][0]
    )
    j.expect("no provider resource has two live allocations", duplicates == 0, duplicates)


def classify(sessions, fault_at, recovered_at=None):
    """Summarize outcomes before the fault, across it, during an outage, and after it."""
    from datetime import datetime as dt

    out = {}
    for row in sessions:
        requested = (
            dt.fromisoformat(row["requested_at"]).timestamp() if row.get("requested_at") else 0
        )
        ended = dt.fromisoformat(row["ended_at"]).timestamp() if row.get("ended_at") else 0
        if requested >= fault_at:
            phase = "during" if recovered_at and requested < recovered_at else "after"
        else:
            phase = "across" if ended >= fault_at else "before"
        bucket = out.setdefault(phase, {})
        key = (
            row["outcome"]
            if row["outcome"] == "ok"
            else f"{row['outcome']}: {row.get('reason', '')}"
        )
        bucket[key] = bucket.get(key, 0) + 1
    return out


def worker_kill(run):
    """Lose one of two workers mid-load; sessions on it end, a replacement is started."""
    j = Journey(run)
    run.deploy(warm=2, max_replicas=2, sessions_per_replica=2)
    victim = sorted(a["allocation_id"] for a in run.allocations())[0]
    run.begin()
    load = Background(lambda: run.load("load", **FAULT_LOAD))
    load.start()
    time.sleep(10)
    fault_at = time.time()
    started = time.monotonic()
    kill_worker(run.stack, victim)
    gone = replaced = None
    while time.monotonic() - started < 240 and replaced is None:
        live = {a["allocation_id"] for a in run.allocations()}
        if gone is None and victim not in live:
            gone = round(time.monotonic() - started, 1)
        if victim not in live and len(live) >= 2 and ready_replicas(run) >= 2:
            replaced = round(time.monotonic() - started, 1)
        time.sleep(1)
    run.outcome["steps"]["fault"] = {"victim_released_s": gone, "replacement_ready_s": replaced}
    j.expect("the lost worker's allocation is released", gone is not None, gone)
    j.expect("a replacement worker becomes ready", replaced is not None, replaced)
    load.finish()
    run.end()
    settle_checks(run, j, fault_at)
    after = run.outcome["fault_sessions"].get("after", {})
    j.expect("sessions requested after the fault are served", set(after) <= {"ok"}, after)


def gateway_restart(run):
    """Kill one of two gateways mid-load, restart it 8 s later."""
    j = Journey(run)
    run.deploy(warm=2, max_replicas=2, sessions_per_replica=2)
    run.begin()
    load = Background(lambda: run.load("load", **FAULT_LOAD))
    load.start()
    time.sleep(10)
    fault_at = time.time()
    run.stack.kill("gateway-a")
    time.sleep(8)
    run.stack.restart("gateway-a")
    run.outcome["steps"]["fault"] = {"gateway_down_s": 8}
    load.finish()
    run.end()
    settle_checks(run, j, fault_at)
    after = run.outcome["fault_sessions"].get("after", {})
    j.expect(
        "sessions requested after the kill are served by the other gateway",
        set(after) <= {"ok"},
        after,
    )
    j.expect("the restarted gateway is running", run.stack.processes["gateway-a"].poll() is None)


def controller_restart(run):
    """Kill the controller two seconds into a burst and restart it five seconds later."""
    j = Journey(run)
    run.deploy(warm=1, max_replicas=4)
    run.begin()
    load = Background(
        lambda: run.load(
            "load",
            sessions=FAULT_LOAD["sessions"],
            concurrency=12,
            session_seconds=6,
            dial_timeout_s=240,
            report_unclean=True,
        )
    )
    load.start()
    time.sleep(2)
    fault_at = time.time()
    run.stack.kill("controller")
    time.sleep(5)
    run.stack.restart("controller")
    load.finish()
    run.end()
    settle_checks(run, j, fault_at)
    sessions = run.outcome["fault_sessions"]
    j.expect(
        "every session is served through the controller restart",
        all(set(v) <= {"ok"} for v in sessions.values()),
        sessions,
    )
    created = int(
        run.stack.sql(f"SELECT count(*) FROM app_allocations WHERE app='{run.app}'")[0][0]
    )
    j.expect("the fleet never exceeds the app's four workers", created <= 4, created)
    log = (run.stack.dir / "logs" / "controller.log").read_text()
    epochs = re.findall(r"controller joined .*epoch=(\d+)", log)
    j.expect(
        "the restarted controller joins a new epoch",
        len(epochs) >= 2 and epochs[-1] != epochs[0],
        epochs,
    )


def postgres_restart(run):
    """Restart PostgreSQL mid-load; the platform rides through and recovers."""
    j = Journey(run)
    run.deploy(warm=2, max_replicas=2, sessions_per_replica=2)
    run.begin()
    load = Background(lambda: run.load("load", **FAULT_LOAD))
    load.start()
    time.sleep(10)
    fault_at = time.time()
    started = time.monotonic()
    quiet_restart = subprocess.run(
        ["docker", "restart", f"{run.stack.project}-postgres-1"], capture_output=True, check=False
    )
    run.outcome["steps"]["fault"] = {
        "postgres_restart_s": round(time.monotonic() - started, 1),
        "restart_exit": quiet_restart.returncode,
    }
    load.finish()
    run.end()
    alive = {n: p.poll() is None for n, p in run.stack.processes.items()}
    j.expect("every platform process survives the restart", all(alive.values()), alive)
    settle_checks(run, j, fault_at)
    j.expect("the app serves again", ready_replicas(run) >= 2)


def with_controller(stack, faults="", extra_args=()):
    """Restart the controller with local worker faults (empty restores the normal one)."""
    stack.kill("controller")
    stack.restart(
        "controller",
        extra_args=extra_args,
        extra_env={"SEMA_LOCAL_WORKER_FAULTS": faults} if faults else None,
    )


def live_allocations(run):
    """Count the app's allocations that are not yet terminated."""
    return int(
        run.stack.sql(
            f"SELECT count(*) FROM app_allocations WHERE app='{run.app}' "
            "AND state IN ('intent','running','unknown','terminating')"
        )[0][0]
    )


def ec2_timing(run):
    """Workers boot for 20 s and the listing lags 5 s, as on a cloud; nothing is lost or doubled."""
    j = Journey(run)
    with_controller(run.stack, "boot-delay=20s,list-lag=5s")
    try:
        started = time.monotonic()
        run.deploy(warm=1, max_replicas=3)
        cold = round(time.monotonic() - started, 1)
        run.outcome["steps"]["cold_start_with_boot_s"] = cold
        j.expect("the first worker serves after its 20 s boot", cold >= 20, cold)
        run.begin()
        fault_at = time.time()
        run.load(
            "load",
            sessions=6,
            concurrency=6,
            session_seconds=8,
            dial_timeout_s=240,
            report_unclean=True,
            arrival_interval_ms=1000,
            profile={"seed": 6, "arrival": "burst", "burst_size": 6},
        )
        run.end()
        dead = int(
            run.stack.sql(
                f"SELECT count(*) FROM app_allocations WHERE app='{run.app}' "
                "AND release_reason='dead'"
            )[0][0]
        )
        j.expect("no booting worker is released as dead", dead == 0, dead)
        created = int(
            run.stack.sql(f"SELECT count(*) FROM app_allocations WHERE app='{run.app}'")[0][0]
        )
        j.expect("the lagging listing causes no extra worker", created <= 3, created)
        report = json.loads(Path(run.outcome["load_reports"][0]).read_text())
        sessions = report["sessions"]
        j.expect(
            "every burst session is served while workers boot",
            all(row["outcome"] == "ok" for row in sessions),
            classify(sessions, fault_at),
        )
        settle_checks(run, j, fault_at, expected=6)
    finally:
        with_controller(run.stack)


def never_enroll(run):
    """Workers never enroll (the first W0 run's failure): reported, bounded, then recovered."""
    j = Journey(run)
    with_controller(run.stack, "no-enroll", ("--worker-provision-grace", "10s"))
    try:
        run.deploy(warm=1, max_replicas=1, startup_timeout_s=5, wait=False)
        run.begin()
        started = time.monotonic()
        failures, status = [], {}
        while time.monotonic() - started < 480:
            status = run.status()
            runtime = status.get("runtime") or {}
            failures = [
                f for f in runtime.get("recent_failures") or [] if f.get("kind") == "worker"
            ]
            if len(failures) >= 3:
                break
            time.sleep(5)
        run.outcome["steps"]["three_failed_starts_s"] = round(time.monotonic() - started, 1)
        j.expect(
            "app status reports each never-ready worker",
            len(failures) >= 3 and all(f.get("reason") == "never_ready" for f in failures),
            [f.get("reason") for f in failures],
        )
        time.sleep(75)
        created = int(
            run.stack.sql(f"SELECT count(*) FROM app_allocations WHERE app='{run.app}'")[0][0]
        )
        j.expect("starts halt after three failures", created == 3, created)
        j.expect(
            "no failed worker is left running", live_allocations(run) == 0, live_allocations(run)
        )
    finally:
        with_controller(run.stack)
    # Recovery: a new revision starts afresh once workers can enroll again.
    proof, _ = run.suite.publish()
    staged = run.stack.api(
        "deployment",
        "stage",
        "--org",
        run.org,
        "--spec",
        str(run.spec(warm=1, max_replicas=1, env=("RECOVERY=1",))),
        "--image-proof",
        str(proof),
        "--artifact",
        run.outcome["steps"]["deploy"]["artifact_id"],
        "--idempotency-key",
        f"{run.stack.run_id}-{run.app}-recover",
    )
    run.stack.prepare(run.org, run.app, staged["revision_id"])
    j.check("a new revision recovers once workers enroll", lambda: promote(run, staged["id"]))
    j.check("the app serves again", lambda: run.wait_slots(1, timeout=180))
    run.end()


def storage_outage(run):
    """Object storage down: an artifact upload is refused clearly, then succeeds after."""
    from stack import ASSETS

    j = Journey(run)
    run.deploy(warm=1, max_replicas=1)
    run.begin()
    spec = run.spec(warm=1, max_replicas=1, env=("STORAGE=2",))

    def upload():
        return run.stack.cli(
            "artifact",
            "upload",
            "--org",
            run.org,
            "--spec",
            str(spec),
            "--source",
            str(ASSETS / "bundle"),
            timeout=120,
        )

    run.stack.kill("minio")
    try:
        j.check("artifact upload is refused while storage is down", upload, refused=True)
        j.check("the running app keeps serving", lambda: run.wait_slots(1, timeout=30))
    finally:
        run.stack.restart("minio")
        run.stack.wait(
            "MinIO", lambda: run.stack.reachable("http://127.0.0.1:9200/minio/health/live")
        )
    j.check("artifact upload succeeds after storage returns", upload)
    run.end()


def registry_outage(run):
    """Image registry down: publishing is refused clearly, then succeeds after."""
    from stack import PORTS

    j = Journey(run)
    run.suite.publish()
    run.begin()
    source = f"127.0.0.1:{PORTS['registry']}/local/websocket:{run.stack.run_id}"
    target = f"127.0.0.1:{PORTS['registry']}/local/websocket:{run.stack.run_id}-again"
    subprocess.run(["docker", "image", "tag", source, target], check=True)

    def publish():
        return run.stack.cli(
            "image",
            "publish",
            "--tag",
            target,
            "--proof-out",
            str(run.dir / "proof.json"),
            timeout=180,
        )

    run.stack.docker("stop", "registry")
    try:
        j.check("image publish is refused while the registry is down", publish, refused=True)
    finally:
        run.stack.docker("start", "registry")
        time.sleep(3)
    j.check("image publish succeeds after the registry returns", publish)
    run.end()


def edge_outage(run):
    """The public edge is down for 5 s mid-load: sessions resume once it returns."""
    j = Journey(run)
    run.deploy(warm=2, max_replicas=2, sessions_per_replica=2)
    run.begin()
    load = Background(lambda: run.load("load", **FAULT_LOAD))
    load.start()
    time.sleep(10)
    fault_at = time.time()
    run.stack.docker("stop", "edge")
    time.sleep(5)
    started = time.monotonic()
    run.stack.docker("start", "edge")
    stack = run.stack
    stack.wait("edge", lambda: stack.reachable(stack.origin + "/", stack.tls_context()), timeout=60)
    run.outcome["steps"]["edge_start_to_serving_s"] = round(time.monotonic() - started, 1)
    recovered_at = time.time()
    load.finish()
    run.end()
    settle_checks(run, j, fault_at, recovered_at=recovered_at)
    after = run.outcome["fault_sessions"].get("after", {})
    j.expect("sessions requested after the edge returns are served", set(after) <= {"ok"}, after)


def turn_outage(run):
    """The TURN relay is down: browser sessions are refused clearly, then served after."""
    j = Journey(run)
    run.kind = "webrtc"
    run.deploy(warm=1, max_replicas=1)
    run.begin()
    run.stack.kill("turn")
    try:
        report = run.load("down", sessions=2, concurrency=1, session_seconds=5, dial_timeout_s=60)
        down = json.loads(report.read_text())["sessions"]
        j.expect(
            "browser sessions are refused while the relay is down",
            all(row["outcome"] != "ok" for row in down),
            [f"{row['outcome']}: {row.get('reason', '')}" for row in down],
        )
    finally:
        run.stack.restart("turn")
        time.sleep(3)
    report = run.load("after", sessions=3, concurrency=1, session_seconds=5, dial_timeout_s=60)
    after = json.loads(report.read_text())["sessions"]
    j.expect(
        "browser sessions are served after the relay returns",
        all(row["outcome"] == "ok" for row in after),
        [row["outcome"] for row in after],
    )
    run.end()


WORKLOADS = {
    "steady-reuse": steady,
    "cold-start": cold_start,
    "ramp": ramp,
    "burst": burst,
    "churn": churn,
    "long-sessions": long_sessions,
    "rollout": rollout,
    "tenants": tenants,
    "webrtc-steady": webrtc_steady,
    "webrtc-burst": webrtc_burst,
    "console": console,
    "team": team,
    "worker-kill": worker_kill,
    "gateway-restart": gateway_restart,
    "controller-restart": controller_restart,
    "postgres-restart": postgres_restart,
    "ec2-timing": ec2_timing,
    "never-enroll": never_enroll,
    "storage-outage": storage_outage,
    "registry-outage": registry_outage,
    "edge-outage": edge_outage,
    "turn-outage": turn_outage,
}
FAULTS = ["worker-kill", "gateway-restart", "controller-restart", "postgres-restart"]
MORE_FAULTS = [
    "ec2-timing",
    "never-enroll",
    "storage-outage",
    "registry-outage",
    "edge-outage",
    "turn-outage",
]


def run_suite(stack, names, outcome):
    """Run each named workload in order behind one sign-in; fill outcome in place."""
    from report import write_report
    from stack import log, shielded

    suite = Suite(stack)
    outcome.update(status="running", workloads={})
    for name in names:
        result = {"status": "running", "steps": {}}
        outcome["workloads"][name] = result
        run = Run(suite, name, result)
        sampler = ProcessSampler(stack)
        reset_postgres_statistics(stack)
        sampler.start()
        log(f"workload {name} starting")
        try:
            WORKLOADS[name](run)
            result["status"] = "complete"
        except KeyboardInterrupt:
            result["status"] = "interrupted"
            raise
        except Exception as error:
            result.update(status="failed", error=f"{type(error).__name__}: {str(error)[-600:]}")
            log(f"workload {name} failed: {result['error']}")
        finally:
            sampler.stopped.set()
            sampler.join()
            result["process_samples"] = sampler.samples
            result["container_samples"] = sampler.containers
            result["postgres_samples"] = sampler.postgres
            with shielded():
                if "window" in result:
                    try:
                        result["report"] = write_report(stack, result, run.dir, name)
                    except Exception as error:
                        result["report_error"] = f"{type(error).__name__}: {error}"
                try:
                    run.release()
                except Exception as error:
                    result["release_error"] = f"{type(error).__name__}: {error}"
        log(f"workload {name} {result['status']}")
    statuses = {w["status"] for w in outcome["workloads"].values()}
    outcome["status"] = "complete" if statuses == {"complete"} else "partial"


def reset_postgres_statistics(stack):
    """Start each workload's statement statistics from zero."""
    subprocess.run(
        [
            "docker",
            "exec",
            f"{stack.project}-postgres-1",
            "psql",
            "-U",
            "sema",
            "-d",
            "sema",
            "-c",
            "CREATE EXTENSION IF NOT EXISTS pg_stat_statements",
            "-c",
            "SELECT pg_stat_statements_reset()",
        ],
        capture_output=True,
        check=False,
    )
