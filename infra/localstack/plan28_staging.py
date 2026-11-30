"""Bind Plan 28 load and fault cases to native staging receipts without launching them."""

import hashlib
import json
import math
import sys
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "validation"))
from ec2_run import plan_digest
from rds_failover_evidence import verify_primary_transition

CAPACITY_CHECKS = (
    "no replica serves more sessions than its slots",
    "the app never serves more sessions than its capacity",
    "no session is settled twice",
)
SETTLEMENT_CHECKS = (
    "usage matches the sessions clients saw (none billed unseen, none missing)",
    "every session ended with an outcome",
    "no session is left open",
    "no slot is left held",
    "no provider resource has two live allocations",
)
STAGING_CASES = {
    "P28-LOAD": {
        "cm-01-burst": ("Admission and settlement under an oversubscribed burst", CAPACITY_CHECKS),
        "cm-04-ramp": (
            "Queue wait and refusal-reason observations as arrivals ramp",
            (
                *CAPACITY_CHECKS,
                "queue wait percentiles are recorded",
                "the generator starts every planned arrival",
            ),
        ),
        "rollout": ("Promotion, rollback and settled sessions on both revisions", ()),
    },
    "P28-FAULT": {
        "worker-kill": (
            "RS-01 loss on the victim, allocation release, replacement and post-stop serving",
            (
                "the lost worker's allocation is released",
                "a replacement worker becomes ready",
                "only sessions live on the lost worker were lost, "
                "each settled and billed to its end",
                "sessions requested after the lost worker stopped serving are served",
            ),
        ),
        "gateway-restart": (
            "Gateway restart and successful sessions requested after the kill",
            (
                "sessions requested after the kill are served by the other gateway",
                "the restarted gateway is running",
            ),
        ),
        "controller-restart": (
            "Serving through restart, new controller epoch and warm-floor recovery",
            (
                "every session is served through the controller restart",
                "the restarted controller joins a new epoch",
                "the warm floor is restored",
            ),
        ),
        "postgres-restart": (
            "Database restart injection, service survival and recovered app readiness",
            ("every platform process survives the restart", "the app serves again"),
        ),
    },
}
OPEN_ASSERTIONS = {
    "P28-LOAD": [
        "Typed overload/timeouts and breaker behavior",
        "Lease renewal under wait pressure",
        "Individual live-session pinning through promotion and rollback",
    ],
    "P28-FAULT": [
        "Hosted failover topology and a live RDS primary-transition receipt",
    ],
}


def staging_pin(campaign_sha256):
    """Return the binding to include in a future frozen suite plan."""
    from workloads import WORKLOADS

    names = [name for cases in STAGING_CASES.values() for name in cases]
    if set(names) - WORKLOADS.keys():
        raise ValueError("The Plan 28 staging slice names an unregistered workload")
    return {
        "campaign_sha256": campaign_sha256,
        "workloads": names,
        "maximum_attempts": 1,
        "keep": True,
    }


def _object(value):
    return value if isinstance(value, dict) else {}


def _counted(value):
    return type(value) is int and value > 0


def scoped_evidence(name, row):
    """Require observations that the native verdict can leave empty."""
    if name in ("cm-01-burst", "cm-04-ramp"):
        queue = _object(row.get("queue"))
        return _counted(queue.get("ok")) and _counted(queue.get("queue_samples"))
    steps = _object(row.get("steps"))
    if name == "rollout":
        original = _object(steps.get("deploy")).get("revision")
        promoted = _object(steps.get("promote")).get("revision")
        counts = _object(row.get("sessions_by_revision"))
        return (
            all(isinstance(revision, str) and revision for revision in (original, promoted))
            and original != promoted
            and _object(steps.get("rollback")).get("revision") == original
            and all(_counted(counts.get(revision)) for revision in (original, promoted))
        )
    if name == "worker-kill":
        losses = _object(row.get("fault_in_flight"))
        fault = _object(steps.get("fault"))
        after = _object(losses.get("after"))
        in_flight = losses.get("in_flight")
        return bool(
            fault.get("allocation")
            and isinstance(fault.get("replicas"), list)
            and fault["replicas"]
            and fault.get("victim_stopped_at")
            and losses.get("unexplained") == []
            and isinstance(in_flight, list)
            and _counted(losses.get("in_flight_lost"))
            and losses["in_flight_lost"] == len(in_flight)
            and _counted(after.get("ok"))
            and set(after) == {"ok"}
        )
    if name == "gateway-restart":
        after = _object(_object(row.get("fault_sessions")).get("after"))
        return _counted(after.get("ok")) and set(after) == {"ok"}
    if name == "postgres-restart":
        duration = _object(steps.get("fault")).get("postgres_restart_s")
        return type(duration) in (int, float) and 0 <= duration < math.inf
    return True


def validate_staging_pin(plan, pin):
    """Require the exact draft and ordered workload binding in a suite packet."""
    if not isinstance(plan, dict) or not isinstance(plan.get("inputs"), dict):
        raise ValueError("Staging plan and inputs must be JSON objects")
    digest = plan_digest(plan)
    run_id = plan["inputs"].get("run_id")
    if (
        plan.get("kind") != "aws-staging-suite"
        or plan.get("plan28_staging_slice") != pin
        or plan.get("plan_sha256") != digest
        or not isinstance(run_id, str)
        or not run_id
    ):
        raise ValueError("The staging plan must pin the exact Plan 28 draft and workloads")
    capacity = _object(plan["inputs"].get("capacity"))
    if any(
        type(capacity.get(key)) is not int or capacity[key] < 2
        for key in ("gateway_count", "peak_worker_count")
    ):
        raise ValueError("The Plan 28 fault slice requires two gateways and at least two workers")
    return digest, run_id


def join_staging_result(report, plan_raw, result_raw, *, failover_raw=None):
    """Record bounded observations from one exact-plan staging receipt."""
    pin = report["staging_slice_pin"]
    plan = json.loads(plan_raw)
    digest, run_id = validate_staging_pin(plan, pin)
    result = json.loads(result_raw)
    if (
        not isinstance(result, dict)
        or result.get("plan_sha256") != digest
        or result.get("run_id") != run_id
        or result.get("workloads_requested") != pin["workloads"]
        or "attached" in result
    ):
        raise ValueError("Staging receipt does not match the pinned plan, run and workload order")
    rows = result.get("workloads", {})
    if (
        not isinstance(rows, dict)
        or list(rows) != pin["workloads"][: len(rows)]
        or any(not isinstance(row, dict) or "attempts" in row for row in rows.values())
    ):
        raise ValueError("Staging receipt records unexpected workload order or repeated attempts")
    retention = _object(result.get("teardown"))
    retained = retention.get("verified_empty") is False and bool(retention.get("kept"))
    stopped_before_apply = (
        not rows
        and result.get("status") in ("failed", "interrupted", "offline")
        and retention.get("verified_empty") is True
        and retention.get("listings") == {}
        and retention.get("errors") == []
    )
    if not (retained or stopped_before_apply):
        raise ValueError("Staging receipt must show the stack was kept or stopped before apply")
    report["staging_receipt"] = {
        "plan_sha256": digest,
        "run_id": run_id,
        "receipt_sha256": hashlib.sha256(result_raw).hexdigest(),
        "runner_status": result.get("status"),
        "retained": retained,
        "observers_clean": (
            isinstance(retention.get("local_left"), dict)
            and not any(retention["local_left"].values())
            and not retention.get("observer_error")
        )
        if retained
        else None,
    }
    stopped_after = None
    for case in report["cases"]:
        section = case.get("staging_slice")
        if section is None:
            continue
        for workload in section["workloads"]:
            name = workload["name"]
            row = rows.get(name)
            if stopped_after or row is None:
                workload.update(
                    status="blocked",
                    reason=(
                        f"preceding workload {stopped_after} has unresolved execution or release"
                        if stopped_after
                        else "workload did not run"
                    ),
                )
                stopped_after = stopped_after or name
                continue
            update_workload(workload, case["id"], row)
            if (
                name == "postgres-restart"
                and failover_raw is not None
                and workload["status"] == "passed"
            ):
                try:
                    workload["rds_primary_transition"] = verify_primary_transition(
                        failover_raw, inputs=plan["inputs"], fault=row["steps"]["fault"]
                    )
                except ValueError as error:
                    workload["rds_primary_transition"] = {"status": "failed", "reason": str(error)}
            if not workload["release_verified"] or result.get("aborted_after") == name:
                stopped_after = name


def update_workload(workload, case_id, row):
    """Join runner outcome, required assertions and a positive release receipt."""
    name = workload["name"]
    release = _object(row.get("release"))
    verified = bool(
        isinstance(release.get("verified_at"), str)
        and release["verified_at"]
        and _object(release.get("last_status")).get("verified") is True
        and not row.get("release_error")
    )
    workload.update(runner_status=row.get("status"), release_verified=verified)
    if row.get("status") == "skipped":
        workload.update(status="blocked", reason="runner skipped the workload")
        return
    if row.get("status") != "complete" or not verified:
        workload.update(status="failed", reason="workload completion or release is unverified")
        return
    _, required = STAGING_CASES[case_id][name]
    if name.startswith("cm-") or case_id == "P28-FAULT":
        required = (*required, *SETTLEMENT_CHECKS)
    checks = _object(row.get("checks"))
    missing = [key for key in required if _object(checks.get(key)).get("pass") is not True]
    if missing or not scoped_evidence(name, row):
        workload.update(
            status="failed",
            reason="receipt lacks required scoped observations",
            required_checks_without_pass=missing,
        )
        return
    workload["status"] = "passed"
