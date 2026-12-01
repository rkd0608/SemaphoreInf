"""Refuse post-stop/survivor losses, implicit closes and incorrect load receipts."""

import json

import pytest
from plan28_rs01 import rs01_receipt
from rs01_fixture import write_rs01_fixture


@pytest.mark.parametrize(
    "mutation",
    [
        None,
        "survivor_loss",
        "post_stop",
        "overbill",
        "unsettled",
        "implicit_close",
        "duplicate",
        "generation",
        "release",
        "cleanup",
        "workload",
        "skip",
        "short",
    ],
)
def test_rs01_requires_actual_load_and_corrected_fault_verdict(tmp_path, mutation):
    write_rs01_fixture(tmp_path)
    path = tmp_path / "worker-kill-load-link.json"
    row = json.loads(path.read_bytes())
    report_path = tmp_path / "worker-kill-load-link-report.json"
    report = json.loads(report_path.read_bytes())
    if mutation == "survivor_loss":
        for key in ("session", "usage"):
            row["receipts"][0][key]["replica_id"] = row["survivor_replica"]
        row["receipts"][0]["session"]["allocation_id"] = row["survivor"]
    elif mutation == "post_stop":
        report["sessions"][1]["requested_at"] = "2026-12-01T00:00:11+00:00"
    elif mutation == "overbill":
        for key in ("session", "usage"):
            row["receipts"][0][key]["ended_at"] = "2026-12-01T00:00:20+00:00"
    elif mutation == "unsettled":
        row["receipts"][0]["session"]["state"] = "connected"
    elif mutation == "implicit_close":
        report["sessions"][0]["close_status"] = -1
    elif mutation == "duplicate":
        report["sessions"][1] = report["sessions"][0]
    elif mutation == "generation":
        row["receipts"][0]["session"]["generation"] = 2
    elif mutation == "release":
        row["confirmed_releases"][0]["controller_epoch"] = 2
    elif mutation == "cleanup":
        row["lost_inner_cleanup"] = "confirmed"
    elif mutation == "workload":
        report["workload_sha256"] = "wrong"
    elif mutation == "skip":
        log = tmp_path / "worker-kill-load.jsonl"
        log.write_text(log.read_text().replace('"pass"', '"skip"'))
    elif mutation == "short":
        report["sessions"].pop()
    path.write_text(json.dumps(row))
    report_path.write_text(json.dumps(report))
    if mutation is None:
        result = rs01_receipt(tmp_path, {})
        assert len(result["allocations"]) == 6
        for arm in result["by_mode"].values():
            assert arm["judgement"]["in_flight_lost"] == 2
            assert arm["judgement"]["after"] == {"ok": 36}
    else:
        with pytest.raises(ValueError):
            rs01_receipt(tmp_path, {})
