"""Reject incomplete or cross-session fault evidence."""

import json

import pytest

from plan28_faults import fault_receipt
from test_plan28_campaign import write_fault_fixture


@pytest.mark.parametrize("mutation", [None, "skip", "epoch", "usage", "replacement", "cleanup", "duplicate", "worker_epoch"])
def test_fault_receipt_requires_recovery_and_exact_settlement(tmp_path, mutation):
    write_fault_fixture(tmp_path)
    path = tmp_path / "worker-path-faults-link.json"
    row = json.loads(path.read_bytes())
    if mutation == "skip":
        log = tmp_path / "worker-path-faults.jsonl"
        log.write_text(log.read_text().replace('"pass"', '"skip"'))
    elif mutation == "epoch":
        row["gateway_epoch_after"] = row["gateway_epoch_before"]
    elif mutation == "usage":
        row["worker_loss_session"]["usage"]["ended_at"] = "wrong"
    elif mutation == "replacement":
        row["replacement_allocation_id"] = row["allocation_id"]
    elif mutation == "cleanup":
        row["lost_inner_cleanup"] = "confirmed"
    elif mutation == "duplicate":
        row["replacement_session"] = row["restart_recovery_session"]
    elif mutation == "worker_epoch":
        row["worker"]["replicas"][0]["agent_epoch"] += 1
    path.write_text(json.dumps(row))
    if mutation is None:
        result = fault_receipt(tmp_path, {})
        assert len(result["allocations"]) == 4
        assert "hosted provider cleanup" in result["remaining"]
    else:
        with pytest.raises(ValueError):
            fault_receipt(tmp_path, {})
