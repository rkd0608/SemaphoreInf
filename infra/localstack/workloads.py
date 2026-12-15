"""Workloads for any target: the local stack, staging, and later production (Plan 20).

Workloads talk only to a target (target.py). A workload that needs a fault the target does not
allow is skipped with the reason; app worker caps are clamped to what the target can run.

A suite signs in once and runs workloads in order. Each workload deploys its own echo app,
drives sessions through the real CLI, and writes its own report into a subdirectory of the
run. Its app is then suspended and its workers confirmed gone, so the next workload starts
from an empty fleet. A failed workload is recorded and the suite continues.
"""

import hashlib
import json
import math
import os
import re
import secrets
import subprocess
import sys
import threading
import time
from datetime import UTC, datetime, timedelta
from pathlib import Path

import target as caps
from concurrency import CONCURRENCY_WORKLOADS
from delivery_copy import run_copy_reuse
from gpu_workers import GPU_WORKLOADS
from multicloud import MULTICLOUD_WORKLOADS
from mvp_data import MVP_WORKLOADS
from remote_build import run_remote_build, run_remote_build_gpu
from resilience_faults import RESILIENCE_WORKLOADS
from target import Unsupported, require

ECHO_TAG = "local-echo-tag"
# The controller's warning when a placement store refuses an artifact copy (with its cause).
COPY_FAILURE_LOG = "placement artifact copy failed"
SUITE = [
    "cold-start",
    "ramp",
    "burst",
    "churn",
    "long-sessions",
    "http-stream",
    "rollout",
    "tenants",
    "webrtc-steady",
    "webrtc-burst",
]


def utc_stamp(moment):
    """Format a time as the CLI's RFC 3339 UTC form ending in Z."""
    return moment.astimezone(UTC).isoformat(timespec="microseconds").replace("+00:00", "Z")


# The API refuses a usage window with more than 1000 sessions (HTTP 422).
USAGE_TOO_LARGE = "more than 1000 sessions"


def merge_usage(first, second):
    """Two usage reports over adjacent windows as one report over both."""
    return {
        **first,
        "to": second.get("to"),
        "session_count": int(first.get("session_count") or 0)
        + int(second.get("session_count") or 0),
        "session_minutes": float(first.get("session_minutes") or 0)
        + float(second.get("session_minutes") or 0),
        "sessions": [*(first.get("sessions") or []), *(second.get("sessions") or [])],
        "unconnected_count": int(first.get("unconnected_count") or 0)
        + int(second.get("unconnected_count") or 0),
        "unconnected": [*(first.get("unconnected") or []), *(second.get("unconnected") or [])],
    }


def usage_over(fetch, start, end):
    """Settled usage over [start, end), read in slices the API accepts.

    fetch(start, end) reads one window. A window the API refuses as too large is halved on a
    whole second, as the CLI stamps times, until each slice fits (R4 staging CM-09 finding:
    2400 churn sessions in one 30-minute window were refused). Other errors are raised.
    """
    try:
        return fetch(start, end)
    except RuntimeError as error:
        span = int((end - start).total_seconds())
        if USAGE_TOO_LARGE not in str(error) or span < 2:
            raise
    middle = start + timedelta(seconds=span // 2)
    return merge_usage(usage_over(fetch, start, middle), usage_over(fetch, middle, end))


# How long the generator may take beyond its plan before it is stopped: sessions start late
# when admission queues them, so the plan is a floor, not a promise.
LOAD_BUDGET_FACTOR = 1.25
LOAD_BUDGET_SLACK_S = 600
LOAD_BUDGET_FLOOR_S = 3600
# After its budget the generator gets this long to cancel, read usage and write its report.
LOAD_STOP_GRACE_S = 180
LOAD_SETTLE_S = 45
RELEASE_TIMEOUT_S = 300
RELEASE_POLL_S = 2
RELEASE_ACCESS_RECHECK_S = 15
# Organization CLI calls have a 30-second request deadline.
RELEASE_REQUEST_S = 30


# A GPU fixture's model bundle uploads from the operator's machine: R7's 1 GB LLM weights took
# about 22 minutes, far past the CLI's default 600 s. The upload resumes from verified chunks.
ARTIFACT_UPLOAD_TIMEOUT_S = 3600


def upload_options(*, observation_only, seconds_left):
    """The artifact upload's CLI bound: an hour, never past the run window when there is one."""
    timeout = ARTIFACT_UPLOAD_TIMEOUT_S
    if seconds_left is not None and math.isfinite(seconds_left):
        if seconds_left < 1:
            raise TimeoutError("the run window has ended before artifact upload")
        timeout = min(timeout, math.floor(seconds_left))
    if observation_only and seconds_left is not None and math.isfinite(seconds_left):
        timeout = math.floor(seconds_left)
    return {"timeout": timeout, "stop_grace": 10}


def planned_load_seconds(
    *,
    sessions,
    concurrency,
    session_seconds,
    arrival_interval_ms=0,
    profile=None,
    per_session_allowance_s=0,
    arrivals=None,
):
    """How long the load generator plans to run, from its own schedule (pkg/loadtest).

    Without a profile each session waits for one of `concurrency` slots, and the next starts at
    least `arrival_interval_ms` later; so the plan is the longer of the arrival schedule plus
    one session, and the slot-bound run of sessions back to back. A profile's arrivals average
    the same interval, and its length distribution's longest session counts. A load whose
    sessions also wait on the platform before admission (a closed loop over restarts) adds
    per_session_allowance_s to each slot hold.
    """
    if arrivals is not None:
        # Open-loop capacity experiments never stretch work to fit generator slots.
        if not arrivals or len(arrivals) != sessions:
            raise ValueError("explicit arrivals require one entry per session")
        return max(a["offset_ms"] + a["duration_ms"] for a in arrivals) / 1000
    longest = session_seconds
    length = (profile or {}).get("length")
    if length:
        longest = max(longest, float(length.get("max_seconds", 0)))
    arrivals = max(0, sessions - 1) * arrival_interval_ms / 1000 + longest
    back_to_back = -(-sessions // max(1, concurrency)) * (longest + per_session_allowance_s)
    return max(arrivals, back_to_back)


def load_budget_seconds(*, planned, dial_timeout_s, settle_s=LOAD_SETTLE_S):
    """The most a load may take: its plan with headroom, one dial and the usage settle.

    Never below an hour, the fixed limit every load had before (R5 rerun finding, 2026-11-22).
    """
    budget = planned * LOAD_BUDGET_FACTOR + dial_timeout_s + settle_s + LOAD_BUDGET_SLACK_S
    return max(LOAD_BUDGET_FLOOR_S, int(budget + 0.999))


def unclean_load_recorded(error, report_path):
    """Whether a load that exited with an error still saved a report to judge.

    The generator exits non-zero when its usage reconciliation flags sessions or when the
    usage read itself fails (R5 staging RS-04: HTTP 503 after a database failover); in both
    cases the report is written, with the findings or `read_failed`, and the workload's checks
    should judge it rather than stop.
    """
    if not Path(report_path).exists():
        return False
    if "usage reconciliation" in str(error):
        return True
    try:
        usage = json.loads(Path(report_path).read_text()).get("usage") or {}
    except (OSError, ValueError):
        return False
    return bool(usage.get("read_failed"))


class Suite:
    """One signed-in tester and organization shared by every workload in a run."""

    def __init__(self, stack, clock=time.monotonic):
        """Prepare a suite for the stack; sign-in happens on first use."""
        self.stack, self.org, self.images = stack, getattr(stack, "retained_organization", None), {}
        self.clock, self.signed_in_at = clock, None

    def sign_in(self):
        """Sign the tester in; the hosted session lasts 30 minutes and is not refreshed."""
        print(
            "\nIn the Chrome window that opens, sign in through Auth0, then approve the code"
            " the terminal shows (ADR-098).\n",
            flush=True,
        )
        self.stack.sign_in()
        self.signed_in_at = self.clock()

    def refresh(self):
        """Sign in again before a workload only if the hosted session is refused.

        A CLI session renews while it is used (ADR-092). A target running an older API still
        ends it 30 minutes after sign-in, so a refused probe signs the tester in again.
        """
        if self.signed_in_at is None:
            return
        try:
            self.stack.api("org", "list")
        except RuntimeError as error:
            if "401" not in str(error):
                raise
            self.sign_in()

    def organization(self):
        """Sign in through the hosted identity provider once, then create the organization."""
        if self.org is None:
            if getattr(self.stack, "reuse_session", False):
                self.org = self.stack.existing_organization()
                self.signed_in_at = self.clock()
            else:
                self.sign_in()
            pilot_name = getattr(self.stack, "pilot_organization_name", None)
            if pilot_name or self.org is None:
                self.org = self.stack.api(
                    "org", "create", "--name", pilot_name or self.stack.run_id
                )["id"]
        return self.org

    def extra_organization(self, label):
        """Create another organization for the signed-in tester (a second tenant)."""
        self.organization()
        prefix = getattr(self.stack, "pilot_organization_name", None) or self.stack.run_id
        return self.stack.api("org", "create", "--name", f"{prefix}-{label}")["id"]

    def publish(self, kind="websocket"):
        """Publish a fixture image once per kind; every workload's app of that kind reuses it."""
        if kind not in self.images:
            self.images[kind] = self.stack.publish_image(kind)
        return self.images[kind]


def fixture_spec_path(stack, fixture):
    """Read the attempt's supplemental spec when one was pinned for this fixture."""
    return getattr(stack, "fixture_specs", {}).get(fixture, stack.assets / f"{fixture}-spec.json")


class Run:
    """One workload's app, keys, load runs and timing window."""

    fixture = None
    observation_only = False

    def __init__(self, suite, name, outcome, *, org=None, app=None, attempt=1):
        """Bind the workload to the suite, an organization and its output directory.

        A retry (attempt 2) gets its own directory and app, so nothing of the first attempt
        is reused or overwritten.
        """
        self.suite, self.stack, self.name, self.outcome = suite, suite.stack, name, outcome
        suffix = "" if attempt == 1 else f"-attempt{attempt}"
        self.dir = self.stack.dir / f"{name}{suffix}"
        resume = ""
        if getattr(self.stack, "reuse_session", False) and self.dir.exists():
            resume = secrets.token_hex(4)
            self.dir = self.stack.dir / f"{name}{suffix}-resume-{resume}"
        self.dir.mkdir(exist_ok=True)
        base = re.sub(r"[^a-z0-9]", "", name) or "app"
        self.app = app or (base[:20] if attempt == 1 else f"{base[:18]}r{attempt}")
        if app is None and getattr(self.stack, "pilot_append", False):
            identity = hashlib.sha256(self.stack.dir.name.encode()).hexdigest()[:8]
            self.app = f"{base[:11]}r{identity}"
        if resume and app is None and name not in getattr(self.stack, "resume_uploads", ()):
            self.app = f"{base[:11]}r{resume}"
        self.keys, self._org = {}, org
        self.kind = "websocket"
        self.fixture = None

    @property
    def org(self):
        """The run's organization: the suite's own unless another was given."""
        return self._org or self.suite.organization()

    def effective_scaling(self, warm, max_replicas):
        """The scaling the target can actually run at once; a clamp is recorded, never hidden.

        R6 (2026-11-22): the AWS peak clamped MC-06's spec to 2 replicas while deploy still
        awaited the original 3 warm slots, timing out on capacity the spec prohibited.
        """
        if max_replicas > self.stack.max_workers:
            self.outcome["steps"].setdefault("capped", {})["max_replicas"] = {
                "asked": max_replicas,
                "ran": self.stack.max_workers,
            }
            max_replicas = self.stack.max_workers
        return min(warm, max_replicas), max_replicas

    def spec(
        self,
        *,
        warm,
        max_replicas,
        sessions_per_replica=1,
        max_duration_s=None,
        env=(),
        startup_timeout_s=None,
        command_prefix="",
        placement=None,
        recycle="reuse",
        artifact_manifest=None,
    ):
        """Write an echo app spec for this run and return its path.

        The worker cap is clamped to what the target can run at once, and recorded. A command
        prefix is Python prepended to the fixture's -c source (the image stays the same).
        """
        warm, max_replicas = self.effective_scaling(warm, max_replicas)

        fixture = self.fixture or self.kind
        _, image = self.suite.publish(fixture)
        spec = json.loads(fixture_spec_path(self.stack, fixture).read_text())
        spec.update(name=self.app, image=image, recycle=recycle)
        spec["sessions_per_replica"] = sessions_per_replica
        spec["scaling"] = {"min_warm": warm, "max_replicas": max_replicas}
        spec["env"] = [*spec.get("env", []), *env]
        if placement:
            spec["placement"] = {"providers": list(placement)}
        if max_duration_s:
            spec["session"]["max_duration_s"] = max_duration_s
        if startup_timeout_s:
            spec["health"]["startup_timeout_s"] = startup_timeout_s
        if artifact_manifest is not None:
            spec["artifacts"] = artifact_manifest
        if command_prefix:
            command = list(spec["command"])
            if command[:3] != ["python", "-u", "-c"]:
                raise ValueError("a command prefix needs the Python -c echo fixture")
            spec["command"] = [*command[:3], command_prefix + command[3]]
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
        wait_timeout_s=600,
        command_prefix="",
        placement=None,
        recycle="reuse",
        artifact_manifest=None,
        public_source=None,
        artifact_source=None,
    ):
        """Publish, upload, deploy, prepare and, unless told not to, wait for the warm floor.

        placement lists the provider names the revision may run on (ADR-104); None allows any.
        A placement with its own artifact store mirrors the revision (ADR-112) before any
        worker can start. Observation uses the run window for that wait.
        """
        org = self.org
        fixture = self.fixture or self.kind
        proof, _ = self.suite.publish(fixture)
        spec_path = self.spec(
            warm=warm,
            max_replicas=max_replicas,
            sessions_per_replica=sessions_per_replica,
            max_duration_s=max_duration_s,
            startup_timeout_s=startup_timeout_s,
            command_prefix=command_prefix,
            placement=placement,
            recycle=recycle,
            artifact_manifest=artifact_manifest,
        )
        uploaded = {}
        if public_source is not None:
            uploaded = self.import_public_artifact(spec_path, public_source)
        elif json.loads(spec_path.read_text()).get("artifacts"):
            supplement = getattr(self.stack, "supplemental_fixtures", {}).get(fixture) or {}
            if artifact_source is None and supplement.get("artifact_dir"):
                # A fixture pinned after the freeze (Plan 31 M0 Haru) carries its own bundle.
                artifact_source = Path(supplement["artifact_dir"])
            elif artifact_source is None:
                artifact_source = self.stack.assets / (
                    self.stack.runner.plan["fixtures"][fixture]["artifact_source"]
                    if self.fixture
                    else "bundle"
                )
            uploaded = self.upload_artifacts(spec_path, artifact_source)
        deployed_at = time.time()
        try:
            deployment = self.stack.api(
                "app",
                "deploy",
                "--org",
                org,
                "--spec",
                str(spec_path),
                "--image-proof",
                str(proof),
                *(["--artifact", uploaded["artifact_id"]] if uploaded else []),
            )
        except RuntimeError as error:
            if caps.api_transport_failure(error):
                self.outcome["deploy_response_lost"] = True
            raise
        revision = deployment["active_revision_id"]
        self.outcome["steps"]["deploy"] = {
            "revision": revision,
            "artifact_id": uploaded.get("artifact_id"),
        }
        if uploaded and self.name == "prepared-delivery":
            self.outcome["steps"]["artifact_upload"] = uploaded
        if uploaded:
            reused = self.stack.prepare(org, self.app, revision)
            if reused is not None:
                if (
                    reused["revision"] != revision
                    or reused["artifact_sha256"] != uploaded["artifact_id"]
                ):
                    raise ValueError(
                        "Reused preparation does not match the deployed revision and artifact"
                    )
                self.outcome["steps"]["deploy"]["preparation"] = reused
        if wait:
            # Await only the warm floor the written spec can run (R6: the clamped spec
            # prohibited the third worker deploy still waited for).
            warm_floor, _ = self.effective_scaling(warm, max_replicas)
            self.wait_slots(warm_floor * sessions_per_replica, timeout=wait_timeout_s)
        self.outcome["steps"]["deploy"]["deploy_to_ready_s"] = round(time.time() - deployed_at, 2)
        for scope in ("sessions:mint", "usage:read"):
            if scope not in self.keys:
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

    def upload_artifacts(self, spec_path, source):
        """Upload or resume a pinned manifest through the campaign CLI."""
        options = {}
        combined = getattr(getattr(self.stack, "runner", None), "plan", {}).get("plan28_dispatch")
        if self.name in GPU_WORKLOADS or combined:
            seconds_left = getattr(self.stack, "seconds_left", None)
            options = upload_options(
                observation_only=self.observation_only,
                seconds_left=seconds_left() if seconds_left else None,
            )
        report_args = []
        receipts = None
        if self.name == "prepared-delivery":
            receipts = self.outcome["steps"].setdefault("artifact_upload_attempts", [])
            report_path = self.dir / f"artifact-upload-{len(receipts) + 1:02}.json"
            report_args = ["--report", str(report_path)]
        try:
            return json.loads(
                self.stack.cli(
                    "artifact",
                    "upload",
                    "--org",
                    self.org,
                    "--spec",
                    str(spec_path),
                    "--source",
                    str(source),
                    *report_args,
                    **options,
                )
            )
        finally:
            if receipts is not None:
                if report_path.is_file():
                    raw = report_path.read_bytes()
                    receipts.append(
                        {
                            "path": report_path.name,
                            "sha256": hashlib.sha256(raw).hexdigest(),
                            "receipt": json.loads(raw),
                        }
                    )
                else:
                    receipts.append({"path": report_path.name, "missing": True})

    def artifact_status(self, artifact):
        """Read the server's committed offsets for the selected bundle."""
        return json.loads(
            self.stack.cli(
                "artifact",
                "status",
                "--org",
                self.org,
                "--app",
                self.app,
                "--artifact",
                artifact,
                timeout=15,
            )
        )

    def import_public_artifact(self, spec_path, source):
        """Start the pinned import and reconcile its owned job if the CLI stops waiting."""
        org = self.org
        source_path = self.dir / "artifact-source.json"
        source_path.write_text(json.dumps(source))
        try:
            status = json.loads(
                self.stack.cli(
                    "artifact",
                    "import",
                    "--org",
                    org,
                    "--spec",
                    str(spec_path),
                    "--source",
                    str(source_path),
                    "--wait",
                    "120s",
                    "--output",
                    "json",
                    timeout=140,
                )
            )
        except (RuntimeError, caps.CommandOverran) as error:
            outcome = self.outcome["steps"]["artifact_import_recovery"] = {"settled": False}
            ids = set(re.findall(r"\bimp_[0-9a-f]{64}\b", str(error)))
            if len(ids) == 1:
                job = ids.pop()
                outcome["job_id"] = job
                args = ("--org", org, "--app", self.app, "--job", job, "--output", "json")
                try:
                    status = json.loads(
                        self.stack.cli("artifact", "import-status", *args, timeout=10)
                    )
                    terminal = {"cancelled", "failed", "succeeded"}
                    if status.get("organization") == org and status.get("app") == self.app:
                        if status.get("state") not in terminal:
                            status = json.loads(
                                self.stack.cli("artifact", "import-cancel", *args, timeout=10)
                            )
                        outcome.update(
                            state=status.get("state"), settled=status.get("state") in terminal
                        )
                except (RuntimeError, ValueError, caps.CommandOverran) as recovery_error:
                    outcome["error_class"] = type(recovery_error).__name__
            raise
        if (
            status.get("state") != "succeeded"
            or status.get("organization") != org
            or status.get("app") != self.app
            or not status.get("artifact_id")
        ):
            self.outcome["steps"]["artifact_import_recovery"] = {"settled": False}
            raise ValueError("Public import did not publish the artifact for this app")
        self.outcome["steps"]["artifact_import"] = status
        return status

    def status(self):
        """Return the app's runtime status."""
        return self.stack.api("app", "status", "--org", self.org, "--name", self.app)

    def wait_slots(self, slots, timeout):
        """Wait until the app has the available slots, failing on worker failures.

        The target's boot allowance is added: a cloud worker takes minutes to boot and enroll.
        """
        if self.observation_only:
            deadline = time.monotonic() + self.stack.seconds_left()
        else:
            deadline = time.monotonic() + timeout + self.stack.boot_allowance_s
            runner = getattr(self.stack, "runner", None)
            if getattr(runner, "plan", {}).get("plan28_dispatch"):
                deadline = min(deadline, runner.deadline)
            if getattr(self.stack, "pilot_append", False):
                deadline = min(
                    deadline, time.monotonic() + self.stack.seconds_left() - RELEASE_TIMEOUT_S
                )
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
                raise RuntimeError(
                    f"{self.app} cannot be placed: {blocked['reason']}"
                    + self.copy_failure_detail(blocked["reason"])
                )
            if hasattr(self.stack, "observe_worker_boot") and self.name in GPU_WORKLOADS:
                self.stack.observe_worker_boot(status, self.dir)
            if self.observation_only and hasattr(self.stack, "observe_worker_route"):
                self.stack.observe_worker_route(self.dir)
            if status.get("available_slots", 0) >= slots:
                return status
            remaining = deadline - time.monotonic()
            if remaining <= 0:
                reason = self.slot_wait_reason()
                window = (
                    "before the observation window ended"
                    if self.observation_only
                    else f"in {timeout}s"
                )
                raise TimeoutError(
                    f"{self.app} did not reach {slots} slots {window}"
                    + (f": {reason}" if reason else "")
                )
            time.sleep(min(2, remaining))

    def copy_failure_detail(self, reason):
        """The controller's own cause for a refused artifact copy, for the run record.

        The client-facing reason never names the placement store's error; the controller logs
        it. Reading it here keeps it after teardown (R6 s5-20261122-1526-cecc lost it).
        """
        if "artifact copy" not in reason:
            return ""
        try:
            lines = self.stack.log_matches(caps.CONTROLLER, COPY_FAILURE_LOG)
        except Exception as exc:  # a log read failure must not hide the workload's own error
            return f" (controller log unreadable: {type(exc).__name__})"
        if not lines:
            return " (no controller copy failure logged)"
        return " (controller: " + " | ".join(line[-600:] for line in lines[-3:]) + ")"

    def slot_wait_reason(self):
        """The controller's own explanation for a starved wait, if it logged one.

        Read once at the timeout, not per poll: a journal grep per poll would cost more
        than the wait. A read failure records nothing; the workload's own timeout stands.
        """
        try:
            for text in (
                "cannot be placed",
                "placement refused a worker",
                "slot bound fully held",
            ):
                found = self.stack.log_matches(caps.CONTROLLER, text) or []
                if found:
                    return f"{text}: " + " | ".join(line[-300:] for line in found[-2:])
        except Exception:  # a log read failure must not hide the workload's own error
            return ""
        return ""

    def failure_snapshot(self):
        """Sanitized evidence for a workload that failed before its measurement window.

        Teardown removes the controller, its journal and the database, so the failed
        workload's own record must keep why nothing served (R6, 2026-11-22: MC-03/05 failed
        with empty steps and checks, and their cause could not be diagnosed afterwards).
        The reads are operator-facing only; none carries credentials, and a read failure
        records itself rather than hiding the workload's own error.
        """
        snapshot = {}
        org = self._org or self.suite.org
        if org is None:
            snapshot["status"] = "the workload failed before its organization existed"
        else:
            try:
                snapshot["status"] = self.stack.api(
                    "app", "status", "--org", org, "--name", self.app
                )
            except Exception as error:
                snapshot["status_error"] = f"{type(error).__name__}: {str(error)[-200:]}"
        try:
            rows = self.stack.allocations()
            snapshot["allocations"] = [r for r in rows if r.get("app") == self.app][-20:]
        except Exception as error:
            snapshot["allocations_error"] = f"{type(error).__name__}: {str(error)[-200:]}"
        journal = {}
        phrases = (
            "cannot be placed",
            "placement refused a worker",
            "placement artifact copy",
            "slot bound fully held",
        )
        hosted_snapshot = getattr(self.stack, "controller_failure_snapshot", None)
        if hosted_snapshot is not None:
            try:
                snapshot.update(hosted_snapshot(phrases))
            except Exception as error:
                snapshot["controller_evidence_error"] = type(error).__name__
            else:
                return snapshot
        for text in phrases:
            try:
                found = self.stack.log_matches(caps.CONTROLLER, text) or []
                journal[text] = [line[-600:] for line in found[-5:]]
            except Exception as error:
                journal[text] = [f"unreadable: {type(error).__name__}"]
        snapshot["controller_journal"] = journal
        return snapshot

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
        per_session_allowance_s=0,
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
        elif self.kind == "http_stream":
            # CORE-03f: one admitted request per session; the fixture streams the answer
            # chunks it produces itself, and the load client reads them opaquely.
            probe = {
                "request": {"text": json.dumps({"prompt": ECHO_TAG})},
                "first_media": {"text_contains": "token"},
                "max_gap_ms": 2000,
            }
            fixture = self.fixture or self.kind
            app_path = json.loads(fixture_spec_path(self.stack, fixture).read_text())["path"]
            gateway = f"{self.stack.origin}/v1/apps/{self.app}/stream{app_path}"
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
            # A session can wait for a worker to boot (ADR-090), so the target's allowance counts.
            "dial_timeout_s": dial_timeout_s + self.stack.boot_allowance_s,
            "probe": probe,
            "app": self.app,
            "org": self.org,
            "transport": self.kind,
            "gateway_url": gateway,
            **extra,
        }
        if os.environ.get(NO_EDGE_RETRY) == "1":
            # A comparison run: clients behave as before ADR-095 and do not retry refusals.
            workload["no_edge_retry"] = True
            self.outcome["edge_retry"] = "off (comparison run)"
        planned = planned_load_seconds(
            sessions=sessions,
            concurrency=concurrency,
            session_seconds=session_seconds,
            arrival_interval_ms=extra.get("arrival_interval_ms", 0),
            profile=extra.get("profile"),
            arrivals=extra.get("arrivals"),
            per_session_allowance_s=per_session_allowance_s,
        )
        budget = load_budget_seconds(planned=planned, dial_timeout_s=workload["dial_timeout_s"])
        observation = getattr(self, "observation_only", False)
        combined = getattr(getattr(self.stack, "runner", None), "plan", {}).get("plan28_dispatch")
        pilot = getattr(self.stack, "pilot_append", False)
        if observation or combined or pilot:
            remaining = self.stack.seconds_left()
            if pilot:
                remaining -= RELEASE_TIMEOUT_S
            if remaining <= LOAD_STOP_GRACE_S:
                raise TimeoutError("the workload window has ended before the load phase")
            if math.isfinite(remaining):
                available = math.floor(remaining - LOAD_STOP_GRACE_S)
                budget = available if observation else min(budget, available)
                scheduled = extra.get("arrival_interval_ms") or extra.get("arrivals")
                if combined and scheduled and budget < planned:
                    raise TimeoutError("The scheduled load cannot finish in the remaining window")
        self.outcome.setdefault("load_budgets", {})[label] = {
            "planned_s": round(planned),
            "budget_s": budget,
        }
        workload_path, report_path = self.dir / f"{label}-workload.json", self.dir / f"{label}.json"
        workload_path.write_text(json.dumps(workload))
        log(f"{self.name}: {sessions} sessions, {concurrency} at a time ({label})")
        browser = ["--browser", str(self.stack.load_browser())] if self.kind == "webrtc" else []
        client = getattr(self.stack, "load_client", lambda: None)()
        try:
            if client is not None and not browser:
                # Plan-23 fairness rule 1: the in-region client drives every arm, not this Mac.
                self.outcome.setdefault("load_client", client["instance_id"])
                self.stack.remote_load(
                    workload_path,
                    report_path,
                    env={
                        "SEMA_API_KEY": self.keys["usage:read"],
                        "SEMA_LOAD_SESSION_KEY": self.keys["sessions:mint"],
                    },
                    settle=f"{LOAD_SETTLE_S}s",
                    timeout=budget,
                    stop_grace=LOAD_STOP_GRACE_S,
                )
                return report_path
            self.stack.cli(
                "load",
                "--workload",
                str(workload_path),
                "--out",
                str(report_path),
                "--settle",
                f"{LOAD_SETTLE_S}s",
                *browser,
                env=self.stack.cli_env(
                    SEMA_API_KEY=self.keys["usage:read"],
                    SEMA_LOAD_SESSION_KEY=self.keys["sessions:mint"],
                ),
                timeout=budget,
                stop_grace=LOAD_STOP_GRACE_S,
            )
        except RuntimeError as error:
            if not (report_unclean and unclean_load_recorded(error, report_path)):
                raise
            self.outcome.setdefault("load_errors", []).append(str(error)[-300:])
        finally:
            if report_path.is_file():
                self.outcome.setdefault("load_reports", []).append(str(report_path))
                self.outcome.setdefault("load_labels", []).append(label)
        return report_path

    def begin(self):
        """Start the measured window."""
        self.outcome["window"] = {"start": datetime.now(UTC).isoformat()}

    def end(self, *, measured_at=None):
        """Close the measured window and record usage over it, when the run has an app."""
        end = datetime.now(UTC) if measured_at is None else datetime.fromtimestamp(measured_at, UTC)
        self.outcome["window"]["end"] = end.isoformat()
        if "deploy" not in self.outcome.get("steps", {}):
            return
        start = datetime.fromisoformat(self.outcome["window"]["start"])
        self.outcome["usage"] = usage_over(
            lambda since, until: self.stack.api(
                "app",
                "usage",
                "--org",
                self.org,
                "--name",
                self.app,
                "--from",
                utc_stamp(since),
                "--to",
                utc_stamp(until),
            ),
            start,
            end,
        )

    def release(self):
        """Suspend once and confirm release through the app's runtime status."""
        org = self._org or self.suite.org
        if self.outcome.get("deploy_response_lost"):
            raise RuntimeError(f"{self.app} deploy response was lost and ownership is unverified")
        if org is None or "deploy" not in self.outcome.get("steps", {}):
            return
        started = time.monotonic()
        deadline = started + min(RELEASE_TIMEOUT_S, self.stack.seconds_left())
        evidence = self.outcome["release"] = {"requested_at": utc_stamp(datetime.now(UTC))}
        problem = None
        try:
            if deadline - time.monotonic() < RELEASE_REQUEST_S:
                raise TimeoutError("no release request budget before teardown")
            self.stack.api("app", "suspend", "--org", org, "--name", self.app)
        except RuntimeError as error:
            if not caps.api_transport_failure(error):
                raise
            problem = error
            evidence["suspend"] = "response_lost"
        else:
            evidence["suspend"] = "acknowledged"
        poll_started = time.monotonic()
        next_access_check = poll_started
        while deadline - time.monotonic() >= RELEASE_REQUEST_S:
            if problem and time.monotonic() >= next_access_check:
                self.release_access(problem, evidence, deadline)
                next_access_check = time.monotonic() + RELEASE_ACCESS_RECHECK_S
                if deadline - time.monotonic() < RELEASE_REQUEST_S:
                    break
            try:
                status = self.stack.api("app", "status", "--org", org, "--name", self.app)
            except RuntimeError as error:
                if not caps.api_transport_failure(error):
                    raise
                evidence["lost_status_reads"] = evidence.get("lost_status_reads", 0) + 1
                problem = error
            else:
                problem = None
                snapshot = self.release_status(status)
                evidence["last_status"] = snapshot
                if snapshot["verified"]:
                    evidence["verified_at"] = utc_stamp(datetime.now(UTC))
                    self.outcome["steps"]["suspend_to_released_s"] = round(
                        time.monotonic() - poll_started, 1
                    )
                    return
            time.sleep(RELEASE_POLL_S)
        raise TimeoutError(f"{self.app} release was not verified before the release deadline")

    def release_status(self, status):
        """Require positive suspension and a complete empty app allocation ledger."""
        runtime = status.get("runtime") or {}
        counters = {
            key: status.get(key) for key in ("open_sessions", "ready_replicas", "starting_replicas")
        }
        allocations = runtime.get("allocations")
        snapshot = {
            "app": status.get("app"),
            "admission_mode": status.get("admission_mode"),
            "traffic_phase": status.get("traffic_phase"),
            **counters,
            "allocations": allocations,
            "cleanup_pending_allocations": runtime.get("cleanup_pending_allocations"),
            "allocations_truncated": runtime.get("allocations_truncated"),
        }
        snapshot["verified"] = (
            snapshot["app"] == self.app
            and snapshot["admission_mode"] == snapshot["traffic_phase"] == "suspended"
            and all(type(value) is int and value == 0 for value in counters.values())
            and "allocations" in runtime
            and allocations in (None, [])
            and snapshot["cleanup_pending_allocations"] == 0
            and snapshot["allocations_truncated"] is False
        )
        return snapshot

    def release_access(self, error, evidence, deadline):
        """Record the interrupted read and give the target a bounded access recovery."""
        events = evidence.setdefault("access", [])
        event = {"at": utc_stamp(datetime.now(UTC)), "api": getattr(error, "api_diagnostic", None)}
        events.append(event)
        recover = getattr(self.stack, "recover_release_access", None)
        if recover:
            event.update(recover(deadline - RELEASE_REQUEST_S, diagnose=len(events) == 1))

    def checkpoint(self):
        """Write the current observation without interrupting release on a disk error."""
        from report import write_observation

        path = self.dir / "observation.json"
        try:
            write_observation(path, self.outcome)
        except OSError as error:
            self.outcome["observation_error"] = type(error).__name__
        else:
            self.outcome["observation"] = str(path)


# -- workloads ------------------------------------------------------------------------------


def needs(*capabilities):
    """Declare the fault capabilities a workload needs.

    The suite then skips it on a target without them before touching that target at all.
    """

    def mark(workload):
        workload.needs = frozenset(capabilities)
        return workload

    return mark


def steady(run):
    """Run 30 short sessions two at a time on one warm worker that must scale to two."""
    run.deploy(warm=1, max_replicas=2)
    if run.observation_only:
        run.outcome["warm_start"] = run.status()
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


def prepared_content_check(manifest):
    """Return fixture startup code that verifies every mounted file before serving."""
    files = manifest["files"]
    if not files:
        raise ValueError("The delivery fixture must pin content")
    root = manifest["mount_path"]
    expected_paths = {
        str(Path(root) / entry["path"]): entry["sha256"].removeprefix("sha256:") for entry in files
    }
    return (
        "import hashlib\n"
        "from pathlib import Path\n"
        f"for artifact_path, expected_sha256 in {expected_paths!r}.items():\n"
        "    if hashlib.sha256(Path(artifact_path).read_bytes()).hexdigest() != expected_sha256:\n"
        "        raise RuntimeError('artifact mismatch')\n"
    )


def first_prepared_reply(run, label, started):
    """Measure one useful reply and require its exact usage settlement."""
    raw = Path(run.load(label, sessions=1, concurrency=1, session_seconds=5, dial_timeout_s=90))
    report = json.loads(raw.read_bytes())
    sessions, usage = report["sessions"], report["usage"]
    if (
        len(sessions) != 1
        or sessions[0].get("outcome") != "ok"
        or sessions[0].get("attempt") != 1
        or not sessions[0].get("session_id")
        or usage.get("clean") is not True
        or usage.get("matched") != 1
    ):
        raise ValueError("Prepared delivery lacks one useful reply with matched usage")
    useful = datetime.fromisoformat(sessions[0]["first_media_at"])
    latency = (useful - started).total_seconds()
    if latency <= 0:
        raise ValueError("Prepared delivery useful output predates invocation")
    return {
        "invoked_at": started.isoformat(),
        "first_useful_at": useful.isoformat(),
        "invocation_to_useful_s": latency,
        "session_id": sessions[0]["session_id"],
    }


def prepared_delivery(run, *, manifest=None, public_source=None, source=None, replicas=1):
    """Measure a prepared bundle from invocation to an artifact-checked worker reply."""
    if manifest is None:
        fixture = json.loads((run.stack.assets / "websocket-spec.json").read_bytes())
        manifest = fixture["artifacts"]
    files = manifest["files"]
    started = datetime.now(UTC)
    run.deploy(
        warm=1,
        max_replicas=replicas,
        command_prefix=prepared_content_check(manifest),
        artifact_manifest=manifest,
        public_source=public_source,
        artifact_source=source,
    )
    run.begin()
    deploy = run.outcome["steps"]["deploy"]
    bytes_verified = sum(row["size"] for row in files)
    if public_source is not None:
        delivery = run.outcome["steps"]["artifact_import"]
        verified = (
            delivery["state"] == "succeeded"
            and delivery["downloaded_bytes"] + delivery["reused_bytes"] == bytes_verified
        )
    else:
        delivery = run.outcome["steps"]["artifact_upload"]
        expected = {row["path"]: (row["size"], row["sha256"]) for row in files}
        offsets = {row["path"]: (row["offset"], row["sha256"]) for row in delivery["files"]}
        verified = (
            delivery.get("complete") is True
            and len(offsets) == len(delivery["files"])
            and offsets == expected
        )
    if (
        not verified
        or not deploy.get("artifact_id")
        or deploy["artifact_id"] != delivery.get("artifact_id")
    ):
        raise ValueError("Prepared delivery lacks matching content, one useful reply and usage")
    receipt = first_prepared_reply(run, "load", started)
    run.end()
    run.outcome["steps"]["prepared_delivery"] = {
        **receipt,
        "artifact_id": delivery["artifact_id"],
        "revision": deploy.get("revision"),
        "verified_content_bytes": bytes_verified,
    }


def private_prepared_delivery(run):
    """Observe committed upload progress, then serve cold, identical and changed cohorts."""
    source = run.dir / "delivery-source"
    source.mkdir()
    seed = f"{run.stack.run_id}/{run.app}".encode()
    shared, initial, changed = (seed + suffix for suffix in (b":shared", b":initial", b":changed"))
    first_name, second_name = "a-shared.txt", "b-revision.txt"

    def manifest(payload):
        return {
            "mount_path": "/semaphore/artifacts",
            "files": [
                {
                    "path": name,
                    "size": len(data),
                    "sha256": "sha256:" + hashlib.sha256(data).hexdigest(),
                }
                for name, data in ((first_name, shared), (second_name, payload))
            ],
        }

    def expect_offsets(bundle, offsets, *, complete):
        # This manifest uses the exact Go JSON field order and sorted ASCII paths.
        artifact = hashlib.sha256(json.dumps(bundle, separators=(",", ":")).encode()).hexdigest()
        status = run.artifact_status(artifact)
        expected = [
            {**entry, "offset": offset}
            for entry, offset in zip(bundle["files"], offsets, strict=True)
        ]
        if (
            status.get("artifact_id") != artifact
            or status.get("complete") is not complete
            or status.get("files") != expected
        ):
            raise ValueError("Prepared upload offsets do not match this cohort")
        return status

    def interrupted(spec):
        try:
            run.upload_artifacts(spec, source)
        except RuntimeError as error:
            if f"upload {second_name}:" not in str(error):
                raise
        else:
            raise ValueError("Incomplete bundle unexpectedly uploaded")

    steps = run.outcome["steps"]
    original = manifest(initial)
    steps["delivery_manifests"] = {"original": original}
    (source / first_name).write_bytes(shared)
    failed_spec = run.spec(warm=1, max_replicas=2, artifact_manifest=original)
    interrupted(failed_spec)
    steps["interrupted_upload"] = expect_offsets(original, (len(shared), 0), complete=False)
    (source / second_name).write_bytes(initial)
    prepared_delivery(run, manifest=original, source=source, replicas=2)
    cold = steps["prepared_delivery"]
    app_id = run.status()["app_id"]
    steps["unchanged_pre_upload"] = expect_offsets(
        original, (len(shared), len(initial)), complete=True
    )
    started = datetime.now(UTC)
    run.deploy(
        warm=1,
        max_replicas=2,
        artifact_manifest=original,
        artifact_source=source,
        command_prefix=prepared_content_check(original),
    )
    if (
        any(steps["deploy"][key] != cold[key] for key in ("artifact_id", "revision"))
        or run.status()["app_id"] != app_id
        or steps["deploy"].get("preparation", {}).get("reused") is not True
    ):
        raise ValueError("Identical redeploy did not preserve app, revision and artifact")
    steps["unchanged_delivery"] = {
        **first_prepared_reply(run, "unchanged", started),
        "revision": cold["revision"],
        "artifact_id": cold["artifact_id"],
    }

    (source / second_name).unlink()
    replacement = manifest(changed)
    steps["delivery_manifests"]["replacement"] = replacement
    started = datetime.now(UTC)
    spec = run.spec(
        warm=1,
        max_replicas=2,
        artifact_manifest=replacement,
        command_prefix=prepared_content_check(replacement),
    )
    interrupted(spec)
    steps["changed_pre_upload"] = expect_offsets(replacement, (len(shared), 0), complete=False)
    (source / second_name).write_bytes(changed)
    uploaded = steps["changed_upload"] = run.upload_artifacts(spec, source)
    verified = expect_offsets(replacement, (len(shared), len(changed)), complete=True)
    artifact = uploaded["artifact_id"]
    if verified["artifact_id"] != artifact or artifact == cold["artifact_id"]:
        raise ValueError("Changed redeploy did not publish the new manifest")
    proof, _ = run.suite.publish()
    staged = steps["changed_stage"] = run.stack.api(
        "deployment",
        "stage",
        "--org",
        run.org,
        "--spec",
        str(spec),
        "--image-proof",
        str(proof),
        "--artifact",
        artifact,
        "--idempotency-key",
        f"{run.stack.run_id}-{run.app}-changed",
    )
    revision = staged["revision_id"]
    if not revision or revision == cold["revision"]:
        raise ValueError("Changed redeploy did not stage a new revision")
    run.stack.prepare(run.org, run.app, revision)
    steps["changed_promote_wait_s"] = promote(run, staged["id"], timeout=run.stack.seconds_left())
    status = run.status()
    if status["active_revision_id"] != revision or status["app_id"] != app_id:
        raise ValueError("Promoted deployment did not activate the candidate for the same app")
    steps["changed_delivery"] = {
        **first_prepared_reply(run, "changed", started),
        "revision": revision,
        "artifact_id": artifact,
    }
    run.end()
    sessions = [cold, steps["unchanged_delivery"], steps["changed_delivery"]]
    expected = {row["session_id"]: row["revision"] for row in sessions}
    metered = run.outcome["usage"]["sessions"]
    if (
        not app_id
        or len(expected) != 3
        or len(metered) != 3
        or any(row.get("app_id") != app_id for row in metered)
        or {row["session_id"]: row["revision_id"] for row in metered} != expected
    ):
        raise ValueError("Prepared delivery sessions do not join to the expected serving revisions")
    steps["delivery_app_id"] = app_id
    steps["delivery_identity"] = {"organization": run.org, "app": run.app, "app_id": app_id}
    from plan28_delivery import upload_cohort_evidence

    steps["delivery_transfer"] = upload_cohort_evidence(
        run.dir,
        steps.get("artifact_upload_attempts", []),
        org=run.org,
        app=run.app,
        original=original,
        replacement=replacement,
    )


def public_prepared_delivery(run):
    """Import a small digest-pinned config from the same source revision as the model pack."""
    prepared_delivery(
        run,
        manifest={
            "mount_path": "/semaphore/artifacts",
            "files": [
                {
                    "path": "config.json",
                    "size": 659,
                    "sha256": (
                        "sha256:18e18afcaccafade98daf13a54092927904649e1dd4eba8299ab717d5d94ff45"
                    ),
                }
            ],
        },
        public_source={
            "huggingface": {
                "repository": "Qwen/Qwen2.5-0.5B-Instruct",
                "revision": "7ae557604adf67be50417f59c2c2f167def9a775",
            }
        },
    )


def release_canary(run):
    """Prove one CPU warm app can serve with matched usage before it is suspended."""
    j = Journey(run)
    run.deploy(warm=1, max_replicas=1)
    run.begin()
    path = run.load(
        "load", sessions=1, concurrency=1, session_seconds=3, dial_timeout_s=60, report_unclean=True
    )
    client = json.loads(path.read_text())
    sessions, usage = client["sessions"], client["usage"]
    j.expect("the canary session served", [row["outcome"] for row in sessions] == ["ok"])
    j.expect("the canary usage reconciled", usage["clean"] and usage["matched"] == 1)
    run.end()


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


def http_stream(run):
    """HTTP streaming (CORE-03f): one admitted request per session through the real gateway.

    The fixture app streams answer chunks as it produces them; the load client reads them
    opaquely, records first-chunk timing, and the run reconciles usage and slot release like
    any session transport.
    """
    run.kind = "http_stream"
    j = Journey(run)
    run.deploy(warm=1, max_replicas=2)
    run.begin()
    run.load("load", sessions=6, concurrency=3, session_seconds=3, dial_timeout_s=180)
    run.end()
    report = json.loads(Path(run.outcome["load_reports"][-1]).read_text())
    sessions = report.get("sessions") or []
    j.expect(
        "all six HTTP sessions received streamed output",
        len(sessions) == 6
        and all(
            session.get("outcome") == "ok"
            and session.get("received", 0) >= 2
            and session.get("healthy_seconds", 0) >= 0.2
            for session in sessions
        ),
    )
    usage = report.get("usage") or {}
    matched, clean = usage.get("matched"), usage.get("clean")
    j.expect(
        "all six HTTP sessions have matched settled usage",
        matched == 6 and clean is True,
        {"matched": matched, "clean": clean},
    )
    settle_checks(run, j, fault_at=0, expected=6)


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


def companion_app(run, name):
    """A workload's second app name, unique per attempt as run.app is.

    App names are unique platform-wide (app_registry), so a fixed name such as cm05b or
    toarchive collides with the same workload's earlier attempt on a kept stack. A first
    attempt keeps the plain name; any other attempt adds a digest of its own app name.
    """
    base = re.sub(r"[^a-z0-9]", "", run.name) or "app"
    if run.app == base[:20]:
        return name[:20]
    return f"{name[:11]}r{hashlib.sha256(run.app.encode()).hexdigest()[:8]}"


def tenant_b_app(app_a):
    """Tenant B's app name: A's name with its tenant letter swapped, keeping A's attempt suffix."""
    return ("tenantb" + app_a[len("tenants") :] if app_a.startswith("tenants") else "tenantb")[:20]


def tenants(run):
    """Measure tenant B's sessions alone, then while tenant A bursts on the same cluster."""
    from stack import log

    second = {"steps": {}}
    run.outcome["tenant_b"] = second
    # App names are unique platform-wide (app_registry), so B's name follows A's per-attempt
    # suffix: a rerun on a kept stack must not collide with an earlier attempt's tenantb.
    b = Run(
        run.suite,
        run.name,
        second,
        org=run.suite.extra_organization("b"),
        app=tenant_b_app(run.app),
    )
    try:
        # Both apps' caps fit the target together: 4 and 2 locally, 2 and 1 on three workers.
        cap_a = max(1, min(4, run.stack.max_workers - 1))
        cap_b = max(1, min(2, run.stack.max_workers - cap_a))
        run.deploy(warm=1, max_replicas=cap_a)
        b.deploy(warm=1, max_replicas=cap_b)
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
    bundle = run.stack.ca_bundle
    context = ssl.create_default_context(cafile=str(bundle) if bundle else None)

    def fetch(path):
        # The console host (console.semafore.app); one host serves both elsewhere.
        request = urllib.request.Request(run.stack.console_origin + path)
        try:
            with urllib.request.urlopen(request, timeout=10, context=context) as response:
                return response.status, dict(response.headers), response.read(400)
        except urllib.error.HTTPError as error:
            return error.code, dict(error.headers), error.read(400)

    j = Journey(run)
    status, headers, body = fetch("/")
    root = {
        "status": status,
        "html": b"Semafore Console" in body,
        "csp": headers.get("Content-Security-Policy", ""),
        "frame_options": headers.get("X-Frame-Options", ""),
    }
    j.expect(
        "the entry page serves with console security headers",
        root["status"] == 200
        and root["html"]
        and bool(root["csp"])
        and root["frame_options"] == "DENY",
        root,
    )
    status, _, body = fetch(f"/orgs/{run.org}/apps/{run.app}")
    j.expect(
        "the app route serves the console", status == 200 and b"Semafore Console" in body, status
    )
    status, headers, _ = fetch("/v1/auth/session")
    kind = headers.get("Content-Type", "")
    j.expect(
        "the API requires a session",
        status == 401 and kind.startswith("application/json"),
        {"status": status, "type": kind},
    )
    orgs = j.check(
        "the signed-in owner can list organizations", lambda: run.stack.api("org", "list")
    )
    j.expect(
        "the signed-in user owns the test organization",
        any(org.get("id") == run.org and org.get("role") == "owner" for org in (orgs or [])),
    )
    for command, action in (
        ("org", "members"),
        ("org", "audit"),
        ("org", "archive-status"),
        ("org-key", "list"),
    ):
        j.check(
            f"the signed-in owner can read {command} {action}",
            lambda command=command, action=action: run.stack.api(command, action, "--org", run.org),
        )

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
        "SEMA_LIVE_AUTH_KIND": "service-key",
        "SEMA_LIVE_ORG": run.org,
        "SEMA_LIVE_APP": run.app,
        "SEMA_LIVE_TOKEN": key(run.org, "console-all", every),
        "SEMA_LIVE_VIEWER_TOKEN": key(run.org, "console-viewer", "apps:read,logs:read,usage:read"),
        "SEMA_LIVE_OUTSIDER_TOKEN": key(outsider_org, "console-outsider", every),
        **({"NODE_EXTRA_CA_CERTS": str(run.stack.ca_bundle)} if run.stack.ca_bundle else {}),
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
        "identity": "service-key",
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
    j.expect(
        "the scoped console API contract passes",
        result.returncode == 0,
        run.outcome["live_contract"]["failed"],
    )
    # Chrome's own diagnostics go to a log, so the prompt below stays visible.
    with (run.dir / "chrome.log").open("ab") as chrome_log:
        subprocess.Popen(
            [str(run.stack.cli_env()["BROWSER"]), run.stack.console_origin + "/"],
            stdout=chrome_log,
            stderr=subprocess.STDOUT,
        )
    print(
        "\nThe console is open in the test Chrome profile. Sign in, browse the pages, then"
        "\ntype done and press Enter here to finish (or wait 15 minutes).\n",
        flush=True,
    )
    started = time.monotonic()
    run.outcome["manual_review"] = wait_for_done(900)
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


SECOND_EMAIL = "SEMA_LOCAL_SECOND_EMAIL"
# Set to 1 for a comparison run whose load clients do not retry edge refusals (ADR-095).
NO_EDGE_RETRY = "SEMA_LOCAL_NO_EDGE_RETRY"
EMAIL = re.compile(r"^[^@\s]+@[^@\s]+\.[^@\s]+$")
# Workloads that need answers from the person running the suite.
NEEDS_SECOND_PERSON = frozenset({"team"})


def collect_launch_inputs(names, ask=input, interactive=None):
    """Ask now, at launch, for everything the named workloads will need from the person.

    The team journey's second user's email used to be asked mid-run, and a stray Enter
    answered it. It is read once here, checked, and kept in this process's environment.
    Raises ValueError when an answer is missing or malformed.
    """
    if not NEEDS_SECOND_PERSON & set(names) or EMAIL.match(os.environ.get(SECOND_EMAIL, "")):
        return
    if os.environ.get(SECOND_EMAIL):
        raise ValueError(f"{SECOND_EMAIL} is not an email address")
    interactive = sys.stdin.isatty() if interactive is None else interactive
    if not interactive:
        raise ValueError(f"the team journey needs {SECOND_EMAIL} (the second test user's email)")
    for _ in range(3):
        email = ask("Second Auth0 test user's verified email (for the team journey): ").strip()
        if EMAIL.match(email):
            os.environ[SECOND_EMAIL] = email
            return
        print("That is not an email address.", flush=True)
    raise ValueError("no valid email for the team journey's second user")


def second_person(stack):
    """Sign in the second test user in their own CLI profile and Chrome profile."""
    email = os.environ.get(SECOND_EMAIL, "")
    if not EMAIL.match(email):
        raise RuntimeError(f"the team journey needs {SECOND_EMAIL}, collected at launch")
    env = stack.cli_env(profile="second")
    print(
        "\nA second Chrome window opens. Sign in there as the SECOND test user, then approve"
        " the code the terminal shows.\n",
        flush=True,
    )
    stack.sign_in(env)
    return email, env


def developer_try_keys(run, journey, identity):
    """Exercise the short app-key contract through the signed-in developer and gateway API."""
    stack = run.stack

    def mint(name, ttl):
        return stack.api(
            "org-key",
            "create",
            "--org",
            run.org,
            "--app",
            run.app,
            "--name",
            name,
            "--scopes",
            "sessions:mint",
            "--ttl-seconds",
            str(ttl),
            env=identity,
        )

    def grant(key):
        return stack.api(
            "session",
            "grant",
            "--org",
            run.org,
            "--app",
            run.app,
            env=stack.cli_env(SEMA_API_KEY=key["token"]),
        )

    def refusal(name, action, status):
        observed = None
        try:
            action()
        except caps.CommandFailed as error:
            event = error.api_diagnostic or {}
            if event.get("class") == "http":
                observed = event.get("status")
        journey.expect(name, observed == status, {"observed_http_status": observed})

    refusal(
        "developer cannot mint a try key longer than five minutes",
        lambda: mint("try-too-long", 301),
        403,
    )
    key = journey.check(
        "developer mints an app-bound five-minute try key", lambda: mint("try-revoke", 300)
    )
    if key and key.get("token") and key.get("id"):
        active = journey.check("the developer try key mints a session grant", lambda: grant(key))
        journey.expect(
            "the active try key returns a grant token", bool(active and active.get("token"))
        )
        journey.check(
            "the developer revokes their try key",
            lambda: stack.api(
                "org-key",
                "revoke",
                "--org",
                run.org,
                "--key",
                key["id"],
                env=identity,
            ),
        )
        refusal("revoked try key is rejected", lambda: grant(key), 401)
    else:
        journey.expect("the developer received a usable try key", False)

    ttl = 15
    short = journey.check("developer mints a short-lived try key", lambda: mint("try-expiry", ttl))
    if short and short.get("token"):
        expires = time.monotonic() + ttl
        active = journey.check("the short-lived key works before expiry", lambda: grant(short))
        journey.expect(
            "the short-lived key returns a grant token", bool(active and active.get("token"))
        )
        time.sleep(max(0, expires - time.monotonic()))
        refusal("expired try key is rejected", lambda: grant(short), 401)
    else:
        journey.expect("the developer received a usable expiry fixture", False)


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
    if getattr(stack, "pilot_organization_name", None):
        owner = json.loads(stack.cli("whoami", "--output", "json")).get("subject")
        if not owner or not run.outcome["second_subject"] or owner == run.outcome["second_subject"]:
            raise RuntimeError("the team workload requires a distinct authenticated second user")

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
    dispatch = getattr(getattr(stack, "runner", None), "plan", {}).get("plan28_dispatch") or {}
    if dispatch.get("window") == "cpu-product-load":
        j.check(
            "owner makes the second person a developer",
            lambda: stack.api(
                "org", "member-role", "--org", org, "--subject", subject, "--role", "developer"
            ),
        )
        developer_try_keys(run, j, b)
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

    ordered = sorted(sessions, key=lambda row: row.get("requested_at", ""))
    in_order = served_in_arrival_order(sessions)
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
    archived = Run(
        run.suite, run.name, {"steps": {}}, org=third, app=companion_app(run, "toarchive")
    )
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


def app_allocations(run, states=None, reason=None):
    """Count the app's allocations in the ledger, optionally by state or release reason."""
    rows = [a for a in run.stack.allocations() if a["app"] == run.app]
    if states is not None:
        rows = [a for a in rows if a["state"] in states]
    if reason is not None:
        rows = [a for a in rows if a.get("release_reason", "") == reason]
    return len(rows)


def ready_replicas(run):
    """Count the app's ready replicas."""
    replicas = (run.status().get("runtime") or {}).get("replicas") or []
    return sum(1 for r in replicas if r.get("phase") == "ready")


def settle_checks(run, j, fault_at, expected=None, recovered_at=None):
    """Shared after-fault checks: sessions accounted for, no stuck state, no duplicates."""
    report = json.loads(Path(run.outcome["load_reports"][0]).read_text())
    sessions = report["sessions"]
    run.outcome["fault_sessions"] = classify(sessions, fault_at, recovered_at)
    # Upgrades refused before any session existed and retried at once (ADR-095).
    run.outcome["edge_retries"] = sum(row.get("edge_retries", 0) for row in sessions)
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
        counts = run.stack.integrity()
        open_sessions, held = counts["open_sessions"], counts["held_slots"]
        if open_sessions == 0 and held == 0:
            break
        time.sleep(2)
    j.expect("no session is left open", open_sessions == 0, open_sessions)
    j.expect("no slot is left held", held == 0, held)
    duplicates = counts["duplicate_live_refs"]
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


@needs(caps.KILL_WORKER)
def worker_kill(run):
    """Lose one of two workers mid-load; sessions on it end, a replacement is started."""
    require(run.stack, caps.KILL_WORKER)
    j = Journey(run)
    run.deploy(warm=2, max_replicas=2, sessions_per_replica=2)
    runtime = run.status()["runtime"]
    victim = min(a["allocation_id"] for a in runtime["allocations"])
    fault = run.outcome["steps"]["fault"] = {
        "allocation": victim,
        "replicas": [
            {"replica_id": r["replica_id"], "generation": r["generation"]}
            for r in runtime.get("replicas") or []
            if r.get("allocation_id") == victim
        ],
    }
    run.begin()
    load = Background(lambda: run.load("load", **FAULT_LOAD))
    load.start()
    time.sleep(10)
    fault_at = time.time()
    fault["requested_at"] = utc_stamp(datetime.fromtimestamp(fault_at, UTC))
    started = time.monotonic()
    run.stack.kill_worker(victim)
    fault["kill_acknowledged_at"] = utc_stamp(datetime.now(UTC))
    gone = replaced = None
    while time.monotonic() - started < 240 + run.stack.boot_allowance_s and replaced is None:
        live = {a["allocation_id"] for a in run.allocations()}
        if gone is None and victim not in live:
            gone = round(time.monotonic() - started, 1)
        if victim not in live and len(live) >= 2 and ready_replicas(run) >= 2:
            replaced = round(time.monotonic() - started, 1)
        time.sleep(1)
    fault.update(victim_released_s=gone, replacement_ready_s=replaced)
    j.expect("the lost worker's allocation is released", gone is not None, gone)
    j.expect("a replacement worker becomes ready", replaced is not None, replaced)
    load.finish()
    sessions = json.loads(Path(run.outcome["load_reports"][0]).read_text())["sessions"]
    run.outcome["fault_sessions"] = classify(sessions, fault_at)
    run.outcome["fault_failures"] = fault_failures(sessions)
    run.checkpoint()
    run.end()
    # Usage records the final replica even for a connected session that produced no output.
    run.outcome["fault_failures"] = fault_failures(sessions, run.outcome.get("usage"))
    # Q-008 (user decision 2026-11-29): sessions live on the lost worker when it stops are lost
    # by design for a black-box app; they are reported as in flight, not failures. "After the
    # fault" starts when the worker stopped serving, not when its kill was requested: an
    # abrupt kill takes seconds, and the gateway rightly admits to a worker that still serves.
    victim_replicas = {r["replica_id"] for r in fault["replicas"]}
    acknowledged = datetime.fromisoformat(fault["kill_acknowledged_at"]).timestamp()
    stopped_at = victim_stopped_at(run.outcome["fault_failures"], victim_replicas, acknowledged)
    fault["victim_stopped_at"] = utc_stamp(datetime.fromtimestamp(stopped_at, UTC))
    failures = run.outcome["fault_failures"]
    verdict = judge_worker_kill(sessions, failures, victim_replicas, stopped_at)
    run.outcome["fault_in_flight"] = verdict
    settle_checks(run, j, stopped_at)
    j.expect(
        "only sessions live on the lost worker were lost, each settled and billed to its end",
        not verdict["unexplained"],
        verdict["unexplained"] or None,
    )
    j.expect(
        "sessions requested after the lost worker stopped serving are served",
        set(verdict["after"]) <= {"ok"},
        verdict["after"],
    )


# A lost session's usage may end a little after the client saw the loss: the gateway settles it
# when it notices. Past this, usage ran on after the session was gone.
FAULT_USAGE_SLACK_S = 5.0


def _stamp(value):
    """Seconds since the epoch for an RFC 3339 stamp, or None."""
    return datetime.fromisoformat(value).timestamp() if value else None


def victim_stopped_at(failures, victim_replicas, fallback):
    """When the lost worker stopped serving: its first lost session's end, else the fallback."""
    ends = [
        _stamp(f["ended_at"])
        for f in failures
        if f.get("usage_replica_id") in victim_replicas and f.get("ended_at")
    ]
    return min(ends) if ends else fallback


def judge_worker_kill(sessions, failures, victim_replicas, stopped_at):
    """Split worker-kill losses into in-flight (allowed) and unexplained (a failure).

    A loss is in flight when usage places it on one of the lost worker's replicas, it was
    settled, and its usage ended within FAULT_USAGE_SLACK_S of the client's loss. Anything else,
    a loss on a surviving replica, one never settled, or one billed past its end, is unexplained.
    """
    in_flight, unexplained = [], []
    for f in failures:
        ended, billed = _stamp(f.get("ended_at")), _stamp(f.get("usage_ended_at"))
        reasons = []
        if f.get("usage_replica_id") not in victim_replicas:
            reasons.append("not on the lost worker")
        if billed is None:
            reasons.append("never settled")
        elif ended is not None and billed > ended + FAULT_USAGE_SLACK_S:
            reasons.append("billed past its end")
        entry = {"index": f.get("index"), "session_id": f.get("session_id")}
        if reasons:
            unexplained.append({**entry, "reasons": reasons})
        else:
            in_flight.append(entry)
    return {
        "in_flight_lost": len(in_flight),
        "in_flight": in_flight,
        "unexplained": unexplained,
        "after": classify(sessions, stopped_at).get("after", {}),
    }


def fault_failures(sessions, usage=None):
    """Join unsuccessful client attempts to their settled replica, when one exists."""
    settled = {row["session_id"]: row for row in (usage or {}).get("sessions") or []}
    keys = (
        "index",
        "attempt",
        "session_id",
        "requested_at",
        "admitted_at",
        "upgraded_at",
        "first_media_at",
        "ended_at",
        "received",
        "outcome",
        "reason",
    )
    failures = []
    for session in sessions:
        if session["outcome"] == "ok":
            continue
        row = {key: session[key] for key in keys if key in session}
        billed = settled.get(session.get("session_id"), {})
        if billed:
            row["usage_replica_id"] = billed.get("replica_id")
            row["usage_started_at"] = billed.get("started_at")
            row["usage_ended_at"] = billed.get("ended_at")
        failures.append(row)
    return failures


@needs(caps.RESTART_GATEWAY)
def gateway_restart(run):
    """Kill one of two gateways mid-load, restart it 8 s later."""
    require(run.stack, caps.RESTART_GATEWAY)
    j = Journey(run)
    run.deploy(warm=2, max_replicas=2, sessions_per_replica=2)
    run.begin()
    load = Background(lambda: run.load("load", **FAULT_LOAD))
    load.start()
    time.sleep(10)
    fault_at = time.time()
    run.stack.kill(caps.GATEWAY)
    time.sleep(8)
    run.stack.restart(caps.GATEWAY)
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
    j.expect("the restarted gateway is running", run.stack.running(caps.GATEWAY))


def controller_join_epochs(lines):
    """Read either one controller epoch or a complete fleet's cluster/epoch mapping."""
    epochs = []
    for line in lines:
        try:
            event = json.loads(line[line.index("{") :])
        except (ValueError, TypeError):
            event = {}
        if not isinstance(event, dict):
            continue
        fleet = event.get("epochs")
        clusters = event.get("clusters")
        if (
            isinstance(fleet, list)
            and fleet
            and isinstance(clusters, list)
            and len(fleet) == len(clusters)
            and all(isinstance(c, str) for c in clusters)
            and len(set(clusters)) == len(clusters)
            and all(type(e) is int and e > 0 for e in fleet)
        ):
            epochs.append(tuple(sorted(zip(clusters, fleet, strict=True))))
        elif type(event.get("epoch")) is int and event["epoch"] > 0:
            epochs.append(event["epoch"])
        elif not event and "{" not in line and (match := re.search(r"epoch\W{1,3}(\d+)", line)):
            epochs.append(int(match.group(1)))
    return epochs


def controller_has_new_epoch(epochs):
    """Require the same placements and an increased epoch for every controller member."""
    if len(epochs) < 2:
        return False
    before, after = epochs[0], epochs[-1]
    if type(before) is int and type(after) is int:
        return after > before
    if isinstance(before, tuple) and isinstance(after, tuple):
        old, new = dict(before), dict(after)
        return old.keys() == new.keys() and all(new[name] > old[name] for name in old)
    return False


@needs(caps.RESTART_CONTROLLER)
def controller_restart(run):
    """Kill the controller two seconds into a burst and restart it five seconds later."""
    require(run.stack, caps.RESTART_CONTROLLER)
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
    run.stack.kill(caps.CONTROLLER)
    time.sleep(5)
    run.stack.restart(caps.CONTROLLER)
    load.finish()
    run.end()
    settle_checks(run, j, fault_at)
    sessions = run.outcome["fault_sessions"]
    j.expect(
        "every session is served through the controller restart",
        all(set(v) <= {"ok"} for v in sessions.values()),
        sessions,
    )
    created = app_allocations(run)
    cap = min(4, run.stack.max_workers)
    j.expect(f"the fleet never exceeds the app's {cap} workers", created <= cap, created)
    # Only the join lines, found where the log lives: a tail through Systems Manager is capped
    # at 24 KB and cut off the restart's line on staging.
    joins = run.stack.log_matches(caps.CONTROLLER, "controller joined")
    epochs = controller_join_epochs(joins)
    j.expect(
        "the restarted controller joins a new epoch",
        controller_has_new_epoch(epochs),
        epochs,
    )
    # RS-03: the restarted controller restores the app's warm floor (one ready replica).
    deadline = time.monotonic() + 120 + run.stack.boot_allowance_s
    while ready_replicas(run) < 1 and time.monotonic() < deadline:
        time.sleep(2)
    j.expect("the warm floor is restored", ready_replicas(run) >= 1, ready_replicas(run))


@needs(caps.RESTART_DATABASE)
def postgres_restart(run):
    """Restart PostgreSQL mid-load; the platform rides through and recovers."""
    require(run.stack, caps.RESTART_DATABASE)
    j = Journey(run)
    run.deploy(warm=2, max_replicas=2, sessions_per_replica=2)
    before = getattr(run.stack, "database_failover_before", lambda: None)()
    if before is not None:
        (run.dir / "rds-failover-before.json").write_text(json.dumps(before, indent=2) + "\n")
    run.begin()
    load = Background(lambda: run.load("load", **FAULT_LOAD))
    load.start()
    time.sleep(10)
    fault_at = time.time()
    fault = run.outcome["steps"]["fault"] = {
        "requested_at": utc_stamp(datetime.fromtimestamp(fault_at, UTC)),
    }
    fault["postgres_restart_s"] = run.stack.restart_database()
    fault["available_at"] = utc_stamp(datetime.now(UTC))
    load.finish()
    run.end()
    if before is not None:
        fault["rds_primary_transition"] = run.stack.database_failover_after(
            before, fault, run.dir / "rds-failover.json"
        )
    alive = {
        n: run.stack.running(n)
        for n in ("api", caps.GATEWAY, "gateway-b", caps.CONTROLLER, caps.RELAY)
    }
    j.expect("every platform process survives the restart", all(alive.values()), alive)
    settle_checks(run, j, fault_at)
    j.expect("the app serves again", ready_replicas(run) >= 2)


def with_controller(stack, faults="", extra_args=()):
    """Restart the controller with local worker faults (empty restores the normal one)."""
    require(stack, caps.SIMULATED_WORKERS)
    stack.kill(caps.CONTROLLER)
    stack.restart(
        caps.CONTROLLER,
        extra_args=extra_args,
        extra_env={"SEMA_LOCAL_WORKER_FAULTS": faults} if faults else None,
    )


def live_allocations(run):
    """Count the app's allocations that are not yet terminated."""
    return app_allocations(run, states=("intent", "running", "unknown", "terminating"))


@needs(caps.SIMULATED_WORKERS)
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
        dead = app_allocations(run, reason="dead")
        j.expect("no booting worker is released as dead", dead == 0, dead)
        created = app_allocations(run)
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


@needs(caps.SIMULATED_WORKERS)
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
        created = app_allocations(run)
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


@needs(caps.OUTAGE_STORAGE)
def storage_outage(run):
    """Object storage down: an artifact upload is refused clearly, then succeeds after."""
    require(run.stack, caps.OUTAGE_STORAGE)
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
            str(run.stack.assets / "bundle"),
            timeout=120,
        )

    run.stack.stop_dependency("storage")
    try:
        j.check("artifact upload is refused while storage is down", upload, refused=True)
        j.check("the running app keeps serving", lambda: run.wait_slots(1, timeout=30))
    finally:
        run.stack.start_dependency("storage")
    j.check("artifact upload succeeds after storage returns", upload)
    run.end()


@needs(caps.OUTAGE_REGISTRY)
def registry_outage(run):
    """Image registry down: publishing is refused clearly, then succeeds after."""
    require(run.stack, caps.OUTAGE_REGISTRY)
    j = Journey(run)
    run.suite.publish()
    run.begin()
    target = run.stack.retag_image("websocket", "-again")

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

    run.stack.stop_dependency("registry")
    try:
        j.check("image publish is refused while the registry is down", publish, refused=True)
    finally:
        run.stack.start_dependency("registry")
    j.check("image publish succeeds after the registry returns", publish)
    run.end()


@needs(caps.OUTAGE_EDGE)
def edge_outage(run):
    """The public edge is down for 5 s mid-load: sessions resume once it returns."""
    require(run.stack, caps.OUTAGE_EDGE)
    j = Journey(run)
    run.deploy(warm=2, max_replicas=2, sessions_per_replica=2)
    run.begin()
    load = Background(lambda: run.load("load", **FAULT_LOAD))
    load.start()
    time.sleep(10)
    fault_at = time.time()
    run.stack.stop_dependency("edge")
    time.sleep(5)
    started = time.monotonic()
    run.stack.start_dependency("edge")
    run.outcome["steps"]["edge_start_to_serving_s"] = round(time.monotonic() - started, 1)
    recovered_at = time.time()
    load.finish()
    run.end()
    settle_checks(run, j, fault_at, recovered_at=recovered_at)
    after = run.outcome["fault_sessions"].get("after", {})
    j.expect("sessions requested after the edge returns are served", set(after) <= {"ok"}, after)


@needs(caps.RESTART_RELAY)
def turn_outage(run):
    """The TURN relay is down: browser sessions are refused clearly, then served after."""
    require(run.stack, caps.RESTART_RELAY)
    j = Journey(run)
    run.kind = "webrtc"
    run.deploy(warm=1, max_replicas=1)
    run.begin()
    run.stack.kill(caps.RELAY)
    try:
        report = run.load("down", sessions=2, concurrency=1, session_seconds=5, dial_timeout_s=60)
        down = json.loads(report.read_text())["sessions"]
        j.expect(
            "browser sessions are refused while the relay is down",
            all(row["outcome"] != "ok" for row in down),
            [f"{row['outcome']}: {row.get('reason', '')}" for row in down],
        )
    finally:
        run.stack.restart(caps.RELAY)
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
    "release-canary-first": release_canary,
    "release-canary-next": release_canary,
    "cold-start": cold_start,
    "prepared-delivery": private_prepared_delivery,
    "delivery-copy-reuse": run_copy_reuse,
    "remote-build": run_remote_build,
    "remote-build-gpu": run_remote_build_gpu,
    "public-prepared-delivery": public_prepared_delivery,
    "ramp": ramp,
    "burst": burst,
    "churn": churn,
    "long-sessions": long_sessions,
    "http-stream": http_stream,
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
# R3 (Plan 22 MVP data): cost, budget alerts, app output and console reads.
WORKLOADS.update(MVP_WORKLOADS)
# R4 (run matrix CM-01..09): concurrency and admission.
WORKLOADS.update(CONCURRENCY_WORKLOADS)
# R5 (run matrix RS-05, RS-08, PL-12): resilience and soak; RS-01..04 and RS-06 are above.
WORKLOADS.update(RESILIENCE_WORKLOADS)
# R6 (run matrix MC-01..06): placement across clouds.
WORKLOADS.update(MULTICLOUD_WORKLOADS)
WORKLOADS.update(GPU_WORKLOADS)
FAULTS = ["worker-kill", "gateway-restart", "controller-restart", "postgres-restart"]
MORE_FAULTS = [
    "ec2-timing",
    "never-enroll",
    "storage-outage",
    "registry-outage",
    "edge-outage",
    "turn-outage",
]


def run_suite(
    stack,
    names,
    outcome,
    *,
    keep_on_failure=False,
    observation_only=False,
    retry_connection=True,
    workload_budgets=None,
    checkpoint=None,
):
    """Run each named workload in order behind one sign-in; fill outcome in place.

    Before each workload the operator's connection is checked: while the API or the cloud is
    unreachable the suite waits instead of failing workloads, up to the target's deadline. A
    workload that failed because of the connection runs once more, as a fresh attempt.
    """
    from stack import log

    suite = Suite(stack)
    outcome.update(status="running", workloads={})
    for name in names:
        result = {"status": "running", "steps": {}}
        outcome["workloads"][name] = result
        missing = sorted(getattr(WORKLOADS[name], "needs", frozenset()) - stack.faults)
        if missing:
            # Decided before anything touches the target: a shared one is never disturbed.
            reason = f"the {stack.name} target does not allow {', '.join(missing)}"
            result.update(status="skipped", reason=reason)
            log(f"workload {name} skipped: {reason}")
            continue
        original_deadline = stack.runner.deadline if workload_budgets is not None else None
        try:
            if workload_budgets is not None:
                stack.runner.deadline = min(
                    original_deadline, time.monotonic() + workload_budgets[name]
                )
            result.update(prepare_workload(stack))
            run_workload(
                suite,
                stack,
                name,
                result,
                attempt=1,
                keep_on_failure=keep_on_failure,
                observation_only=observation_only,
            )
        finally:
            if original_deadline is not None:
                stack.runner.deadline = original_deadline
            if checkpoint is not None:
                checkpoint(outcome)
        if result.get("release_error"):
            outcome.update(aborted_after=name, safety_stop="workload release unverified")
            break
        if observation_only:
            duplicate_owners = (
                result.get("checks", {})
                .get("no provider resource has two live allocations", {})
                .get("detail")
            )
            if duplicate_owners:
                outcome["aborted_after"] = name
                outcome["safety_stop"] = "duplicate provider resource ownership"
                break
            continue
        import_recovery = result["steps"].get("artifact_import_recovery")
        if (name in GPU_WORKLOADS and result["status"] != "complete") or (
            import_recovery and import_recovery["settled"] is not True
        ):
            outcome["aborted_after"] = name
            break
        if retry_connection and result["status"] == "failed" and connection_failure(stack, result):
            log(f"workload {name} failed on the connection; running it once more")
            first = {k: v for k, v in result.items() if k != "attempts"}
            retry = {"status": "running", "steps": {}, **prepare_workload(stack)}
            run_workload(suite, stack, name, retry, attempt=2)
            result.clear()
            result.update(retry, attempts=[first])
            if result.get("release_error"):
                outcome.update(aborted_after=name, safety_stop="workload release unverified")
                break
    # A skipped workload is one the target does not allow (a fault on a shared environment).
    statuses = {w["status"] for w in outcome["workloads"].values()} - {"skipped"}
    if observation_only:
        outcome["status"] = (
            "complete"
            if len(outcome["workloads"]) == len(names)
            and not outcome.get("safety_stop")
            and all(
                w["status"] == "observed" and not w.get("release_error")
                for w in outcome["workloads"].values()
            )
            else "partial"
        )
    else:
        outcome["status"] = (
            "complete" if not outcome.get("safety_stop") and statuses <= {"complete"} else "partial"
        )


def aws_hint(reason):
    """What the operator can do about an offline reason, if anything."""
    if "credentials" in reason:
        return (
            "AWS credentials expired: run `aws login` (or refresh the AWS_PROFILE session) in "
            "another terminal; the run continues by itself once they work."
        )
    return None


def prepare_workload(stack):
    """Wait until the operator reaches the target, then recheck it before a workload.

    Returns what to record (an offline wait, a moved operator address); raises OfflineTooLong
    at the target's deadline.
    """
    from resilience import wait_until_online
    from stack import log

    waited = wait_until_online(
        stack.online, seconds_left=stack.seconds_left, log=log, hint=aws_hint
    )
    record = stack.before_workload() or {}
    if waited >= 1:
        record["waited_offline_s"] = round(waited, 1)
    return record


def connection_failure(stack, result):
    """Whether a failed workload failed on the operator's connection, not the platform."""
    from resilience import connectivity_error, credentials_expired

    text = result.get("error", "")
    # The harness's own time budget ran out: retrying would only overrun again (R5 rerun,
    # 2026-11-22, when "timed out" in a TimeoutExpired read as a network failure).
    if text.startswith(("CommandOverran:", "TimeoutExpired:")):
        return False
    return stack.online() is not None or connectivity_error(text) or credentials_expired(text)


def run_workload(
    suite,
    stack,
    name,
    result,
    *,
    attempt,
    keep_on_failure=False,
    observation_only=False,
):
    """Run one workload attempt into result, with its report and release."""
    from report import write_report
    from resilience import OfflineTooLong
    from stack import log, shielded

    run = Run(suite, name, result, attempt=attempt)
    run.observation_only = observation_only
    access_failure = False
    sampler = stack.sampler()
    stack.reset_database_statistics()
    if sampler is not None:
        sampler.start()
    log(f"workload {name} starting" + (f" (attempt {attempt})" if attempt > 1 else ""))
    try:
        suite.refresh()
        WORKLOADS[name](run)
        failed_checks = [
            key for key, check in result.get("checks", {}).items() if not check.get("pass")
        ]
        if observation_only:
            result["status"] = "observed"
        elif failed_checks:
            raise RuntimeError("workload checks failed: " + ", ".join(failed_checks))
        else:
            result["status"] = "complete"
    except Unsupported as reason:
        result.update(status="skipped", reason=str(reason))
        log(f"workload {name} skipped: {reason}")
    except (KeyboardInterrupt, OfflineTooLong):
        result["status"] = "interrupted"
        raise
    except Exception as error:
        access_failure = caps.api_transport_failure(error)
        result.update(
            status="blocked" if observation_only else "failed",
            error=f"{type(error).__name__}: {str(error)[-600:]}",
        )
        if diagnostic := getattr(error, "api_diagnostic", None):
            result["api_diagnostic"] = diagnostic
        # Teardown removes the controller, its journal and the database: keep the failed
        # workload's evidence now, even when it never reached a measurement window (R6).
        if not access_failure:
            try:
                result["failure_evidence"] = run.failure_snapshot()
            except Exception:
                result["failure_evidence_error"] = "the failure snapshot itself failed"
        log(f"workload {name} failed: {result['error']}")
    finally:
        if sampler is not None:
            result.update(sampler.stop())
        with shielded():
            run.checkpoint()
            probe = getattr(stack, "api_access_snapshot", None)
            if access_failure and probe:
                try:
                    result["api_access"] = probe(time.monotonic() + min(31, stack.seconds_left()))
                except Exception as error:
                    result["api_access_error"] = type(error).__name__
            if "window" in result:
                try:
                    result["report"] = write_report(stack, result, run.dir, name)
                except Exception as error:
                    result["report_error"] = f"{type(error).__name__}: {error}"
            verify_metrics = getattr(stack, "verify_comparison_report", None)
            if result["status"] == "complete" and verify_metrics:
                try:
                    verify_metrics(result)
                except Exception as error:
                    result.update(status="failed", error=f"{type(error).__name__}: {error}")
            preserve = (
                keep_on_failure
                and name in GPU_WORKLOADS
                and result["status"] in ("failed", "interrupted")
            )
            if not preserve:
                try:
                    run.release()
                except Exception as error:
                    result["release_error"] = f"{type(error).__name__}: {error}"
                    if diagnostic := getattr(error, "api_diagnostic", None):
                        result["release_api_diagnostic"] = diagnostic
                    if name in GPU_WORKLOADS:
                        result["status"] = "failed"
            run.checkpoint()
    log(f"workload {name} {result['status']}")


def wait_for_done(seconds, stream=None, clock=time.monotonic):
    """Wait until the person types done, or seconds pass; return which.

    Keys pressed before the prompt are discarded, and any other line is ignored, so a stray
    Enter cannot end the step. The descriptor is read directly: a buffered readline would
    hold lines typed ahead where select cannot see them.
    """
    import select

    stream = stream or sys.stdin
    fd = stream.fileno()
    if stream.isatty():
        import termios

        termios.tcflush(fd, termios.TCIFLUSH)
    deadline, pending = clock() + seconds, ""
    while True:
        while "\n" in pending:
            line, pending = pending.split("\n", 1)
            if line.strip().lower() == "done":
                return "done"
            print("Type done to finish.", flush=True)
        left = deadline - clock()
        if left <= 0:
            return "timed_out"
        ready, _, _ = select.select([fd], [], [], left)
        if not ready:
            return "timed_out"
        chunk = os.read(fd, 1024)
        if not chunk:
            return "done" if pending.strip().lower() == "done" else "input_closed"
        pending += chunk.decode(errors="replace")


# Requests sent this close together over separate connections are simultaneous: which one the
# server sees first is not knowable from client clocks, so their order is not checked.
ARRIVAL_TIE_S = 0.25


def served_in_arrival_order(sessions, tie_s=ARRIVAL_TIE_S):
    """Whether every session was admitted no later than each one requested clearly after it."""

    def at(row, *keys):
        for key in keys:
            if row.get(key):
                return datetime.fromisoformat(row[key])
        return None

    for a in sessions:
        for b in sessions:
            requested_a, requested_b = at(a, "requested_at"), at(b, "requested_at")
            admitted_a, admitted_b = (
                at(a, "admitted_at", "upgraded_at"),
                at(b, "admitted_at", "upgraded_at"),
            )
            if None in (requested_a, requested_b, admitted_a, admitted_b):
                continue
            if (requested_b - requested_a).total_seconds() > tie_s and admitted_a > admitted_b:
                return False
    return True
