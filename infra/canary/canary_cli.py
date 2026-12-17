"""The only way the canary acts on an environment: the public `sema-app` CLI, fenced in.

Every call is checked here before it runs (ADR-145):
- the credential is an organization service key (`svc_`), which the API binds to one org;
- `--org` is always the configured canary org and cannot be passed by the caller;
- every app name matches `canary-*`;
- only customer commands on an allowlist run;
- the CLI gets a private, empty home and config directory and a scrubbed environment, so an
  operator's signed-in session or admin token on this machine is never used.
"""

from __future__ import annotations

import hashlib
import json
import os
import platform
import re
import signal
import subprocess
import threading
import urllib.request
from collections.abc import Callable
from dataclasses import dataclass
from pathlib import Path

from canary_config import APP_NAME, ORG_ID

SERVICE_KEY = re.compile(r"^svc_[0-9a-f]{64}$")
# Service, user and host keys, and session grants (pkg/appcontrol: SessionGrantPrefix "sg_").
SECRET_TEXT = re.compile(r"(svc_|usr_|hss_|sgr_|sg_)[0-9A-Za-z_-]{8,}")
VERSION = re.compile(r"^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-[A-Za-z0-9.-]+)?$")
ALLOWED = frozenset(
    {
        ("version",),
        ("init",),
        ("validate",),
        ("deploy",),
        ("connect",),
        ("app", "status"),
        ("app", "list"),
        ("app", "delete"),
        ("app", "suspend"),
        ("app", "resume"),
    }
)
# The API's answer for an app (or org) the key cannot see; anything else is not "absent".
NOT_FOUND = "HTTP 404: organization resource not found"
REFUSED_BY_API = re.compile(r"HTTP (401|403)\b")
# Passed through to the CLI; everything else, including any SEMA_* variable, is dropped.
PASS_THROUGH = ("PATH", "TMPDIR", "DOCKER_HOST", "DOCKER_CONFIG", "SSL_CERT_FILE", "LANG")


class CanaryRefused(RuntimeError):
    """A safety check refused the call; nothing was sent."""


class CliFailed(RuntimeError):
    """The CLI ran and exited non-zero."""

    def __init__(self, command: str, code: int, detail: str):
        super().__init__(f"sema-app {command} exited {code}: {detail}")
        self.command, self.code, self.detail = command, code, detail


@dataclass(frozen=True)
class Outcome:
    """What one CLI run printed."""

    code: int
    stdout: str
    stderr: str


Runner = Callable[[list[str], dict[str, str], Path | None, float], Outcome]


_RUNNING: set[subprocess.Popen] = set()
_RUNNING_LOCK = threading.Lock()


def _kill_group(proc: subprocess.Popen) -> None:
    try:
        os.killpg(proc.pid, signal.SIGKILL)
    except (ProcessLookupError, PermissionError):
        pass


def kill_running() -> int:
    """Kill every CLI process group still running (a deploy outliving its watch, or teardown
    after a signal), so nothing can re-create an app after it was torn down."""
    with _RUNNING_LOCK:
        procs = list(_RUNNING)
    for proc in procs:
        _kill_group(proc)
    return len(procs)


def subprocess_runner(
    argv: list[str], env: dict[str, str], cwd: Path | None, timeout: float
) -> Outcome:
    """Run the CLI in its own process group and kill the whole group on timeout or on any
    exception (including the canary's own SIGTERM), so no child (a docker build or push, the
    deploy's API calls) outlives the call."""
    proc = subprocess.Popen(
        argv,
        env=env,
        cwd=cwd,
        stdout=subprocess.PIPE,
        stderr=subprocess.PIPE,
        text=True,
        start_new_session=True,
    )
    with _RUNNING_LOCK:
        _RUNNING.add(proc)
    try:
        out, err = proc.communicate(timeout=timeout)
    except subprocess.TimeoutExpired:
        _kill_group(proc)
        out, _ = proc.communicate()
        return Outcome(124, out or "", f"timed out after {timeout:.0f}s")
    except BaseException:
        _kill_group(proc)
        proc.wait()
        raise
    finally:
        with _RUNNING_LOCK:
            _RUNNING.discard(proc)
    return Outcome(proc.returncode, out, err)


def redact(text: str) -> str:
    return SECRET_TEXT.sub(lambda m: m.group(1) + "…", text)


def last_json(text: str) -> dict:
    """The last line of stdout that is a JSON object (the CLI's machine-readable result)."""
    for line in reversed(text.strip().splitlines()):
        line = line.strip()
        if line.startswith("{"):
            try:
                value = json.loads(line)
            except json.JSONDecodeError:
                continue
            if isinstance(value, dict):
                return value
    try:
        value = json.loads(text)
    except json.JSONDecodeError:
        return {}
    return value if isinstance(value, dict) else {}


def refused_by_api(error: BaseException) -> bool:
    """The API refused the credential (401/403): a canary set-up problem, not a verdict."""
    return isinstance(error, CliFailed) and bool(REFUSED_BY_API.search(error.detail))


def check_service_key(key: str, what: str) -> None:
    if not SERVICE_KEY.match(key or ""):
        raise CanaryRefused(
            f"{what} must be an organization service key (svc_…); refusing any other credential"
        )


@dataclass
class SemaCli:
    """One `sema-app` binary acting for the canary org."""

    binary: Path
    role: str
    origin: str
    org: str
    deploy_key: str
    home: Path
    runner: Runner = subprocess_runner

    def __post_init__(self) -> None:
        # Commands run inside each project directory, so the binary path must not be relative.
        self.binary = Path(self.binary).resolve()
        if not ORG_ID.match(self.org):
            raise CanaryRefused(
                "the canary org is not configured (canary_org must be org_<64 hex>)"
            )
        if not self.origin.startswith("https://"):
            raise CanaryRefused("the API origin must be https")
        check_service_key(self.deploy_key, "the deploy key")
        (self.home / "config").mkdir(parents=True, exist_ok=True, mode=0o700)

    def environment(self, key: str) -> dict[str, str]:
        env = {name: os.environ[name] for name in PASS_THROUGH if name in os.environ}
        env.update(
            HOME=str(self.home),
            SEMA_CONFIG_DIR=str(self.home / "config"),
            SEMA_API_URL=self.origin,
            SEMA_API_KEY=key,
            NO_COLOR="1",
            TERM="dumb",
        )
        return env

    def call(
        self,
        args: list[str],
        *,
        app: str = "",
        key: str = "",
        cwd: Path | None = None,
        timeout: float = 300,
        org_flag: bool = True,
    ) -> Outcome:
        head = tuple(args[:2]) if args[:1] == ["app"] else tuple(args[:1])
        if head not in ALLOWED:
            raise CanaryRefused(f"sema-app {' '.join(head)} is not a canary command")
        if any(a in ("--org", "-org") or a.startswith(("--org=", "-org=")) for a in args):
            raise CanaryRefused("callers may not choose the organization")
        if app and not APP_NAME.match(app):
            raise CanaryRefused(f"{app!r} is not a canary app name")
        for flag in ("--name", "--app"):
            if flag in args and not APP_NAME.match(args[args.index(flag) + 1]):
                raise CanaryRefused(f"{flag} must name a canary app")
        if key:
            check_service_key(key, "the session key")
        argv = [str(self.binary), *args, *(["--org", self.org] if org_flag else [])]
        return self.runner(argv, self.environment(key or self.deploy_key), cwd, timeout)

    def checked(self, args: list[str], **kwargs) -> Outcome:
        outcome = self.call(args, **kwargs)
        if outcome.code != 0:
            raise CliFailed(
                " ".join(args[:2]), outcome.code, redact(outcome.stderr.strip()[-1500:])
            )
        return outcome

    # -- customer commands ------------------------------------------------------------------

    def version(self) -> str:
        out = self.checked(["version"], org_flag=False).stdout.strip().split()
        return out[1] if len(out) > 1 else (out[0] if out else "unknown")

    def init(self, template: str, name: str, parent: Path, gpu: str = "") -> Path:
        args = ["init", "--template", template, *(["--gpu", gpu] if gpu else []), name]
        self.checked(args, app=name, cwd=parent, org_flag=False)
        return parent / name

    def validate(self, spec: Path) -> None:
        self.checked(["validate", "--spec", str(spec)], org_flag=False)

    def deploy(self, project: Path, app: str, build: str, timeout_s: int, report: Path) -> Outcome:
        args = ["deploy", "--timeout", f"{timeout_s}s", "--report", str(report)]
        args += {"docker": [], "remote": ["--remote-build"], "inline": ["--no-build"]}[build]
        return self.call(args, app=app, cwd=project, timeout=timeout_s + 300)

    def status(self, app: str) -> dict | None:
        """The app's status, or None when the API says it does not exist.

        Only the API's own not-found answer counts as absent: any other failure (a load
        balancer 404, a route regression, a timeout) raises, so a leak is never hidden.
        """
        outcome = self.call(
            ["app", "status", "--name", app, "--output", "json"], app=app, timeout=60
        )
        if outcome.code != 0:
            if NOT_FOUND in outcome.stderr:
                return None
            raise CliFailed("app status", outcome.code, redact(outcome.stderr.strip()[-800:]))
        return last_json(outcome.stdout)

    def list_apps(self) -> list[dict]:
        """Every app in the canary org (first page; the org holds only a few), with its `state`
        and `traffic_phase`. Deleted apps stay listed with state "deleted" until the name is
        reused (pkg/directory/appdir/operations.go)."""
        data = last_json(self.checked(["app", "list", "--output", "json"], timeout=60).stdout)
        items = data.get("data", data)
        if isinstance(items, dict):
            items = items.get("apps") or items.get("items") or []
        return [
            {
                "app": item.get("app") or item.get("name", ""),
                "state": item.get("state", ""),
                "traffic_phase": item.get("traffic_phase", ""),
            }
            for item in items
            if isinstance(item, dict)
        ]

    def traffic(self, action: str, app: str) -> dict:
        """`app suspend` or `app resume`; returns the app as the API now reports it."""
        if action not in ("suspend", "resume"):
            raise CanaryRefused(f"{action} is not a canary traffic action")
        out = self.checked(["app", action, "--name", app, "--output", "json"], app=app, timeout=120)
        return last_json(out.stdout)

    def delete(self, app: str, wait_s: int = 600) -> Outcome:
        return self.call(
            ["app", "delete", "--name", app, "--yes", "--wait", f"{wait_s}s", "--output", "json"],
            app=app,
            timeout=wait_s + 120,
        )

    def connect(
        self,
        project: Path,
        app: str,
        session_key: str,
        request_kind: str,
        request: dict,
        timeout_s: int = 120,
    ) -> dict:
        args = ["connect", "--app", app, "--timeout", f"{timeout_s}s", "--output", "json"]
        if request_kind == "websocket":
            args += ["--message", str(request.get("message", "canary"))]
        else:
            body = json.dumps(request.get("body", {})).replace("{{APP}}", app)
            args += ["--body", body]
        outcome = self.call(args, app=app, key=session_key, cwd=project, timeout=timeout_s + 60)
        if outcome.code != 0:
            raise CliFailed("connect", outcome.code, redact(outcome.stderr.strip()[-1500:]))
        return last_json(outcome.stdout)


def holds_nothing(status: dict | None) -> bool:
    """True when the API reports the app can hold no session, replica or machine: absent,
    deleted, or suspended with every allocation released (the runtime view reports
    "cleanup_pending" while one remains)."""
    if status is None:
        return True
    body = status.get("data", status) if isinstance(status.get("data"), dict) else status
    return body.get("state") == "deleted" or body.get("traffic_phase") == "suspended"


# -- the published CLI ---------------------------------------------------------------------------


def platform_name() -> tuple[str, str]:
    arch = {"x86_64": "amd64", "amd64": "amd64", "arm64": "arm64", "aarch64": "arm64"}[
        platform.machine().lower()
    ]
    return platform.system().lower(), arch


def _fetch(url: str, limit: int, opener: Callable = urllib.request.urlopen) -> bytes:
    with opener(url, timeout=120) as response:
        data = response.read(limit + 1)
    if len(data) > limit:
        raise RuntimeError(f"{url} is larger than {limit} bytes")
    return data


def fetch_published(
    origin: str, directory: Path, version: str = "", opener: Callable = urllib.request.urlopen
) -> tuple[Path, str]:
    """Download the CLI customers install (origin/latest, or `version`), verified by SHA256SUMS."""
    if not version:
        version = _fetch(f"{origin}/latest", 256, opener).decode().strip()
    if not VERSION.match(version):
        raise RuntimeError(f"the release origin named an invalid version {version!r}")
    goos, goarch = platform_name()
    name = f"sema-app-{version}-{goos}-{goarch}"
    sums = _fetch(f"{origin}/{version}/SHA256SUMS", 64 << 10, opener).decode()
    want = next(
        (
            line.split()[0]
            for line in sums.splitlines()
            if len(line.split()) == 2 and line.split()[1].lstrip("*") == name
        ),
        "",
    )
    if not re.fullmatch(r"[0-9a-f]{64}", want):
        raise RuntimeError(f"{version}/SHA256SUMS has no entry for {name}")
    binary = _fetch(f"{origin}/{version}/{name}", 512 << 20, opener)
    if hashlib.sha256(binary).hexdigest() != want:
        raise RuntimeError(f"{name} does not match its published SHA-256")
    directory.mkdir(parents=True, exist_ok=True)
    path = directory / name
    path.write_bytes(binary)
    path.chmod(0o755)
    return path, version
