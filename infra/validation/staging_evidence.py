"""Join the two W0 client observations to settled usage and worker start costs."""

import math
from datetime import datetime, timedelta
from decimal import Decimal

CLIENT_TIMING = {
    "websocket": ("websocket_peer_rtt_ms", "matched_echo_ms"),
    "webrtc": ("ice_pair_rtt_ms", "presented_frame_interval_mean_ms"),
}

WORKER_PHASES = ("startup", "warm_idle", "serving", "recycle", "teardown", "unresolved")


def duration(value) -> timedelta:
    """Resolve a finite, nonnegative directory duration."""
    if type(value) not in (float, int) or not math.isfinite(value) or value < 0:
        raise ValueError("invalid worker phase duration")
    return timedelta(seconds=value)


def instant(value) -> datetime:
    """Resolve an absolute directory timestamp without accepting a local clock."""
    at = datetime.fromisoformat(value)
    if at.utcoffset() is None:
        raise ValueError("worker phase timestamp has no time zone")
    return at


def worker_intervals(worker: dict, terminal: dict, row: dict) -> list[dict]:
    """Partition one sequenced W0 worker with one settled session and recycle."""
    if (
        any(
            terminal[key] != worker[key]
            for key in ("allocation_id", "organization", "app", "revision")
        )
        or terminal["allocation_state"] not in ("terminated", "absent")
        or not terminal.get("terminal_at")
    ):
        raise ValueError("worker allocation has no matching confirmed terminal boundary")
    launch = worker["launch"]
    intent = instant(launch["started_at"])
    ready = intent + duration(launch["admittable_seconds"])
    served = instant(row["started_at"])
    ended = instant(row["ended_at"])
    if ended <= served:
        raise ValueError("settled session has no positive serving interval")
    replica = next(r for r in worker["replicas"] if r["replica_id"] == row["replica_id"])
    starts = replica.get("starts", [])
    cold_idle = [
        step["idle_seconds"]
        for step in starts
        if step["kind"] == "cold_start"
        and step["outcome"] == "admittable"
        and step.get("idle_seconds") is not None
        and instant(step["started_at"]) + duration(step["admittable_seconds"]) == ready
    ]
    held = ready + duration(cold_idle[0]) if len(cold_idle) == 1 else ready
    recycles = [
        step
        for step in starts
        if step["kind"] == "recycle"
        and step["generation"] == replica["generation"]
        and step["outcome"] == "admittable"
    ]
    if len(recycles) != 1:
        raise ValueError("worker has no unique completed recycle for its recorded generation")
    recycle = instant(recycles[0]["started_at"])
    recycled = recycle + duration(recycles[0]["admittable_seconds"])
    stopped = instant(terminal["terminal_at"])
    terminating = terminal.get("terminating_at")
    boundaries = [
        ("startup", intent, ready),
        ("warm_idle", ready, held),
        ("unresolved", held, served),
        ("serving", served, ended),
        ("unresolved", ended, recycle),  # The replica may be draining before recycle starts.
        ("recycle", recycle, recycled),
    ]
    if terminating:
        teardown = instant(terminating)
        boundaries.extend([("unresolved", recycled, teardown), ("teardown", teardown, stopped)])
    else:
        boundaries.append(("unresolved", recycled, stopped))
    if any(end < start for _, start, end in boundaries):
        raise ValueError("worker phase boundaries are out of order")
    return [
        {
            "phase": phase,
            "started_at": start.isoformat(),
            "ended_at": end.isoformat(),
            "seconds": (end - start).total_seconds(),
        }
        for phase, start, end in boundaries
        if end > start
    ]


def price_worker_intervals(intervals: dict, hourly_micros: int, minutes: float) -> dict:
    """Estimate the directory-observed time once per worker; record coverage."""
    totals = dict.fromkeys(WORKER_PHASES, Decimal(0))
    for worker in intervals.values():
        for phase in worker:
            seconds = Decimal(str(phase["seconds"]))
            totals[phase["phase"]] += seconds
            phase["estimated_cost_micros"] = float(seconds * hourly_micros / 3600)
    seconds = sum(totals.values())
    estimated = seconds * hourly_micros / 3600
    return {
        "basis": "estimate_from_directory_intent_to_confirmed_terminal_at_frozen_hourly_price",
        "scope": "sequenced_W0_worker_compute_only",
        "seconds_by_phase": {phase: float(total) for phase, total in totals.items()},
        "estimated_worker_cost_micros": float(estimated),
        "estimated_worker_cost_micros_per_successful_minute": float(
            estimated / Decimal(str(minutes))
        ),
        "observed_warm_idle_fraction_lower_bound": float(totals["warm_idle"] / seconds),
        "allocation_intervals": intervals,
    }


def join_w0_observations(
    reports: dict,
    usage: dict,
    workers: list[dict],
    *,
    organization: str,
    run_hourly_cost_micros: int,
    terminal_workers: dict,
) -> dict:
    """Build a bounded per-run record from CLI and operator exports.

    Use dedicated W0 reports, organization, and settlement window. Worker
    estimates distinguish in-worker lifecycle phases and retain startup substages.
    Other infrastructure, reservations and invoice reconciliation use separate evidence.
    """
    if set(reports) != {"websocket", "webrtc"} or run_hourly_cost_micros <= 0:
        raise ValueError("W0 needs both client reports and a positive frozen worker price")
    rows = usage["sessions"]
    by_session = {row["session_id"]: row for row in rows}
    if len(rows) != len(by_session) or usage.get("unconnected"):
        raise ValueError("W0 usage contains duplicate or unconnected sessions")

    by_replica = {}
    for worker in workers:
        if worker["organization"] != organization:
            raise ValueError("worker status belongs to a different organization")
        for replica in worker["replicas"]:
            identifier = replica["replica_id"]
            if identifier in by_replica:
                raise ValueError("replica belongs to more than one worker status")
            by_replica[identifier] = worker

    sessions, allocations, intervals, used = [], {}, {}, set()
    for transport, report in reports.items():
        if (
            len(report["sessions"]) != 1
            or not report["usage"]["clean"]
            or report["generator"]["generator_bound"]
        ):
            raise ValueError(f"{transport} client or usage evidence is invalid")
        attempt = report["sessions"][0]
        session = attempt.get("session_id")
        if attempt["outcome"] != "ok" or not session or session in used:
            raise ValueError(f"{transport} did not produce one distinct successful session")
        if transport == "webrtc" and attempt.get("decoded_color_changes", 0) < 1:
            raise ValueError("WebRTC did not decode a changed frame")
        if transport == "webrtc" and (
            attempt.get("ice_local_candidate_type") not in {"relay", "prflx"}
            or attempt.get("ice_relay_protocol") not in {"udp", "tcp", "tls"}
        ):
            raise ValueError("WebRTC did not report a selected relay candidate")
        row = by_session.get(session)
        if not row or row["org_id"] != organization or row["session_minutes"] <= 0:
            raise ValueError(f"{transport} session has no matching settled usage")
        worker = by_replica.get(row["replica_id"])
        if not worker or worker["app"] != row["app"] or worker["revision"] != row["revision_id"]:
            raise ValueError(f"{transport} usage cannot be joined to its worker and revision")
        timing = {}
        for field in CLIENT_TIMING[transport]:
            sample = attempt.get("timing", {}).get(field)
            if sample is None:
                continue
            if type(sample) not in (float, int) or not math.isfinite(sample) or sample < 0:
                raise ValueError(f"{transport} client timing is invalid")
            timing[field] = sample
        allocation = worker["allocation_id"]
        used.add(session)
        if allocation in intervals or allocation not in terminal_workers:
            raise ValueError("W0 needs one terminal worker allocation per successful session")
        intervals[allocation] = worker_intervals(worker, terminal_workers[allocation], row)

        if allocation not in allocations:
            launch = worker.get("launch") or {}
            if launch.get("admittable_seconds") is None:
                raise ValueError("worker launch chain did not reach admittable")
            phases = []
            for entry in launch.get("milestones", []):
                seconds = Decimal(str(entry["step_seconds"]))
                if not seconds.is_finite() or seconds < 0:
                    raise ValueError("worker launch phase has invalid duration")
                micros = seconds * run_hourly_cost_micros / Decimal(3600)
                phases.append(
                    {
                        "phase": entry["name"],
                        "seconds": float(seconds),
                        "estimated_cost_micros": float(micros),
                    }
                )
            if not phases:
                raise ValueError("worker launch chain has no measurable phases")
            allocations[allocation] = phases
        sessions.append(
            {
                "transport": transport,
                "session_id": session,
                "app": row["app"],
                "revision_id": row["revision_id"],
                "replica_id": row["replica_id"],
                "allocation_id": allocation,
                "settled_minutes": row["session_minutes"],
                "end_reason": row["end_reason"],
                "first_useful_ms": attempt["first_useful_ms"],
                "max_receive_gap_ms": attempt["max_gap_ms"],
                "workload_sha256": report["workload_sha256"],
                **({"client_timing": timing} if timing else {}),
                **(
                    {
                        "ice_local_candidate_type": attempt["ice_local_candidate_type"],
                        "ice_relay_protocol": attempt.get("ice_relay_protocol"),
                        "decoded_colors": attempt.get("decoded_colors", []),
                    }
                    if transport == "webrtc"
                    else {}
                ),
            }
        )
    if used != by_session.keys():
        raise ValueError("W0 usage includes sessions outside the two workloads")
    return {
        "schema_version": 1,
        "organization": organization,
        "sessions": sessions,
        "worker_startup_cost_basis": "estimated_from_frozen_hourly_price_and_launch_milestones",
        "worker_hourly_cost_micros": run_hourly_cost_micros,
        "allocation_startup_phases": allocations,
        "worker_phase_cost": price_worker_intervals(
            intervals, run_hourly_cost_micros, sum(row["settled_minutes"] for row in sessions)
        ),
    }
