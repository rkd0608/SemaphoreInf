"""The AWS staging target: the same workloads against the hosted topology (Plan 20 phase 5).

It drives a W0 StagingRun for the environment's life: Terraform apply, the worker image, the
role boot, and verified teardown. Customer calls go through the public origin; operator calls
run on the API host through Systems Manager (infra/staging/operator.sh). Faults are real cloud
events: a worker instance terminated, a service killed on its host, RDS rebooted with failover.
Outages of S3, ECR and the load balancer are not allowed: AWS runs those.

Observation:
- each service's own metrics, scraped by a local Prometheus through Systems Manager port
  forwards (no infrastructure change);
- CloudWatch for RDS, the load balancer and every instance (including t2 CPU credits);
- the database's slowest statements through the operator API;
- each worker's launch and self-enrollment times (workers enroll themselves, ADR-091).
"""

from __future__ import annotations

import contextlib
import ipaddress
import json
import math
import os
import re
import shlex
import socket
import ssl
import subprocess
import sys
import threading
import time
import urllib.error
import urllib.parse
import urllib.request
from datetime import UTC, datetime
from itertools import pairwise
from pathlib import Path

import target as caps
from multicloud import working_capacity
from resilience import (
    EDGE_PROBE_MARK,
    connectivity_error,
    credentials_expired,
    edge_protocol_error,
)
from target import Unsupported

ROOT = Path(__file__).resolve().parents[2]
sys.path.insert(0, str(ROOT / "infra/validation"))

CHROME = "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome"
PROMETHEUS_IMAGE = "prom/prometheus:v3.5.0"
DOCKER_CHECK_TIMEOUT_S = 15
DOCKER_START_TIMEOUT_S = 180
METRICS_SCRAPE_INTERVAL_S = 5
METRICS_MAX_SCRAPE_GAP_S = 8
SERVICE_UNIT, RELAY_UNIT = "sema-stage.service", "sema-turn.service"
SERVICE_METRICS_PORT = 9100
# The services and the relay, by the component names workloads use on every target.
SERVICES = ("api", "gateway-a", "gateway-b", "controller")
# The public HTTPS and TURN client rules that admit only the operator's address.
OPERATOR_RULES = [
    "aws_vpc_security_group_ingress_rule.public_https",
    'module.turn.aws_vpc_security_group_ingress_rule.clients["tcp"]',
    'module.turn.aws_vpc_security_group_ingress_rule.clients["udp"]',
]
# Run time kept back for a verified teardown, which takes about 20 minutes.
TEARDOWN_RESERVE_S = 30 * 60
# How long a resumed run waits for the apps an earlier attempt left to release their workers.
LEFTOVER_RELEASE_S = 300


def public_address():
    """This machine's public IPv4 address, as the edge rules see it."""
    with urllib.request.urlopen("https://checkip.amazonaws.com", timeout=10) as reply:
        return reply.read().decode().strip()


EDGE_PROBE_BYTES = 160
# Bytes of an untrusted non-TLS answer kept in the result: enough for a status line, short
# enough that a portal's Location/Set-Cookie headers are not written into result.json.
EDGE_PROBE_KEEP = 48


def describe_first_bytes(first: bytes) -> str:
    """Label the first bytes a peer sent after our ClientHello."""
    if not first:
        return "closed without answering"
    if len(first) >= 2 and 0x14 <= first[0] <= 0x17 and first[1] == 0x03:
        return f"a TLS record (content type {first[0]:#04x})"
    line = first.split(b"\r\n", 1)[0][:EDGE_PROBE_KEEP]
    return f"NOT TLS: {line!r}"


def edge_probe(origin: str, *, timeout: float = 5.0) -> str:
    """What answers a TLS ClientHello at origin's host and port: its address and first bytes.

    An ALB HTTPS listener answers with a TLS record; plain text such as b'HTTP/1.1 ...' means
    something else on the path (a gateway filter, a captive portal or a wrong target)
    answered instead. Connects directly, so a configured HTTPS proxy is named, not used.
    Never raises: a failed probe is described, not thrown.
    """
    try:
        parts = urllib.parse.urlsplit(origin)
        host, port = parts.hostname or "", parts.port or 443
        if not host:
            return f"no host in {origin!r}"
        proxy = urllib.request.getproxies().get("https")
        note = f" (urllib would use proxy {proxy}; probe went direct)" if proxy else ""
        addresses = sorted({row[4][0] for row in socket.getaddrinfo(host, port, socket.AF_INET)})
        if not addresses:
            return f"{host} resolved to no IPv4 address{note}"
        incoming, outgoing = ssl.MemoryBIO(), ssl.MemoryBIO()
        hello = ssl.create_default_context().wrap_bio(incoming, outgoing, server_hostname=host)
        with contextlib.suppress(ssl.SSLWantReadError):
            hello.do_handshake()
        with socket.create_connection((addresses[0], port), timeout=timeout) as connection:
            connection.sendall(outgoing.read())
            first = connection.recv(EDGE_PROBE_BYTES)
        answer = describe_first_bytes(first)
        return f"{host} -> {addresses}; {addresses[0]}:{port} answered {answer}{note}"
    except Exception as error:  # a diagnostic must never end the run
        return f"probe failed: {type(error).__name__}: {str(error)[:120]}"


def free_port() -> int:
    """A free loopback TCP port for a port forward."""
    with socket.socket() as probe:
        probe.bind(("127.0.0.1", 0))
        return probe.getsockname()[1]


class WorkerWatcher(threading.Thread):
    """Records every worker the controller starts and when it enrolled itself (ADR-091).

    It never relays: workers claim their own challenges. It maps each allocation to its
    instance (for CloudWatch) and times boot to enrollment from the operator status.
    """

    def __init__(self, staging: StagingTarget, poll_s: float = 5):
        """Watch the staging ledger every poll_s seconds."""
        super().__init__(daemon=True)
        self.staging, self.poll_s = staging, poll_s
        self.stopped = threading.Event()
        self.handled: dict[str, dict] = {}
        self.lock = threading.Lock()

    def run(self):
        """Watch the ledger; follow each new running allocation until it enrolls."""
        while not self.stopped.wait(self.poll_s):
            try:
                ledger = self.staging.allocations()
            except Exception:  # a transient operator call; try again next pass
                continue
            for row in ledger:
                allocation = row["allocation_id"]
                if row["state"] != "running" or allocation in self.handled:
                    continue
                record = {"allocation_id": allocation, "app": row["app"], "seen_at": now()}
                with self.lock:
                    self.handled[allocation] = record
                threading.Thread(target=self.follow, args=(record,), daemon=True).start()

    def follow(self, record):
        """Find the worker's instance, then wait for its own enrollment."""
        runner = self.staging.runner
        allocation = record["allocation_id"]
        try:
            while not self.stopped.is_set() and not record.get("instance_id"):
                instance = runner.worker_instance(allocation)
                if instance:
                    record.update(instance_id=instance, instance_found_at=now())
                else:
                    time.sleep(self.poll_s)
            while not self.stopped.is_set():
                status = self.staging.operator("GET", f"/v1/worker-enrollment/{allocation}/status")
                if status.get("credential_expires_at"):
                    record["enrolled_at"] = now()
                    break
                if status.get("allocation_state") in ("terminated", "absent", "failed"):
                    record["ended_unenrolled_at"] = now()
                    break
                time.sleep(self.poll_s)
        except Exception as error:
            record["error"] = f"{type(error).__name__}: {str(error)[-300:]}"
        self.save()

    def save(self):
        """Write every worker's timeline into the run directory."""
        with self.lock:
            rows = [dict(v) for v in self.handled.values()]
        (self.staging.dir / "enrollments.json").write_text(json.dumps(rows, indent=2))

    def stop(self):
        """Stop watching and write the final timelines."""
        self.stopped.set()
        self.save()


class Metrics:
    """A local Prometheus scraping each service through a Systems Manager port forward."""

    def __init__(self, staging: StagingTarget):
        """Choose the local Prometheus port and container name."""
        self.staging = staging
        self.forwards: dict[str, tuple[subprocess.Popen, int]] = {}
        self.container = f"sema-staging-prometheus-{staging.run_id}"
        self.native_binary = os.environ.get("SEMA_STAGING_PROMETHEUS")
        self.native_process = None
        self.port = free_port()
        self.url = f"http://127.0.0.1:{self.port}"

    def check_backend(self):
        """Check the selected metrics backend before creating hosted infrastructure."""
        if self.native_binary:
            version = subprocess.run(
                [self.native_binary, "--version"],
                capture_output=True,
                text=True,
                timeout=10,
                check=True,
            )
            expected = PROMETHEUS_IMAGE.split(":", 1)[1].removeprefix("v")
            if not re.search(
                rf"^prometheus, version {re.escape(expected)}\s", version.stdout + version.stderr
            ):
                raise RuntimeError(f"staging metrics: native Prometheus must be version {expected}")
            return
        self.docker("version", "--format", "{{.Server.Version}}")

    def docker(self, *args, timeout=DOCKER_CHECK_TIMEOUT_S, allow_missing=False):
        """Bound local observer commands even when the Docker engine stalls."""
        try:
            result = subprocess.run(
                ["docker", *args], capture_output=True, text=True, timeout=timeout
            )
        except subprocess.TimeoutExpired as error:
            raise RuntimeError(
                f"staging metrics: Docker {args[0]} timed out after {timeout}s"
            ) from error
        if result.returncode and not (allow_missing and "No such container:" in result.stderr):
            raise RuntimeError(
                f"staging metrics: Docker {args[0]} failed: {result.stderr.strip()[-400:]}"
            )
        return result.stdout

    def start(self):
        """Open one forward per service host, then start Prometheus on them."""
        if subprocess.run(["which", "session-manager-plugin"], capture_output=True).returncode:
            raise RuntimeError(
                "staging metrics need the AWS Session Manager plugin: "
                "brew install --cask session-manager-plugin"
            )
        if not self.native_binary:
            # Reattachment reuses this name. Check Docker before opening any forwards.
            self.docker("rm", "-f", self.container, allow_missing=True)
        for name in SERVICES:
            if name not in self.staging.runner.outputs["services"]:
                continue  # one gateway
            local = free_port()
            parameters = json.dumps(
                {"portNumber": [str(SERVICE_METRICS_PORT)], "localPortNumber": [str(local)]}
            )
            log = (self.staging.dir / f"forward-{name}.log").open("ab")
            process = subprocess.Popen(
                [
                    "aws",
                    "--region",
                    self.staging.runner.region,
                    "ssm",
                    "start-session",
                    "--target",
                    self.staging.instance(name),
                    "--document-name",
                    "AWS-StartPortForwardingSession",
                    "--parameters",
                    parameters,
                ],
                stdout=log,
                stderr=subprocess.STDOUT,
                start_new_session=True,
            )
            self.forwards[name] = (process, local)
        config = self.staging.dir / "prometheus.yml"
        host = "127.0.0.1" if self.native_binary else "host.docker.internal"
        config.write_text(
            f"global:\n  scrape_interval: {METRICS_SCRAPE_INTERVAL_S}s\n  evaluation_interval: 5s\n"
            "scrape_configs:\n  - job_name: platform\n    static_configs:\n"
            + "".join(
                f"      - targets: ['{host}:{local}']\n        labels: {{component: {name}}}\n"
                for name, (_, local) in self.forwards.items()
            )
        )
        if self.native_binary:
            self.start_native(config)
            return
        self.docker(
            "run",
            "-d",
            "--name",
            self.container,
            "--label",
            f"semaphore.staging={self.staging.run_id}",
            "--add-host",
            "host.docker.internal:host-gateway",
            "-p",
            f"127.0.0.1:{self.port}:9090",
            "-v",
            f"{config}:/etc/prometheus/prometheus.yml:ro",
            PROMETHEUS_IMAGE,
            timeout=DOCKER_START_TIMEOUT_S,
        )

    def start_native(self, config):
        """Start the same Prometheus version on loopback, with a bounded readiness check."""
        with (self.staging.dir / "prometheus.log").open("ab") as log:
            self.native_process = subprocess.Popen(
                [
                    self.native_binary,
                    f"--config.file={config}",
                    f"--web.listen-address=127.0.0.1:{self.port}",
                    f"--storage.tsdb.path={self.staging.dir / 'prometheus-data'}",
                ],
                stdout=log,
                stderr=subprocess.STDOUT,
            )
        deadline = time.monotonic() + 15
        while self.native_process.poll() is None and time.monotonic() < deadline:
            try:
                with urllib.request.urlopen(f"{self.url}/-/ready", timeout=1):
                    return
            except (OSError, urllib.error.URLError):
                time.sleep(0.25)
        raise RuntimeError("staging metrics: native Prometheus did not become ready")

    def verify_window(self, start, end):
        """Require successful scrapes from every platform role across the entire window."""
        from report import prometheus

        gap = METRICS_MAX_SCRAPE_GAP_S
        deadline = min(time.time() + 30, end + 4 * gap)
        expected = set(SERVICES) & self.staging.runner.outputs["services"].keys()
        while True:
            at = time.time()
            self.staging.runner.check_clock()
            seconds = max(1, math.ceil(at - start + gap))
            try:
                rows = prometheus(self.staging, f'up{{job="platform"}}[{seconds}s]', at, timeout=3)
            except OSError:
                rows = []
            evidence = scrape_coverage(rows, expected, start, end, gap)
            if evidence is not None:
                return evidence
            if at >= deadline:
                raise RuntimeError("staging metrics: incomplete platform scrapes for the window")
            time.sleep(1)

    def stop(self):
        """Close the forwards and remove the Prometheus container."""
        for process, _ in self.forwards.values():
            if process.poll() is None:
                with contextlib.suppress(ProcessLookupError):
                    os.killpg(process.pid, 15)
                with contextlib.suppress(subprocess.TimeoutExpired):
                    process.wait(timeout=10)
        if self.native_binary:
            if self.native_process and self.native_process.poll() is None:
                self.native_process.terminate()
                with contextlib.suppress(subprocess.TimeoutExpired):
                    self.native_process.wait(timeout=10)
        else:
            with contextlib.suppress(RuntimeError):
                self.docker("rm", "-f", self.container, allow_missing=True)

    def left(self):
        """What is still running: forwards and the container (empty after stop)."""
        alive = [name for name, (process, _) in self.forwards.items() if process.poll() is None]
        if self.native_binary:
            listed = []
            if self.native_process and self.native_process.poll() is None:
                listed = [str(self.native_process.pid)]
            return {"forwards": alive, "prometheus": listed}
        try:
            listed = self.docker("ps", "-aq", "--filter", f"name={self.container}").split()
        except RuntimeError as error:
            listed = [f"unverified: {error}"]
        return {"forwards": alive, "prometheus": listed}


def now():
    """The current UTC time in ISO form."""
    return datetime.now(UTC).isoformat()


def scrape_coverage(rows, expected, start, end, max_gap):
    """Summarize a window bracketed by healthy, consecutive scrapes for each role."""
    coverage = {}
    for row in rows:
        component = row["metric"].get("component")
        if component not in expected or component in coverage:
            return None
        samples = [(float(at), float(value)) for at, value in row["values"]]
        before = [sample for sample in samples if sample[0] <= start]
        after = [sample for sample in samples if sample[0] >= end]
        if not before or not after:
            return None
        first, last = before[-1][0], after[0][0]
        used = [sample for sample in samples if first <= sample[0] <= last]
        max_observed = max((right[0] - left[0] for left, right in pairwise(used)), default=0)
        if start - first > max_gap or last - end > max_gap or max_observed > max_gap:
            return None
        if any(value != 1 for _, value in used):
            return None
        coverage[component] = {"samples": len(used), "max_gap_s": round(max_observed, 3)}
    return coverage if expected and coverage.keys() == expected else None


class StagingTarget:
    """The hosted staging topology as a target (target.Target)."""

    name = "staging"
    pilot_append = False
    gpu_evidence_environment = "real GPU"
    # EC2 boot, Systems Manager registration and enrollment: minutes, not seconds.
    boot_allowance_s = 360
    faults = frozenset(
        {
            caps.KILL_WORKER,
            caps.RESTART_GATEWAY,
            caps.RESTART_CONTROLLER,
            caps.RESTART_DATABASE,
            caps.RESTART_RELAY,
            caps.OUTAGE_ANALYTICS,
        }
    )

    def __init__(self, runner):
        """Wrap a StagingRun built from a frozen suite packet."""
        self.runner = runner
        self.run_id = runner.run_id
        self.dir = runner.work
        self.origin = runner.origin
        self.console_origin = getattr(runner, "console_origin", runner.origin)
        self.ca_bundle = None  # the API certificate is public (ACM)
        self.assets = runner.artifacts  # the packet's pinned fixture pack
        self.fixture_specs = {}
        self.supplemental_fixtures = {}
        self.reuse_session = False
        self.worker_boot_poll_at = 0
        self.worker_boot = {}
        self.max_workers = runner.inputs["capacity"]["peak_worker_count"]
        # A fleet run (R6): the controller places workers on AWS and Nebius; the ledger is read
        # per placement cluster. Only the Nebius copy placement keeps its own artifacts.
        self.placements, self.copy_placement = {}, None
        if runner.inputs.get("nebius"):
            import staging_nebius

            self.placements = staging_nebius.placement_table(runner.inputs)
            self.copy_placement = staging_nebius.placement_name(runner.inputs["nebius"])
            self.faults = type(self).faults | {caps.PLACEMENTS, caps.PLACEMENT_COPIES}
            # The fleet's usable capacity is every placement that can create workers; the AWS
            # peak alone clamped MC-06's warm pool to 2 while deploy still awaited 3 (R6).
            self.max_workers = working_capacity(self.placements)
        self.watcher = WorkerWatcher(self)
        self.metrics = Metrics(self)
        self.started = False
        # The address the edge rules admit now; a resumed run may have moved them.
        self.operator_cidr = runner.inputs["terraform"].get("operator_cidr", "")
        self.address_moves: list[dict] = []

    # -- lifecycle -------------------------------------------------------------------------
    def up(self, *, resume_provisioning=False, refresh_outputs=False):
        """Apply the topology, bake the worker image, boot the roles, start observing."""
        self.runner.stage("image_preflight", self.runner.preflight_images)
        self.runner.stage("metrics_preflight", self.metrics.check_backend)
        print("staging: applying infrastructure", file=sys.stderr, flush=True)
        apply = self.runner.infrastructure
        if resume_provisioning:
            apply = self.runner.resume_infrastructure
        if refresh_outputs:
            apply = self.runner.refresh_infrastructure_outputs
        self.runner.stage("infrastructure", apply)
        self.started = True
        if self.runner.inputs["terraform"].get("build_worker_ami", True):
            print("staging: baking the AWS worker image", file=sys.stderr, flush=True)
            self.runner.stage("worker_ami", self.runner.ami)
        else:
            print("staging: using the qualified Nebius worker image", file=sys.stderr, flush=True)
        print("staging: booting the relay, API, gateways and controller", file=sys.stderr)
        self.runner.stage("role_startup", self.runner.boot)
        self.watcher.start()
        self.metrics.start()

    def down(self):
        """Stop observing, then the runner's verified teardown of every AWS resource."""
        left = self.stop_observing()
        # Always the runner's: it knows whether an apply began (even one that failed part-way)
        # and removes and verifies whatever exists. Skipping it once reported partial applies
        # as verified empty (R3 attempts 1 and 2, 2026-11-21).
        teardown = self.runner.teardown()
        if any(left.values()):
            teardown = {**teardown, "verified_empty": False, "local_left": left}
        return teardown

    def stop_observing(self):
        """Stop the workstation's observers while leaving staging resources running."""
        try:
            self.watcher.stop()
        finally:
            self.metrics.stop()
        return self.metrics.left()

    def observe_worker_route(self, directory):
        """Reconcile exact Nebius worker routes while the R8 app waits for admission."""
        if not self.runner.inputs.get("nebius"):
            return
        now_s = time.monotonic()
        if now_s < getattr(self, "_r8_route_poll_at", 0):
            return
        self._r8_route_poll_at = now_s + 10
        from r8_observation import sync_worker_routes, worker_routes
        from staging_nebius import list_run_workers, nebius_cli, placement_name

        nebius = self.runner.inputs["nebius"]
        cluster = f"{self.run_id}-{placement_name(nebius)}"
        group = json.loads(self.runner.nebius_state_path.read_text())["group"]
        control = self.runner.outputs["control_settings"]
        workers = list_run_workers(
            nebius_cli, "instance", nebius["project"], self.run_id, timeout=20
        )
        routes = worker_routes(workers, group, cluster)
        if len(routes) > nebius["cap"]:
            raise RuntimeError("Nebius has more running workers than the frozen cap")
        changes = sync_worker_routes(
            self.runner.aws,
            group=control["gateway_security_group"],
            run_id=self.run_id,
            port=control["worker_port"],
            routes=routes,
        )
        if changes:
            with (directory / "worker-route.jsonl").open("a") as out:
                out.write(json.dumps({"time": now(), "changes": changes}) + "\n")

    # -- the customer side -----------------------------------------------------------------
    # -- plan-23 in-region load client (fairness rule 1: never the operator's Mac) ----------
    def load_client(self):
        """The in-region load client added to this stack (bench_client.up), or None."""
        path = self.dir / "bench-client.json"
        return json.loads(path.read_text()) if path.exists() else None

    def remote_load(self, workload_path, report_path, *, env, settle, timeout, stop_grace):
        """Run `sema-app load` on the in-region client and bring its report back.

        The workload and the two org keys travel through the run's own artifact bucket (the
        keys file is deleted as soon as the client reads it); the report returns the same way.
        A failed load still returns its report when one was written, then raises like cli().
        """
        client = self.load_client()
        if client is None:
            raise RuntimeError("no in-region load client on this stack (bench_launch --client-up)")
        exchange = f"bench/{report_path.parent.name}/{report_path.stem}-{os.urandom(6).hex()}"
        bucket, region = client["bucket"], client["region"]
        keys = ("SEMA_API_KEY", "SEMA_LOAD_SESSION_KEY")
        lines = [f"SEMA_API_URL={shlex.quote(self.origin)}", "SEMA_API_DIAGNOSTICS=1"]
        lines += [f"{name}={shlex.quote(env[name])}" for name in keys]
        with contextlib.ExitStack() as cleanup:
            secrets = self.dir / f".{report_path.stem}.client-env"
            secrets.touch(mode=0o600)
            cleanup.callback(secrets.unlink, missing_ok=True)
            secrets.write_text("\n".join(lines) + "\n")
            files = [(workload_path, "workload.json"), (secrets, "env")]
            if client.get("raw_ca"):
                ca = self.dir / ".bench-raw-ca.pem"
                ca.write_text(client["raw_ca"])
                files.append((ca, "raw-ca.pem"))
            for local, name in files:
                self.runner.aws(
                    "s3", "cp", "--only-show-errors", str(local), f"s3://{bucket}/{exchange}/{name}"
                )
        s3 = f"aws --region {shlex.quote(region)} s3"
        source = f"s3://{bucket}/{exchange}"
        host, edge = client["api_hostname"], client["public_edge_dns"]
        if not re.fullmatch(r"[a-z0-9.-]+", host) or not re.fullmatch(r"[a-z0-9.-]+", edge):
            raise ValueError("the API and edge names must be plain DNS names")
        command = "\n".join(
            [
                "set -u",
                "umask 077",
                # Inside the VPC a private zone maps the API name to the INTERNAL balancer; pin it
                # to the public edge (looked up now: its addresses rotate), as a customer sees it.
                f"ip=$(getent ahostsv4 {shlex.quote(edge)} | awk 'NR==1{{print $1}}')",
                '[ -n "$ip" ] || { echo "public edge does not resolve" >&2; exit 1; }',
                f"sed -i '/ {host.replace('.', chr(92) + '.')}$/d' /etc/hosts",
                f'echo "$ip {host}" >> /etc/hosts',
                f"curl -sS -o /dev/null -m 10 https://{shlex.quote(host)}/v1/auth/session "
                '|| { echo "public edge unreachable from the client" >&2; exit 1; }',
                'd=$(mktemp -d) && cd "$d" || exit 1',
                f"{s3} cp --only-show-errors "
                f"s3://{bucket}/{client['binary_key']} sema-app || exit 1",
                "chmod 700 sema-app",
                f"{s3} cp --only-show-errors {source}/workload.json workload.json || exit 1",
                f"{s3} cp --only-show-errors {source}/env env || exit 1",
                f"{s3} rm --only-show-errors {source}/env",
                # The raw container's own certificate, added to the system roots (sema-app reads
                # SEMA_CA_BUNDLE), so the direct arm verifies wss like the proxied arm does.
                *(
                    [
                        f"{s3} cp --only-show-errors {source}/raw-ca.pem raw-ca.pem || exit 1",
                        "export SEMA_CA_BUNDLE=$PWD/raw-ca.pem",
                    ]
                    if client.get("raw_ca")
                    else []
                ),
                "set -a; . ./env; set +a; rm -f env",
                f"timeout -s INT -k {int(stop_grace) + 5} {int(timeout)} ./sema-app load "
                f"--workload workload.json --out report.json --settle {shlex.quote(settle)}",
                "status=$?",
                f"[ -f report.json ] && {s3} cp --only-show-errors "
                f"report.json {source}/report.json",
                # The per-session journal survives a load that never wrote its report (M0).
                f"[ -f report.sessions.jsonl ] && {s3} cp --only-show-errors "
                f"report.sessions.jsonl {source}/sessions.jsonl",
                'cd / && rm -rf "$d"',
                'exit "$status"',
            ]
        )
        try:
            self.runner.ssm(client["instance_id"], command, timeout=int(timeout + stop_grace + 120))
        finally:
            with contextlib.suppress(RuntimeError):
                self.runner.aws(
                    "s3", "cp", "--only-show-errors", f"{source}/report.json", str(report_path)
                )
            with contextlib.suppress(RuntimeError):
                self.runner.aws(
                    "s3",
                    "cp",
                    "--only-show-errors",
                    f"{source}/sessions.jsonl",
                    str(report_path.with_suffix(".sessions.jsonl")),
                )
            # The bucket is versioned: delete every version, so no copy of the keys survives.
            try:
                listed = json.loads(
                    self.runner.aws(
                        "s3api",
                        "list-object-versions",
                        "--bucket",
                        bucket,
                        "--prefix",
                        f"{exchange}/",
                    )
                    or "{}"
                )
                for row in listed.get("Versions", []) + listed.get("DeleteMarkers", []):
                    self.runner.aws(
                        "s3api",
                        "delete-object",
                        "--bucket",
                        bucket,
                        "--key",
                        row["Key"],
                        "--version-id",
                        row["VersionId"],
                    )
            except (RuntimeError, ValueError, KeyError) as error:
                print(
                    f"staging: WARNING bench key file versions under s3://{bucket}/{exchange} were "
                    f"not purged ({type(error).__name__}); they go with the bucket at teardown",
                    file=sys.stderr,
                    flush=True,
                )

    def cli_env(self, profile="", **extra):
        """A person's CLI environment: the public origin and a Chrome profile per person."""
        suffix = f"-{profile}" if profile else ""
        browser = self.dir / f"chrome-signin{suffix}.sh"
        if not browser.exists():
            browser.write_text(
                "#!/bin/sh\n"
                f'exec "{CHROME}" --user-data-dir="{self.dir}/chrome{suffix}" --no-first-run '
                '--no-default-browser-check "$1"\n'
            )
            browser.chmod(0o700)
        env = {k: v for k, v in os.environ.items() if not k.startswith(("SEMA_", "TF_VAR_"))}
        env.update(
            SEMA_API_URL=self.origin,
            BROWSER=str(browser),
            DOCKER_CONFIG=str(self.runner.docker),
            **({"SEMA_CLI_PROFILE": profile} if profile else {}),
            **extra,
        )
        return env

    @property
    def cli_path(self):
        """The frozen CLI binary, for a long-running command such as a log follower."""
        return self.runner.cli

    def cli(self, *args, env=None, timeout=600, stop_grace=0):
        """Run the frozen CLI against the public origin.

        Past timeout the CLI is stopped (gracefully within stop_grace) and
        target.CommandOverran is raised.
        """
        if self.pilot_append:
            self.runner.check_clock()
            timeout = min(timeout, max(1, int(self.seconds_left())))
        return caps.run_command(
            [self.runner.cli, *args],
            cwd=self.dir,
            env={**(env or self.cli_env()), "SEMA_API_DIAGNOSTICS": "1"},
            timeout=timeout,
            stop_grace=stop_grace,
            label=f"sema-app {args[0]} {args[1] if len(args) > 1 else ''}".rstrip(),
        )

    def api(self, *args, env=None):
        """Run a CLI command with JSON output and return its data."""
        return json.loads(self.cli(*args, "--output", "json", env=env))["data"]

    def sign_in(self, env=None):
        """Sign a person in through Auth0 in their own Chrome profile."""
        subprocess.run(
            [str(self.runner.cli), "auth", "login", "--origin", self.origin],
            cwd=self.dir,
            env=env or self.cli_env(),
            check=True,
            # The API's device code lives 10 minutes (appdir.DeviceLoginTTL); give the
            # person the full window instead of abandoning them at 5m20s.
            timeout=590,
        )

    def existing_organization(self):
        """Reuse this registered run's organization through the normal CLI session."""
        try:
            organizations = self.api("org", "list")
        except RuntimeError as error:
            if not sign_in_required(error):
                raise
            self.sign_in()
            organizations = self.api("org", "list")
        return next(
            (org["id"] for org in rows(organizations) if org.get("name") == self.run_id), None
        )

    def observe_worker_boot(self, status, directory):
        """Sample only the current GPU revision's VM during the slot wait."""
        from staging_nebius import NebiusNotFound, list_run_workers, nebius_cli, worker_boot_events

        if time.monotonic() < self.worker_boot_poll_at:
            return
        self.worker_boot_poll_at = time.monotonic() + 10
        revision = status.get("active_revision_id")
        allocations = {
            row["allocation_id"]
            for row in (status.get("runtime") or {}).get("allocations", [])
            if row.get("revision_id") == revision
        }
        if not allocations:
            return
        project = self.runner.inputs["nebius"]["project"]
        try:
            instances = list_run_workers(nebius_cli, "instance", project, self.run_id, timeout=8)
        except (RuntimeError, ValueError, OSError, NebiusNotFound):
            return
        for item in instances:
            metadata = item["metadata"]
            name, identity = metadata.get("name"), metadata["id"]
            if name not in allocations:
                continue
            state = item.get("status", {}).get("state")
            record = self.worker_boot.setdefault(identity, {"allocation": name, "events": []})
            events = [f"vm-{state.lower()}"] if state else []
            if state in ("RUNNING", "STOPPING", "STOPPED", "DELETING", "ERROR"):
                try:
                    console = nebius_cli(
                        "compute",
                        "instance",
                        "logs",
                        "--id",
                        identity,
                        "--project-id",
                        project,
                        "--limit",
                        "4000",
                        "--forward",
                        "--no-browser",
                        timeout=8,
                    )
                    events.extend(worker_boot_events(console))
                except (RuntimeError, ValueError, OSError, NebiusNotFound):
                    pass
            fresh = [event for event in events if event not in record["events"]]
            if fresh:
                from stack import log

                record["events"].extend(fresh)
                log(f"worker {identity}: {', '.join(fresh)}")
                (directory / "worker-boot.json").write_text(json.dumps(self.worker_boot, indent=2))
            if "bootstrap-invocation-denied" in record["events"]:
                raise RuntimeError(
                    f"worker {identity}: cloud-init could not invoke the bootstrap: "
                    "permission denied"
                )
            if "bootstrap-failed" in record["events"]:
                raise RuntimeError(f"worker {identity}: bootstrap failed before agent startup")
            if {"cloud-config-rejected", "cloud-init-finished"} <= set(record["events"]) and (
                "bootstrap-started" not in record["events"]
            ):
                raise RuntimeError(f"worker {identity}: cloud-init rejected the worker bootstrap")
            for stage in ("runtime-verify", "http-client", "enroll"):
                if f"{stage}-failed" in record["events"]:
                    raise RuntimeError(f"worker {identity}: {stage} failed")

    def publish_image(self, kind):
        """Push the pinned fixture to the run's ECR repository and publish it."""
        fixture = self.supplemental_fixtures.get(kind)
        if fixture is None:
            fixture = self.runner.plan["fixtures"][kind]
        suffix = f"-{self.dir.name}" if self.pilot_append else ""
        return self.runner.publish(
            fixture, f"{self.run_id}-{kind}{suffix}", proof_directory=self.dir
        )

    def load_browser(self):
        """Chrome for the WebRTC load driver; the API certificate is public."""
        wrapper = self.dir / "chrome-load.sh"
        if not wrapper.exists():
            wrapper.write_text(f'#!/bin/sh\nexec "{CHROME}" "$@"\n')
            wrapper.chmod(0o700)
        return wrapper

    def r7_probe(self, run, mode):
        """Run the frozen fixture protocol client with a process-only session-mint key."""
        report = run.dir / f"{mode}-probe.json"
        args = [
            str(self.assets / self.runner.plan["files"]["r7_probe"]),
            "--mode",
            mode,
            "--origin",
            self.origin,
            "--org",
            run.org,
            "--app",
            run.app,
            "--out",
            str(report),
        ]
        if mode == "speech":
            args += [
                "--audio",
                str(self.assets / "speech.pcm.gz"),
                "--model",
                self.runner.plan["fixtures"]["speaches"]["model_id"],
            ]
        timeout, probe_env = 240, {}
        if run.observation_only:
            timeout = int(self.seconds_left())
            if timeout <= 10:
                raise TimeoutError("the observation window has ended before the model probe")
            # Let the fixture save partial output before the outer process limit.
            probe_env["SEMA_R7_PROBE_TIMEOUT"] = f"{timeout - 10}s"
        try:
            self.runner.process(
                *args,
                env=self.cli_env(SEMA_LOAD_SESSION_KEY=run.keys["sessions:mint"], **probe_env),
                timeout=timeout,
            )
        except (RuntimeError, subprocess.TimeoutExpired):
            if report.is_file():
                run.outcome.setdefault("partial_gpu_probe_reports", {})[mode] = str(report)
                if run.observation_only:
                    return json.loads(report.read_text())
            raise
        return json.loads(report.read_text())

    # -- the operator side -----------------------------------------------------------------
    def operator(self, method, path, body=None):
        """One operator endpoint, called on the API host with its admin token."""
        args = ["call", method, path] + ([json.dumps(body)] if body is not None else [])
        return json.loads(self.runner.operator(*args))["data"]

    def prepare(self, org, app, revision):
        """Prepare a revision on the API host, as the operator does."""
        result = json.loads(self.runner.operator("prepare", org, app, revision))
        return result if result.get("reused") is True else None

    def integrity(self):
        """Open sessions, held slots and doubly owned resources."""
        return self.operator("GET", "/v1/operator/integrity")

    def allocations(self):
        """The run's allocation ledger, with release reasons.

        A fleet records each placement's workers under `<run>-<placement>`; each row then names
        its placement.
        """
        if not self.placements:
            return self.operator("GET", f"/v1/operator/allocations?cluster={self.run_id}") or []
        rows = []
        for name in self.placements:
            cluster = f"{self.run_id}-{name}"
            for row in self.operator("GET", f"/v1/operator/allocations?cluster={cluster}") or []:
                rows.append({**row, "placement": name})
        return rows

    def placement_copy_of(self, allocation):
        """The placement a worker was made on and that placement's copy of its revision."""
        return self.operator("GET", f"/v1/operator/allocations/{allocation}/placement-copy") or {}

    def instance(self, component):
        """The EC2 instance that runs a component."""
        if component == caps.RELAY:
            return self.runner.outputs["turn_instance_id"]
        return self.runner.outputs["services"][component]["instance_id"]

    @staticmethod
    def unit(component):
        """The systemd unit that runs a component."""
        return RELAY_UNIT if component == caps.RELAY else SERVICE_UNIT

    def log_matches(self, component, text):
        """The journal lines that contain text, searched on the host.

        Systems Manager caps command output at 24 KB, so a tail of the journal can cut off the
        one line a check needs; grep on the host returns only the matches.
        """
        unit = self.unit(component)
        out = self.runner.ssm(
            self.instance(component),
            f"journalctl -u {unit} --no-pager -o cat | grep -F -- {shlex.quote(text)}"
            " | tail -n 200 || true",
            timeout=120,
        )
        return [line for line in out.splitlines() if text in line]

    def controller_failure_snapshot(self, phrases):
        """Capture supervisor state and bounded controller decisions in one SSM call."""
        unit = self.unit(caps.CONTROLLER)
        phrases = (
            *phrases,
            "controller joined",
            "controller lease lost",
            "allocator reconcile",
            "scale pass",
            "no placement can start the revision yet",
            "nebius worker create failed",
        )
        script = [
            "set -eu",
            f"systemctl show {unit} -p ActiveState -p SubState -p Result"
            " -p ExecMainStatus -p NRestarts",
        ]
        for index, phrase in enumerate(phrases):
            script.append(f"echo __SEMA_CONTROLLER_JOURNAL_{index}__")
            script.append(
                f"journalctl -u {unit} --no-pager -o cat | grep -F -- {shlex.quote(phrase)}"
                " | tail -n 3 | cut -c 1-600"
            )
        out = self.runner.ssm(self.instance(caps.CONTROLLER), "\n".join(script), timeout=120)
        sections = re.split(r"(?m)^__SEMA_CONTROLLER_JOURNAL_\d+__\s*\n?", out)
        if len(sections) != len(phrases) + 1:
            raise ValueError("controller failure snapshot incomplete")
        return {
            "controller_service": dict(
                line.split("=", 1) for line in sections[0].splitlines() if "=" in line
            ),
            "controller_journal": {
                phrase: records.splitlines()
                for phrase, records in zip(phrases, sections[1:], strict=True)
            },
        }

    def logs(self, component):
        """The component's journal for this run, from its host."""
        unit = self.unit(component)
        return self.runner.ssm(
            self.instance(component),
            f"journalctl -u {unit} --no-pager -o cat | tail -n 5000",
            timeout=120,
        )

    def running(self, component):
        """Whether the component's unit is active on its host."""
        out = self.runner.ssm(
            self.instance(component),
            f"systemctl is-active {self.unit(component)} || true",
            timeout=60,
        )
        return out.strip() == "active"

    # -- faults ----------------------------------------------------------------------------
    def kill(self, component):
        """Crash the component on its host (SIGKILL), and keep it down until restarted.

        The unit restarts on failure, so it is stopped right after: either the pending
        restart is cancelled or the restarted process is stopped. The first exit is a crash.
        """
        unit = self.unit(component)
        script = (
            f"pid=$(systemctl show -p MainPID --value {unit}); "
            f'[ "$pid" -gt 0 ] && kill -9 "$pid"; systemctl stop {unit}'
        )
        self.runner.ssm(self.instance(component), script, timeout=120)

    def restart(self, component, extra_args=(), extra_env=None):
        """Start a killed component with its deployed settings and wait until active."""
        if extra_args or extra_env:
            raise Unsupported("staging services restart only with their deployed settings")
        unit = self.unit(component)
        self.runner.ssm(
            self.instance(component),
            f"systemctl start {unit} && for i in $(seq 60); do "
            f"systemctl is-active --quiet {unit} && exit 0; sleep 1; done; exit 1",
            timeout=120,
        )

    def kill_worker(self, allocation):
        """Terminate the worker's instance, as a VM that dies takes its agent and app."""
        instance = self.runner.worker_instance(allocation)
        if not instance:
            raise RuntimeError(f"no running instance for allocation {allocation}")
        self.runner.aws("ec2", "terminate-instances", "--instance-ids", instance)

    def verify_build_probe(self, controls):
        """A denied probe counts only with a live control-plane destination baseline."""
        from urllib.parse import urlsplit

        probe = urlsplit(controls["private_probe_url"])
        port = probe.port or (443 if probe.scheme == "https" else 80)
        code = (
            "import socket; "
            f"socket.create_connection({(probe.hostname, port)!r},timeout=5).close(); "
            "print('sema-build-probe-reachable')"
        )
        self.runner.ssm(self.instance("api"), "python3 -c " + shlex.quote(code), timeout=15)
        return {"target": controls["private_probe_url"], "reachable_from": "trusted API host"}

    def verify_build_image(self, controls, manifest):
        """Read the exact private AMI and every attached snapshot before source admission."""
        images = (
            self.runner.aws("ec2", "describe-images", "--image-ids", controls["image"]).get(
                "Images"
            )
            or []
        )
        if len(images) != 1:
            raise ValueError("build image readback lacks one exact image")
        image = images[0]
        tags = {t["Key"]: t["Value"] for t in image.get("Tags", [])}
        expected = {
            "ImageId": controls["image"],
            "OwnerId": controls["account"],
            "State": "available",
            "Architecture": "x86_64",
            "VirtualizationType": "hvm",
            "RootDeviceType": "ebs",
            "RootDeviceName": manifest["root_device"],
            "Public": False,
        }
        if any(image.get(k) != v for k, v in expected.items()) or tags.get(
            "semaphore:build-manifest-sha256"
        ) != controls["ami_manifest_sha256"].removeprefix("sha256:"):
            raise ValueError("build image identity, ingredients or private runtime shape differs")
        permissions = self.runner.aws(
            "ec2",
            "describe-image-attribute",
            "--image-id",
            controls["image"],
            "--attribute",
            "launchPermission",
        )
        if (
            permissions.get("ImageId") != controls["image"]
            or permissions.get("LaunchPermissions") != []
        ):
            raise ValueError("build image has missing or externally shared launch permissions")
        mappings = image.get("BlockDeviceMappings") or []
        if len(mappings) != 1 or mappings[0].get("DeviceName") != manifest["root_device"]:
            raise ValueError("build image must have one bounded EBS root mapping")
        root = mappings[0].get("Ebs") or {}
        if (
            root.get("Encrypted") is not True
            or root.get("VolumeSize") != 40
            or root.get("DeleteOnTermination") is not True
            or not re.fullmatch(r"snap-[0-9a-f]{8,17}", root.get("SnapshotId", ""))
        ):
            raise ValueError("build image root is not encrypted, disposable and bounded")
        snapshots = (
            self.runner.aws("ec2", "describe-snapshots", "--snapshot-ids", root["SnapshotId"]).get(
                "Snapshots"
            )
            or []
        )
        if len(snapshots) != 1 or any(
            snapshots[0].get(k) != v
            for k, v in {
                "SnapshotId": root["SnapshotId"],
                "OwnerId": controls["account"],
                "State": "completed",
                "Encrypted": True,
                "VolumeSize": 40,
            }.items()
        ):
            raise ValueError("build image snapshot identity/encryption readback differs")
        return {
            "image": image,
            "permissions": permissions,
            "snapshots": snapshots,
            "qualification": "ingredients checked; actual RUN/boot evidence required",
        }

    def verify_build_network(self, controls):
        """Prove the independent SG boundary; a guest firewall alone cannot qualify it."""
        rules, token, seen = [], "", set()
        while True:
            args = [
                "ec2",
                "describe-security-group-rules",
                "--filters",
                f"Name=group-id,Values={controls['security_group']}",
                "--no-paginate",
            ]
            if token:
                args += ["--next-token", token]
            page = self.runner.aws(*args)
            rules.extend(page.get("SecurityGroupRules") or [])
            token = page.get("NextToken", "")
            if not token:
                break
            if token in seen:
                raise ValueError("build security group pagination did not advance")
            seen.add(token)
        ingress, egress = [], []
        for rule in rules:
            if rule.get("GroupId") != controls["security_group"] or rule.get("IpProtocol") not in (
                "tcp",
                "6",
            ):
                raise ValueError("unexpected build security group rule scope/protocol")
            if rule.get("GroupOwnerId") != controls["account"]:
                raise ValueError("build security group rule belongs to another account")
            if rule.get("IsEgress") is True:
                if (
                    rule.get("FromPort") != 443
                    or rule.get("ToPort") != 443
                    or not rule.get("CidrIpv4")
                ):
                    raise ValueError("build egress differs from the frozen HTTPS destinations")
                egress.append(rule["CidrIpv4"])
            else:
                if (
                    rule.get("FromPort") != 22
                    or rule.get("ToPort") != 22
                    or rule.get("ReferencedGroupInfo", {}).get("GroupId")
                    != controls["supervisor_security_group"]
                    or any(rule.get(k) for k in ("CidrIpv4", "CidrIpv6", "PrefixListId"))
                ):
                    raise ValueError("build ingress is not restricted to its private supervisor")
                ingress.append(rule)
        expected = [controls["transfer_ipv4"] + "/32", *controls["dependency_ipv4_cidrs"]]
        if len(ingress) != 1 or sorted(egress) != sorted(expected):
            raise ValueError("build security group has missing, duplicate or extra permissions")
        return {"security_group": controls["security_group"], "rules": rules, "verified": True}

    def build_inventory(self, controls, attempt, *, terminate=False):
        """Read every page for one exact build attempt; fault only its verified VM."""
        import hashlib

        if not re.fullmatch(r"bld_[0-9a-f]{64}-f[1-9][0-9]*", attempt):
            raise ValueError("invalid build attempt identity")
        cluster = "plan29-build-" + controls["namespace"]
        token = hashlib.sha256(f"{cluster}/{attempt}".encode()).hexdigest()
        filters = [
            f"Name=tag:semaphore:cluster,Values={cluster}",
            f"Name=tag:semaphore:allocation,Values={token}",
        ]

        def pages(action, key):
            values, seen, next_token = [], set(), ""
            while True:
                args = ["ec2", action, "--filters", *filters, "--no-paginate"]
                if next_token:
                    args += ["--next-token", next_token]
                response = self.runner.aws(*args)
                values.extend(response.get(key) or [])
                next_token = response.get("NextToken", "")
                if not next_token:
                    return values
                if next_token in seen:
                    raise ValueError("provider build inventory pagination repeated a cursor")
                seen.add(next_token)

        reservations = pages("describe-instances", "Reservations")
        instances = []
        for reservation in reservations:
            if reservation.get("OwnerId") != controls["account"]:
                raise ValueError("build inventory returned a foreign account")
            instances.extend(reservation.get("Instances") or [])
        if len(instances) != 1:
            raise ValueError("build attempt lacks one positively identified VM")
        vm = instances[0]
        tags = {tag["Key"]: tag["Value"] for tag in vm.get("Tags", [])}
        if (
            tags.get("semaphore:cluster") != cluster
            or tags.get("semaphore:allocation") != token
            or vm.get("ClientToken") != token
            or vm.get("ImageId") != controls["image"]
            or vm.get("InstanceType") != "c7i.xlarge"
            or vm.get("SubnetId") != controls["subnet"]
            or [g.get("GroupId") for g in vm.get("SecurityGroups", [])]
            != [controls["security_group"]]
            or vm.get("IamInstanceProfile")
            or vm.get("PublicIpAddress")
            or vm.get("MetadataOptions", {}).get("HttpEndpoint") != "disabled"
            or any(
                n.get("Association", {}).get("PublicIp") for n in vm.get("NetworkInterfaces", [])
            )
        ):
            raise ValueError("build VM differs from its isolated credential-free profile")
        evidence = {"attempt_id": attempt, "instances": instances}
        if terminate:
            if vm.get("State", {}).get("Name") != "running":
                raise ValueError("lost-worker fault requires the exact running build VM")
            self.runner.aws("ec2", "terminate-instances", "--instance-ids", vm["InstanceId"])
            evidence["fault"] = "terminate exact running build worker"
            return evidence
        children = {
            "volumes": pages("describe-volumes", "Volumes"),
            "network_interfaces": pages("describe-network-interfaces", "NetworkInterfaces"),
            "addresses": pages("describe-addresses", "Addresses"),
        }
        evidence["children"] = children
        if vm.get("State", {}).get("Name") != "terminated" or any(children.values()):
            raise ValueError("build VM or tagged child cleanup remains unconfirmed")
        evidence["cleanup_confirmed"] = True
        return evidence

    def restart_database(self):
        """Reboot RDS with a Multi-AZ failover; return the time until it is available."""
        started = time.monotonic()
        identifier = f"{self.run_id}-db"
        self.runner.aws(
            "rds", "reboot-db-instance", "--db-instance-identifier", identifier, "--force-failover"
        )
        self.runner.aws(
            "rds", "wait", "db-instance-available", "--db-instance-identifier", identifier
        )
        return round(time.monotonic() - started, 1)

    def database_failover_before(self):
        """Capture provider identity and topology before the combined fault request."""
        if "plan28_dispatch" not in getattr(self.runner, "plan", {}):
            return None
        from rds_failover_evidence import read_database

        remaining = self.seconds_left()
        if remaining <= 0:
            raise TimeoutError("No time left to capture the RDS baseline")
        return read_database(self.runner.aws, f"{self.run_id}-db", timeout=min(30, remaining))

    def database_failover_after(self, before, fault, path):
        """Save and verify the provider transition independently of workload recovery."""
        from rds_failover_evidence import (
            MissingCompletionEvent,
            read_database,
            read_events,
            verify_primary_transition,
        )

        deadline = min(self.runner.deadline, time.monotonic() + 300)
        instance = f"{self.run_id}-db"
        remaining = deadline - time.monotonic()
        if remaining <= 0:
            raise TimeoutError("No time left to observe the RDS transition")
        after = read_database(self.runner.aws, instance, timeout=min(30, remaining))
        # Preserve the primary identity even if the event query fails or publication lags.
        receipt = {"before": before, "after": after, "events": []}
        path.write_text(json.dumps(receipt, indent=2) + "\n")
        while (remaining := deadline - time.monotonic()) > 0:
            receipt["events_through"] = datetime.now(UTC).isoformat()
            receipt["events"] = read_events(
                self.runner.aws,
                instance,
                start=fault["requested_at"],
                end=receipt["events_through"],
                timeout=min(30, remaining),
            )
            raw = (json.dumps(receipt, indent=2) + "\n").encode()
            path.write_bytes(raw)
            try:
                return verify_primary_transition(raw, inputs=self.runner.inputs, fault=fault)
            except MissingCompletionEvent:
                time.sleep(min(5, max(0, deadline - time.monotonic())))
        raise MissingCompletionEvent(
            "RDS failover completion event missing within the phase window"
        )

    def stop_dependency(self, name):
        """Stop ClickHouse on the analytics host; AWS runs the other dependencies."""
        if name != "analytics":
            raise Unsupported(f"AWS runs {name} on staging; it cannot be stopped")
        self.runner.ssm(self.analytics()["instance_id"], "docker stop clickhouse", timeout=120)

    def start_dependency(self, name):
        """Start ClickHouse again and wait until it answers."""
        if name != "analytics":
            raise Unsupported(f"AWS runs {name} on staging; it cannot be stopped")
        host = self.analytics()
        self.runner.ssm(
            host["instance_id"],
            "docker start clickhouse && for i in $(seq 60); do "
            f"curl -fsS --max-time 2 http://{host['private_ip']}:8123/ping >/dev/null && exit 0; "
            "sleep 1; done; exit 1",
            timeout=120,
        )

    def analytics(self):
        """The ClickHouse analytics host (ADR-101, ADR-115)."""
        return self.runner.outputs["services"]["analytics"]

    # -- the operator's own connection ----------------------------------------------------
    def seconds_left(self):
        """Run time left before the teardown reserve."""
        # Combined work and pilot appends reserve their own closeout windows.
        reserve = (
            0
            if self.pilot_append or getattr(self.runner, "plan", {}).get("plan28_dispatch")
            else TEARDOWN_RESERVE_S
        )
        return self.runner.deadline - time.monotonic() - reserve

    def online(self):
        """None when AWS and the API answer, or why not.

        A new public address cannot reach the API (the edge admits only the operator's /32), so
        once AWS answers the rules are moved to it before the API is tried. Any HTTP answer
        from the API counts: only no answer at all means it is unreachable.
        """
        problem = self.aws_problem()
        if problem:
            return problem
        try:
            moved = self.ensure_operator_address()
        except (ValueError, urllib.error.URLError, OSError) as error:
            return f"public address unknown: {str(error)[-120:]}"
        if moved:
            self.address_moves.append(moved)
        try:
            urllib.request.urlopen(self.origin + "/v1/auth/session", timeout=10).close()
        except urllib.error.HTTPError:
            pass  # 401 without a session: the API answered
        except (urllib.error.URLError, OSError) as error:
            text = str(error)
            reason = f"API unreachable: {text[-120:]}"
            # Classify on the full text: the tail alone can lose the [SSL: ...] tag.
            if edge_protocol_error(text):
                # Name what answered instead of the edge, on every such check.
                probe = edge_probe(self.origin)
                # wait_until_online re-classifies this string: keep the [SSL: ...] tag (near
                # the front of a urlopen message) inside the displayed text[:160].
                reason = f"API answered in plain text: {text[:160]}{EDGE_PROBE_MARK} {probe}"
            return reason
        return None

    def aws_problem(self):
        """None when AWS answers with working credentials, or why not."""
        try:
            self.runner.cloud.run(
                ["aws", "sts", "get-caller-identity", "--output", "json"], timeout=30
            )
        except (RuntimeError, subprocess.TimeoutExpired) as error:
            text = str(error)
            if credentials_expired(text):
                return "AWS credentials expired"
            if connectivity_error(text) or isinstance(error, subprocess.TimeoutExpired):
                return "AWS unreachable"
            return f"AWS refused the identity check: {text[-160:]}"
        return None

    def ensure_operator_address(self, *, current=None, timeout=None):
        """Move the operator rules to this machine's address if it changed; return the move.

        Terraform owns the rules, so the final destroy still removes them.
        """
        if self.pilot_append:
            return None
        if current is None:
            current = f"{ipaddress.IPv4Address(public_address())}/32"
        if current == self.operator_cidr:
            return None
        print(f"staging: moving the operator rules to {current}", file=sys.stderr, flush=True)
        targets = [f"-target={rule}" for rule in OPERATOR_RULES]
        self.runner.tf(
            "apply",
            "-input=false",
            "-auto-approve",
            "-var-file=w0.tfvars.json",
            f"-var=operator_cidr={current}",
            *targets,
            **({"timeout": timeout} if timeout is not None else {}),
        )
        moved = {"from": self.operator_cidr, "to": current, "rules": OPERATOR_RULES}
        self.operator_cidr = current
        return moved

    def api_access_snapshot(self, deadline):
        """Compare the operator path, the public target group, and loopback on the API host."""

        def remaining():
            return deadline - time.monotonic()

        evidence = {"at": datetime.now(UTC).isoformat(), "configured_cidr": self.operator_cidr}
        if remaining() < 1:
            return evidence
        try:
            with urllib.request.urlopen(
                self.origin + "/v1/auth/session", timeout=min(5, remaining())
            ) as reply:
                evidence["public_api"] = {"status": reply.status}
        except urllib.error.HTTPError as error:
            evidence["public_api"] = {"status": error.code}
            error.close()
        except (urllib.error.URLError, OSError) as error:
            cause = getattr(error, "reason", error)
            classes = (
                (socket.gaierror, "dns"),
                (ssl.SSLError, "tls"),
                (TimeoutError, "deadline"),
                (ConnectionError, "connect"),
            )
            evidence["public_api"] = {
                "class": next(
                    (label for kind, label in classes if isinstance(cause, kind)), "transport"
                )
            }
        group = self.runner.outputs.get("target_groups", {}).get("public-api")
        if group and remaining() >= 1:
            try:
                data = json.loads(
                    self.runner.aws(
                        "elbv2",
                        "describe-target-health",
                        "--target-group-arn",
                        group,
                        timeout=min(8, remaining()),
                    )
                )
                evidence["alb_targets"] = [
                    {
                        "state": row["TargetHealth"]["State"],
                        "reason": row["TargetHealth"].get("Reason"),
                    }
                    for row in data["TargetHealthDescriptions"]
                ]
            except (
                RuntimeError,
                ValueError,
                KeyError,
                OSError,
                subprocess.TimeoutExpired,
            ) as error:
                evidence["alb_probe_error"] = type(error).__name__
        if remaining() >= 5:
            try:
                result = self.runner.ssm(
                    self.runner.outputs["services"]["api"]["instance_id"],
                    "curl --silent --max-time 4 --output /dev/null --write-out '%{http_code}' "
                    "http://127.0.0.1:8080/v1/auth/session",
                    timeout=30,
                    wait_timeout=min(18, remaining()),
                ).strip()
                evidence["api_host"] = (
                    {"status": int(result)}
                    if re.fullmatch(r"[1-5][0-9]{2}", result)
                    else {"class": "invalid_probe_response"}
                )
            except (RuntimeError, OSError, subprocess.TimeoutExpired, KeyError) as error:
                evidence["api_host"] = {"class": type(error).__name__}
        return evidence

    def recover_release_access(self, deadline, *, diagnose):
        """Reconcile the existing operator /32 before another read-only release check."""
        record = (
            self.api_access_snapshot(min(deadline - 10, time.monotonic() + 31)) if diagnose else {}
        )
        left = deadline - time.monotonic()
        if left < 11:
            return record
        try:
            current = f"{ipaddress.IPv4Address(public_address())}/32"
            record["observed_cidr"] = current
            left = deadline - time.monotonic()
            if current != self.operator_cidr and left >= 1:
                move = self.ensure_operator_address(current=current, timeout=min(45, left))
                if move:
                    self.address_moves.append(move)
                    record["operator_cidr_move"] = move
        except (RuntimeError, ValueError, OSError, subprocess.TimeoutExpired) as error:
            record["address_recheck_error"] = type(error).__name__
        return record

    def before_workload(self):
        """Recheck the operator's address before each workload; report any move since the last."""
        moved = self.ensure_operator_address()
        if moved:
            self.address_moves.append(moved)
        moves, self.address_moves = self.address_moves, []
        return {"operator_cidr": moves} if moves else {}

    def release_leftovers(self):
        """Suspend every app an interrupted attempt left running, and wait for its workers.

        Two such apps held 2 of the 3 workers in the second staging run until suspended by
        hand. Only this run's organizations are touched.
        """
        try:
            orgs = self.api("org", "list")
        except RuntimeError as error:
            if not sign_in_required(error):
                raise
            self.sign_in()
            orgs = self.api("org", "list")
        suspended, failed = [], []
        for org in rows(orgs):
            if not str(org.get("name", "")).startswith(self.run_id):
                continue
            for app in rows(self.api("app", "list", "--org", org["id"])):
                name = app.get("app") or app.get("name")
                if not name or app.get("admission_mode") == "suspended":
                    continue
                try:
                    self.api("app", "suspend", "--org", org["id"], "--name", name)
                    suspended.append(f"{org['id']}/{name}")
                except RuntimeError as error:
                    failed.append({"app": f"{org['id']}/{name}", "error": str(error)[-200:]})
        deadline = time.monotonic() + LEFTOVER_RELEASE_S
        live = self.live_allocations()
        while live and time.monotonic() < deadline:
            time.sleep(5)
            live = self.live_allocations()
        return {"suspended": suspended, "failed": failed, "still_live": live}

    def live_allocations(self):
        """Allocations still holding or starting a worker."""
        return [
            row["allocation_id"]
            for row in self.allocations()
            if row.get("state") in ("intent", "unknown", "running", "terminating")
        ]

    # -- observation -----------------------------------------------------------------------
    def verify_comparison_scrapes(self, window=None):
        """Check the paired comparison's scrape evidence before load and over its measurement."""
        if (
            getattr(self.runner, "plan", {}).get("plan28_dispatch", {}).get("window")
            != "comparison"
        ):
            return None
        if window is None:
            # A newly started collector needs to scrape before the check boundary.
            start = end = time.time() + 2 * METRICS_SCRAPE_INTERVAL_S
        else:
            start, end = (
                datetime.fromisoformat(window[key]).timestamp() for key in ("start", "end")
            )
        evidence = self.metrics.verify_window(start, end)
        if window is None:
            (self.dir / "metrics-preflight.json").write_text(json.dumps(evidence, indent=2) + "\n")
            print(
                f"staging: healthy Prometheus scrapes for {', '.join(sorted(evidence))}", flush=True
            )
        return evidence

    def verify_comparison_report(self, outcome):
        """Require the platform series and all report sources for a measured comparison."""
        if (
            getattr(self.runner, "plan", {}).get("plan28_dispatch", {}).get("window")
            != "comparison"
        ):
            return
        evidence = self.verify_comparison_scrapes(outcome["window"])
        outcome["scrape_coverage"] = evidence
        report = json.loads(Path(outcome["report"]["json"]).read_text())
        if report.get("source_errors") or not report.get("platform"):
            raise RuntimeError("staging metrics: comparison report has incomplete sources")
        services = report.get("services") or {}
        for name in evidence:
            if not {"avg_cpu_percent", "peak_rss_mib"} <= services.get(name, {}).keys():
                raise RuntimeError(f"staging metrics: missing process metrics for {name}")

    def prometheus_url(self):
        """The local Prometheus that scrapes the staging services."""
        return self.metrics.url

    def sampler(self):
        """No host sampler: services and CloudWatch report resources."""
        return None  # services report their own CPU and memory; CloudWatch has the hosts

    def reset_database_statistics(self):
        """Reset RDS statement statistics through the operator API."""
        if not self.pilot_append:
            caps.statements_reset(self)

    def database_top(self):
        """RDS's slowest statements through the operator API."""
        return caps.statements_top(self)

    def cloud_metrics(self, start, end):
        """CloudWatch over the window: RDS, the load balancer and every instance."""
        from cloudwatch import collect

        return collect(self.runner, self, start, end)

    def describe(self):
        """The instance types, counts and database the numbers ran on."""
        capacity = self.runner.inputs["capacity"]
        tf = self.runner.inputs["terraform"]
        return {
            "region": self.runner.region,
            "service_type": capacity["service_instance_type"],
            "relay_type": capacity["relay_instance_type"],
            "worker_type": capacity["worker_instance_type"],
            "workers": capacity["peak_worker_count"],
            "gateways": capacity["gateway_count"],
            "database": tf["postgres_instance_class"],
            "postgres": tf["postgres_version"],
        }


def rows(data):
    """The list in a CLI reply: the reply itself, or its one list field."""
    if isinstance(data, list):
        return data
    if isinstance(data, dict):
        for value in data.values():
            if isinstance(value, list):
                return value
    return []


def sign_in_required(error):
    """The CLI reports both an empty local session store and an API refusal."""
    detail = str(error)
    return "401" in detail or "no CLI session for this origin" in detail
