"""Plan 28 accounting invariants across idle, concurrent, failed and useful sessions."""

import copy
import json
import subprocess
import sys
from pathlib import Path

import pytest

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
import economics


def interval(start, end):
    return {"started_at": f"2026-11-29T00:{start}:00Z", "ended_at": f"2026-11-29T00:{end}:00Z"}


def records():
    return {
        "window": interval("00", "02"),
        "currency": "USD",
        "workloads": ["app"],
        "allocation_rule": "All fixture costs belong to app",
        "expected_cost_components": ["gpu", "client"],
        "costs": [
            {
                **interval("00", "02"),
                "id": "gpu",
                "amount_micros": 800,
                "currency": "USD",
                "source": "estimate",
                "scope": "serving",
                "evidence_ref": "frozen-rate",
                "shares": {"app": 1},
            },
            {
                **interval("00", "02"),
                "id": "client",
                "amount_micros": 200,
                "currency": "USD",
                "source": "estimate",
                "scope": "test",
                "evidence_ref": "client-rate",
                "shares": {"app": 1},
            },
        ],
        "resources": [
            {
                "resource_id": "gpu-1",
                "workload": "app",
                "gpu_count": 1,
                **interval("00", "02"),
                "states": [{"state": "ready_idle", **interval("00", "02")}],
            }
        ],
        "sessions": [
            {
                "session_id": "a",
                "workload": "app",
                "resource_id": "gpu-1",
                "connected_intervals": [interval("00", "01")],
                "successful_intervals": [interval("00", "01"), interval("00", "01")],
            },
            {
                "session_id": "b",
                "workload": "app",
                "resource_id": "gpu-1",
                "connected_intervals": [interval("00", "01")],
                "successful_intervals": [],
            },
        ],
    }


def test_concurrent_and_failed_sessions_do_not_double_gpu_time_or_useful_minutes():
    report = economics.summarize(records())
    app = report["workloads"]["app"]
    assert app["gpu_seconds"] == 120
    assert app["gpu_states_s"] == {"serving": 60, "ready_idle": 60}
    assert app["successful_minutes"] == 1
    assert app["connected_seconds"] == 120
    assert app["service_cost_per_successful_minute_micros"] == 800
    assert app["cost_per_successful_minute_micros"] == 1000
    assert (
        report["allocated_cost_micros"] + report["unallocated_cost_micros"]
        == report["total_cost_micros"]
    )


def test_zero_useful_minutes_preserves_idle_and_failed_attempt_costs():
    data = records()
    data["sessions"] = []
    data["resources"][0]["states"] = [{"state": "startup", **interval("00", "02")}]
    data["costs"][0]["evidence_ref"] = "failed-boot-interval"
    report = economics.summarize(data)
    app = report["workloads"]["app"]
    assert app["gpu_states_s"] == {"startup": 120}
    assert app["total_cost_micros"] == 1000
    assert app["cost_per_successful_minute_micros"] is None


def test_missing_costs_and_fractional_shares_are_explicit():
    data = records()
    data["expected_cost_components"].append("storage")
    data["costs"][0]["shares"] = {"app": 0.333333}
    report = economics.summarize(data)
    assert report["missing_cost_components"] == ["storage"]
    assert report["complete_cost_inventory"] is False
    assert report["allocated_cost_micros"] == 466
    assert report["unallocated_cost_micros"] == 534
    assert report["campaign_cost_per_successful_minute_micros"] == 1000


def test_refused_demand_is_counted_without_a_resource_assignment():
    data = records()
    data["sessions"].append(
        {
            "session_id": "refused",
            "workload": "app",
            "connected_intervals": [],
            "successful_intervals": [],
        }
    )
    report = economics.summarize(data)
    assert report["workloads"]["app"]["offered_sessions"] == 3
    assert report["workloads"]["app"]["connected_sessions"] == 2
    assert report["workloads"]["app"]["useful_sessions"] == 1


@pytest.mark.parametrize(
    "mutation",
    [
        lambda d: d["costs"].append(copy.deepcopy(d["costs"][0])),
        lambda d: d["costs"][0].update(shares={"app": 1.1}),
        lambda d: d["costs"][0].update(currency="EUR"),
        lambda d: d["sessions"].append(copy.deepcopy(d["sessions"][0])),
        lambda d: d["resources"][0].update(states=[{"state": "recycle", **interval("00", "02")}]),
        lambda d: d["sessions"][0].update(successful_intervals=[interval("00", "02")]),
    ],
)
def test_inconsistent_records_refuse(mutation):
    data = records()
    mutation(data)
    with pytest.raises(ValueError):
        economics.summarize(data)


def test_offline_command_writes_a_usable_report(tmp_path):
    source, output = tmp_path / "records.json", tmp_path / "economics.json"
    source.write_text(json.dumps(records()))
    subprocess.run(
        [sys.executable, economics.__file__, "--input", str(source), "--output", str(output)],
        check=True,
    )
    assert json.loads(output.read_text())["complete_cost_inventory"] is True
