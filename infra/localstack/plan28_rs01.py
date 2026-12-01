"""Qualify bounded local worker-kill load using the accepted RS-01 judge."""

import hashlib
import json
from datetime import UTC, datetime

from plan28_faults import process_records
from plan28_load import go_terminal_actions
from workloads import fault_failures, judge_worker_kill, victim_stopped_at


def rs01_receipt(run, hashes):
    """Join actual compiled-client results, release lineage and exactly-once usage."""
    log = (run / "worker-kill-load.jsonl").read_bytes()
    hashes["worker-kill-load.jsonl"] = hashlib.sha256(log).hexdigest()
    names = ["TestPgDockerWorkerKillLoad" + suffix for suffix in ("", "/dial", "/link")]
    if any(actions != ["pass"] for actions in go_terminal_actions(log, names).values()):
        raise ValueError("RS-01 requires both unskipped compiled Docker load arms")
    process_records(run, hashes, "load")
    allocations, all_sessions, arms = set(), set(), {}
    for mode in ("dial", "link"):
        raw = {}
        for suffix in (".json", "-workload.json", "-report.json"):
            name = "worker-kill-load-" + mode + suffix
            raw[suffix] = (run / name).read_bytes()
            hashes[name] = hashlib.sha256(raw[suffix]).hexdigest()
        row, workload, report = (
            json.loads(raw[key]) for key in (".json", "-workload.json", "-report.json")
        )
        try:
            if (
                row["mode"] != mode
                or workload["app"] != row["app"]
                or workload["org"] != row["organization"]
                or workload["sessions"] != 40
                or workload["concurrency"] != 4
                or workload["session_seconds"] != 6
                or workload["dial_timeout_s"] != 180
                or workload["min_warm"] != 2
                or workload.get("profile")
                or workload.get("arrivals")
                or report["workload_sha256"] != hashlib.sha256(raw["-workload.json"]).hexdigest()
                or report["usage"]["clean"] is not True
                or report["usage"]["matched"] != 40
                or report["generator"]["skipped_arrivals"] != 0
                or report["generator"]["send_samples"] < 1
                or row["live_victim"] != 2
                or row["live_survivor"] != 2
                or row["settlement_rechecks"] != 3
                or row["lost_state"] != "terminated"
                or row["lost_inner_cleanup"] != "unobserved"
                or row["orphan_containers_removed"] < 1
            ):
                raise ValueError("RS-01 lacks its pinned workload, active workers or cleanup")
            for key in ("app_id", "revision_id", "artifact_id", "image", "spec_sha256"):
                if not row[key]:
                    raise ValueError("RS-01 lacks release identities")
            roles = {}
            for role in ("victim", "survivor", "replacement"):
                allocation = row[role]
                worker = row["workers"][allocation]
                replicas = [
                    r for r in worker["replicas"] if r["replica_id"] == row[role + "_replica"]
                ]
                if (
                    not allocation
                    or allocation in allocations
                    or allocation in roles
                    or worker["allocation_id"] != allocation
                    or worker["revision"] != row["revision_id"]
                    or worker["agent_epoch"] < 1
                    or worker["artifact_verified_epoch"] != worker["agent_epoch"]
                    or row[role + "_generation"] != 1
                    or len(replicas) != 1
                    or replicas[0]["agent_epoch"] != worker["agent_epoch"]
                    or replicas[0]["generation"] != 1
                    or replicas[0]["gateway_path_healthy"] is not True
                ):
                    raise ValueError("RS-01 lost its exact worker/release lineage")
                roles[allocation] = role
            sessions, receipts = report["sessions"], row["receipts"]
            if (
                len(sessions) != 40
                or len(receipts) != 40
                or len({s["index"] for s in sessions}) != 40
            ):
                raise ValueError("RS-01 must record every offered session exactly once")
            clients = {s["session_id"]: s for s in sessions}
            if len(clients) != 40 or any(not sid or sid in all_sessions for sid in clients):
                raise ValueError("RS-01 contains missing or duplicate session identities")
            seen = set()
            for receipt in receipts:
                session, usage = receipt["session"], receipt["usage"]
                sid = session["session_id"]
                client = clients[sid]
                role = roles[session["allocation_id"]]
                if (
                    sid in seen
                    or session["state"] != "ended"
                    or not session["started_at"]
                    or not session["ended_at"]
                    or session["org_revision_id"] != row["revision_id"]
                    or session["tenant_id"] != row["organization"]
                    or session["app"] != row["app"]
                    or session["replica_id"] != row[role + "_replica"]
                    or session["generation"] != 1
                    or session["gateway_epoch"] < 1
                    or client["received"] < 1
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
                ):
                    raise ValueError("RS-01 lacks exact session placement and usage settlement")
                if client["outcome"] == "ok":
                    if usage["reason"] != "closed":
                        raise ValueError("RS-01 successful session did not close cleanly")
                elif (
                    client["outcome"] != "disconnected"
                    or client.get("close_status") != 1014
                    or usage["reason"] not in ("upstream_disconnected", "replica_lost")
                ):
                    raise ValueError("RS-01 loss lacks the explicit upstream failure close")
                seen.add(sid)
            if seen != set(clients):
                raise ValueError("RS-01 session and receipt sets disagree")
            failures = fault_failures(sessions, {"sessions": [r["usage"] for r in receipts]})
            acknowledged = datetime.fromisoformat(row["kill_acknowledged_at"]).timestamp()
            if datetime.fromisoformat(row["requested_at"]).timestamp() > acknowledged:
                raise ValueError("RS-01 fault clock is reversed")
            stopped = victim_stopped_at(failures, {row["victim_replica"]}, acknowledged)
            verdict = judge_worker_kill(sessions, failures, {row["victim_replica"]}, stopped)
            if (
                verdict["in_flight_lost"] != 2
                or verdict["unexplained"]
                or set(verdict["after"]) != {"ok"}
                or verdict["after"]["ok"] < 1
            ):
                raise ValueError("RS-01 found unexplained or post-stop losses")
            releases = row["confirmed_releases"]
            if (
                len(releases) != 2
                or {r["allocation_id"] for r in releases} != {row["survivor"], row["replacement"]}
                or any(
                    r["state"] != "terminated"
                    or r["inner_cleanup"] != "confirmed"
                    or r["release_reason"] != "operator"
                    or r["controller_id"] != "rs01-controller-" + mode
                    or r["controller_epoch"] != 1
                    for r in releases
                )
            ):
                raise ValueError("RS-01 lacks current-owner confirmed releases")
            allocations.update(roles)
            all_sessions.update(clients)
            arms[mode] = {
                "receipt": row,
                "judgement": verdict,
                "victim_stopped_at": datetime.fromtimestamp(stopped, UTC).isoformat(),
                "generator": report["generator"],
                "summary": report["summary"],
            }
        except (KeyError, TypeError) as error:
            raise ValueError("Malformed RS-01 receipt") from error
    if any(
        arms["dial"]["receipt"][key] != arms["link"]["receipt"][key]
        for key in ("artifact_id", "image", "spec_sha256")
    ):
        raise ValueError("RS-01 modes changed release inputs")
    return {
        "scope": "Local compiled CLI RS-01 load with fixture-owned machine cleanup",
        "allocations": sorted(allocations),
        "by_mode": arms,
        "remaining": ["hosted RS-01 workload", "actual provider termination timing"],
    }
