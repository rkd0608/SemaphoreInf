"""One canary run: preflight, sweep, deploy and test each reference app, always tear down (ADR-145).

Exit codes: 0 passed, 1 failed (a step or an enforced SLO), 2 refused before acting (config,
credentials, budget, lock), 3 teardown could not be confirmed (resources may still be held).
"""

from __future__ import annotations

import json
import secrets
import signal
import threading
import time
from collections.abc import Callable
from dataclasses import dataclass, field
from datetime import UTC, datetime, timedelta
from pathlib import Path

import canary_apps
import canary_timeline as timeline
from canary_cli import CanaryRefused, CliFailed, SemaCli, check_service_key, last_json, redact
from canary_config import REQUEST_BUDGET_S, TEARDOWN_BUDGET_S, AppConfig, CanaryConfig, EnvCanary
from canary_store import (
    LockHeld,
    Metrics,
    Store,
    acquire_lock,
    gpu_runs_on,
    release_lock,
    result_key,
)

PASSED, FAILED, REFUSED, LEAKED = 0, 1, 2, 3
OUTCOMES = {PASSED: "pass", FAILED: "fail", REFUSED: "refused", LEAKED: "leak"}
DELETE_ATTEMPTS = 3
DELETE_WAIT_S = 600
CREDENTIAL_WARN_DAYS = 7


class Interrupted(BaseException):
    """SIGTERM or SIGINT arrived; unwinds through every finally so teardown still runs."""


@dataclass(frozen=True)
class Key:
    """A service key and, when known, when it expires."""

    token: str
    expires_at: datetime | None = None


KeySource = Callable[[str], Key | None]  # "deploy" or an app name -> its key


@dataclass
class Clock:
    """Injected time, so tests run without waiting."""

    monotonic: Callable[[], float] = time.monotonic
    sleep: Callable[[float], None] = time.sleep
    now: Callable[[], datetime] = lambda: datetime.now(UTC)


@dataclass
class RunOptions:
    env: EnvCanary
    config: CanaryConfig
    clis: dict[str, SemaCli]  # role -> CLI; "published" always, "candidate" for a release
    keys: KeySource
    store: Store
    metrics: Metrics
    workdir: Path
    only_apps: tuple[str, ...] = ()
    allow_gpu: bool = False
    trigger: str = "manual"
    release_version: str = ""
    clock: Clock = field(default_factory=Clock)


@dataclass
class Step:
    """One app deployed by one CLI."""

    app: AppConfig
    role: str
    record: dict = field(default_factory=dict)


def plan_steps(apps: list[AppConfig], roles: set[str]) -> list[Step]:
    """Deploy each app once per CLI role it names, skipping roles this run has no CLI for."""
    steps = []
    for app in apps:
        deploy_roles = [r for r in app.deploy_with if r in roles] or ["published"]
        steps += [Step(app, role) for role in dict.fromkeys(deploy_roles)]
    return steps


def worst_case_usd(config: CanaryConfig, steps: list[Step]) -> float:
    """What the run costs if every app uses every deadline, one app at a time."""
    total = 0.0
    for step in steps:
        hours = (step.app.ready_timeout_s + REQUEST_BUDGET_S + TEARDOWN_BUDGET_S) / 3600
        total += config.hourly_usd(step.app) * hours
    return round(total, 2)


def max_run_seconds(steps: list[Step]) -> int:
    return (
        sum(s.app.ready_timeout_s + REQUEST_BUDGET_S + TEARDOWN_BUDGET_S + 300 for s in steps) + 900
    )


def evaluate_slos(app: AppConfig, values: dict[str, float | None], *, fault: bool = False) -> list[dict]:
    """Check the SLOs that apply: recovery only in a fault case, start-up times only outside one.

    A phase the start never entered took 0 s; any other missing value fails its SLO.
    """
    results = []
    for name, slo in sorted(app.slo.items()):
        if (name == "recovery_s") != fault and name != "first_request_s":
            continue
        value = values.get(name, 0.0 if name.startswith("phase:") else None)
        ok = value is not None and value <= slo.max_s
        results.append({"name": name, "max_s": slo.max_s, "value_s": value, "enforce": slo.enforce, "ok": ok})
    return results


class CanaryRun:
    """Runs the plan; `execute` always returns an exit code and leaves a record."""

    def __init__(self, options: RunOptions):
        self.o = options
        self.run_id = options.clock.now().strftime("%Y%m%dt%H%M%S") + "-" + secrets.token_hex(3)
        self.created: list[str] = []  # app names this run may have created, in order
        self.failures: list[str] = []
        self.leaks: list[str] = []
        self.record: dict = {
            "schema_version": 1,
            "run_id": self.run_id,
            "environment": options.env.name,
            "trigger": options.trigger,
            "release_version": options.release_version,
            "started_at": options.clock.now().isoformat(timespec="seconds"),
            "steps": [],
            "gpu_deployed": False,
            "clis": {},
        }
        self.locked = False

    # -- entry --------------------------------------------------------------------------------

    def execute(self) -> int:
        previous = self._install_signals()
        code = REFUSED
        try:
            try:
                steps = self.preflight()
            except CliFailed as error:
                raise CanaryRefused(f"preflight: {error}") from error
            code = FAILED  # until every step passed and teardown is confirmed
            try:
                self.sweep()
                for step in steps:
                    self.run_step(step)
            except Interrupted:
                self.failures.append("interrupted; tearing down")
            except Exception as error:  # a canary bug must still tear down and fail the gate
                self.failures.append(f"canary error: {redact(repr(error))}")
            finally:
                self.teardown_all()
            code = FAILED if self.failures else PASSED
        except (CanaryRefused, LockHeld) as refusal:
            self.failures.append(f"refused: {refusal}")
        except Interrupted:
            self.failures.append("interrupted")
        finally:
            # Anything not confirmed deleted may still hold a machine.
            self.leaks += [name for name in self.created if name not in self.leaks]
            if self.leaks:
                code = LEAKED
            self._finish(code)
            self._restore_signals(previous)
        return code

    def _install_signals(self) -> dict:
        if threading.current_thread() is not threading.main_thread():
            return {}

        def interrupt(_signum, _frame):
            # The first signal unwinds into teardown; later ones are ignored so teardown can
            # finish (a SIGKILL cannot be caught: the next run's sweep and the hourly sweeper
            # delete what is left).
            for sig in (signal.SIGTERM, signal.SIGINT):
                signal.signal(sig, signal.SIG_IGN)
            raise Interrupted()

        return {sig: signal.signal(sig, interrupt) for sig in (signal.SIGTERM, signal.SIGINT)}

    @staticmethod
    def _restore_signals(previous: dict) -> None:
        for sig, handler in previous.items():
            signal.signal(sig, handler)

    # -- preflight ----------------------------------------------------------------------------

    def preflight(self) -> list[Step]:
        o = self.o
        apps = o.config.apps_for(o.env, o.only_apps)
        if not apps:
            raise CanaryRefused("no enabled canary apps for this environment")
        steps = plan_steps(apps, set(o.clis))
        gpu = [s for s in steps if s.app.uses_gpu]
        if gpu and not o.allow_gpu:
            raise CanaryRefused(f"{gpu[0].app.key} rents a GPU; pass --allow-gpu to spend on it")
        for step in steps:
            if step.app.template == "llm" and not step.app.weights_pinned:
                raise CanaryRefused(f"{step.app.key}: weights are not pinned")
        worst = worst_case_usd(o.config, steps)
        self.record["worst_case_usd"] = worst
        if worst > o.env.max_run_usd:
            raise CanaryRefused(
                f"worst-case cost ${worst} is over max_run_usd ${o.env.max_run_usd}"
            )
        if gpu:
            today = o.clock.now().strftime("%Y-%m-%d")
            used = gpu_runs_on(o.store, today)
            if used >= o.env.max_gpu_runs_per_day:
                raise CanaryRefused(f"{used} GPU canary runs today already (max_gpu_runs_per_day)")
        self._check_keys(steps)
        acquire_lock(o.store, self.run_id, o.clock.now(), max_run_seconds(steps))
        self.locked = True
        for role, cli in o.clis.items():
            self.record["clis"][role] = {"version": cli.version(), "binary": cli.binary.name}
        # The deploy key must see the canary org: service keys get not-found for any other org,
        # so a successful list also proves the key belongs to this org.
        for cli in o.clis.values():
            cli.list_apps()
        self.record["plan"] = [{"app": s.app.key, "cli": s.role} for s in steps]
        return steps

    def _check_keys(self, steps: list[Step]) -> None:
        now = self.o.clock.now()
        names = ["deploy", *dict.fromkeys(s.app.name for s in steps)]
        soonest = None
        for name in names:
            key = self.o.keys(name)
            if key is None:
                raise CanaryRefused(f"no canary key for {name}")
            check_service_key(key.token, f"the {name} key")
            if key.expires_at is not None:
                if key.expires_at <= now:
                    raise CanaryRefused(
                        f"the {name} key expired at {key.expires_at.isoformat()}; run rotate-keys"
                    )
                left = (key.expires_at - now) / timedelta(days=1)
                soonest = left if soonest is None else min(soonest, left)
        if soonest is not None:
            self.record["credential_days_left"] = round(soonest, 1)
            self.o.metrics.add("CredentialDaysLeft", soonest, "None")

    # -- sweep and teardown --------------------------------------------------------------------

    def sweep(self) -> None:
        """Delete canary apps a crashed earlier run left behind (this run holds the lock)."""
        cli = self._any_cli()
        leftovers = [name for name in cli.list_apps() if name.startswith("canary-")]
        self.record["swept"] = leftovers
        for name in leftovers:
            if name not in self.created:
                self.created.append(name)
            self.delete(cli, name)

    def delete(self, cli: SemaCli, name: str) -> bool:
        """Delete and confirm the app is gone; True when confirmed."""
        started = self.o.clock.monotonic()
        for attempt in range(1, DELETE_ATTEMPTS + 1):
            try:
                outcome = cli.delete(name, DELETE_WAIT_S)
                # "deleted" is the API's confirmed retirement: no session, replica or machine of
                # the app remains (pkg/directory/appdir/org_app_delete.go). Not-found means the
                # app never existed or is already gone; preflight proved the key sees this org.
                gone = deletion_phase(outcome.stdout) == "deleted" if outcome.code == 0 else False
                if gone or cli.status(name) is None:
                    if name in self.created:
                        self.created.remove(name)
                    self.o.metrics.add(
                        "TeardownSeconds", self.o.clock.monotonic() - started, App=name
                    )
                    return True
            except Exception as error:  # keep retrying; an unconfirmed delete is reported as a leak
                self.failures.append(f"delete {name} attempt {attempt}: {redact(str(error))}")
            self.o.clock.sleep(10 * attempt)
        return False

    def teardown_all(self) -> None:
        cli = self._any_cli()
        for name in list(self.created):
            if not self.delete(cli, name):
                self.leaks.append(name)

    def _any_cli(self) -> SemaCli:
        return self.o.clis.get("candidate") or self.o.clis["published"]

    # -- one step -------------------------------------------------------------------------------

    def run_step(self, step: Step) -> None:
        o, app = self.o, step.app
        cli = o.clis[step.role]
        rec = step.record = {
            "app": app.key,
            "name": app.name,
            "cli": step.role,
            "gpu": app.uses_gpu,
        }
        self.record["steps"].append(rec)
        values: dict[str, float | None] = {}
        try:
            project = canary_apps.prepare(cli, app, o.workdir / self.run_id / step.role)
            if app.uses_gpu:
                self.record["gpu_deployed"] = True
            self.created.append(app.name)
            ready, deploy_started = self.deploy_and_watch(cli, app, project, rec)
            values["ready_s"] = rec.get("ready_s")
            for phase, seconds in rec.get("phases", {}).items():
                values[f"phase:{phase}"] = seconds
            if not ready:
                raise StepFailed(
                    f"{app.key} via {step.role} CLI did not become ready: {rec.get('deploy_error', '')}"
                )
            reply = self.request(cli, app, project, rec)
            values["first_request_s"] = reply
            for role in app.read_with:
                if role != step.role and role in o.clis:
                    self.cross_read(o.clis[role], app, project, rec)
            rec["held_seconds"] = round(o.clock.monotonic() - deploy_started, 1)
        except (StepFailed, CliFailed, CanaryRefused) as error:
            rec["error"] = redact(str(error))
            self.failures.append(rec["error"])
            self.diagnose(cli, app, rec)
        finally:
            if app.name in self.created:
                started = o.clock.monotonic()
                rec["teardown_ok"] = self.delete(cli, app.name)
                rec["teardown_s"] = round(o.clock.monotonic() - started, 1)
                if not rec["teardown_ok"]:
                    self.leaks.append(app.name)
                    self.created.remove(app.name)
            rec["slo"] = evaluate_slos(app, values)
            for slo in rec["slo"]:
                if slo["enforce"] and not slo["ok"] and "error" not in rec:
                    self.failures.append(
                        f"{app.key}: SLO {slo['name']} {slo['value_s']} > {slo['max_s']}s"
                    )
            self._step_metrics(step, values)

    def deploy_and_watch(
        self,
        cli: SemaCli,
        app: AppConfig,
        project: Path,
        rec: dict,
        hook: Callable[[float, dict], None] | None = None,
    ) -> tuple[bool, float]:
        """Run `sema-app deploy` and poll status beside it; True when the app went ready.

        `hook` sees every status answer (fault cases use it to strike at the right phase).
        """
        o = self.o
        report = project / ".sema" / "canary-deploy.json"
        result: dict = {}

        def deploy() -> None:
            try:
                result["outcome"] = cli.deploy(
                    project, app.name, app.build, app.ready_timeout_s, report
                )
            except Exception as error:  # surfaced in the record, never swallowed
                result["error"] = error

        started = o.clock.monotonic()
        worker = threading.Thread(target=deploy, name=f"deploy-{app.key}", daemon=True)
        worker.start()
        samples: list[timeline.Sample] = []
        poll_errors = 0
        deadline = started + app.ready_timeout_s + 120
        while o.clock.monotonic() < deadline:
            try:
                status = cli.status(app.name)
                if status is not None:
                    at = o.clock.monotonic() - started
                    samples.append(timeline.sample(at, status))
                    if hook is not None:
                        hook(at, status)
            except CliFailed as error:
                poll_errors += 1
                rec["last_poll_error"] = error.detail[-300:]
            if not worker.is_alive():
                break
            o.clock.sleep(o.config.poll_interval_s)
        worker.join(timeout=5)
        elapsed = o.clock.monotonic() - started
        final = cli.status(app.name) or {}
        samples.append(timeline.sample(elapsed, final))
        outcome = result.get("outcome")
        rec["deploy_exit"] = outcome.code if outcome else None
        if outcome is not None and outcome.code != 0:
            rec["deploy_error"] = redact(outcome.stderr.strip()[-1200:])
        if "error" in result:
            rec["deploy_error"] = redact(str(result["error"]))
        rec["status_poll_errors"] = poll_errors
        rec["last_phase"] = timeline.last_phase(samples)
        observed = timeline.first_ready(samples)
        rec["phases"] = timeline.phase_seconds(
            samples, end=observed if observed is not None else elapsed
        )
        weights = max((s.weights_bytes for s in samples), default=0)
        if weights:
            rec["weights_bytes"] = weights
        reported = _read_report(report)
        rec["deploy_report"] = reported
        ready = outcome is not None and outcome.code == 0 and timeline.classify(final) == "ready"
        rec["ready_s"] = reported.get("ready_seconds") if ready else None
        if ready and rec["ready_s"] is None:
            rec["ready_s"] = round(observed if observed is not None else elapsed, 1)
        rec["observed_ready_s"] = observed
        return ready, started

    def request(self, cli: SemaCli, app: AppConfig, project: Path, rec: dict) -> float:
        key = self.o.keys(app.name)
        reply = cli.connect(
            project, app.name, key.token if key else "", app.request_kind, app.request
        )
        check_reply(app, reply)
        rec["request"] = {
            "grant_s": _seconds(reply.get("grant_ns")),
            "first_output_s": _seconds(reply.get("first_output_ns")),
            "total_s": _seconds(reply.get("total_ns")),
            "bytes": reply.get("bytes"),
            "chunks": reply.get("chunks"),
            "status": reply.get("status"),
        }
        return rec["request"]["first_output_s"]

    def cross_read(self, other: SemaCli, app: AppConfig, project: Path, rec: dict) -> None:
        """The other CLI version reads the live app and sends it a request."""
        try:
            status = other.status(app.name)
        except CliFailed as error:
            raise StepFailed(
                f"{app.key}: the {other.role} CLI could not read the ready app's status: {error}"
            ) from error
        if status is None or timeline.classify(status) != "ready":
            raise StepFailed(
                f"{app.key}: the {other.role} CLI could not read the ready app's status"
            )
        key = self.o.keys(app.name)
        reply = other.connect(
            project, app.name, key.token if key else "", app.request_kind, app.request
        )
        check_reply(app, reply)
        rec.setdefault("reads", []).append(
            {
                "cli": other.role,
                "status_ok": True,
                "request_ok": True,
                "first_output_s": _seconds(reply.get("first_output_ns")),
            }
        )

    def diagnose(self, cli: SemaCli, app: AppConfig, rec: dict) -> None:
        """Keep what the API says went wrong (redacted), for the record and the alarm."""
        try:
            status = timeline.unwrap(cli.status(app.name) or {})
        except (CliFailed, CanaryRefused):
            return
        runtime = status.get("runtime") or {}
        rec["diagnostics"] = json.loads(
            redact(
                json.dumps(
                    {
                        "state": status.get("state"),
                        "revisions": runtime.get("revisions"),
                        "recent_failures": (runtime.get("recent_failures") or [])[:5],
                        "placement_blocked": runtime.get("placement_blocked"),
                    }
                )
            )
        )

    # -- results --------------------------------------------------------------------------------

    def _step_metrics(self, step: Step, values: dict[str, float | None]) -> None:
        m, dims = self.o.metrics, {"App": step.app.key, "Cli": step.role}
        m.add("StepSucceeded", 0 if "error" in step.record else 1, "Count", **dims)
        for name, metric in (
            ("ready_s", "ReadySeconds"),
            ("first_request_s", "FirstRequestSeconds"),
        ):
            if values.get(name) is not None:
                m.add(metric, values[name], **dims)
        for phase, seconds in step.record.get("phases", {}).items():
            m.add("PhaseSeconds", seconds, Phase=phase, **dims)
        breaches = sum(1 for slo in step.record.get("slo", []) if not slo["ok"])
        m.add("SloBreaches", breaches, "Count", **dims)

    def _finish(self, code: int) -> None:
        o = self.o
        self.record.update(
            finished_at=o.clock.now().isoformat(timespec="seconds"),
            exit_code=code,
            outcome=OUTCOMES[code],
            failures=[redact(f) for f in self.failures],
            leaks=self.leaks,
        )
        o.metrics.add("RunSucceeded", 1 if code == PASSED else 0, "Count")
        o.metrics.add("TeardownFailed", 1 if code == LEAKED else 0, "Count")
        try:
            o.store.put_json(result_key(self.record), self.record)
        except Exception as error:  # the local copy below still exists; say so loudly
            self.record.setdefault("failures", []).append(f"storing the result failed: {error}")
        o.workdir.mkdir(parents=True, exist_ok=True)
        (o.workdir / f"{self.run_id}.json").write_text(json.dumps(self.record, indent=2) + "\n")
        try:
            o.metrics.flush()
        except Exception as error:
            self.record["failures"].append(f"sending metrics failed: {error}")
        if self.locked:
            release_lock(o.store, self.run_id)


class StepFailed(RuntimeError):
    """A reference app did not behave like a working customer app."""


def check_reply(app: AppConfig, reply: dict) -> None:
    if not reply.get("session_id"):
        raise StepFailed(f"{app.key}: connect returned no session")
    if app.request_kind == "websocket":
        want = len(str(app.request.get("message", "canary")).encode())
        if app.request.get("expect_echo", True) and reply.get("bytes") != want:
            raise StepFailed(f"{app.key}: echo returned {reply.get('bytes')} bytes, want {want}")
    else:
        if reply.get("status", 200) != 200 or (reply.get("bytes") or 0) < int(
            app.request.get("min_bytes", 1)
        ):
            raise StepFailed(
                f"{app.key}: request returned status {reply.get('status')} and {reply.get('bytes')} bytes"
            )


def deletion_phase(stdout: str) -> str:
    return str(timeline.unwrap(last_json(stdout)).get("phase", ""))


def _seconds(nanoseconds) -> float | None:
    return round(nanoseconds / 1e9, 3) if isinstance(nanoseconds, int | float) else None


def _read_report(path: Path) -> dict:
    try:
        report = json.loads(path.read_text())
    except (OSError, json.JSONDecodeError):
        return {}
    return {
        k: report.get(k)
        for k in (
            "attempt_id",
            "outcome",
            "elapsed_seconds",
            "ready_seconds",
            "revision_id",
            "artifact_import_job",
        )
        if k in report
    } | {
        "phases": {
            p.get("name"): p.get("seconds") for p in report.get("phases") or [] if p.get("name")
        }
    }
