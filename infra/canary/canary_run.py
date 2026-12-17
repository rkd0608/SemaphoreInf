"""One canary run: preflight, sweep, deploy and test each reference app, always tear down (ADR-145).

Exit codes: 0 passed; 1 failed (the platform did not behave: a step or an enforced SLO); 2 no
verdict (refused before acting, or the canary itself could not do its job: credentials, the
lock, a refused delete); 3 teardown could not be confirmed (resources may still be held).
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
from canary_cli import (
    CanaryRefused,
    CliFailed,
    SemaCli,
    check_service_key,
    holds_nothing,
    kill_running,
    last_json,
    redact,
    refused_by_api,
)
from canary_config import REQUEST_BUDGET_S, AppConfig, CanaryConfig, EnvCanary
from canary_store import (
    LockHeld,
    Metrics,
    Store,
    acquire_lock,
    gpu_runs_on,
    mark_gpu_start,
    release_lock,
    result_key,
)

PASSED, FAILED, REFUSED, LEAKED = 0, 1, 2, 3
OUTCOMES = {PASSED: "pass", FAILED: "fail", REFUSED: "refused", LEAKED: "leak"}
RELEASE_ATTEMPTS = 3
RELEASE_WAIT_S = 600  # per attempt: the delete's --wait, or the wait for a confirmed suspension
CREDENTIAL_WARN_DAYS = 7
POLL_SLACK_S = 120  # status polling continues this long past the deploy's own --timeout
KILL_SLACK_S = 300  # the deploy subprocess is killed this long past its --timeout
DELETE_FORBIDDEN = (
    "the API refused to delete a canary app with the deploy key (service keys cannot hold the "
    "manage permission DeleteOrgApp needs); the app was suspended instead. Set teardown "
    '"suspend" for this environment, or add a delete scope to the API (ADR-145)'
)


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
    # Creates the apps without testing them, so their sessions:mint keys can be issued
    # (rotate-keys needs an active app). Always a no-verdict run.
    bootstrap: bool = False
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


def step_seconds(step: Step, extra_s: float = 0) -> float:
    """The longest one step can hold its machine when every deadline runs out: the deploy and
    its watch, the kill slack, the request and every cross-version read, `extra_s` (a fault
    case's recovery wait), and every teardown attempt with its back-off."""
    reads = len([r for r in step.app.read_with if r != step.role])
    return (
        step.app.ready_timeout_s
        + POLL_SLACK_S
        + KILL_SLACK_S
        + REQUEST_BUDGET_S * (1 + reads)
        + extra_s
        + RELEASE_ATTEMPTS * (RELEASE_WAIT_S + 120)
        + sum(10 * a for a in range(1, RELEASE_ATTEMPTS + 1))
    )


def worst_case_usd(config: CanaryConfig, steps: list[Step], extra_s: float = 0) -> float:
    """What the run costs if every app uses every deadline, one app at a time. A teardown the
    API never confirms is not bounded here: it exits 3 and alarms."""
    total = sum(config.hourly_usd(s.app) * step_seconds(s, extra_s) / 3600 for s in steps)
    return round(total, 2)


def max_run_seconds(steps: list[Step], extra_s: float = 0) -> int:
    return int(sum(step_seconds(s, extra_s) for s in steps)) + 900


def evaluate_slos(
    app: AppConfig, values: dict[str, float | None], *, fault: bool = False
) -> list[dict]:
    """Check the SLOs that apply: recovery only in a fault case, start-up times only outside one.

    A phase the start never entered took 0 s; any other missing value fails its SLO.
    """
    results = []
    for name, slo in sorted(app.slo.items()):
        if (name == "recovery_s") != fault and name != "first_request_s":
            continue
        value = values.get(name, 0.0 if name.startswith("phase:") else None)
        ok = value is not None and value <= slo.max_s
        results.append(
            {"name": name, "max_s": slo.max_s, "value_s": value, "enforce": slo.enforce, "ok": ok}
        )
    return results


class CanaryRun:
    """Runs the plan; `execute` always returns an exit code and leaves a record."""

    def __init__(self, options: RunOptions):
        self.o = options
        self.run_id = options.clock.now().strftime("%Y%m%dt%H%M%S") + "-" + secrets.token_hex(3)
        self.created: list[str] = []  # app names this run may have created, in order
        self.failures: list[str] = []  # the platform misbehaved: a verdict
        self.problems: list[str] = []  # the canary could not do its job: no verdict
        self.leaks: list[str] = []
        self.delete_forbidden = options.env.teardown == "suspend"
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
            except PreflightFailed as error:
                self.failures.append(str(error))
                raise CanaryRefused("preflight failed against the API") from error
            except CliFailed as error:
                raise CanaryRefused(f"preflight: {error}") from error
            code = FAILED  # until every step passed and teardown is confirmed
            try:
                self.sweep()
                for index, step in enumerate(steps):
                    last = all(s.app.name != step.app.name for s in steps[index + 1 :])
                    self.run_step(step, last=last)
            except Interrupted:
                self.problems.append("interrupted; tearing down")
            except Exception as error:  # a canary bug must still tear down; no verdict
                self.problems.append(f"canary error: {redact(repr(error))}")
            finally:
                self.teardown_all()
                self.audit()
            code = FAILED if self.failures else REFUSED if self.problems else PASSED
        except (CanaryRefused, LockHeld) as refusal:
            self.problems.append(f"refused: {refusal}")
            if self.failures:  # preflight reached the new API and it failed: a verdict
                code = FAILED
        except Interrupted:
            self.problems.append("interrupted")
        finally:
            # Anything not confirmed released may still hold a machine.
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
        for role, cli in o.clis.items():
            self.record["clis"][role] = {"version": cli.version(), "binary": cli.binary.name}
        self.take_lock(max_run_seconds(steps, self.extra_step_s()))
        # The deploy key must see the canary org: service keys get not-found for any other org,
        # so a successful list also proves the key belongs to this org. A refused key is a set-up
        # problem; any other failure is the API misbehaving (a verdict on this release).
        for cli in o.clis.values():
            try:
                cli.list_apps()
            except CliFailed as error:
                if refused_by_api(error) or "HTTP 404" in error.detail:
                    raise CanaryRefused(
                        f"the deploy key cannot read the canary org: {error}"
                    ) from error
                raise PreflightFailed(
                    f"{cli.role} CLI could not list the canary org's apps: {error}"
                ) from error
        self.record["plan"] = [{"app": s.app.key, "cli": s.role} for s in steps]
        self.record["teardown_mode"] = o.env.teardown
        return steps

    def extra_step_s(self) -> float:
        """Seconds a step may hold its machine beyond the normal deadlines (fault recovery)."""
        return 0

    def take_lock(self, max_run_s: int) -> None:
        """Release runs wait a few minutes for the hourly sweeper; other runs refuse at once."""
        o = self.o
        waited = 0
        while True:
            try:
                acquire_lock(o.store, self.run_id, o.clock.now(), max_run_s)
                self.locked = True
                return
            except LockHeld:
                if o.trigger != "release" or waited >= LOCK_WAIT_S:
                    raise
            o.clock.sleep(30)
            waited += 30

    def _check_keys(self, steps: list[Step]) -> None:
        now = self.o.clock.now()
        names = (
            ["deploy"]
            if self.o.bootstrap
            else ["deploy", *dict.fromkeys(s.app.name for s in steps)]
        )
        soonest = None
        for name in names:
            key = self.o.keys(name)
            if key is None:
                hint = (
                    ""
                    if name == "deploy"
                    else (
                        "; if the app does not exist yet, run once with --bootstrap, then rotate-keys"
                    )
                )
                raise CanaryRefused(f"no canary key for {name}{hint}")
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
        """Release canary apps a crashed earlier run left holding machines (this run holds the
        lock, so no live run owns them). Deleted apps stay listed; suspended ones hold nothing."""
        cli = self._any_cli()
        leftovers = [
            item["app"]
            for item in cli.list_apps()
            if item["app"].startswith("canary-")
            and item["state"] != "deleted"
            and item["traffic_phase"] != "suspended"
        ]
        self.record["swept"] = leftovers
        for name in leftovers:
            if name not in self.created:
                self.created.append(name)
            if self.release(cli, name):
                self.created.remove(name)
            else:
                self.leaks.append(name)
                self.created.remove(name)

    def release(self, cli: SemaCli, name: str) -> str:
        """Give back everything the app holds and confirm it with the API.

        Returns "deleted", "suspended", or "" when the API never confirmed it.
        """
        started = self.o.clock.monotonic()
        for attempt in range(1, RELEASE_ATTEMPTS + 1):
            try:
                result = (
                    self._suspend(cli, name) if self.delete_forbidden else self._delete(cli, name)
                )
                if result:
                    self.o.metrics.add(
                        "TeardownSeconds", self.o.clock.monotonic() - started, App=name
                    )
                    return result
            except Interrupted:
                raise
            except Exception as error:  # keep trying; an unconfirmed release is a leak
                self.failures.append(f"release {name} attempt {attempt}: {redact(str(error))}")
            self.o.clock.sleep(10 * attempt)
        return ""

    def _delete(self, cli: SemaCli, name: str) -> str:
        outcome = cli.delete(name, RELEASE_WAIT_S)
        # "deleted" is the API's confirmed retirement: no session, replica or machine of the app
        # remains (pkg/directory/appdir/org_app_delete.go).
        if outcome.code == 0 and deletion_phase(outcome.stdout) == "deleted":
            return "deleted"
        if outcome.code != 0 and refused_by_api(
            CliFailed("app delete", outcome.code, outcome.stderr)
        ):
            self.delete_forbidden = True
            if DELETE_FORBIDDEN not in self.problems:
                self.problems.append(DELETE_FORBIDDEN)
            return self._suspend(cli, name)
        status = cli.status(name)
        if status is None or timeline.unwrap(status).get("state") == "deleted":
            return "deleted"
        return ""

    def _suspend(self, cli: SemaCli, name: str) -> str:
        """Suspend and wait until the API reports no session and no allocation left."""
        status = cli.status(name)
        if status is None or timeline.unwrap(status).get("state") == "deleted":
            return "deleted"
        if timeline.unwrap(status).get("admission_mode") != "suspended":
            cli.traffic("suspend", name)
        deadline = self.o.clock.monotonic() + RELEASE_WAIT_S
        while True:
            status = cli.status(name)
            if holds_nothing(status):
                return (
                    "deleted"
                    if status is None or timeline.unwrap(status).get("state") == "deleted"
                    else "suspended"
                )
            if self.o.clock.monotonic() >= deadline:
                return ""
            self.o.clock.sleep(self.o.config.poll_interval_s)

    def teardown_all(self) -> None:
        # A deploy still running (its watch gave up, or a signal arrived) could re-create or
        # resume the app after it was released: kill every CLI process group first.
        kill_running()
        cli = self._any_cli()
        for name in list(self.created):
            if self.release(cli, name):
                self.created.remove(name)
            else:
                self.leaks.append(name)
                self.created.remove(name)

    def audit(self) -> None:
        """After teardown, every canary app must hold nothing; anything else is a leak."""
        try:
            listed = self._any_cli().list_apps()
        except Exception as error:
            self.problems.append(f"post-teardown audit could not list apps: {redact(str(error))}")
            return
        for item in listed:
            name = item["app"]
            if not name.startswith("canary-") or item["state"] == "deleted" or name in self.leaks:
                continue
            try:
                held = not holds_nothing(self._any_cli().status(name))
            except Exception:
                held = True
            if held:
                self.leaks.append(name)

    def _any_cli(self) -> SemaCli:
        return self.o.clis.get("candidate") or self.o.clis["published"]

    # -- one step -------------------------------------------------------------------------------

    def run_step(self, step: Step, last: bool = True) -> None:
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
                mark_gpu_start(o.store, o.clock.now().strftime("%Y-%m-%d"), self.run_id, app.key)
                self.record["gpu_deployed"] = True
            if app.name not in self.created:
                self.created.append(app.name)
            self.reopen(cli, app, rec)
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
            rec["completed"] = True
        except SetupProblem as problem:
            rec["problem"] = redact(str(problem))
            self.problems.append(rec["problem"])
        except (StepFailed, CliFailed, CanaryRefused) as error:
            rec["error"] = redact(str(error))
            self.failures.append(rec["error"])
            self.diagnose(cli, app, rec)
        finally:
            # The next step of the same app (the other CLI) redeploys over this one; release
            # once, after the app's last step.
            if last and app.name in self.created:
                started = o.clock.monotonic()
                rec["teardown"] = self.release(cli, app.name)
                rec["teardown_ok"] = bool(rec["teardown"])
                rec["teardown_s"] = round(o.clock.monotonic() - started, 1)
                self.created.remove(app.name)
                if not rec["teardown_ok"]:
                    self.leaks.append(app.name)
            rec["slo"] = evaluate_slos(app, values)
            for slo in rec["slo"]:
                # Only a step that ran to the end is judged by its SLOs; an error, a set-up
                # problem or an interruption already decided it.
                if slo["enforce"] and not slo["ok"] and rec.get("completed"):
                    self.failures.append(
                        f"{app.key}: SLO {slo['name']} {slo['value_s']} > {slo['max_s']}s"
                    )
            self._step_metrics(step, values)

    def reopen(self, cli: SemaCli, app: AppConfig, rec: dict) -> None:
        """A suspended canary app (teardown "suspend") must be resumed before a deploy can go
        ready. Resuming warms its old revision until the new one replaces it (max_replicas 1)."""
        status = cli.status(app.name)
        if status is None:
            return
        body = timeline.unwrap(status)
        if body.get("state") != "active" or body.get("admission_mode") != "suspended":
            return
        rec["resumed_existing_app"] = True
        deadline = self.o.clock.monotonic() + RELEASE_WAIT_S
        while True:
            try:
                cli.traffic("resume", app.name)
                return
            except CliFailed as error:  # still draining its last suspension
                if self.o.clock.monotonic() >= deadline:
                    raise StepFailed(
                        f"{app.key}: could not resume the suspended app: {error}"
                    ) from error
            self.o.clock.sleep(self.o.config.poll_interval_s)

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
        deadline = started + app.ready_timeout_s + POLL_SLACK_S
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
        if worker.is_alive():
            # Past every deadline: kill the deploy's process group so it cannot create or update
            # the app after teardown, then wait for its thread.
            kill_running()
            worker.join(timeout=30)
            rec["deploy_killed"] = True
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
        reply = self._connect(cli, app, project)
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
        reply = self._connect(other, app, project)
        check_reply(app, reply)
        rec.setdefault("reads", []).append(
            {
                "cli": other.role,
                "status_ok": True,
                "request_ok": True,
                "first_output_s": _seconds(reply.get("first_output_ns")),
            }
        )

    def _connect(self, cli: SemaCli, app: AppConfig, project: Path) -> dict:
        if self.o.bootstrap:
            raise SetupProblem(f"bootstrap run: {app.name} exists now; run rotate-keys")
        key = self.o.keys(app.name)
        if key is None:
            raise SetupProblem(
                f"no session key for {app.name}; the app now exists, so run rotate-keys"
            )
        try:
            return cli.connect(project, app.name, key.token, app.request_kind, app.request)
        except CliFailed as error:
            if refused_by_api(error):
                raise SetupProblem(
                    f"the API refused {app.name}'s session key ({error.detail[-200:]}); it may "
                    "have expired or been revoked (deleting an app revokes its session keys); "
                    "run rotate-keys"
                ) from error
            raise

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
            problems=[redact(p) for p in self.problems],
            leaks=self.leaks,
        )
        if code == REFUSED and self.record["steps"]:
            self.record["outcome"] = "no_verdict"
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


class SetupProblem(RuntimeError):
    """The canary's own set-up (credentials, keys) stopped it; says nothing about the release."""


class PreflightFailed(RuntimeError):
    """The just-released API failed a read the canary needs before deploying anything."""


LOCK_WAIT_S = 600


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
