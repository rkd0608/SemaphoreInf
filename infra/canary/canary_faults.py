"""On-demand fault cases: break the canary's own start-up and check the platform recovers.

- worker-kill: delete the canary app's worker while it downloads weights (or boots, for an app
  without weights). The controller must start a new worker.
- lease-expiry: stop that worker so it stops renewing its lease; the lease must expire and the
  controller must replace the worker.
- api-restart: restart the API service while the app starts. This touches every organization in
  the environment, so the config refuses it on prod.

The target worker is found only through the canary org's own app status (its allocation ID),
then matched on the provider by allocation label and this environment's cluster prefix; anything
but exactly one match is refused. A case passes when the app is ready again within its
`recovery_s` SLO, a request succeeds, and teardown leaves no worker behind.
"""

from __future__ import annotations

import json
from collections.abc import Callable
from dataclasses import dataclass

import canary_apps
import canary_timeline as timeline
from canary_cli import CanaryRefused, CliFailed, redact
from canary_config import FAULTS, SHARED_IMPACT_FAULTS
from canary_run import CanaryRun, RunOptions, SetupProblem, Step, StepFailed, evaluate_slos
from canary_store import mark_gpu_start

TRIGGER_PHASES = {
    "worker-kill": ("weight_download", "image_pull", "app_start"),
    "lease-expiry": ("weight_download", "image_pull", "app_start"),
    "api-restart": ("app_start", "weight_download", "image_pull"),
}
DEFAULT_RECOVERY_S = {"cpu": 600, "gpu": 2400}


@dataclass(frozen=True)
class Worker:
    """A provider machine matched to one canary allocation."""

    provider: str  # nebius or ec2
    instance: str
    allocation: str


# provider actions, injected so tests never reach a cloud
NebiusCall = Callable[..., dict]
AwsCall = Callable[..., str]
SsmRestart = Callable[[], None]


@dataclass
class FaultTools:
    """How the case reaches the provider and the API host (operator credentials)."""

    nebius: NebiusCall | None
    aws: AwsCall | None
    nebius_project: str
    restart_api: SsmRestart | None


def canary_allocations(status: dict) -> list[str]:
    """Allocation IDs of the desired revision in the canary app's own status."""
    data = timeline.unwrap(status)
    revision = timeline.desired_revision(data).get("revision_id")
    runtime = data.get("runtime") or {}
    return [
        a["allocation_id"]
        for a in runtime.get("allocations") or []
        if a.get("revision_id") == revision and a.get("allocation_id")
    ]


def find_worker(tools: FaultTools, allocation: str, cluster_prefix: str) -> Worker:
    matches: list[Worker] = []
    if tools.nebius is not None:
        listed = tools.nebius("compute", "instance", "list", "--parent-id", tools.nebius_project)
        for item in listed.get("items", []):
            labels = item.get("metadata", {}).get("labels", {})
            if labels.get("semaphore-allocation") == allocation and labels.get(
                "semaphore-cluster", ""
            ).startswith(cluster_prefix):
                matches.append(Worker("nebius", item["metadata"]["id"], allocation))
    if tools.aws is not None:
        described = json.loads(
            tools.aws(
                "ec2",
                "describe-instances",
                "--filters",
                f"Name=tag:semaphore:allocation,Values={allocation}",
                "Name=instance-state-name,Values=pending,running,stopping,stopped",
            )
            or "{}"
        )
        for reservation in described.get("Reservations", []):
            for instance in reservation.get("Instances", []):
                tags = {t["Key"]: t["Value"] for t in instance.get("Tags", [])}
                if tags.get("semaphore:cluster", "").startswith(cluster_prefix):
                    matches.append(Worker("ec2", instance["InstanceId"], allocation))
    if len(matches) != 1:
        raise CanaryRefused(
            f"allocation {allocation} matched {len(matches)} workers; refusing to touch any"
        )
    return matches[0]


def inject(case: str, tools: FaultTools, worker: Worker | None) -> str:
    if case == "api-restart":
        if tools.restart_api is None:
            raise CanaryRefused("api-restart needs the environment's API host")
        tools.restart_api()
        return "restarted the API service"
    if worker is None:
        raise CanaryRefused(f"{case} needs a worker")
    stop = case == "lease-expiry"
    if worker.provider == "nebius":
        tools.nebius("compute", "instance", "stop" if stop else "delete", "--id", worker.instance)
    else:
        tools.aws(
            "ec2",
            "stop-instances" if stop else "terminate-instances",
            "--instance-ids",
            worker.instance,
        )
    return f"{'stopped' if stop else 'deleted'} {worker.provider} worker {worker.instance}"


def worker_still_running(tools: FaultTools, worker: Worker) -> bool:
    try:
        if worker.provider == "nebius":
            got = tools.nebius("compute", "instance", "get", "--id", worker.instance)
            return (got.get("status", {}).get("state", "") or "").upper() not in (
                "DELETED",
                "DELETING",
                "",
            )
        described = json.loads(
            tools.aws("ec2", "describe-instances", "--instance-ids", worker.instance) or "{}"
        )
        states = [
            i["State"]["Name"]
            for r in described.get("Reservations", [])
            for i in r.get("Instances", [])
        ]
        return any(s not in ("terminated", "shutting-down") for s in states)
    except RuntimeError as error:
        return "not found" not in str(error).lower() and "NotFound" not in str(error)


class FaultRun(CanaryRun):
    """A canary run of one app with one injected fault."""

    def __init__(self, options: RunOptions, case: str, tools: FaultTools):
        if case not in FAULTS:
            raise CanaryRefused(f"unknown fault case {case}")
        if case not in options.env.faults:
            raise CanaryRefused(f"{case} is not enabled for {options.env.name}")
        if options.env.name == "prod" and case in SHARED_IMPACT_FAULTS:
            raise CanaryRefused(f"{case} affects every organization; refused on prod")
        if len(options.only_apps) != 1:
            raise CanaryRefused("a fault case runs against exactly one app (--apps)")
        super().__init__(options)
        self.case, self.tools = case, tools
        self.workers: list[Worker] = []
        self.record["trigger"] = "fault"
        self.record["fault"] = {"case": case}

    def extra_step_s(self) -> float:
        """The recovery wait, which holds the machine on top of the normal deadlines."""
        app = self.o.config.apps[self.o.only_apps[0]]
        if "recovery_s" in app.slo:
            return app.slo["recovery_s"].max_s
        return DEFAULT_RECOVERY_S["gpu" if app.uses_gpu else "cpu"]

    def run_step(self, step: Step, last: bool = True) -> None:
        o, app = self.o, step.app
        cli = o.clis[step.role]
        rec = step.record = {
            "app": app.key,
            "name": app.name,
            "cli": step.role,
            "gpu": app.uses_gpu,
            "fault": self.case,
        }
        self.record["steps"].append(rec)
        values: dict[str, float | None] = {}
        injected: dict = {}

        def hook(at: float, status: dict) -> None:
            if injected or timeline.classify(status) not in TRIGGER_PHASES[self.case]:
                return
            worker = None
            if self.case != "api-restart":
                allocations = canary_allocations(status)
                if not allocations:
                    return
                worker = find_worker(self.tools, allocations[0], o.env.nebius_cluster_prefix)
                self.workers.append(worker)
            injected.update(
                at=at, phase=timeline.classify(status), action=inject(self.case, self.tools, worker)
            )

        try:
            project = canary_apps.prepare(cli, app, o.workdir / self.run_id / step.role)
            if app.uses_gpu:
                mark_gpu_start(o.store, o.clock.now().strftime("%Y-%m-%d"), self.run_id, app.key)
                self.record["gpu_deployed"] = True
            if app.name not in self.created:
                self.created.append(app.name)
            self.reopen(cli, app, rec)
            ready, started = self.deploy_and_watch(cli, app, project, rec, hook=hook)
            rec["injected"] = injected
            if not injected:
                raise StepFailed(
                    f"{self.case}: the start-up never reached {TRIGGER_PHASES[self.case]}"
                )
            limit = (
                app.slo["recovery_s"].max_s
                if "recovery_s" in app.slo
                else DEFAULT_RECOVERY_S["gpu" if app.uses_gpu else "cpu"]
            )
            ready_at = (
                self.wait_ready(cli, app, started, injected["at"] + limit)
                if not ready
                else rec.get("observed_ready_s")
            )
            if ready_at is None:
                raise StepFailed(f"{self.case}: {app.key} did not recover within {limit:.0f}s")
            values["recovery_s"] = round(ready_at - injected["at"], 1)
            rec["recovery_s"] = values["recovery_s"]
            values["first_request_s"] = self.request(cli, app, project, rec)
            rec["completed"] = True
        except SetupProblem as problem:
            rec["problem"] = redact(str(problem))
            self.problems.append(rec["problem"])
        except (StepFailed, CliFailed, CanaryRefused) as error:
            rec["error"] = redact(str(error))
            self.failures.append(rec["error"])
            self.diagnose(cli, app, rec)
        finally:
            if last and app.name in self.created:
                rec["teardown"] = self.release(cli, app.name)
                rec["teardown_ok"] = bool(rec["teardown"])
                self.created.remove(app.name)
                if not rec["teardown_ok"]:
                    self.leaks.append(app.name)
            for worker in self.workers:
                if worker_still_running(self.tools, worker):
                    self.leaks.append(f"{worker.provider}:{worker.instance}")
            rec["slo"] = evaluate_slos(app, values, fault=True)
            for slo in rec["slo"]:
                # Only a step that ran to the end is judged by its SLOs; an error, a set-up
                # problem or an interruption already decided it.
                if slo["enforce"] and not slo["ok"] and rec.get("completed"):
                    self.failures.append(
                        f"{app.key}: SLO {slo['name']} {slo['value_s']} > {slo['max_s']}s"
                    )
            self._step_metrics(step, values)

    def wait_ready(self, cli, app, started: float, deadline_at: float) -> float | None:
        o = self.o
        while o.clock.monotonic() - started < deadline_at:
            try:
                status = cli.status(app.name)
            except CliFailed:
                status = None
            if status is not None and timeline.classify(status) == "ready":
                return o.clock.monotonic() - started
            o.clock.sleep(o.config.poll_interval_s)
        return None
