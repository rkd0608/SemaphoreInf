"""Bounded local gateway restart and worker-loss evidence; no hosted qualification."""

import hashlib
import json
import math
from datetime import datetime

from plan28_load import go_terminal_actions


def controller_fault(row, recorded_pids):
    """Bind live-session continuity and fenced release to the restarted controller."""
    controller = row["controller_restart"]
    if (
        controller["id"] != "fault-controller-" + row["mode"]
        or controller["epoch_before"] < 1
        or controller["epoch_process"] != controller["epoch_before"] + 1
        or controller["epoch_after"] != controller["epoch_process"] + 1
        or controller["pid"] not in recorded_pids
        or controller["stale_release_fenced"] is not True
        or controller["stale_renewal_fenced"] is not True
        or controller["provider_creates"] != 1
        or controller["provider_terminations"] != 0
        or controller["verified_echoes"] != 3
        or type(controller["recovery_s"]) not in (int, float)
        or not math.isfinite(controller["recovery_s"])
        or controller["recovery_s"] <= 0
    ):
        raise ValueError("Controller restart lacks process loss, fencing or live Echo evidence")
    recorded_pids.remove(controller["pid"])
    snapshot = controller["before"]
    session, replica, allocation = (snapshot[key] for key in ("session", "replica", "allocation"))
    settled = row["crash_recovery_session"]["session"]
    if (
        snapshot != controller["after_kill"]
        or snapshot != controller["after"]
        or snapshot["usage_rows"] != 0
        or session["state"] != "connected"
        or session["ended_at"] is not None
        or any(
            session[key] != settled[key]
            for key in (
                "session_id",
                "started_at",
                "tenant_id",
                "app",
                "allocation_id",
                "replica_id",
                "generation",
                "org_revision_id",
                "gateway_epoch",
            )
        )
        or replica["replica_id"] != row["replica_id"]
        or replica["agent_epoch"] != row["worker"]["agent_epoch"]
        or replica["generation"] != row["recycled_generation"]
        or replica["state"] != "ready"
        or replica["held"] != 1
        or allocation["allocation_id"] != row["allocation_id"]
        or allocation["state"] != "running"
        or not allocation["provider_ref"]
    ):
        raise ValueError("Controller loss changed the exact live session or worker placement")
    release = controller["release"]
    if (
        release["allocation_id"] != row["replacement_allocation_id"]
        or release["state"] != "terminated"
        or release["inner_cleanup"] != "confirmed"
        or release["release_reason"] != "operator"
        or release["controller_id"] != controller["id"]
        or release["controller_epoch"] != controller["epoch_after"]
    ):
        raise ValueError("Replacement controller lacks exact confirmed-release ownership")


def process_records(run, hashes, kind):
    """Read the exact independently checked subprocess records for both modes."""
    name = kind + "-resources.jsonl"
    raw = (run / name).read_bytes()
    hashes[name] = hashlib.sha256(raw).hexdigest()
    try:
        pids = [json.loads(line)["pid"] for line in raw.splitlines()]
    except (KeyError, TypeError) as error:
        raise ValueError("Malformed fault process records") from error
    if (
        len(pids) != 2
        or any(type(pid) is not int or pid < 1 for pid in pids)
        or len(set(pids)) != 2
    ):
        raise ValueError("Faults require two distinct recorded subprocesses per kind")
    return pids


def fault_receipt(run, hashes):
    """Require fenced recovery, bounded billing and exactly matched fault sessions."""
    log = (run / "worker-path-faults.jsonl").read_bytes()
    hashes["worker-path-faults.jsonl"] = hashlib.sha256(log).hexdigest()
    names = ["TestPgDockerWorkerPathFaults" + suffix for suffix in ("", "/dial", "/link")]
    if any(actions != ["pass"] for actions in go_terminal_actions(log, names).values()):
        raise ValueError("Worker faults require both unskipped Docker transport arms")
    arms, allocations, sessions = {}, set(), set()
    recorded_pids = process_records(run, hashes, "gateway")
    controllers = process_records(run, hashes, "controller")
    for mode in ("dial", "link"):
        name = f"worker-path-faults-{mode}.json"
        raw = (run / name).read_bytes()
        hashes[name] = hashlib.sha256(raw).hexdigest()
        row = json.loads(raw)
        try:
            if (
                row["mode"] != mode
                or row["gateway_epoch_after"] <= row["gateway_epoch_before"]
                or row["gateway_epoch_before"] < 1
                or row["settlement_rechecks"] != 3
                or row["lost_inner_cleanup"] != "unobserved"
                or type(row["orphan_containers_removed"]) is not int
                or row["orphan_containers_removed"] < 1
            ):
                raise ValueError("Worker faults lack restart, lost cleanup or settlement evidence")
            if (
                row["crash_epoch_before"] <= row["gateway_epoch_after"]
                or row["crash_epoch_after"] <= row["crash_epoch_before"]
                or row["crash_state_before_rejoin"] != "connected"
                or row["crash_pid"] not in recorded_pids
            ):
                raise ValueError("Gateway faults lack abrupt loss and fenced rejoin evidence")
            recorded_pids.remove(row["crash_pid"])
            for metric in ("restart_recovery_s", "worker_loss_recovery_s", "crash_recovery_s"):
                if (
                    type(row[metric]) not in (int, float)
                    or not math.isfinite(row[metric])
                    or row[metric] <= 0
                ):
                    raise ValueError("Worker faults lack positive recovery timing")
            for key in (
                "organization",
                "app",
                "app_id",
                "revision_id",
                "artifact_id",
                "image",
                "spec_sha256",
            ):
                if not row[key]:
                    raise ValueError("Worker faults lack release pins")
            for prefix in ("", "replacement_"):
                allocation = row[prefix + "allocation_id"]
                worker = row[prefix + "worker"]
                if (
                    not allocation
                    or allocation in allocations
                    or worker["allocation_id"] != allocation
                    or worker["revision"] != row["revision_id"]
                    or worker["agent_epoch"] < 1
                    or worker["artifact_verified_epoch"] != worker["agent_epoch"]
                    or row[prefix + "generation"] != 1
                    or not row[prefix + "replica_id"]
                ):
                    raise ValueError("Worker faults lost exact worker/release lineage")
                replicas = [
                    r for r in worker["replicas"] if r["replica_id"] == row[prefix + "replica_id"]
                ]
                if (
                    len(replicas) != 1
                    or replicas[0]["agent_epoch"] != worker["agent_epoch"]
                    or replicas[0]["generation"] != row[prefix + "generation"]
                    or replicas[0]["gateway_path_healthy"] is not True
                ):
                    raise ValueError("Worker faults lack an epoch-bound serving replica")
                allocations.add(allocation)
            recycled = row["recycled_worker"]
            replicas = [r for r in recycled["replicas"] if r["replica_id"] == row["replica_id"]]
            if (
                row["recycled_generation"] != row["generation"] + 1
                or recycled["allocation_id"] != row["allocation_id"]
                or recycled["revision"] != row["revision_id"]
                or recycled["agent_epoch"] != row["worker"]["agent_epoch"]
                or recycled["artifact_verified_epoch"] != recycled["agent_epoch"]
                or len(replicas) != 1
                or replicas[0]["agent_epoch"] != recycled["agent_epoch"]
                or replicas[0]["generation"] != row["recycled_generation"]
                or replicas[0]["gateway_path_healthy"] is not True
            ):
                raise ValueError(
                    "Gateway loss must recycle its pinned replica before serving again"
                )
            crash = row["crash_session"]["session"]
            if datetime.fromisoformat(crash["ended_at"]) != max(
                datetime.fromisoformat(crash["started_at"]),
                datetime.fromisoformat(row["crash_last_renewed_at"]),
            ):
                raise ValueError("Gateway loss billing must stop at its last confirmed renewal")
            controller_fault(row, controllers)
            for key, prefix, epoch, generation, reasons in (
                (
                    "restart_session",
                    "",
                    row["gateway_epoch_before"],
                    row["generation"],
                    {"gateway_shutdown"},
                ),
                (
                    "restart_recovery_session",
                    "",
                    row["gateway_epoch_after"],
                    row["generation"],
                    {"closed"},
                ),
                (
                    "crash_session",
                    "",
                    row["crash_epoch_before"],
                    row["generation"],
                    {"gateway_lost"},
                ),
                (
                    "crash_recovery_session",
                    "",
                    row["crash_epoch_after"],
                    row["recycled_generation"],
                    {"closed"},
                ),
                (
                    "worker_loss_session",
                    "",
                    row["crash_epoch_after"],
                    row["recycled_generation"],
                    {"upstream_disconnected", "replica_lost"},
                ),
                (
                    "replacement_session",
                    "replacement_",
                    row["crash_epoch_after"],
                    row["replacement_generation"],
                    {"closed"},
                ),
            ):
                session, usage = row[key]["session"], row[key]["usage"]
                sid = session["session_id"]
                if (
                    not sid
                    or sid in sessions
                    or session["state"] != "ended"
                    or session["allocation_id"] != row[prefix + "allocation_id"]
                    or session["replica_id"] != row[prefix + "replica_id"]
                    or session["generation"] != generation
                    or session["org_revision_id"] != row["revision_id"]
                    or session["gateway_epoch"] != epoch
                    or session["end_reason"] not in reasons
                    or not session["started_at"]
                    or not session["ended_at"]
                    or usage["reason"] != session["end_reason"]
                    or any(
                        usage[k] != session[k]
                        for k in (
                            "session_id",
                            "replica_id",
                            "started_at",
                            "ended_at",
                            "tenant_id",
                            "app",
                        )
                    )
                    or session["tenant_id"] != row["organization"]
                    or session["app"] != row["app"]
                ):
                    raise ValueError(
                        "Worker faults lack exact session/usage lifetime and placement"
                    )
                sessions.add(sid)
            arms[mode] = row
        except (KeyError, TypeError) as error:
            raise ValueError("Malformed worker fault evidence") from error
    if any(
        arms["dial"][key] != arms["link"][key] for key in ("artifact_id", "image", "spec_sha256")
    ):
        raise ValueError("Worker fault modes changed their release inputs")
    return {
        "scope": (
            "Local orderly gateway restart, gateway/controller subprocess SIGKILL, worker SIGKILL "
            "and fixture-owned outer cleanup; controller session continuity, "
            "fresh sessions after gateway/worker loss"
        ),
        "allocations": sorted(allocations),
        "by_mode": arms,
        "remaining": [
            "corrected RS-01 load cohort",
            "database failover",
            "hosted provider cleanup",
        ],
    }
