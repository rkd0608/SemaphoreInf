"""The environment a workload runs against: local, staging, and later production.

Workloads talk only to a Target. A target gives the customer side (the CLI, sign-in, images,
the load browser), the operator side (artifact preparation, platform reads) and, if it allows
them, faults. Each fault is a named capability. A workload declares the capabilities it needs,
and a target without one skips that workload with the reason, rather than running part of it.

Production would allow no faults at all: only load, the operator's read-only integrity checks
and observation. That is the line between a test environment and a live one.
"""

from __future__ import annotations

import json
import re
import signal
import subprocess
import urllib.error
from pathlib import Path
from typing import Protocol


class CommandOverran(Exception):
    """A command ran past its time budget and was stopped.

    Deliberately not a RuntimeError, and its text never says "timed out": an overrun is the
    harness's own budget, not the operator's connection, so it is never retried as one.
    """


class CommandFailed(RuntimeError):
    """A subprocess failed, with any sanitized API receipt available to the workload."""

    def __init__(self, message, api_diagnostic):
        """Preserve the existing command message and its structured event."""
        super().__init__(message)
        self.api_diagnostic = api_diagnostic


def command_failure(label, code, stderr):
    """Extract only known diagnostic values, keeping the original CLI error separate."""
    diagnostic = None
    lines = []
    for line in stderr.splitlines():
        if not line.startswith("sema-api-diagnostic "):
            lines.append(line)
            continue
        try:
            event = json.loads(line.removeprefix("sema-api-diagnostic "))
        except ValueError:
            continue
        if not isinstance(event, dict):
            continue
        if (
            event.get("phase") in ("request", "response", "body")
            and event.get("class")
            in ("dns", "connect", "tls", "deadline", "transport", "canceled", "http")
            and event.get("method") in ("GET", "POST", "PUT", "DELETE", "PATCH", "HEAD")
            and re.fullmatch(r"[A-Z2-7]{26}", str(event.get("event_id", "")))
            and re.fullmatch(r"[0-9TZ:.+-]{20,35}", str(event.get("at", "")))
        ):
            diagnostic = {key: event[key] for key in ("phase", "class", "method", "event_id", "at")}
            status = event.get("status")
            if type(status) is int and 100 <= status <= 599:
                diagnostic["status"] = status
            if re.fullmatch(r"req_[A-Z2-7]{26}", str(event.get("request_id", ""))):
                diagnostic["request_id"] = event["request_id"]
    detail = "\n".join(lines).strip()[-600:]
    return CommandFailed(f"{label} exited {code}: {detail}", diagnostic)


def api_transport_failure(error):
    """Whether an organization API call may have lost its response."""
    event = getattr(error, "api_diagnostic", None)
    if event:
        return event["phase"] in ("request", "body") and event["class"] != "canceled"
    return isinstance(error, RuntimeError) and str(error).endswith(
        "sema-app: could not reach the organization API"
    )


def run_command(argv, *, cwd, env, timeout=600, stop_grace=0, label=None):
    """Run a command and return its standard output, or raise with its error output.

    Past timeout the command gets SIGTERM and stop_grace seconds to finish (the load generator
    writes its report on SIGTERM), then SIGKILL; either way CommandOverran is raised. Without
    stop_grace it is killed at once.
    """
    label = label or " ".join(str(a) for a in argv[:2])
    process = subprocess.Popen(
        [str(a) for a in argv],
        cwd=cwd,
        env=env,
        stdout=subprocess.PIPE,
        stderr=subprocess.PIPE,
        text=True,
    )
    try:
        out, err = process.communicate(timeout=timeout)
    except subprocess.TimeoutExpired:
        stopped = "killed"
        if stop_grace > 0:
            process.send_signal(signal.SIGTERM)
            try:
                process.communicate(timeout=stop_grace)
                stopped = "stopped"
            except subprocess.TimeoutExpired:
                pass
        if process.poll() is None:
            process.kill()
            process.communicate()
        raise CommandOverran(f"{label} ran past its {timeout} s budget and was {stopped}") from None
    if process.returncode:
        raise command_failure(label, process.returncode, err)
    return out


# Faults a target can inject. Each one disrupts a running platform.
KILL_WORKER = "kill-worker"  # lose one worker at once, as a VM that dies
RESTART_GATEWAY = "restart-gateway"  # kill one of two gateways, start it again
RESTART_CONTROLLER = "restart-controller"  # kill the controller, start it again
RESTART_DATABASE = "restart-database"  # restart PostgreSQL (RDS: reboot with failover)
RESTART_RELAY = "restart-relay"  # kill the TURN relay, start it again
OUTAGE_STORAGE = "outage-storage"  # object storage unavailable
OUTAGE_REGISTRY = "outage-registry"  # image registry unavailable
OUTAGE_EDGE = "outage-edge"  # the public edge unavailable
OUTAGE_ANALYTICS = "outage-analytics"  # ClickHouse unavailable (RS-05)
# Not faults: what a target's fleet offers (R6, ADR-106).
PLACEMENTS = "placements"  # one controller over several placements; allocations name theirs
REFUSE_PLACEMENT = "refuse-placement"  # a placement can be made to refuse new workers
PLACEMENT_COPIES = "placement-copies"  # a placement keeps its own image and bundle copies
FEATURES = frozenset({PLACEMENTS, REFUSE_PLACEMENT, PLACEMENT_COPIES})
SIMULATED_WORKERS = "simulated-workers"  # boot delay, listing lag, never-enroll workers

FAULTS = frozenset(
    {
        KILL_WORKER,
        RESTART_GATEWAY,
        RESTART_CONTROLLER,
        RESTART_DATABASE,
        RESTART_RELAY,
        OUTAGE_STORAGE,
        OUTAGE_REGISTRY,
        OUTAGE_EDGE,
        OUTAGE_ANALYTICS,
        SIMULATED_WORKERS,
    }
)

# Components a restart fault names, on every target.
GATEWAY, CONTROLLER, RELAY = "gateway-a", "controller", "turn"


class Unsupported(Exception):
    """The target does not allow what a workload needs; the workload is skipped."""


class Target(Protocol):
    """What every environment provides to a workload."""

    name: str  # "local", "staging"
    run_id: str
    dir: Path  # this run's output directory
    origin: str  # the public HTTPS origin
    ca_bundle: Path | None  # a private CA to trust, or None for public certificates
    faults: frozenset[str]  # the fault capabilities this target allows
    max_workers: int  # how many workers can run at once
    boot_allowance_s: int  # extra wait for a new worker to boot and enroll
    assets: Path  # the pinned fixture pack: app specs, artifact bundle and image archives

    # -- the customer side -----------------------------------------------------------------
    def cli_env(self, profile: str = "", **extra: str) -> dict[str, str]:
        """Environment for a person's CLI; a profile is a second person."""

    @property
    def cli_path(self) -> Path:
        """The CLI binary, for a long-running command such as a log follower."""

    def cli(self, *args: str, env: dict | None = None, timeout: int = 600) -> str:
        """Run the CLI and return its output, or raise with its error output."""

    def api(self, *args: str, env: dict | None = None) -> dict:
        """Run a CLI command with JSON output and return its data."""

    def sign_in(self, env: dict | None = None) -> None:
        """Sign a person in through the hosted identity provider."""

    def publish_image(self, kind: str) -> tuple[Path, str]:
        """Push a fixture image for an app kind; return its proof file and image reference."""

    def load_browser(self) -> Path:
        """A Chrome executable for the WebRTC load driver."""

    # -- the operator side -----------------------------------------------------------------
    def operator(self, method: str, path: str, body: dict | None = None) -> dict:
        """Call one operator endpoint and return its data."""

    def prepare(self, org: str, app: str, revision: str) -> dict | None:
        """Prepare a deployed revision and return evidence when reusing a completed receipt."""

    def integrity(self) -> dict:
        """Open sessions, held slots and doubly owned resources (operator read)."""

    def placement_copy_of(self, allocation: str) -> dict:
        """The catalog placement and copy for one worker (operator read)."""

    def allocations(self) -> list[dict]:
        """The cluster's allocation ledger, with each allocation's release reason."""

    def logs(self, component: str) -> str | None:
        """A component's log, or None where the target cannot read it."""

    def log_matches(self, component: str, text: str) -> list[str]:
        """The lines of a component's log that contain text, searched where the log lives."""

    # -- the operator's own connection ------------------------------------------------------
    def online(self) -> str | None:
        """None when the operator reaches the target (API and cloud), or why not."""

    def seconds_left(self) -> float:
        """Run time left for workloads before teardown must start."""

    def before_workload(self) -> dict:
        """Recheck what can change between workloads (the operator's address); report it."""

    # -- faults (each guarded by its capability) -------------------------------------------
    def kill(self, component: str) -> None:
        """Kill a platform component at once."""

    def restart(self, component: str, extra_args=(), extra_env=None) -> None:
        """Start a killed component again."""

    def kill_worker(self, allocation: str) -> None:
        """Lose one worker at once."""

    def restart_database(self) -> float:
        """Restart the database; return how long the restart took, in seconds."""

    def stop_dependency(self, name: str) -> None:
        """Make storage, the registry or the edge unavailable."""

    def start_dependency(self, name: str) -> None:
        """Bring a stopped dependency back and wait until it serves."""

    # -- observation -----------------------------------------------------------------------
    def prometheus_url(self) -> str | None:
        """Where this run's metrics can be queried, or None."""

    def sampler(self):
        """A sampler of process, container and database activity, or None."""

    def reset_database_statistics(self) -> None:
        """Start statement statistics from zero, where the target can."""

    def database_top(self) -> list | dict | None:
        """The statements with the most execution time, or None."""

    def cloud_metrics(self, start, end) -> dict | None:
        """The cloud's own metrics over a window (database, load balancers), or None."""

    def describe(self) -> dict:
        """What the numbers ran on: instance types, counts, versions."""

    def running(self, component: str) -> bool:
        """Whether a platform component is running."""


def require(target: Target, *capabilities: str) -> None:
    """Raise Unsupported naming each capability the target does not allow."""
    unknown = set(capabilities) - FAULTS - FEATURES
    if unknown:
        raise ValueError(f"unknown capabilities {sorted(unknown)}")
    missing = sorted(set(capabilities) - target.faults)
    if missing:
        raise Unsupported(f"the {target.name} target does not allow {', '.join(missing)}")


def require_workers(target: Target, count: int) -> None:
    """Raise Unsupported when a workload needs more workers than the target can run."""
    if count > target.max_workers:
        raise Unsupported(
            f"needs {count} workers at once; the {target.name} target runs {target.max_workers}"
        )


def statements_reset(target: Target) -> None:
    """Reset statement statistics; a database without them is left as it is."""
    try:
        target.operator("POST", "/v1/operator/database/statements/reset")
    except (urllib.error.HTTPError, RuntimeError):
        pass  # 409: pg_stat_statements is not loaded; database_top reports why


def statements_top(target: Target) -> list | dict:
    """The slowest statements, or why they are unavailable."""
    try:
        return target.operator("GET", "/v1/operator/database/statements")
    except urllib.error.HTTPError as error:
        return {"error": f"HTTP {error.code}: {error.read(300).decode(errors='replace')}"}
    except RuntimeError as error:
        return {"error": str(error)[-300:]}
