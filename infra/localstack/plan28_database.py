"""Bounded local synchronous PostgreSQL promotion and serving-path evidence."""

import hashlib
import json
from datetime import datetime

from plan28_load import go_terminal_actions


def wal_lsn(value):
    """Order PostgreSQL WAL locations independently of lexical representation."""
    high, low = value.split("/")
    return (int(high, 16) << 32) + int(low, 16)


def database_receipt(run, hashes):
    """Require a real standby promotion, surviving ownership and confirmed release."""
    raw_log = (run / "database-failover.jsonl").read_bytes()
    hashes["database-failover.jsonl"] = hashlib.sha256(raw_log).hexdigest()
    names = ["TestPgDockerDatabaseFailover" + s for s in ("", "/dial", "/link")]
    if any(actions != ["pass"] for actions in go_terminal_actions(raw_log, names).values()):
        raise ValueError("Database failover requires both unskipped Docker arms")
    resource_bytes = (run / "database-resources.jsonl").read_bytes()
    hashes["database-resources.jsonl"] = hashlib.sha256(resource_bytes).hexdigest()
    records = [json.loads(line) for line in resource_bytes.splitlines()]
    pids = {r["pid"] for r in records if r["pid"]}
    if len(pids) != 4 or any(type(p) is not int or p < 1 for p in pids):
        raise ValueError("Database failover lacks four owned postmaster processes")
    arms, allocations, sessions = {}, set(), set()
    for mode in ("dial", "link"):
        name = "database-failover-" + mode + ".json"
        raw = (run / name).read_bytes()
        hashes[name] = hashlib.sha256(raw).hexdigest()
        row = json.loads(raw)
        try:
            before, standby, after = (
                row[k] for k in ("primary_before", "standby_before", "primary_after")
            )
            requested, available = (
                datetime.fromisoformat(row[k]) for k in ("requested_at", "available_at")
            )
            if (
                row["mode"] != mode
                or not before["system_id"]
                or len({s["system_id"] for s in (before, standby, after)}) != 1
                or before["in_recovery"] is not False
                or standby["in_recovery"] is not True
                or after["in_recovery"] is not False
                or before["timeline"] < 1
                or before["timeline"] != standby["timeline"]
                or after["timeline"] <= before["timeline"]
                or before["port"] == standby["port"]
                or after["port"] != standby["port"]
                or before["pid"] == standby["pid"]
                or after["pid"] != standby["pid"]
                or before["pid"] not in pids
                or standby["pid"] not in pids
                or not datetime.fromisoformat(before["observed_at"]) < requested
                or not datetime.fromisoformat(standby["observed_at"]) < requested
                or not requested <= datetime.fromisoformat(after["observed_at"]) <= available
                or not 0 < (available - requested).total_seconds() < 5
                or row["synchronous_commit"] != "remote_apply"
                or row["sync_state"] != "sync"
                or wal_lsn(row["standby_replay_lsn"]) < wal_lsn(row["barrier_lsn"])
                or row["marker"] != "committed-before-failover"
                or row["during_admission_status"] == 101
                or row["during_admission_status"]
                not in (0, 400, 401, 403, 409, 429, 500, 502, 503, 504)
                or not row["endpoint"]
                or row["settlement_rechecks"] != 3
            ):
                raise ValueError(
                    "Database evidence lacks physical promotion or bounded authority recovery"
                )
            pids.remove(before["pid"])
            pids.remove(standby["pid"])
            allocation = row["allocation_id"]
            if not allocation or allocation in allocations:
                raise ValueError("Database failover repeats an allocation")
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
                    raise ValueError("Database failover lacks release pins")
            worker = row["worker"]
            replicas = [r for r in worker["replicas"] if r["replica_id"] == row["replica_id"]]
            if (
                worker["allocation_id"] != allocation
                or worker["revision"] != row["revision_id"]
                or worker["agent_epoch"] < 1
                or worker["artifact_verified_epoch"] != worker["agent_epoch"]
                or row["generation"] != 1
                or len(replicas) != 1
                or replicas[0]["agent_epoch"] != worker["agent_epoch"]
                or replicas[0]["generation"] != 1
                or replicas[0]["gateway_path_healthy"] is not True
            ):
                raise ValueError("Database failover lost its serving worker lineage")
            live = row["live_before"]
            if (
                live != row["live_after"]
                or live["usage_rows"] != 0
                or row["epochs_before"] != row["epochs_after"]
                or not row["epochs_before"]
                or any(type(v) is not int or v < 1 for v in row["epochs_before"].values())
                or live["session"]["state"] != "connected"
                or live["session"]["ended_at"] is not None
                or live["replica"]["replica_id"] != row["replica_id"]
                or live["replica"]["generation"] != 1
                or live["replica"]["held"] != 1
                or live["replica"]["state"] != "ready"
                or live["allocation"]["state"] != "running"
                or live["allocation"]["allocation_id"] != allocation
            ):
                raise ValueError("Short database failover changed its live ownership")
            for key in ("session", "new_session"):
                session, usage = row[key]["session"], row[key]["usage"]
                sid = session["session_id"]
                if (
                    not sid
                    or sid in sessions
                    or session["state"] != "ended"
                    or session["allocation_id"] != allocation
                    or session["replica_id"] != row["replica_id"]
                    or session["org_revision_id"] != row["revision_id"]
                    or session["generation"] != 1
                    or session["tenant_id"] != row["organization"]
                    or session["app"] != row["app"]
                    or not session["started_at"]
                    or not session["ended_at"]
                    or session["gateway_epoch"] != live["session"]["gateway_epoch"]
                    or session["end_reason"] != "closed"
                    or usage["reason"] != "closed"
                    or any(
                        session[k] != usage[k]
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
                    raise ValueError("Database failover lacks exact settled usage")
                if key == "session" and any(
                    session[k] != live["session"][k]
                    for k in (
                        "session_id",
                        "started_at",
                        "allocation_id",
                        "replica_id",
                        "generation",
                        "gateway_epoch",
                        "org_revision_id",
                    )
                ):
                    raise ValueError("Database failover changed the original session")
                sessions.add(sid)
            release = row["release"]
            if (
                release["allocation_id"] != allocation
                or release["state"] != "terminated"
                or release["inner_cleanup"] != "confirmed"
                or release["release_reason"] != "operator"
                or release["controller_id"] != "dbfail-controller-" + mode
                or release["controller_epoch"] != row["epochs_after"][release["controller_id"]]
            ):
                raise ValueError("Database failover lacks current-owner confirmed release")
            allocations.add(allocation)
            arms[mode] = row
        except (KeyError, TypeError, AttributeError) as error:
            raise ValueError("Malformed local database failover receipt") from error
    if any(arms["dial"][k] != arms["link"][k] for k in ("artifact_id", "image", "spec_sha256")):
        raise ValueError("Database modes changed their release inputs")
    return {
        "scope": "Local synchronous standby promotion with connection resets and short outage",
        "allocations": sorted(allocations),
        "by_mode": arms,
        "remaining": [
            "hosted RDS primary-transition receipt",
            "DNS propagation",
            "long-outage lease fencing",
            "Linux TCP blackhole",
        ],
    }
