"""Reject incomplete or cross-session fault evidence."""

import json

import pytest
from plan28_faults import fault_receipt
from test_plan28_campaign import write_fault_fixture


@pytest.mark.parametrize(
    "mutation",
    [
        None,
        "skip",
        "epoch",
        "usage",
        "replacement",
        "cleanup",
        "duplicate",
        "worker_epoch",
        "crash_reason",
        "crash_epoch",
        "crash_pid",
        "crash_settled",
        "crash_usage",
        "recycle",
        "billing",
        "recycled_epoch",
        "controller_epoch",
        "controller_pid",
        "controller_release",
        "controller_fence",
        "controller_usage",
        "controller_changed",
        "controller_binding",
        "controller_creates",
    ],
)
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
    elif mutation == "crash_reason":
        row["crash_session"]["session"]["end_reason"] = "gateway_shutdown"
        row["crash_session"]["usage"]["reason"] = "gateway_shutdown"
    elif mutation == "crash_epoch":
        row["crash_epoch_after"] = row["crash_epoch_before"]
    elif mutation == "crash_pid":
        row["crash_pid"] = 123
    elif mutation == "crash_settled":
        row["crash_state_before_rejoin"] = "ended"
    elif mutation == "crash_usage":
        row["crash_session"]["usage"]["ended_at"] = "wrong"
    elif mutation == "recycle":
        row["recycled_generation"] = row["generation"]
    elif mutation == "billing":
        row["crash_last_renewed_at"] = "2026-11-30T00:00:00Z"
    elif mutation == "recycled_epoch":
        row["recycled_worker"]["agent_epoch"] += 1
    elif mutation == "controller_epoch":
        row["controller_restart"]["epoch_after"] = 2
    elif mutation == "controller_pid":
        row["controller_restart"]["pid"] = 125
    elif mutation == "controller_release":
        row["controller_restart"]["release"]["controller_epoch"] = 2
    elif mutation == "controller_fence":
        row["controller_restart"]["stale_release_fenced"] = False
    elif mutation == "controller_usage":
        for key in ("before", "after_kill", "after"):
            row["controller_restart"][key]["usage_rows"] = 1
    elif mutation == "controller_changed":
        row["controller_restart"]["after"]["replica"]["generation"] += 1
    elif mutation == "controller_binding":
        for key in ("before", "after_kill", "after"):
            row["controller_restart"][key]["session"]["session_id"] = "wrong"
    elif mutation == "controller_creates":
        row["controller_restart"]["provider_creates"] = 2
    path.write_text(json.dumps(row))
    if mutation is None:
        result = fault_receipt(tmp_path, {})
        assert len(result["allocations"]) == 4
        assert "hosted provider cleanup" in result["remaining"]
    else:
        with pytest.raises(ValueError):
            fault_receipt(tmp_path, {})
