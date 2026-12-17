"""A fake `sema-app` platform: the canary's runner talks to this instead of any environment."""

from __future__ import annotations

import json
import sys
import threading
import time
from dataclasses import dataclass, field
from datetime import UTC, datetime
from pathlib import Path

import pytest

HERE = Path(__file__).resolve().parent
sys.path.insert(0, str(HERE.parent))

import canary_config  # noqa: E402
from canary_cli import Outcome, SemaCli  # noqa: E402
from canary_run import Clock, Key, RunOptions  # noqa: E402
from canary_store import LocalStore, Metrics  # noqa: E402

ORG = "org_" + "a" * 64
DEPLOY_KEY = "svc_" + "1" * 64
SESSION_KEY = "svc_" + "2" * 64


def revision(preparation="not_required", readiness="waiting_for_replica"):
    return {
        "revision_id": "rev_1",
        "active": False,
        "desired": True,
        "preparation": preparation,
        "readiness": readiness,
    }


def status(phase: str) -> dict:
    """A status answer as the API would print it for one phase of a start."""
    base = {"app": "x", "state": "active", "desired_revision_id": "rev_1", "active_revision_id": ""}
    runtime = {"revisions": [revision()], "replicas": [], "allocations": []}
    alloc = {"allocation_id": "alloc_1", "revision_id": "rev_1", "phase": "running"}
    replica = {"replica_id": "r1", "revision_id": "rev_1", "phase": "starting"}
    if phase == "submitted":
        runtime["revisions"] = []
    elif phase == "preparation":
        runtime["revisions"] = [revision("preparing")]
    elif phase == "machine_boot":
        runtime["allocations"] = [{**alloc, "phase": "booting"}]
    elif phase == "weight_download":
        runtime["allocations"] = [
            {**alloc, "weights": {"downloaded_bytes": 5, "total_bytes": 17_000_000_000}}
        ]
    elif phase == "image_pull":
        runtime["allocations"] = [alloc]
        runtime["replicas"] = [{**replica, "startup_phase": "image_pull"}]
    elif phase == "app_start":
        runtime["allocations"] = [alloc]
        runtime["replicas"] = [{**replica, "startup_phase": "application_startup"}]
    elif phase == "gateway_probe":
        runtime["allocations"] = [alloc]
        runtime["replicas"] = [{**replica, "phase": "gateway_probe_pending"}]
    elif phase == "ready":
        runtime["revisions"] = [revision(readiness="ready")]
        runtime["allocations"] = [alloc]
        runtime["replicas"] = [{**replica, "phase": "ready"}]
    elif phase == "failed":
        runtime["revisions"] = [revision(readiness="waiting_for_replica")]
        runtime["recent_failures"] = [{"code": "image_pull_failed", "message": "manifest unknown"}]
    return {"data": {**base, "runtime": runtime}}


CPU_SCRIPT = [
    "submitted",
    "machine_boot",
    "machine_boot",
    "image_pull",
    "app_start",
    "gateway_probe",
    "ready",
]
GPU_SCRIPT = [
    "preparation",
    "preparation",
    "machine_boot",
    "weight_download",
    "weight_download",
    "image_pull",
    "app_start",
    "app_start",
    "ready",
]


@dataclass
class FakeApp:
    script: list[str]
    polls: int = 0
    ready: threading.Event = field(default_factory=threading.Event)
    state: str = "active"  # "deleted" apps stay listed and status-able, as in the API
    admission: str = "open"
    releasing: int = 0  # status reads left before a suspension's allocations are released

    def traffic_phase(self) -> str:
        if self.state == "deleted":
            return "deleted"
        if self.admission == "suspended":
            return "cleanup_pending" if self.releasing > 0 else "suspended"
        return "serving"

    def answer(self) -> dict:
        if self.state == "deleted" or self.admission == "suspended":
            if self.releasing > 0:
                self.releasing -= 1
            body = status("submitted")
            body["data"]["runtime"]["revisions"] = []
        else:
            phase = self.script[min(self.polls, len(self.script) - 1)]
            self.polls += 1
            if phase == "ready":
                self.ready.set()
            body = status(phase)
        body["data"].update(
            state=self.state, admission_mode=self.admission, traffic_phase=self.traffic_phase()
        )
        return body


@dataclass
class FakePlatform:
    """Scripted behaviour of the API as seen through the CLI."""

    scripts: dict[str, list[str]] = field(default_factory=dict)
    apps: dict[str, FakeApp] = field(default_factory=dict)
    calls: list[list[str]] = field(default_factory=list)
    envs: list[dict] = field(default_factory=list)
    deploy_fails: set[str] = field(default_factory=set)
    delete_stuck: set[str] = field(default_factory=set)
    delete_forbidden: bool = False  # the real API: service keys cannot delete (no manage scope)
    suspend_stuck: set[str] = field(default_factory=set)
    revoked_session_keys: bool = False
    list_fails: str = ""
    status_broken_for: set[str] = field(default_factory=set)  # binary names whose status reads fail
    interrupt_on_status: int = 0
    leftovers: list[str] = field(default_factory=list)
    connect_bytes: int | None = None
    lock: threading.Lock = field(default_factory=threading.Lock)

    def __post_init__(self):
        for name in self.leftovers:
            self.apps[name] = FakeApp(["ready"])

    def __call__(self, argv: list[str], env: dict, cwd: Path | None, timeout: float) -> Outcome:
        with self.lock:
            self.calls.append(argv)
            self.envs.append(env)
        args = argv[1:]
        if "--org" in args:
            assert args[args.index("--org") + 1] == ORG, (
                "the canary must only ever name its own org"
            )
        flag = lambda name: args[args.index(name) + 1] if name in args else ""  # noqa: E731
        command = args[0]
        if command == "version":
            return Outcome(0, f"sema-app v0.9.{len(Path(argv[0]).name) % 10} linux/amd64\n", "")
        if command == "init":
            return self.init(args, cwd)
        if command == "validate":
            return Outcome(0, "valid\n", "")
        if command == "deploy":
            return self.deploy(args, cwd)
        if command == "connect":
            if self.revoked_session_keys:
                return Outcome(
                    1, "", "sema-app: organization API returned HTTP 401: session key revoked"
                )
            message = flag("--message")
            size = (
                self.connect_bytes
                if self.connect_bytes is not None
                else (len(message.encode()) if message else 300)
            )
            reply = {
                "app": flag("--app"),
                "session_id": "ses_1",
                "status": 0 if message else 200,
                "grant_ns": 20_000_000,
                "first_output_ns": 150_000_000,
                "total_ns": 400_000_000,
                "bytes": size,
                "chunks": 3,
            }
            return Outcome(0, "tokens…\n" + json.dumps(reply) + "\n", "")
        if args[:2] == ["app", "status"]:
            return self.status(argv, flag("--name"))
        if args[:2] == ["app", "list"]:
            if self.list_fails:
                return Outcome(1, "", self.list_fails)
            items = [
                {"app": n, "state": a.state, "traffic_phase": a.traffic_phase()}
                for n, a in self.apps.items()
            ]
            return Outcome(0, json.dumps({"data": items}), "")
        if args[:2] == ["app", "delete"]:
            name = flag("--name")
            if self.delete_forbidden:
                return Outcome(1, "", "sema-app: organization API returned HTTP 403: forbidden")
            if name in self.delete_stuck:
                return Outcome(1, "", "delete timed out waiting for workers to stop")
            if name in self.apps:
                self.apps[name].state = "deleted"
            return Outcome(0, json.dumps({"data": {"app": name, "phase": "deleted"}}), "")
        if args[:2] in (["app", "suspend"], ["app", "resume"]):
            name = flag("--name")
            app = self.apps.get(name)
            if app is None or app.state != "active":
                return Outcome(
                    1,
                    "",
                    "sema-app: organization API returned HTTP 404: organization resource not found",
                )
            if args[1] == "suspend":
                app.admission = "suspended"
                app.releasing = 10**9 if name in self.suspend_stuck else 2
            else:
                if app.traffic_phase() != "suspended":
                    return Outcome(
                        1, "", "sema-app: organization API returned HTTP 409: suspension pending"
                    )
                app.admission = "open"
            return Outcome(
                0, json.dumps({"data": {"app": name, "admission_mode": app.admission}}), ""
            )
        raise AssertionError(f"unexpected CLI call {args}")

    def init(self, args, cwd: Path) -> Outcome:
        template = args[args.index("--template") + 1]
        name = args[-1]
        project = cwd / name
        project.mkdir(parents=True)
        spec = {
            "name": name,
            "image": "python@sha256:" + "b" * 64,
            "command": ["python", "/app/server.py"],
            "scaling": {"min_warm": 1, "max_replicas": 1},
        }
        if template == "llm":
            spec["artifacts"] = {"files": [], "mount_path": "/semaphore/artifacts/model"}
            spec["gpu"] = {"type": "H100", "count": 1}
        else:
            (project / "Dockerfile").write_text("FROM python\n")
            (project / "server.py").write_text("print('echo')\n")
        (project / "app.json").write_text(json.dumps(spec))
        return Outcome(0, "", "")

    def deploy(self, args, cwd: Path) -> Outcome:
        name = json.loads((cwd / "app.json").read_text())["name"]
        existing = self.apps.get(name)
        app = FakeApp(list(self.scripts.get(name, CPU_SCRIPT)))
        if existing is not None and existing.state == "active":
            app.admission = existing.admission  # a deploy does not resume a suspended app
            self.redeploys = getattr(self, "redeploys", 0) + 1
        with self.lock:
            self.apps[name] = app
        if name in self.deploy_fails:
            app.script = ["machine_boot", "failed"]
            return Outcome(1, "", "deploy: the app did not go live: image pull failed")
        if app.admission == "suspended" or not app.ready.wait(timeout=10):
            return Outcome(1, "", "deploy timed out")
        report = Path(args[args.index("--report") + 1])
        report.parent.mkdir(parents=True, exist_ok=True)
        report.write_text(
            json.dumps(
                {
                    "attempt_id": "a1",
                    "outcome": "live",
                    "ready_seconds": 42.5,
                    "phases": [{"name": "wait_for_ready", "seconds": 40.0}],
                }
            )
        )
        return Outcome(0, "live\n", "")

    def status(self, argv, name: str) -> Outcome:
        if self.interrupt_on_status:
            self.interrupt_on_status -= 1
            if self.interrupt_on_status == 0:
                from canary_run import Interrupted

                raise Interrupted()
        if Path(argv[0]).name in self.status_broken_for:
            return Outcome(1, "", "sema-app: cannot decode status: unknown field")
        app = self.apps.get(name)
        if app is None:
            return Outcome(
                1,
                "",
                "sema-app: organization API returned HTTP 404: organization resource not found",
            )
        return Outcome(0, json.dumps(app.answer()) + "\n", "")


@dataclass
class FakeClock:
    t: float = 1000.0
    day: datetime = datetime(2026, 12, 16, 3, 0, tzinfo=UTC)

    def monotonic(self) -> float:
        return self.t

    def sleep(self, seconds: float) -> None:
        self.t += seconds
        time.sleep(0.002)  # let the real deploy thread run between polls

    def now(self) -> datetime:
        return self.day

    def clock(self) -> Clock:
        return Clock(monotonic=self.monotonic, sleep=self.sleep, now=self.now)


def config_dict() -> dict:
    raw = json.loads(canary_config.CONFIG_PATH.read_text())
    raw["environments"]["stage"].update(
        enabled=True, canary_org=ORG, api_origin="https://api.stage.example"
    )
    raw["apps"]["gpu-8b"]["weights"] = {
        "huggingface": {"repository": "Qwen/Qwen3-8B", "revision": "c" * 40},
        "files": [
            {"path": "model-00001-of-00002.safetensors", "size": 9_000_000_000, "sha256": "d" * 64},
            {"path": "config.json", "size": 700, "sha256": "e" * 64},
        ],
    }
    return raw


class RecordingMetrics(Metrics):
    def __init__(self, env):
        super().__init__(env)
        self.sent = []

    def flush(self):
        self.sent += self.data
        self.data = []

    def values(self, name, **dims):
        return [
            m["Value"]
            for m in self.sent
            if m["MetricName"] == name
            and all({"Name": k, "Value": v} in m["Dimensions"] for k, v in dims.items())
        ]


@pytest.fixture
def platform():
    return FakePlatform(scripts={"canary-cpu": CPU_SCRIPT, "canary-llm-8b": GPU_SCRIPT})


@pytest.fixture
def make_options(tmp_path, platform):
    def build(
        raw=None,
        apps=(),
        allow_gpu=False,
        keys=None,
        roles=("candidate", "published"),
        store=None,
        clock=None,
    ):
        config = canary_config.parse(raw or config_dict())
        env = config.environment("stage")
        clis = {
            role: SemaCli(
                binary=tmp_path / f"sema-{role}",
                role=role,
                origin=env.api_origin,
                org=ORG,
                deploy_key=DEPLOY_KEY,
                home=tmp_path / f"home-{role}",
                runner=platform,
            )
            for role in roles
        }
        default_keys = {
            "deploy": Key(DEPLOY_KEY),
            "canary-cpu": Key(SESSION_KEY),
            "canary-llm-8b": Key(SESSION_KEY),
        }
        lookup = keys if keys is not None else default_keys
        fake_clock = clock or FakeClock()
        return RunOptions(
            env=env,
            config=config,
            clis=clis,
            keys=lambda name: lookup.get(name),
            store=store or LocalStore(tmp_path / "results"),
            metrics=RecordingMetrics("stage"),
            workdir=tmp_path / "work",
            only_apps=tuple(apps),
            allow_gpu=allow_gpu,
            clock=fake_clock.clock(),
        )

    return build
