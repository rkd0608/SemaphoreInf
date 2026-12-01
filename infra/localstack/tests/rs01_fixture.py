"""Synthetic receipts for RS-01 refusal tests; these are not runtime evidence."""

import hashlib
import json
from datetime import UTC, datetime, timedelta


def write_rs01_fixture(run):
    """Write two complete local receipt shapes for adversarial validation checks."""
    (run / "load-resources.jsonl").write_text("\n".join(json.dumps({"pid": p}) for p in (127, 128)))
    (run / "worker-kill-load.jsonl").write_text(
        "\n".join(
            json.dumps({"Test": "TestPgDockerWorkerKillLoad" + suffix, "Action": "pass"})
            for suffix in ("", "/dial", "/link")
        )
    )
    origin = datetime(2026, 12, 1, tzinfo=UTC)

    def stamp(seconds):
        return (origin + timedelta(seconds=seconds)).isoformat()

    for mode in ("dial", "link"):
        row = {
            "mode": mode,
            "app": "echo",
            "organization": "org1",
            "app_id": "app1",
            "revision_id": "rev1",
            "artifact_id": "weights1",
            "image": "fixture-image",
            "spec_sha256": "spec1",
            "requested_at": stamp(10),
            "kill_acknowledged_at": stamp(10.1),
            "live_victim": 2,
            "live_survivor": 2,
            "settlement_rechecks": 3,
            "lost_state": "terminated",
            "lost_inner_cleanup": "unobserved",
            "orphan_containers_removed": 2,
            "receipts": [],
            "workers": {},
        }
        for role in ("victim", "survivor", "replacement"):
            allocation, replica = f"rs01-{role}-{mode}", f"rs01-replica-{role}-{mode}"
            row[role], row[role + "_replica"], row[role + "_generation"] = allocation, replica, 1
            row["workers"][allocation] = {
                "allocation_id": allocation,
                "revision": "rev1",
                "agent_epoch": 1,
                "artifact_verified_epoch": 1,
                "replicas": [
                    {
                        "replica_id": replica,
                        "agent_epoch": 1,
                        "generation": 1,
                        "gateway_path_healthy": True,
                    }
                ],
            }
        workload = {
            "app": "echo",
            "org": "org1",
            "sessions": 40,
            "concurrency": 4,
            "session_seconds": 6,
            "dial_timeout_s": 180,
            "min_warm": 2,
        }
        raw = json.dumps(workload).encode()
        report = {
            "workload_sha256": hashlib.sha256(raw).hexdigest(),
            "usage": {"clean": True, "matched": 40},
            "generator": {"skipped_arrivals": 0, "send_samples": 4000, "generator_bound": False},
            "summary": {"Total": 40, "OK": 38},
            "sessions": [],
        }
        for index in range(40):
            role = "victim" if index < 2 else "survivor" if index < 20 else "replacement"
            failed = index < 2
            requested = 6 if index < 4 else 14 + index
            ended = 10.2 if failed else requested + 6
            sid = f"{mode}-rs01-{index}"
            client = {
                "index": index,
                "session_id": sid,
                "requested_at": stamp(requested),
                "ended_at": stamp(ended),
                "received": 4,
                "outcome": "disconnected" if failed else "ok",
            }
            if failed:
                client.update(close_status=1014, reason="connection_lost")
            report["sessions"].append(client)
            session = {
                "session_id": sid,
                "state": "ended",
                "allocation_id": row[role],
                "replica_id": row[role + "_replica"],
                "generation": 1,
                "gateway_epoch": 1,
                "org_revision_id": "rev1",
                "tenant_id": "org1",
                "app": "echo",
                "started_at": stamp(requested + 0.01),
                "ended_at": stamp(ended),
                "end_reason": "upstream_disconnected" if failed else "closed",
            }
            usage = {
                key: session[key]
                for key in (
                    "session_id",
                    "replica_id",
                    "started_at",
                    "ended_at",
                    "tenant_id",
                    "app",
                )
            }
            usage["reason"] = session["end_reason"]
            row["receipts"].append({"session": session, "usage": usage})
        row["confirmed_releases"] = [
            {
                "allocation_id": row[role],
                "state": "terminated",
                "inner_cleanup": "confirmed",
                "release_reason": "operator",
                "controller_id": "rs01-controller-" + mode,
                "controller_epoch": 1,
            }
            for role in ("survivor", "replacement")
        ]
        prefix = "worker-kill-load-" + mode
        (run / (prefix + "-workload.json")).write_bytes(raw)
        (run / (prefix + "-report.json")).write_text(json.dumps(report))
        (run / (prefix + ".json")).write_text(json.dumps(row))
