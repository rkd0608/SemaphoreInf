"""Reject restarts disguised as failover and losses of durable serving authority."""

import json

import pytest
from database_fixture import write_database_fixture
from plan28_database import database_receipt


@pytest.mark.parametrize(
    "mutation",
    [
        None,
        "same_primary",
        "unrelated_cluster",
        "no_standby",
        "no_timeline",
        "async",
        "lag",
        "admitted",
        "long",
        "ownership",
        "epoch",
        "usage",
        "release",
        "process",
        "skip",
    ],
)
def test_local_failover_requires_physical_promotion_and_exact_ownership(tmp_path, mutation):
    write_database_fixture(tmp_path)
    path = tmp_path / "database-failover-link.json"
    row = json.loads(path.read_bytes())
    if mutation == "same_primary":
        row["primary_after"] = row["primary_before"]
    elif mutation == "unrelated_cluster":
        row["primary_after"]["system_id"] = "unrelated"
    elif mutation == "no_standby":
        row["standby_before"]["in_recovery"] = False
    elif mutation == "no_timeline":
        row["primary_after"]["timeline"] = 1
    elif mutation == "async":
        row["synchronous_commit"] = "on"
    elif mutation == "lag":
        row["standby_replay_lsn"] = "0/FF"
    elif mutation == "admitted":
        row["during_admission_status"] = 101
    elif mutation == "long":
        row["available_at"] = "2026-12-01T00:00:20Z"
    elif mutation == "ownership":
        row["live_after"]["session"]["generation"] = 2
    elif mutation == "epoch":
        row["epochs_after"]["worker"] = 2
    elif mutation == "usage":
        row["new_session"]["usage"]["ended_at"] = "wrong"
    elif mutation == "release":
        row["release"]["controller_epoch"] = 2
    elif mutation == "process":
        row["primary_after"]["pid"] = 999
    elif mutation == "skip":
        log = tmp_path / "database-failover.jsonl"
        log.write_text(log.read_text().replace('"pass"', '"skip"'))
    path.write_text(json.dumps(row))
    if mutation is None:
        result = database_receipt(tmp_path, {})
        assert len(result["allocations"]) == 2
        assert "hosted RDS primary-transition receipt" in result["remaining"]
    else:
        with pytest.raises(ValueError):
            database_receipt(tmp_path, {})
