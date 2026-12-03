"""Run the whole platform locally, drive a workload through the real CLI, and report (Plan 20).

    python3 infra/localstack/stack.py up                   # start, then wait for Ctrl-C
    python3 infra/localstack/stack.py run --workload suite   # every phase 2 workload, one sign-in

Everything the run starts carries its run ID: Docker resources through the Compose project and
the workers' allocation labels, processes through this supervisor. Teardown runs on exit, on
Ctrl-C and on SIGTERM, and verifies that nothing is left. Credentials stay in this process's
memory and its children's environments; only the throwaway test CA and certificates are files.
"""

import argparse
import base64
import contextlib
import getpass
import hashlib
import json
import os
import secrets
import shlex
import shutil
import signal
import ssl
import subprocess
import sys
import time
import urllib.parse
import urllib.request
from datetime import UTC, datetime
from pathlib import Path

HERE = Path(__file__).resolve().parent
ROOT = HERE.parents[1]
sys.path.insert(0, str(HERE))

import target  # noqa: E402
from concurrency import R4  # noqa: E402
from mvp_data import R3  # noqa: E402
from resilience_faults import R5  # noqa: E402
from workloads import (  # noqa: E402
    FAULTS,
    MORE_FAULTS,
    SUITE,
    WORKLOADS,
    collect_launch_inputs,
    run_suite,
)

HOSTNAME = "api.sema.localhost"
# A gateway stop as on staging (ADR-094): readiness fails for two edge checks, then live
# sessions drain. STOP_TIMEOUT_S covers both before teardown falls back to SIGKILL.
GATEWAY_READINESS_WAIT = "10s"
GATEWAY_DRAIN = "30s"
STOP_TIMEOUT_S = 60

PORTS = {
    "api": 8080,
    "gateway-a": 8081,
    "gateway-b": 8082,
    "edge": 8443,
    "postgres": 55432,
    "clickhouse": 8124,
    "minio": 9200,
    "minio-console": 9201,
    "registry": 5001,
    "prometheus": 9090,
    "grafana": 3000,
    "turn-control": 8099,
    "browser-driver": 8783,
    "downloads": 8791,
}
METRICS = {
    "api": 9101,
    "gateway-a": 9102,
    "gateway-b": 9103,
    "controller": 9104,
    "turn": 9105,
}
# Per-session TURN listener ports for browser WebRTC (UDP, and TCP for TURN over TLS).
TURN_PORTS = "49200-49299"
# R6 local fleet: two placements of local workers standing in for two clouds. The prices
# mirror the staging catalog's order (AWS t2.small cheaper than the Nebius CPU VM).
LOCAL_PLACEMENTS = {
    "aws-sim": {"provider": "local-aws", "price": 23000, "cap": 2},
    "nebius-sim": {"provider": "local-nebius", "price": 30000, "cap": 2},
}
# MC-05 locally: the simulated Nebius placement keeps its own versioned MinIO bucket and
# registry repository, so the placement-copy path runs without Nebius (ADR-112).
COPY_PLACEMENT = "nebius-sim"
PLACEMENT_BUCKET = "sema-local-artifacts-nebius"
PLACEMENT_S3_ENV = "SEMA_ARTIFACT_PLACEMENT_S3"
PLACEMENT_REGISTRY_ENV = "SEMA_ARTIFACT_PLACEMENT_REGISTRY"
ASSETS = ROOT / "dist/w0-assets-20261116-provider"
AUTH0_CONFIG = ROOT / "dist/w0-config-20261116.json"
AWS_CLI = ROOT / "dist/w0-aws-cli/aws"
# Local workers are Docker containers; this nominal hourly price makes their cost visible.
LOCAL_WORKER_PRICE_MICROS = 23000
MINIO = ROOT / "dist/localstack/bin/minio"
CHROME = "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome"
BUCKET = "sema-local-artifacts"


def quiet(command, **options):
    """Run a helper command; on failure, raise with the end of its error output."""
    result = subprocess.run([str(c) for c in command], capture_output=True, **options)
    if result.returncode:
        tail = result.stderr or result.stdout or b""
        tail = tail.decode(errors="replace") if isinstance(tail, bytes) else tail
        raise RuntimeError(
            f"{Path(str(command[0])).name} {command[1] if len(command) > 1 else ''} "
            f"exited {result.returncode}: {tail.strip()[-800:]}"
        )
    return result


def log(message):
    """Progress goes to stderr; a closed terminal must not stop teardown."""
    with contextlib.suppress(OSError):
        print(f"[{datetime.now(UTC):%H:%M:%S}] {message}", file=sys.stderr, flush=True)


@contextlib.contextmanager
def shielded():
    """Let teardown finish through repeated Ctrl-C, SIGTERM or a closed terminal."""
    names = (signal.SIGINT, signal.SIGTERM, signal.SIGHUP)
    previous = {
        n: signal.signal(
            n, lambda n, _f: log(f"teardown running; ignoring {signal.Signals(n).name}")
        )
        for n in names
    }
    try:
        yield
    finally:
        for number, handler in previous.items():
            signal.signal(number, handler)


class Stack:
    """One local stack: its run directory, generated secrets, containers and processes.

    It is the local target (target.Target): it allows every fault, as nothing here is shared.
    """

    name = "local"
    faults = target.FAULTS
    max_workers = 8
    boot_allowance_s = 0  # local workers start in seconds
    assets = ASSETS  # the pinned fixture pack: specs, bundle and image archives

    def __init__(self, run_id, fleet=False, rehearsal=False):
        """Name the run and generate its throwaway secrets in memory.

        With fleet, one controller places workers across two local placements standing in for
        two clouds (R6), and the stack can make either refuse. With rehearsal, the stack also
        runs the platform registry and a local download origin, so a person can follow
        docs/quickstart.md against it (Plan 26 J7).
        """
        self.run_id = run_id
        self.rehearsal = rehearsal
        self.registry_password = secrets.token_hex(16)
        self.placements = dict(LOCAL_PLACEMENTS) if fleet else {}
        self.copy_placement = COPY_PLACEMENT if fleet else None
        if fleet:
            self.faults = target.FAULTS | {
                target.PLACEMENTS,
                target.REFUSE_PLACEMENT,
                target.PLACEMENT_COPIES,
            }
        self.dir = ROOT / "dist/localstack/runs" / run_id
        self.tls = self.dir / "tls"
        self.bin = self.dir / "bin/sema-app"
        self.project = f"sema-local-{run_id}"
        self.processes, self.launch = {}, {}
        self.origin = f"https://{HOSTNAME}:{PORTS['edge']}"
        self.console_origin = self.origin
        self.ca_bundle = self.tls / "ca.pem"
        self.api_url = f"http://127.0.0.1:{PORTS['api']}"
        # Throwaway local values, never written to disk.
        self.admin_token = secrets.token_hex(32)
        self.turn_token = secrets.token_hex(32)
        self.pg_password = secrets.token_hex(16)
        self.clickhouse_password = secrets.token_hex(16)
        self.minio_user, self.minio_password = "sema" + secrets.token_hex(4), secrets.token_hex(20)
        self.app_key, self.org_key = secrets.token_hex(32), secrets.token_hex(32)
        self.started = False

    # -- helpers ----------------------------------------------------------------------------
    @property
    def clickhouse_url(self):
        """The run's ClickHouse HTTP endpoint."""
        return f"http://127.0.0.1:{PORTS['clickhouse']}"

    @property
    def dsn(self):
        """The platform's PostgreSQL connection string."""
        return f"postgresql://sema:{self.pg_password}@127.0.0.1:{PORTS['postgres']}/sema?sslmode=disable"

    def compose_env(self):
        """Variables the Compose file and Caddyfile read."""
        return {
            **os.environ,
            "SEMA_LOCAL_PROJECT": self.project,
            "SEMA_LOCAL_PG_PASSWORD": self.pg_password,
            "SEMA_LOCAL_CLICKHOUSE_PASSWORD": self.clickhouse_password,
            "SEMA_LOCAL_HOSTNAME": HOSTNAME,
            "SEMA_LOCAL_GATEWAYS": " ".join(
                f"host.docker.internal:{PORTS[g]}" for g in ("gateway-a", "gateway-b")
            ),
            "SEMA_LOCAL_TLS_DIR": str(self.tls),
            "SEMA_LOCAL_PROMETHEUS_CONFIG": str(self.dir / "prometheus.yml"),
            **{f"SEMA_LOCAL_{k.upper().replace('-', '_')}_PORT": str(v) for k, v in PORTS.items()},
        }

    def compose(self, *args, check=True):
        """Run docker compose for this run's project."""
        return subprocess.run(
            ["docker", "compose", "-f", str(HERE / "compose.yml"), *args],
            env=self.compose_env(),
            check=check,
            capture_output=True,
            text=True,
        )

    def service_env(self, **extra):
        """Environment for a platform process, without the caller's SEMA_ or AWS_ settings."""
        env = {k: v for k, v in os.environ.items() if not k.startswith(("SEMA_", "AWS_"))}
        env.update(SEMA_APP_DSN=self.dsn, SEMA_APP_ADMIN_TOKEN=self.admin_token, **extra)
        return env

    def start(self, name, *args, env):
        """Start one platform process in its own session, logging to logs/<name>.log."""
        self.launch[name] = (args, env)
        log_file = (self.dir / "logs" / f"{name}.log").open("ab")
        process = subprocess.Popen(
            [str(self.bin), *args],
            cwd=ROOT,
            env=env,
            stdout=log_file,
            stderr=subprocess.STDOUT,
            start_new_session=True,
        )
        self.processes[name] = process
        return process

    def kill(self, name):
        """Kill a platform process at once, as a crashed host would lose it (fault workloads)."""
        process = self.processes[name]
        if process.poll() is None:
            os.killpg(process.pid, signal.SIGKILL)
            process.wait()

    def restart(self, name, extra_args=(), extra_env=None):
        """Start a killed platform process again, with its original arguments by default.

        Extra arguments and environment apply to this start only; the original launch is kept
        so a later plain restart restores it. MinIO restarts on its kept data directory.
        """
        if name == "minio":
            return self.start_minio()
        return self._restart(name, extra_args, extra_env)

    def _restart(self, name, extra_args=(), extra_env=None):
        args, env = self.launch[name]
        process = self.start(name, *args, *extra_args, env={**env, **(extra_env or {})})
        self.launch[name] = (args, env)
        return process

    def docker(self, action, service):
        """Stop or start one of the run's infrastructure containers."""
        quiet(["docker", action, f"{self.project}-{service}-1"])

    def sql(self, query):
        """Run one read query in the platform database and return its rows as tuples."""
        result = quiet(
            [
                "docker",
                "exec",
                f"{self.project}-postgres-1",
                "psql",
                "-U",
                "sema",
                "-d",
                "sema",
                "-At",
                "-F",
                "\t",
                "-c",
                query,
            ],
            text=True,
        )
        return [tuple(line.split("\t")) for line in result.stdout.splitlines() if line]

    def wait(self, label, ready, timeout=120):
        """Wait until ready() is true, failing early if a platform process exits."""
        deadline = time.monotonic() + timeout
        while not ready():
            for name, process in self.processes.items():
                if process.poll() is not None and not getattr(self, "faulting", False):
                    raise RuntimeError(f"{name} exited ({process.returncode}); see logs/{name}.log")
            if time.monotonic() > deadline:
                raise TimeoutError(f"{label} not ready in {timeout}s")
            time.sleep(0.5)

    def tls_context(self):
        """A TLS context that trusts only the run's test CA."""
        return ssl.create_default_context(cafile=str(self.tls / "ca.pem"))

    def reachable(self, url, context=None):
        """Report whether the URL answers HTTP at all."""
        try:
            with urllib.request.urlopen(url, timeout=3, context=context):
                return True
        except urllib.error.HTTPError:
            return True
        except OSError:
            return False

    # -- up ---------------------------------------------------------------------------------
    def up(self, auth0):
        """Build sema-app and start every component, in dependency order."""
        for directory in ("logs", "tls", "bin", "ingress", "workers", "minio"):
            (self.dir / directory).mkdir(parents=True, exist_ok=True)
        os.chmod(self.dir, 0o700)
        self.started = True
        log(f"run {self.run_id} in {self.dir.relative_to(ROOT)}")
        # The API serves the console on its origin, as on staging (ADR-096): build the console
        # first, then embed it.
        log("building the web console")
        quiet(["npm", "run", "build"], cwd=ROOT / "console")
        log("building sema-app")
        subprocess.run(
            ["go", "build", "-tags", "console", "-o", str(self.bin), "./cmd/sema-app"],
            cwd=ROOT,
            check=True,
        )
        self.certificates()
        self.prometheus_config()
        log("starting PostgreSQL, ClickHouse and the registry")
        self.compose("up", "-d", "--wait", "postgres", "clickhouse", "registry")
        self.minio()
        log("applying migrations")
        quiet([self.bin, "migrate"], cwd=ROOT, env=self.service_env())
        if self.placements:
            # The API reads the same catalog as the controller for placement grant routing.
            self.write_provider_catalog()
        self.platform(auth0)
        log("starting the edge, Prometheus, Grafana and cAdvisor")
        self.compose("up", "-d", "edge", "prometheus", "grafana", "cadvisor")
        self.wait("edge", lambda: self.reachable(self.origin + "/", self.tls_context()))
        log(f"stack ready: API {self.origin}  Grafana http://127.0.0.1:{PORTS['grafana']}")
        if self.rehearsal:
            self.serve_downloads()
            self.write_rehearsal_env()

    @property
    def download_origin(self):
        """The rehearsal's stand-in for the public download origin (J8 picks the real one)."""
        return f"http://127.0.0.1:{PORTS['downloads']}"

    def serve_downloads(self):
        """Build a release of this checkout and serve it, with /install, on loopback."""
        log("building the CLI release for the local download origin")
        downloads = self.dir / "downloads"
        quiet(
            [
                sys.executable,
                ROOT / "tools/build_cli_release.py",
                "v0.0.0-rehearsal",
                "--output",
                downloads,
                "--download-url",
                self.download_origin,
                "--api-url",
                self.origin,
                "--latest",
            ],
            cwd=ROOT,
            timeout=900,
        )
        log_file = (self.dir / "logs/downloads.log").open("ab")
        self.processes["downloads"] = subprocess.Popen(
            [
                sys.executable,
                "-m",
                "http.server",
                str(PORTS["downloads"]),
                "--bind",
                "127.0.0.1",
                "--directory",
                str(downloads),
            ],
            stdout=log_file,
            stderr=subprocess.STDOUT,
            start_new_session=True,
        )
        self.wait("download origin", lambda: self.reachable(self.download_origin + "/install"))

    def write_rehearsal_env(self):
        """Write the one file a person sources before following the quickstart locally.

        It holds paths only, no secrets: the test CA, the sign-in browser trusting it, and an
        install directory and CLI profile inside this run, so the rehearsal leaves the
        person's own PATH, shell startup file and remembered CLI context untouched.
        """
        install_dir = self.dir / "install-bin"
        env = self.cli_env(profile=f"rehearsal-{self.run_id}")
        lines = [
            "# Plan 26 J7 rehearsal: source this in a new terminal, then follow the quickstart.",
            f"# Use {self.download_origin} wherever the quickstart says <download-origin>.",
            f"export SEMA_CA_BUNDLE={shlex.quote(env['SEMA_CA_BUNDLE'])}",
            f"export BROWSER={shlex.quote(env['BROWSER'])}",
            f"export SEMA_CLI_PROFILE={shlex.quote(env['SEMA_CLI_PROFILE'])}",
            f"export SEMA_INSTALL_DIR={shlex.quote(str(install_dir))}",
            "export SEMA_NO_MODIFY_PATH=1",
            f'export PATH={shlex.quote(str(install_dir))}:"$PATH"',
            "",
        ]
        path = self.dir / "rehearsal.env"
        path.write_text("\n".join(lines))
        log(f"rehearsal ready. In a new terminal: source {path}")
        log(f"then follow docs/quickstart.md; <download-origin> is {self.download_origin}")

    def certificates(self):
        """A throwaway CA for the edge hostname, and the platform's worker ingress CA."""
        log("generating the local test CA and certificates")
        t = self.tls
        # Named-curve keys and explicit key identifiers and usages, so strict X.509
        # verification (Python 3.13+, VERIFY_X509_STRICT) accepts the chain with any openssl.
        ec = [
            "-newkey",
            "ec",
            "-pkeyopt",
            "ec_paramgen_curve:P-256",
            "-pkeyopt",
            "ec_param_enc:named_curve",
            "-nodes",
        ]
        (t / "ca.cnf").write_text(
            "[req]\ndistinguished_name = dn\nx509_extensions = ca\nprompt = no\n"
            f"[dn]\nCN = Semaphore local test CA {self.run_id}\n"
            "[ca]\nbasicConstraints = critical,CA:TRUE,pathlen:0\n"
            "keyUsage = critical,keyCertSign,cRLSign\nsubjectKeyIdentifier = hash\n"
        )
        quiet(
            [
                "openssl",
                "req",
                "-x509",
                "-config",
                t / "ca.cnf",
                *ec,
                "-days",
                "2",
                "-keyout",
                t / "ca-key.pem",
                "-out",
                t / "ca.pem",
            ]
        )
        quiet(
            [
                "openssl",
                "req",
                *ec,
                "-subj",
                f"/CN={HOSTNAME}",
                "-keyout",
                t / "edge-key.pem",
                "-out",
                t / "edge.csr",
            ]
        )
        (t / "edge.ext").write_text(
            f"subjectAltName=DNS:{HOSTNAME}\nextendedKeyUsage=serverAuth\n"
            "basicConstraints=critical,CA:FALSE\nkeyUsage=critical,digitalSignature\n"
            "subjectKeyIdentifier=hash\nauthorityKeyIdentifier=keyid:always\n"
        )
        quiet(
            [
                "openssl",
                "x509",
                "-req",
                "-in",
                t / "edge.csr",
                "-CA",
                t / "ca.pem",
                "-CAkey",
                t / "ca-key.pem",
                "-CAcreateserial",
                "-days",
                "2",
                "-extfile",
                t / "edge.ext",
                "-out",
                t / "edge.pem",
            ]
        )
        os.chmod(t / "edge-key.pem", 0o644)  # read by the edge container's own user
        public = quiet(["openssl", "x509", "-in", t / "edge.pem", "-pubkey", "-noout"]).stdout
        spki = quiet(["openssl", "pkey", "-pubin", "-outform", "der"], input=public).stdout
        self.spki = base64.b64encode(hashlib.sha256(spki).digest()).decode()
        ingress = self.dir / "ingress"
        quiet([self.bin, "ingress-ca", "init", "--dir", ingress / "ca", "--days", "2"])
        quiet(
            [
                self.bin,
                "ingress-ca",
                "gateway-cert",
                "--ca-dir",
                ingress / "ca",
                "--out-dir",
                ingress / "gateway",
                "--days",
                "2",
            ]
        )

    def prometheus_config(self):
        """Write the scrape configuration for the platform processes and cAdvisor."""
        targets = [f"host.docker.internal:{port}" for port in METRICS.values()]
        (self.dir / "prometheus.yml").write_text(
            "global:\n  scrape_interval: 2s\n  evaluation_interval: 2s\n"
            "scrape_configs:\n"
            "  - job_name: platform\n    static_configs:\n"
            + "".join(
                f"      - targets: ['host.docker.internal:{port}']\n"
                f"        labels: {{component: {name}}}\n"
                for name, port in METRICS.items()
            )
            + "  - job_name: containers\n    static_configs:\n      - targets: ['cadvisor:8080']\n"
        )
        del targets

    def minio(self):
        """Start MinIO on loopback and create the versioned artifact buckets."""
        log("starting MinIO")
        self.start_minio()
        self._create_bucket(BUCKET)
        if self.copy_placement:
            self._create_bucket(PLACEMENT_BUCKET)

    def start_minio(self):
        """Start the MinIO process; its data directory survives a restart (fault workloads)."""
        env = {
            **os.environ,
            "MINIO_ROOT_USER": self.minio_user,
            "MINIO_ROOT_PASSWORD": self.minio_password,
            "MINIO_BROWSER": "off",
        }
        log_file = (self.dir / "logs/minio.log").open("ab")
        self.processes["minio"] = subprocess.Popen(
            [
                str(MINIO),
                "server",
                str(self.dir / "minio"),
                "--address",
                f"127.0.0.1:{PORTS['minio']}",
                "--console-address",
                f"127.0.0.1:{PORTS['minio-console']}",
            ],
            env=env,
            stdout=log_file,
            stderr=subprocess.STDOUT,
            start_new_session=True,
        )
        endpoint = f"http://127.0.0.1:{PORTS['minio']}"
        self.wait("MinIO", lambda: self.reachable(endpoint + "/minio/health/live"))

    def _create_bucket(self, name):
        """Create one versioned artifact bucket."""
        endpoint = f"http://127.0.0.1:{PORTS['minio']}"
        aws = {
            **os.environ,
            "AWS_ACCESS_KEY_ID": self.minio_user,
            "AWS_SECRET_ACCESS_KEY": self.minio_password,
            "AWS_DEFAULT_REGION": "us-east-1",
            "AWS_EC2_METADATA_DISABLED": "true",
        }
        for variable in ("AWS_PROFILE", "AWS_SESSION_TOKEN", "AWS_CONFIG_FILE"):
            aws.pop(variable, None)
        base = [str(AWS_CLI), "--endpoint-url", endpoint, "s3api"]
        quiet([*base, "create-bucket", "--bucket", name], env=aws)
        quiet(
            [
                *base,
                "put-bucket-versioning",
                "--bucket",
                name,
                "--versioning-configuration",
                "Status=Enabled",
            ],
            env=aws,
        )

    def artifact_env(self):
        """The platform artifact store the API serves and the controller copies from."""
        return {
            "SEMA_ARTIFACT_S3_BUCKET": BUCKET,
            "SEMA_ARTIFACT_S3_REGION": "us-east-1",
            "SEMA_ARTIFACT_S3_ENDPOINT": f"http://127.0.0.1:{PORTS['minio']}",
            "SEMA_ARTIFACT_S3_CREDENTIALS": "keys",
            "SEMA_ARTIFACT_S3_ACCESS_KEY": self.minio_user,
            "SEMA_ARTIFACT_S3_SECRET_KEY": self.minio_password,
        }

    def placement_env(self):
        """Process-only credentials for the copy placement's own MinIO store and registry."""
        if not self.copy_placement:
            return {}
        return {
            f"{PLACEMENT_S3_ENV}_CREDENTIALS": "keys",
            f"{PLACEMENT_S3_ENV}_ACCESS_KEY": self.minio_user,
            f"{PLACEMENT_S3_ENV}_SECRET_KEY": self.minio_password,
            f"{PLACEMENT_REGISTRY_ENV}_USERNAME": "sema-local",
            f"{PLACEMENT_REGISTRY_ENV}_PASSWORD": "sema-local",
        }

    def platform_registry_env(self):
        """The ADR-118 platform registry on the local registry, for a rehearsal's deploy.

        The local registry has no login of its own; the API still issues these as the push
        credential, as it issues a short-lived ECR credential when hosted.
        """
        if not self.rehearsal:
            return {}
        return {
            "SEMA_PLATFORM_REGISTRY": f"127.0.0.1:{PORTS['registry']}",
            "SEMA_PLATFORM_REGISTRY_USERNAME": "sema-local",
            "SEMA_PLATFORM_REGISTRY_PASSWORD": self.registry_password,
        }

    def platform(self, auth0):
        """Start the API, both gateways and the controller as staging configures them."""
        ingress = self.dir / "ingress"
        api_env = self.service_env(
            SEMA_APP_SECRET_KEY=self.app_key,
            SEMA_APP_ORG_SECRET_KEY=self.org_key,
            SEMA_OIDC_ISSUER=auth0["issuer"],
            SEMA_OIDC_CLIENT_ID=auth0["client_id"],
            SEMA_OIDC_CLIENT_SECRET=auth0["client_secret"],
            SEMA_OIDC_PILOT_SUBJECTS=json.dumps([auth0["subject"]]),
            SEMA_PUBLIC_ORIGIN=self.origin,
            SEMA_WORKER_LOCAL_IDENTITY="1",
            SEMA_WORKER_INGRESS_CA_CERT=str(ingress / "ca/ca.pem"),
            SEMA_WORKER_INGRESS_CA_KEY=str(ingress / "ca/ca-key.pem"),
            SEMA_CLICKHOUSE_USER="sema",
            SEMA_CLICKHOUSE_PASSWORD=self.clickhouse_password,
            **self.artifact_env(),
            **self.placement_env(),
            **self.platform_registry_env(),
            **(
                {"SEMA_ARTIFACT_PLACEMENT_CATALOG": str(self.dir / "providers.json")}
                if self.copy_placement
                else {}
            ),
        )
        log("starting the API")
        self.start(
            "api",
            "api",
            "--listen",
            f"127.0.0.1:{PORTS['api']}",
            "--hosted-organizations",
            "--clickhouse-url",
            self.clickhouse_url,
            "--clickhouse-database",
            "sema",
            "--metrics-listen",
            f"127.0.0.1:{METRICS['api']}",
            env=api_env,
        )
        self.wait("API", lambda: self.reachable(self.api_url + "/"))
        log("starting the TURN relay")
        self.start(
            "turn",
            "turn-relay",
            "--public-host",
            "127.0.0.1",
            "--listen-ip",
            "127.0.0.1",
            "--relay-ip",
            "127.0.0.1",
            "--ports",
            TURN_PORTS,
            "--control",
            f"127.0.0.1:{PORTS['turn-control']}",
            "--metrics-listen",
            f"127.0.0.1:{METRICS['turn']}",
            env=self.service_env(SEMA_TURN_CONTROL_TOKEN=self.turn_token),
        )
        for name in ("gateway-a", "gateway-b"):
            log(f"starting {name}")
            self.start(
                name,
                "durable-gateway",
                "--id",
                f"{name}-{self.run_id}",
                "--listen",
                f"127.0.0.1:{PORTS[name]}",
                "--session-grants",
                "--turn-control-url",
                f"http://127.0.0.1:{PORTS['turn-control']}",
                "--allowed-origins",
                f"http://127.0.0.1:{PORTS['browser-driver']}",
                # The staging stop (ADR-094): the edge's checks see /readyz fail first.
                "--readiness-wait",
                GATEWAY_READINESS_WAIT,
                "--drain-timeout",
                GATEWAY_DRAIN,
                "--metrics-listen",
                f"127.0.0.1:{METRICS[name]}",
                env=self.service_env(
                    SEMA_TURN_CONTROL_TOKEN=self.turn_token,
                    SEMA_GATEWAY_INGRESS_CA=str(ingress / "gateway/ca.pem"),
                    SEMA_GATEWAY_INGRESS_CERT=str(ingress / "gateway/gateway.pem"),
                    SEMA_GATEWAY_INGRESS_KEY=str(ingress / "gateway/gateway-key.pem"),
                ),
            )
        log("starting the controller with local workers")
        self.start(
            "controller",
            "controller",
            "--id",
            f"controller-{self.run_id}",
            "--cluster",
            self.run_id,
            *self.provider_args(),
            "--clickhouse-url",
            self.clickhouse_url,
            "--clickhouse-database",
            "sema",
            "--work-dir",
            str(self.dir / "workers"),
            "--max-allocations",
            "4",
            "--metrics-listen",
            f"127.0.0.1:{METRICS['controller']}",
            env=self.service_env(
                SEMA_API_URL=self.api_url,
                SEMA_CLICKHOUSE_USER="sema",
                SEMA_CLICKHOUSE_PASSWORD=self.clickhouse_password,
                **self.artifact_env(),
                **self.placement_env(),
            ),
        )
        self.wait(
            "platform metrics",
            lambda: all(
                self.reachable(f"http://127.0.0.1:{port}/metrics") for port in METRICS.values()
            ),
        )

    def check(self):
        """Confirm the edge reaches the API and Prometheus scrapes every component."""
        from report import prometheus

        # Without its PKCE parameters the API answers 400: proof the edge reached the API over TLS.
        try:
            with urllib.request.urlopen(
                self.origin + "/v1/auth/cli/login", timeout=10, context=self.tls_context()
            ) as response:
                edge = response.status
        except urllib.error.HTTPError as error:
            edge = error.code
        if edge != 400:
            raise RuntimeError(f"the edge returned HTTP {edge} for the API, want 400")
        deadline = time.monotonic() + 60
        while True:
            try:
                rows = prometheus(self, "up", time.time())
            except (urllib.error.URLError, OSError):
                rows = []  # Prometheus answers 503 for a moment while it starts
            up = {
                row["metric"].get("component") or row["metric"]["job"]: row["value"][1]
                for row in rows
            }
            if len(up) == len(METRICS) + 1 and all(v == "1" for v in up.values()):
                break
            if time.monotonic() > deadline:
                raise RuntimeError(f"Prometheus targets not all up after 60s: {up}")
            time.sleep(2)
        log(f"check passed: edge HTTP {edge}, scrape targets {sorted(up)}")
        return {"edge_status": edge, "scrape_targets": up}

    # -- the customer and operator sides ------------------------------------------------------
    def cli_env(self, profile="", **extra):
        """Environment for a person's CLI: the hosted origin, test CA and sign-in browser.

        A profile is a second person: their own stored CLI session (SEMA_CLI_PROFILE) and
        their own Chrome profile, so their Auth0 sign-in does not reuse the first person's.
        """
        suffix = f"-{profile}" if profile else ""
        browser = self.dir / f"chrome-signin{suffix}.sh"
        if not browser.exists():
            browser.write_text(
                "#!/bin/sh\n"
                f'exec "{CHROME}" --user-data-dir="{self.dir}/chrome{suffix}" --no-first-run '
                "--no-default-browser-check "
                f'--ignore-certificate-errors-spki-list={self.spki} "$1"\n'
            )
            browser.chmod(0o700)
        env = {k: v for k, v in os.environ.items() if not k.startswith(("SEMA_", "AWS_"))}
        env.update(
            SEMA_API_URL=self.origin,
            SEMA_CA_BUNDLE=str(self.tls / "ca.pem"),
            BROWSER=str(browser),
            **({"SEMA_CLI_PROFILE": profile} if profile else {}),
            **extra,
        )
        return env

    def load_browser(self):
        """Chrome for the WebRTC load driver, trusting only this run's test CA certificate."""
        wrapper = self.dir / "chrome-load.sh"
        if not wrapper.exists():
            wrapper.write_text(
                "#!/bin/sh\n"
                f'exec "{CHROME}" --ignore-certificate-errors-spki-list={self.spki} "$@"\n'
            )
            wrapper.chmod(0o700)
        return wrapper

    @property
    def cli_path(self):
        """The CLI binary, for a long-running command such as a log follower."""
        return self.bin

    def cli(self, *args, env=None, timeout=600, stop_grace=0):
        """Run the CLI and return its standard output, or raise with its error output.

        Past timeout the CLI is stopped (gracefully within stop_grace) and
        target.CommandOverran is raised.
        """
        return target.run_command(
            [self.bin, *args],
            cwd=self.dir,
            env=env or self.cli_env(),
            timeout=timeout,
            stop_grace=stop_grace,
            label=f"sema-app {args[0]} {args[1] if len(args) > 1 else ''}".rstrip(),
        )

    def api(self, *args, env=None):
        """Run a CLI command with JSON output and return its data."""
        return json.loads(self.cli(*args, "--output", "json", env=env))["data"]

    def operator(self, method, path, body=None):
        """Call the API's operator endpoint with the admin token."""
        request = urllib.request.Request(
            self.api_url + path,
            method=method,
            data=json.dumps(body).encode() if body is not None else None,
            headers={
                "Authorization": f"Bearer {self.admin_token}",
                "Content-Type": "application/json",
            },
        )
        with urllib.request.urlopen(request, timeout=30) as response:
            return json.loads(response.read())["data"]

    def prepare(self, org, app, revision):
        """The operator's artifact preparation, as infra/staging/operator.sh does it."""
        job = self.operator(
            "POST",
            "/v1/artifact-preparation/jobs",
            {"organization": org, "app": app, "revision": revision, "reuse_prepared": True},
        )
        if job.get("prepared_at"):
            return {
                "reused": True,
                "revision": job["revision"],
                "artifact_sha256": job["artifact_sha256"],
                "prepared_at": job["prepared_at"],
            }
        root = self.dir / "prepare" / revision
        root.mkdir(parents=True, mode=0o700)  # as operator.sh's install -d -m 0700
        env = self.service_env(SEMA_API_URL=self.api_url, SEMA_ARTIFACT_JOB_TOKEN=job["token"])
        quiet(
            [self.bin, "prepare-artifacts", "--job", job["id"], "--artifact-root", root],
            cwd=ROOT,
            env=env,
            timeout=600,
        )

    # -- the rest of the target interface ----------------------------------------------------
    def sign_in(self, env=None):
        """Sign a person in through Auth0, in a Chrome profile trusting the test CA."""
        subprocess.run(
            [str(self.bin), "auth", "login", "--origin", self.origin],
            cwd=self.dir,
            env=env or self.cli_env(),
            check=True,
            timeout=320,
        )

    def image_tag(self, kind, suffix=""):
        """A fixture image reference in the local registry."""
        return f"127.0.0.1:{PORTS['registry']}/local/{kind}:{self.run_id}{suffix}"

    def publish_image(self, kind):
        """Load the pinned fixture archive, tag it into the local registry and publish it."""
        import re

        loaded = subprocess.run(
            ["docker", "image", "load", "--input", str(ASSETS / f"{kind}.tar")],
            capture_output=True,
            text=True,
            check=True,
        ).stdout
        images = re.findall(r"^Loaded image: (.+)$", loaded, re.M)
        if len(images) != 1:
            raise RuntimeError(f"fixture archive loaded {images}")
        tag = self.image_tag(kind)
        subprocess.run(["docker", "image", "tag", images[0], tag], check=True)
        proof = self.dir / f"{kind}-image-proof.json"
        published = json.loads(
            self.cli("image", "publish", "--tag", tag, "--proof-out", str(proof))
        )
        return proof, published["image"]

    def retag_image(self, kind, suffix):
        """Tag the published fixture under a second name; return the new reference."""
        tag = self.image_tag(kind, suffix)
        subprocess.run(["docker", "image", "tag", self.image_tag(kind), tag], check=True)
        return tag

    def integrity(self):
        """Open sessions, held slots and doubly owned resources, from the operator API."""
        return self.operator("GET", "/v1/operator/integrity")

    def placement_copy_of(self, allocation):
        """The placement a worker was made on and that placement's copy of its revision."""
        return self.operator("GET", f"/v1/operator/allocations/{allocation}/placement-copy") or {}

    def write_provider_catalog(self):
        """Write the fleet catalog, giving the copy placement its own MinIO store and repository."""
        profiles = []
        for name, placement in self.placements.items():
            profile = {
                "name": name,
                "provider": "local",
                "pricing": {"instance_micros_per_hour": placement["price"]},
                "max_allocations": placement["cap"],
                "config": {
                    "provider_name": placement["provider"],
                    "refuse_file": str(self.refuse_file(name)),
                },
            }
            if name == self.copy_placement:
                profile["artifacts"] = {
                    "endpoint": f"http://127.0.0.1:{PORTS['minio']}",
                    "region": "us-east-1",
                    "bucket": PLACEMENT_BUCKET,
                    "credentials_env": PLACEMENT_S3_ENV,
                    "registry": {
                        "repository": f"127.0.0.1:{PORTS['registry']}/local-nebius/websocket",
                        "credentials_env": PLACEMENT_REGISTRY_ENV,
                    },
                }
            profiles.append(profile)
        catalog = self.dir / "providers.json"
        catalog.write_text(json.dumps({"profiles": profiles}, indent=2))
        return catalog

    def provider_args(self):
        """The controller's worker provider: local workers, or a fleet over local placements."""
        if not self.placements:
            # A nominal price (the staging t2.small's), so cost and budgets are exercised.
            return [
                "--provider",
                "local",
                "--instance-hourly-cost-micros",
                str(LOCAL_WORKER_PRICE_MICROS),
            ]
        catalog = self.write_provider_catalog()
        return [
            "--provider-catalog",
            str(catalog),
            "--provider-profile",
            ",".join(self.placements),
        ]

    def refuse_file(self, placement):
        """While this file exists the local placement refuses new workers."""
        return self.dir / f"refuse-{placement}"

    def refuse_placement(self, placement, refusing):
        """Make a local placement refuse new workers, or accept them again."""
        path = self.refuse_file(placement)
        if refusing:
            path.touch()
        else:
            path.unlink(missing_ok=True)

    def allocations(self):
        """The run's allocation ledger, from the operator API.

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

    def logs(self, component):
        """A platform process's log file."""
        path = self.dir / "logs" / f"{component}.log"
        return path.read_text() if path.exists() else None

    def log_matches(self, component, text):
        """The lines of a platform process's log that contain text."""
        log = self.logs(component) or ""
        return [line for line in log.splitlines() if text in line]

    # The local stack runs on this machine: it is never offline and has no run deadline.
    def online(self):
        """None: the local stack needs no network."""
        return None

    def seconds_left(self):
        """No deadline locally."""
        return float("inf")

    def before_workload(self):
        """Nothing to recheck locally."""
        return {}

    def running(self, component):
        """Whether a platform process is running."""
        process = self.processes.get(component)
        return process is not None and process.poll() is None

    def kill_worker(self, allocation):
        """Lose a local worker at once, as a VM that dies takes its agent and app with it."""
        subprocess.run(
            ["pkill", "-9", "-f", f"prepared-worker --allocation {allocation} "], check=False
        )
        ids = self.docker_ids("ps", "-aq", "--filter", f"label=semaphore.agent={allocation}")
        if ids:
            subprocess.run(["docker", "rm", "-f", *ids], capture_output=True, check=False)

    def restart_database(self):
        """Restart the PostgreSQL container; return how long it took."""
        started = time.monotonic()
        subprocess.run(
            ["docker", "restart", f"{self.project}-postgres-1"], capture_output=True, check=True
        )
        return round(time.monotonic() - started, 1)

    def stop_dependency(self, name):
        """Stop object storage, the registry, the edge or ClickHouse."""
        if name == "storage":
            self.kill("minio")
        elif name in ("registry", "edge"):
            self.docker("stop", name)
        elif name == "analytics":
            self.docker("stop", "clickhouse")
        else:
            raise ValueError(f"unknown dependency {name}")

    def start_dependency(self, name):
        """Start a stopped dependency and wait until it answers."""
        if name == "storage":
            self.restart("minio")
            url, context = f"http://127.0.0.1:{PORTS['minio']}/minio/health/live", None
        elif name == "registry":
            self.docker("start", "registry")
            url, context = f"http://127.0.0.1:{PORTS['registry']}/v2/", None
        elif name == "edge":
            self.docker("start", "edge")
            url, context = self.origin + "/", self.tls_context()
        elif name == "analytics":
            self.docker("start", "clickhouse")
            url, context = f"http://127.0.0.1:{PORTS['clickhouse']}/ping", None
        else:
            raise ValueError(f"unknown dependency {name}")
        self.wait(name, lambda: self.reachable(url, context), timeout=60)

    def prometheus_url(self):
        """The run's Prometheus."""
        return f"http://127.0.0.1:{PORTS['prometheus']}"

    def sampler(self):
        """Samples of this run's processes, containers and PostgreSQL."""
        from local_observe import ProcessSampler

        return ProcessSampler(self)

    def reset_database_statistics(self):
        """Start statement statistics from zero, through the operator API."""
        target.statements_reset(self)

    def database_top(self):
        """The statements with the most execution time, through the operator API."""
        return target.statements_top(self)

    def cloud_metrics(self, start, end):
        """No cloud underneath the local stack."""
        return None

    def describe(self):
        """The local machine: everything on this Mac, workers as local processes."""
        return {"machine": "local Mac", "workers": "local processes, Docker apps"}

    # -- down -------------------------------------------------------------------------------
    def down(self):
        """Stop everything this run started and verify nothing is left."""
        if not self.started:
            return {"verified_empty": True, "left": {}}
        with shielded():
            log("tearing down")
            # Both gateways stop together: each fails readiness, waits and drains (ADR-094).
            for group in (
                ("downloads",),
                ("controller",),
                ("gateway-a", "gateway-b"),
                ("turn",),
                ("api",),
                ("minio",),
            ):
                stopping = []
                for name in group:
                    process = self.processes.get(name)
                    if process and process.poll() is None:
                        process.send_signal(signal.SIGTERM)
                        stopping.append(process)
                for process in stopping:
                    try:
                        process.wait(timeout=STOP_TIMEOUT_S)
                    except subprocess.TimeoutExpired:
                        os.killpg(process.pid, signal.SIGKILL)
                        process.wait()
            allocations = [
                p.name.removeprefix("local-") for p in (self.dir / "workers").glob("local-*")
            ]
            for allocation in allocations:
                self.remove_labelled(f"label=semaphore.agent={allocation}")
            self.compose("down", "-v", "--remove-orphans", check=False)
            left = {
                "processes": [n for n, p in self.processes.items() if p.poll() is None],
                "containers": self.docker_ids(
                    "ps", "-aq", "--filter", f"label=com.docker.compose.project={self.project}"
                )
                + [
                    c
                    for a in allocations
                    for c in self.docker_ids("ps", "-aq", "--filter", f"label=semaphore.agent={a}")
                ],
                "volumes": self.docker_ids(
                    "volume",
                    "ls",
                    "-q",
                    "--filter",
                    f"label=com.docker.compose.project={self.project}",
                )
                + [
                    v
                    for a in allocations
                    for v in self.docker_ids(
                        "volume", "ls", "-q", "--filter", f"label=semaphore.agent={a}"
                    )
                ],
                "networks": self.docker_ids(
                    "network",
                    "ls",
                    "-q",
                    "--filter",
                    f"label=com.docker.compose.project={self.project}",
                )
                + [
                    n
                    for a in allocations
                    for n in self.docker_ids(
                        "network", "ls", "-q", "--filter", f"label=semaphore.agent={a}"
                    )
                ],
            }
            shutil.rmtree(self.dir / "minio", ignore_errors=True)
            verified = not any(left.values())
            log(
                "teardown verified: nothing left"
                if verified
                else f"teardown left resources: {left}"
            )
            return {"verified_empty": verified, "left": left}

    def docker_ids(self, *args):
        """Return the IDs a docker listing command prints."""
        result = subprocess.run(["docker", *args], capture_output=True, text=True, check=False)
        return result.stdout.split()

    def remove_labelled(self, label):
        """Remove containers, volumes and networks with the label."""
        for container in self.docker_ids("ps", "-aq", "--filter", label):
            subprocess.run(["docker", "rm", "-f", container], capture_output=True, check=False)
        for volume in self.docker_ids("volume", "ls", "-q", "--filter", label):
            subprocess.run(
                ["docker", "volume", "rm", "-f", volume], capture_output=True, check=False
            )
        for network in self.docker_ids("network", "ls", "-q", "--filter", label):
            subprocess.run(["docker", "network", "rm", network], capture_output=True, check=False)


def auth0_inputs():
    """Read the Auth0 settings, test user ID and masked client secret."""
    config = json.loads(AUTH0_CONFIG.read_text())
    subject = (
        os.environ.get("SEMA_LOCAL_AUTH0_SUBJECT")
        or input("Auth0 test user ID (User Management → Users): ").strip()
    )
    # From the Keychain via the environment when set (read once and removed, so no child process
    # inherits it); otherwise the masked prompt.
    secret = os.environ.pop("SEMA_AUTH0_CLIENT_SECRET", "") or getpass.getpass(
        "Auth0 client secret: "
    )
    if not subject or not secret:
        raise SystemExit("the Auth0 test user ID and client secret are required")
    return {
        "issuer": config["oidc_issuer"],
        "client_id": config["oidc_client_id"],
        "client_secret": secret,
        "subject": subject,
    }


def preflight():
    """Refuse to start when a prerequisite is missing or a port is taken."""
    problems = []
    if subprocess.run(["docker", "info"], capture_output=True).returncode:
        problems.append("Docker is not running")
    for path in (ASSETS / "websocket.tar", AUTH0_CONFIG, AWS_CLI, MINIO, Path(CHROME)):
        if not path.exists():
            problems.append(f"missing {path}")
    for name, port in {**PORTS, **{f"{k} metrics": v for k, v in METRICS.items()}}.items():
        with contextlib.closing(__import__("socket").socket()) as s:
            if s.connect_ex(("127.0.0.1", port)) == 0:
                problems.append(f"port {port} ({name}) is already in use")
    if problems:
        raise SystemExit("preflight failed:\n  " + "\n  ".join(problems))


def main():
    """Parse the command, run it, and always tear down."""
    parser = argparse.ArgumentParser(
        description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter
    )
    parser.add_argument(
        "command",
        choices=("check", "up", "run", "rehearse"),
        help="check: start everything with a placeholder Auth0 secret, verify, tear down; "
        "rehearse: up, plus the platform registry and a local download origin for "
        "following docs/quickstart.md (Plan 26 J7)",
    )
    parser.add_argument(
        "--no-sign-in",
        action="store_true",
        help="rehearse only: use a placeholder Auth0 secret (self-test; sign-in cannot work)",
    )
    parser.add_argument(
        "--workload",
        default="steady-reuse",
        help=f"one workload, a comma-separated list, 'suite' ({','.join(SUITE)}), 'r3' "
        f"or 'faults' ({','.join(FAULTS)}); "
        f"choices: {', '.join(sorted(WORKLOADS))}",
    )
    args = parser.parse_args()
    # Imported here, not at the top: a running suite imports this module for its helpers and
    # must not load workloads newer than its own (R5 rerun, 2026-11-22).
    from multicloud import R6

    names = {
        "suite": SUITE,
        "faults": FAULTS,
        "more-faults": MORE_FAULTS,
        "r3": R3,
        "r4": R4,
        "r5": R5,
        "r6": R6,
    }.get(args.workload) or args.workload.split(",")
    unknown = [n for n in names if n not in WORKLOADS]
    if unknown:
        parser.error(f"unknown workloads {unknown}; choose from {sorted(WORKLOADS)} or suite")
    if args.no_sign_in and args.command != "rehearse":
        parser.error("--no-sign-in applies to rehearse only")
    preflight()
    if args.command == "check" or args.no_sign_in:
        # Sign-in cannot work with this value; every service can still start and be measured.
        config = json.loads(AUTH0_CONFIG.read_text())
        auth0 = {
            "issuer": config["oidc_issuer"],
            "client_id": config["oidc_client_id"],
            "client_secret": "placeholder-not-a-secret",
            "subject": "auth0|placeholder",
        }
    elif not sys.stdin.isatty():
        raise SystemExit("run from a terminal: the Auth0 secret is typed at a masked prompt")
    else:
        auth0 = auth0_inputs()
        # Every answer a workload needs is asked for now, never mid-run.
        try:
            if args.command != "rehearse":
                collect_launch_inputs(names)
        except ValueError as error:
            parser.error(str(error))
    run_id = datetime.now(UTC).strftime("%Y%m%d-%H%M") + "-" + secrets.token_hex(2)
    # A fleet of two local placements runs only for workloads that need one (R6).
    fleet = any(target.PLACEMENTS in getattr(WORKLOADS[n], "needs", ()) for n in names)
    stack = Stack(run_id, fleet=fleet, rehearsal=args.command == "rehearse")

    def interrupt(_number, _frame):
        raise KeyboardInterrupt

    signal.signal(signal.SIGTERM, interrupt)
    signal.signal(signal.SIGHUP, interrupt)
    outcome, teardown = {"status": "not run"}, None
    try:
        stack.up(auth0)
        if args.command == "check":
            outcome.update(status="complete", check=stack.check())
        elif args.command in ("up", "rehearse"):
            log("press Ctrl-C to tear down")
            while all(p.poll() is None for p in stack.processes.values()):
                time.sleep(1)
            raise RuntimeError("a platform process exited; see the run logs")
        else:
            run_suite(stack, names, outcome)
    except KeyboardInterrupt:
        outcome["status"] = "interrupted"
        log("interrupted")
    except Exception as error:
        outcome.update(status="failed", error=f"{type(error).__name__}: {str(error)[-600:]}")
        log(f"failed: {outcome['error']}")
    finally:
        with shielded():
            teardown = stack.down()
    result = {"run_id": run_id, "workloads_requested": names, **outcome, "teardown": teardown}
    (stack.dir / "result.json").write_text(json.dumps(result, indent=2, default=str))
    log(f"result: {stack.dir.relative_to(ROOT)}/result.json")
    raise SystemExit(0 if outcome.get("status") == "complete" and teardown["verified_empty"] else 1)


if __name__ == "__main__":
    main()
