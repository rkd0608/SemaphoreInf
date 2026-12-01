"""Bounded local gateway restart and worker-loss evidence; no hosted qualification."""

import hashlib
import json
import math

from plan28_load import go_terminal_actions


def fault_receipt(run, hashes):
    log = (run / "worker-path-faults.jsonl").read_bytes()
    hashes["worker-path-faults.jsonl"] = hashlib.sha256(log).hexdigest()
    names = ["TestPgDockerWorkerPathFaults" + suffix for suffix in ("", "/dial", "/link")]
    if any(actions != ["pass"] for actions in go_terminal_actions(log, names).values()):
        raise ValueError("Worker faults require both unskipped Docker transport arms")
    arms, allocations, sessions = {}, set(), set()
    for mode in ("dial", "link"):
        name = f"worker-path-faults-{mode}.json"
        raw = (run / name).read_bytes()
        hashes[name] = hashlib.sha256(raw).hexdigest()
        row = json.loads(raw)
        try:
            if (row["mode"] != mode or row["gateway_epoch_after"] <= row["gateway_epoch_before"]
                    or row["gateway_epoch_before"] < 1 or row["settlement_rechecks"] != 3
                    or row["lost_inner_cleanup"] != "unobserved"
                    or type(row["orphan_containers_removed"]) is not int
                    or row["orphan_containers_removed"] < 1):
                raise ValueError("Worker faults lack restart, lost cleanup or settlement evidence")
            for metric in ("restart_recovery_s", "worker_loss_recovery_s"):
                if type(row[metric]) not in (int, float) or not math.isfinite(row[metric]) or row[metric] <= 0:
                    raise ValueError("Worker faults lack positive recovery timing")
            for key in ("organization", "app", "app_id", "revision_id", "artifact_id", "image", "spec_sha256"):
                if not row[key]:
                    raise ValueError("Worker faults lack release pins")
            for prefix in ("", "replacement_"):
                allocation = row[prefix + "allocation_id"]
                worker = row[prefix + "worker"]
                if (not allocation or allocation in allocations
                        or worker["allocation_id"] != allocation
                        or worker["revision"] != row["revision_id"]
                        or worker["agent_epoch"] < 1
                        or worker["artifact_verified_epoch"] != worker["agent_epoch"]
                        or row[prefix + "generation"] != 1 or not row[prefix + "replica_id"]):
                    raise ValueError("Worker faults lost exact worker/release lineage")
                replicas = [r for r in worker["replicas"] if r["replica_id"] == row[prefix + "replica_id"]]
                if (len(replicas) != 1 or replicas[0]["agent_epoch"] != worker["agent_epoch"]
                        or replicas[0]["generation"] != row[prefix + "generation"]
                        or replicas[0]["gateway_path_healthy"] is not True):
                    raise ValueError("Worker faults lack an epoch-bound serving replica")
                allocations.add(allocation)
            for key, prefix, epoch, reasons in (
                ("restart_session", "", row["gateway_epoch_before"], {"gateway_shutdown"}),
                ("restart_recovery_session", "", row["gateway_epoch_after"], {"closed"}),
                ("worker_loss_session", "", row["gateway_epoch_after"], {"upstream_disconnected", "replica_lost"}),
                ("replacement_session", "replacement_", row["gateway_epoch_after"], {"closed"}),
            ):
                session, usage = row[key]["session"], row[key]["usage"]
                sid = session["session_id"]
                if (not sid or sid in sessions or session["state"] != "ended"
                        or session["allocation_id"] != row[prefix + "allocation_id"]
                        or session["replica_id"] != row[prefix + "replica_id"]
                        or session["generation"] != row[prefix + "generation"]
                        or session["org_revision_id"] != row["revision_id"]
                        or session["gateway_epoch"] != epoch
                        or session["end_reason"] not in reasons
                        or not session["started_at"] or not session["ended_at"]
                        or usage["reason"] != session["end_reason"]
                        or any(usage[k] != session[k] for k in ("session_id", "replica_id", "started_at", "ended_at", "tenant_id", "app"))
                        or session["tenant_id"] != row["organization"]
                        or session["app"] != row["app"]):
                    raise ValueError("Worker faults lack exact session/usage lifetime and placement")
                sessions.add(sid)
            arms[mode] = row
        except (KeyError, TypeError) as error:
            raise ValueError("Malformed worker fault evidence") from error
    if any(arms["dial"][key] != arms["link"][key] for key in ("artifact_id", "image", "spec_sha256")):
        raise ValueError("Worker fault modes changed their release inputs")
    return {"scope": "Local orderly gateway restart, worker SIGKILL and fixture-owned outer cleanup; fresh sessions only",
            "allocations": sorted(allocations), "by_mode": arms,
            "remaining": ["abrupt gateway process loss", "controller restart", "corrected RS-01 load cohort", "database failover", "hosted provider cleanup"]}
