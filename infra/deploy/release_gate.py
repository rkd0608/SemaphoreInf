"""Release gates (ADR-145): a restarted host must really run the new release and stay up, and the
released environment must pass the canary; otherwise the release rolls back to the one it replaced.

On 2026-12-16 a config check crashed the new API right after start. systemd restarted it again
and again (`Restart=on-failure`); the load balancer and a single 200 from the API between crashes
let the release report success while prod's API was down for seven minutes. So after each host
restart the gate checks, on the host, that the new binary is installed and its unit is active,
then watches the API for a soak window and fails if the unit restarted or its process changed.
"""

from __future__ import annotations

import hashlib
import json
import time
import urllib.request
from collections.abc import Callable
from dataclasses import dataclass
from datetime import UTC, datetime
from pathlib import Path

# Role -> (systemd unit, installed binary). Analytics runs a container, not the release binary.
HOST_UNITS = {
    "relay": ("sema-turn.service", "/opt/semaphore/sema-turn"),
    "api": ("sema-stage.service", "/opt/semaphore/sema-app"),
    "controller": ("sema-stage.service", "/opt/semaphore/sema-app"),
    "gateway-a": ("sema-stage.service", "/opt/semaphore/sema-app"),
    "gateway-b": ("sema-stage.service", "/opt/semaphore/sema-app"),
}
SOAK_S = {"api": 120}
DEFAULT_SOAK_S = 30
SOAK_POLL_S = 5
HEALTH_PATH = "/v1/auth/providers"
CHECK_MARK = "SEMA_HOST_CHECK"
RELEASE_KEY = "state/release.json"
PREVIOUS_KEY = "state/release-previous.json"
SCRIPTS_PREFIX = "state/release-scripts"


class GateFailed(RuntimeError):
    """The release did not pass a gate; it should be rolled back."""


class CanaryNotRun(RuntimeError):
    """The canary could not start (config, keys, budget, lock): fail the release, keep it."""


class RollbackFailed(RuntimeError):
    """Rolling back did not restore a healthy environment: an operator must act now."""


@dataclass(frozen=True)
class HostState:
    """What the host reported about its service."""

    binary_sha256: str
    active: str
    restarts: int
    pid: int
    local_health: int  # HTTP status from the API on the host itself; 0 when not checked


def host_check_command(role: str) -> str:
    unit, binary = HOST_UNITS[role]
    probe = ""
    if role == "api":
        probe = (f"code=$(curl -s -o /dev/null -m 5 -w '%{{http_code}}' http://127.0.0.1:8080{HEALTH_PATH} || true); "
                 "echo \"LocalHealth=$code\"; ")
    return "\n".join([
        "set -u",
        f"echo {CHECK_MARK}",
        f"echo \"BinarySha256=$(sha256sum {binary} 2>/dev/null | cut -d' ' -f1)\"",
        f"systemctl show {unit} -p ActiveState -p NRestarts -p MainPID",
        probe + "true",
    ])


def parse_host_state(output: str) -> HostState:
    if CHECK_MARK not in output:
        raise GateFailed(f"host check printed no result: {output[-300:]!r}")
    values = dict(line.split("=", 1) for line in output.splitlines() if "=" in line)

    def number(name: str) -> int:
        try:
            return int(values.get(name, "") or 0)
        except ValueError:
            return 0

    return HostState(values.get("BinarySha256", ""), values.get("ActiveState", ""), number("NRestarts"),
                     number("MainPID"), number("LocalHealth"))


def api_healthy(origin: str, opener: Callable = urllib.request.urlopen) -> bool:
    try:
        with opener(f"{origin}{HEALTH_PATH}", timeout=10) as response:
            return response.status == 200
    except OSError:
        return False


def verify_host(env, role: str, instance: str, agent_sha256: str, *, sleep: Callable[[float], None] | None = None,
                healthy: Callable[[str], bool] | None = None, log: Callable[[str], None] = print) -> None:
    """Fail unless the host runs agent_sha256, its unit is active, and stays so through the soak."""
    if role not in HOST_UNITS:
        return
    sleep = sleep or time.sleep
    healthy = healthy or api_healthy
    command = host_check_command(role)
    first = parse_host_state(env.ssm(instance, command, timeout=120))
    if first.binary_sha256 != agent_sha256:
        raise GateFailed(f"{role}: installed binary {first.binary_sha256[:12] or 'missing'} is not the release "
                         f"{agent_sha256[:12]}")
    if first.active != "active" or first.pid == 0:
        raise GateFailed(f"{role}: service is {first.active or 'unknown'} after restart")
    if role == "api" and first.local_health != 200:
        raise GateFailed(f"{role}: API on the host answered {first.local_health} for {HEALTH_PATH}")
    soak = SOAK_S.get(role, DEFAULT_SOAK_S)
    failures = 0
    for _ in range(max(1, soak // SOAK_POLL_S)):
        sleep(SOAK_POLL_S)
        if role == "api" and not healthy(env.api_origin):
            failures += 1
    last = parse_host_state(env.ssm(instance, command, timeout=120))
    if last.active != "active" or last.restarts != first.restarts or last.pid != first.pid:
        raise GateFailed(f"{role}: service restarted during the {soak}s soak (restarts {first.restarts}->"
                         f"{last.restarts}, pid {first.pid}->{last.pid}, state {last.active})")
    if failures:
        raise GateFailed(f"{role}: {failures} failed public health checks during the {soak}s soak")
    log(f"{role}: release binary running, stable for {soak}s")


# -- release records -------------------------------------------------------------------------------


def read_json(env, key: str) -> dict | None:
    try:
        text = env.aws("s3", "cp", "--only-show-errors", f"s3://{env.outputs['artifact_bucket']}/{key}", "-")
    except RuntimeError as error:
        if "404" in str(error) or "NoSuchKey" in str(error) or "Not Found" in str(error):
            return None
        raise
    return json.loads(text) if text.strip() else None


def write_json(env, key: str, value: dict) -> None:
    env.aws("s3", "cp", "--only-show-errors", "-", f"s3://{env.outputs['artifact_bucket']}/{key}",
            stdin=json.dumps(value, indent=2).encode())


def save_role_scripts(env, agent_sha256: str, scripts: dict[str, str]) -> None:
    """Keep the role scripts this release ran, so a rollback can rerun the matching ones."""
    for name, text in scripts.items():
        env.aws("s3", "cp", "--only-show-errors", "-",
                f"s3://{env.outputs['artifact_bucket']}/{SCRIPTS_PREFIX}/{agent_sha256}/{name}", stdin=text.encode())


def load_role_scripts(env, agent_sha256: str, names: list[str]) -> dict[str, str] | None:
    scripts = {}
    for name in names:
        try:
            scripts[name] = env.aws("s3", "cp", "--only-show-errors",
                                    f"s3://{env.outputs['artifact_bucket']}/{SCRIPTS_PREFIX}/{agent_sha256}/{name}", "-")
        except RuntimeError:
            return None
    return scripts


def download_agent(url: str, sha256: str, directory: Path, opener: Callable = urllib.request.urlopen) -> Path:
    """The previous release's agent from its content-addressed, immutable public URL."""
    with opener(url, timeout=600) as response:
        data = response.read(1 << 30)
    if hashlib.sha256(data).hexdigest() != sha256:
        raise RollbackFailed(f"the agent at {url} does not match {sha256}")
    path = directory / "sema-linux"
    path.write_bytes(data)
    path.chmod(0o755)
    return path


def now_iso() -> str:
    return datetime.now(UTC).isoformat(timespec="seconds")


# -- the canary gate ----------------------------------------------------------------------------


def run_canary_gate(env_name: str, *, mode: str, allow_gpu: bool, candidate_cli: Path, release_version: str,
                    api_origin: str, bucket: str, runner: Callable | None = None,
                    log: Callable[[str], None] = print) -> dict:
    """Run the canary against the released environment. Returns its summary for the release record.

    mode: "off" skips (recorded); "auto" runs when canary.json enables the environment;
    "required" fails the release when it is not enabled.
    """
    if mode == "off":
        log("canary skipped (--canary off)")
        return {"outcome": "skipped"}
    import sys

    sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "canary"))
    import canary
    import canary_config
    from canary_cli import CanaryRefused

    env = canary_config.load().environment(env_name)
    if not env.enabled:
        if mode == "required":
            raise CanaryNotRun(f"the canary is not enabled for {env_name}")
        log(f"canary not enabled for {env_name} (infra/canary/canary.json); release is not canary-gated")
        return {"outcome": "not_enabled"}
    run = runner or canary.run_canary
    try:
        code, record = run(env_name, allow_gpu=allow_gpu, candidate_cli=candidate_cli, trigger="release",
                           release_version=release_version, api_origin=api_origin, bucket=bucket)
    except CanaryRefused as refusal:
        raise CanaryNotRun(str(refusal)) from refusal
    summary = {"outcome": record.get("outcome"), "run_id": record.get("run_id"), "exit_code": code,
               "failures": record.get("failures", [])[:5]}
    if code == 2:
        raise CanaryNotRun(f"canary refused to run: {summary['failures']}")
    if code != 0:
        raise GateFailed(f"canary {summary['outcome']}: {summary['failures']}")
    return summary
