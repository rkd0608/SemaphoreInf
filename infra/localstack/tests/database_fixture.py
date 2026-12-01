"""Synthetic local promotion receipts for refusal tests, never runtime evidence."""

import copy
import json


def write_database_fixture(run):
    """Write two complete short-failover receipt shapes and their process records."""
    records = []
    (run / "database-failover.jsonl").write_text(
        "\n".join(
            json.dumps({"Test": "TestPgDockerDatabaseFailover" + suffix, "Action": "pass"})
            for suffix in ("", "/dial", "/link")
        )
    )
    for index, mode in enumerate(("dial", "link")):
        allocation, replica = "dbfail-" + mode, "dbfail-replica-" + mode
        system = "system-" + mode
        first = {
            "system_id": system,
            "in_recovery": False,
            "timeline": 1,
            "port": 5000 + index * 2,
            "pid": 200 + index * 2,
            "observed_at": "2026-12-01T00:00:00Z",
        }
        standby = {**first, "in_recovery": True, "port": first["port"] + 1, "pid": first["pid"] + 1}
        after = {
            **standby,
            "in_recovery": False,
            "timeline": 2,
            "observed_at": "2026-12-01T00:00:11Z",
        }
        worker = {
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

        def receipt(suffix, started, ended, *, mode=mode, allocation=allocation, replica=replica):
            session = {
                "session_id": mode + suffix,
                "state": "ended",
                "allocation_id": allocation,
                "replica_id": replica,
                "generation": 1,
                "org_revision_id": "rev1",
                "tenant_id": "org1",
                "app": "echo",
                "gateway_epoch": 1,
                "started_at": started,
                "ended_at": ended,
                "end_reason": "closed",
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
            return {"session": session, "usage": {**usage, "reason": "closed"}}

        current = receipt("original", "2026-12-01T00:00:05Z", "2026-12-01T00:00:13Z")
        next_session = receipt("new", "2026-12-01T00:00:14Z", "2026-12-01T00:00:20Z")
        live = {
            "session": {**current["session"], "state": "connected", "ended_at": None},
            "replica": {
                "replica_id": replica,
                "generation": 1,
                "agent_epoch": 1,
                "held": 1,
                "state": "ready",
            },
            "allocation": {
                "allocation_id": allocation,
                "state": "running",
                "provider_ref": "local-ref",
            },
            "usage_rows": 0,
        }
        row = {
            "mode": mode,
            "organization": "org1",
            "app": "echo",
            "app_id": "app1",
            "revision_id": "rev1",
            "artifact_id": "weights1",
            "image": "fixture-image",
            "spec_sha256": "spec1",
            "allocation_id": allocation,
            "replica_id": replica,
            "generation": 1,
            "worker": worker,
            "primary_before": first,
            "standby_before": standby,
            "primary_after": after,
            "requested_at": "2026-12-01T00:00:10Z",
            "available_at": "2026-12-01T00:00:12Z",
            "synchronous_commit": "remote_apply",
            "sync_state": "sync",
            "barrier_lsn": "0/100",
            "standby_replay_lsn": "0/110",
            "marker": "committed-before-failover",
            "during_admission_status": 503,
            "endpoint": "127.0.0.1:9999",
            "settlement_rechecks": 3,
            "live_before": live,
            "live_after": copy.deepcopy(live),
            "epochs_before": {"dbfail-controller-" + mode: 1, "worker": 1, "gateway": 1},
            "epochs_after": {"dbfail-controller-" + mode: 1, "worker": 1, "gateway": 1},
            "session": current,
            "new_session": next_session,
            "release": {
                "allocation_id": allocation,
                "state": "terminated",
                "inner_cleanup": "confirmed",
                "release_reason": "operator",
                "controller_id": "dbfail-controller-" + mode,
                "controller_epoch": 1,
            },
        }
        (run / f"database-failover-{mode}.json").write_text(json.dumps(row))
        for role, snapshot in (("primary", first), ("standby", standby)):
            data = run / f"database-failover-{mode}" / role
            records.extend(
                [{"data_dir": str(data), "pid": 0}, {"data_dir": str(data), "pid": snapshot["pid"]}]
            )
    (run / "database-resources.jsonl").write_text("\n".join(json.dumps(row) for row in records))
