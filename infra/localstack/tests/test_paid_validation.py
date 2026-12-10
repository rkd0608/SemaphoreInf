"""Paid preparation remains indexed without launching or silently qualifying missing cases."""

import json
import sys
from pathlib import Path

import pytest

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
from paid_validation import build_index, join_result
from staging_suite import M0_ROWS


def test_all_m0_rows_and_existing_delivery_dispatch_are_indexed():
    index = build_index()
    assert not index["launch_ready"] and not index["paid_run_started"]
    for name, workloads in M0_ROWS.items():
        assert index["groups"][name]["workloads"] == workloads
    delivery = index["groups"]["p28-cpu-product-load"]
    assert {"prepared-delivery", "public-prepared-delivery"} <= set(delivery["workloads"])
    assert index["groups"]["delivery-copy-reuse"]["selector"] == "pre-m0-copy-reuse"
    assert index["groups"]["remote-build"]["selector"] == "pre-m0-remote-builds"
    assert index["groups"]["remote-build"]["execution_status"] == "not_run"
    assert index["groups"]["remote-build-gpu"]["workloads"] == ["remote-build-gpu"]
    bake = index["held_preparation"]["remote-build-ami"]
    assert bake["execution_status"] == "not_run"
    assert bake["followed_by"] == ["remote-build", "remote-build-gpu"]
    assert index["gated_validation"]["p27-private-worker"]["status"] == "blocked_on_prerequisites"
    assert all(g["qualification_status"] == "unverified" for g in index["groups"].values())


@pytest.mark.parametrize("status", ["complete", "skipped", "failed"])
def test_execution_receipt_never_becomes_qualification(tmp_path, status):
    index = build_index()
    group = index["groups"]["delivery-copy-reuse"]
    path = tmp_path / "result.json"
    result = {
        "run_id": "run",
        "plan_sha256": "a" * 64,
        "status": "complete",
        "workloads_requested": group["workloads"],
        "workloads": {"delivery-copy-reuse": {"status": status}},
    }
    path.write_text(json.dumps(result))
    join_result(index, "delivery-copy-reuse", path)
    assert group["execution_status"] == (
        "executed_pending_evidence_review" if status == "complete" else "incomplete"
    )
    assert group["qualification_status"] == "unverified" and not index["launch_ready"]
    result["workloads_requested"] = ["steady-reuse"]
    path.write_text(json.dumps(result))
    with pytest.raises(ValueError):
        join_result(index, "delivery-copy-reuse", path)
