"""Join the two W0 client observations to settled usage and worker start costs."""

import math
from decimal import Decimal

CLIENT_TIMING = {
    "websocket": ("websocket_peer_rtt_ms", "matched_echo_ms"),
    "webrtc": ("ice_pair_rtt_ms", "presented_frame_interval_mean_ms"),
}


def join_w0_observations(
    reports: dict,
    usage: dict,
    workers: list[dict],
    *,
    organization: str,
    run_hourly_cost_micros: int,
) -> dict:
    """Build a bounded per-run record from CLI and operator exports.

    Use dedicated W0 reports, organization, and settlement window. Worker
    costs here cover the startup intervals in the recorded launch chain.
    The run's other costs and invoice reconciliation use separate evidence.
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

    sessions, allocations, used = [], {}, set()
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
    }
