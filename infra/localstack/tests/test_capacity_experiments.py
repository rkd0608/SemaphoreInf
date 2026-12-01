"""Paired load controls and honest cost/wait reporting, all offline."""

import copy
import hashlib
import json
import sys
from datetime import UTC, datetime, timedelta
from pathlib import Path

import pytest

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
import capacity_experiments as capacity


def controls():
    return json.loads(
        (Path(__file__).parent / "fixtures" / "plan28-capacity-controls.json").read_text()
    )


def stamp(seconds):
    return (datetime(2026, 11, 29, tzinfo=UTC) + timedelta(seconds=seconds)).isoformat()


def span(start, end):
    return {"started_at": stamp(start), "ended_at": stamp(end)}


def observed(arm):
    rows = []
    accounts = []
    for i, arrival in enumerate(arm["workload"]["arrivals"]):
        at = arrival["offset_ms"] / 1000
        rows.append(
            {
                "index": i,
                "attempt": 1,
                "session_id": f"s{i}",
                "outcome": "ok",
                "scheduled_at": stamp(at),
                "requested_at": stamp(at),
                "admitted_at": stamp(at + 0.01),
                "planned_seconds": arrival["duration_ms"] / 1000,
                "arrival_lateness_ms": 0,
            }
        )
        accounts.append(
            {
                "session_id": f"s{i}",
                "workload": arm["id"],
                "resource_id": "cpu",
                "connected_intervals": [span(at + 0.01, at + 0.02)],
                "successful_intervals": [span(at + 0.01, at + 0.02)],
                "qualification_evidence_ref": "fixture-check",
            }
        )
    return {
        "arm_id": arm["id"],
        "applied_spec": copy.deepcopy(arm["spec"]),
        "identity": {
            "app_id": "app",
            "revision_id": "revision",
            "spec_digest": "digest",
            "artifact_digest": "none",
            "placement": "cpu-fixture",
            "worker_epochs": ["epoch"],
            "replica_generations": [1],
        },
        "initial_capacity": {
            "ready_idle_replicas": arm["spec"]["scaling"]["min_warm"],
            "busy_replicas": 0,
            "recycling_replicas": 0,
            "foreign_replicas": 0,
            "evidence_ref": "fixture-snapshot",
        },
        "load_report": {
            "workload_sha256": arm["workload_sha256"],
            "arrival_sha256": arm["arrival_sha256"],
            **span(0, 1000),
            "sessions": rows,
            "usage": {"clean": True},
            "generator": {
                "generator_bound": False,
                "skipped_arrivals": 0,
                "arrival_samples": len(rows),
                "arrival_lateness_p99_ms": 0,
            },
        },
        "observation_window": span(0, 1001),
        "economics_records": {
            "window": span(0, 1001),
            "currency": "USD",
            "workloads": [arm["id"]],
            "allocation_rule": "fixture only",
            "expected_cost_components": ["cpu"],
            "costs": [
                {
                    "id": "cpu",
                    "amount_micros": 1000,
                    "currency": "USD",
                    "scope": "serving",
                    "source": "estimate",
                    "evidence_ref": "fixture-rate",
                    "shares": {arm["id"]: 1},
                    **span(0, 1001),
                }
            ],
            "resources": [
                {
                    "resource_id": "cpu",
                    "workload": arm["id"],
                    "gpu_count": 0,
                    **span(0, 1001),
                    "states": [],
                }
            ],
            "sessions": accounts,
        },
    }


def test_controls_are_repeatable_and_only_warm_floor_changes(tmp_path):
    source = controls()
    saved = copy.deepcopy(source)
    plan = capacity.make_plan(source)
    assert source == saved
    assert plan == capacity.make_plan(source)
    assert len(plan["arms"]) == 12 and plan["launch_ready"] is False
    for left, right in zip(plan["arms"][::2], plan["arms"][1::2], strict=True):
        assert left["workload"]["arrivals"] == right["workload"]["arrivals"]
        assert left["arrival_sha256"] == right["arrival_sha256"]
        assert left["offered_minutes"] == right["offered_minutes"]
        assert right["spec"]["scaling"] == {"min_warm": 2, "max_replicas": 2}
        assert left["workload_sha256"] != right["workload_sha256"]
    assert [a["offset_ms"] for a in plan["arms"][0]["workload"]["arrivals"]] == [
        0,
        1000,
        2000,
        3000,
    ]
    assert [a["offset_ms"] for a in plan["arms"][2]["workload"]["arrivals"]] == [0, 0, 2000, 2000]
    capacity.write_plan(plan, tmp_path / "plan")
    for arm in plan["arms"]:
        raw = (tmp_path / "plan" / (arm["id"] + ".workload.json")).read_bytes()
        assert hashlib.sha256(raw).hexdigest() == arm["workload_sha256"]
    with pytest.raises(FileExistsError):
        capacity.write_plan(plan, tmp_path / "plan")


@pytest.mark.parametrize(
    "change",
    [
        lambda c: c["base_spec"]["scaling"].update(max_replicas=1),
        lambda c: c["base_spec"]["scaling"].update(min_warm=0),
        lambda c: c["base_spec"].update(image="example:latest"),
        lambda c: c["base_workload"].update(profile={"arrival": "fixed"}),
        lambda c: c["base_workload"].update(direct_websocket_url="ws://fixture"),
        lambda c: c["base_workload"].update(app="other"),
        lambda c: c["base_spec"]["gpu"].update(type="h100", count=1),
        lambda c: c["cohorts"][0].update(duration_ms=1900000),
        lambda c: c["cohorts"][0].update(interval_ms=86400000),
        lambda c: c["cohorts"][0].update(sessions=True),
        lambda c: c["cohorts"].append(copy.deepcopy(c["cohorts"][0])),
        lambda c: c.update(expected_cost_components=[]),
        lambda c: c.update(minimum_wait_samples=5),
    ],
)
def test_unfair_or_unbounded_controls_refuse(change):
    source = controls()
    change(source)
    with pytest.raises(ValueError):
        capacity.make_plan(source)


def test_comparison_reports_conditional_wait_and_never_infers_warm_hit():
    plan = capacity.make_plan(controls())
    obs = observed(plan["arms"][0])
    report = capacity.compare(plan, [obs])
    arm = report["arms"][0]
    assert arm["comparable"] is True, arm["problems"]
    assert arm["admitted_wait_ms"] == {"samples": 4, "p50": 10, "p95": 10, "p99": 10}
    assert arm["warm_hit_rate"] is None and arm["refusal_rate"] == 0
    assert report["arms"][1]["problems"] == ["missing observation"]
    assert all(p["comparable"] is False for p in report["pairs"])


@pytest.mark.parametrize(
    "change,expected",
    [
        (lambda o: o["load_report"].update(arrival_sha256="wrong"), "frozen workload"),
        (lambda o: o["load_report"]["generator"].update(generator_bound=True), "saturated"),
        (lambda o: o["load_report"]["generator"].update(arrival_lateness_p99_ms=11), "late"),
        (lambda o: o["load_report"]["usage"].update(clean=False), "unclean"),
        (lambda o: o["initial_capacity"].update(busy_replicas=1), "initial ready"),
        (lambda o: o["identity"].pop("revision_id"), "identity evidence"),
        (lambda o: o["load_report"]["sessions"].pop(), "every offered"),
        (lambda o: o["load_report"]["sessions"][1].update(index=0), "attempt identity"),
        (lambda o: o["load_report"]["sessions"][1].update(planned_seconds=1), "duration"),
        (
            lambda o: o["load_report"]["sessions"][1].update(scheduled_at=stamp(2)),
            "scheduled offsets",
        ),
        (
            lambda o: o["load_report"]["sessions"][1].pop("arrival_lateness_ms"),
            "per-attempt arrival",
        ),
        (
            lambda o: o["economics_records"]["expected_cost_components"].append("missing"),
            "incomplete",
        ),
        (lambda o: o["economics_records"]["costs"][0].update(shares={}), "unallocated"),
        (lambda o: o["economics_records"]["resources"][0].update(gpu_count=1), "unknown GPU"),
        (lambda o: o["load_report"].update(ended_at=stamp(1001)), "observation tail"),
        (
            lambda o: o["economics_records"]["sessions"][0].pop("qualification_evidence_ref"),
            "qualification evidence",
        ),
    ],
)
def test_missing_or_biased_evidence_cannot_be_comparable(change, expected):
    plan = capacity.make_plan(controls())
    obs = observed(plan["arms"][0])
    change(obs)
    arm = capacity.compare(plan, [obs])["arms"][0]
    assert arm["comparable"] is False
    assert any(expected in p for p in arm["problems"]), arm["problems"]


def test_refusals_keep_denominator_and_zero_useful_cost_is_undefined():
    plan = capacity.make_plan(controls())
    obs = observed(plan["arms"][0])
    refused = obs["load_report"]["sessions"][3]
    refused.update(outcome="refused")
    refused.pop("admitted_at")
    refused.pop("session_id")
    obs["economics_records"]["sessions"].pop()
    for session in obs["economics_records"]["sessions"]:
        session["successful_intervals"] = []
    arm = capacity.compare(plan, [obs])["arms"][0]
    assert arm["refusal_rate"] == 0.25 and arm["admitted_wait_ms"]["samples"] == 3
    assert arm["economics"]["campaign_cost_per_successful_minute_micros"] is None
    assert arm["economics"]["successful_minutes"] == 0
    assert arm["comparable"] is False


def test_control_tampering_and_duplicate_observations_refuse():
    plan = capacity.make_plan(controls())
    obs = observed(plan["arms"][0])
    with pytest.raises(ValueError, match="duplicate"):
        capacity.compare(plan, [obs, obs])
    plan["arms"][1]["spec"]["sessions_per_replica"] = 2
    # Even recomputing the per-file digest cannot hide an unfair pair.
    plan["arms"][1]["spec_file_sha256"] = capacity.digest(plan["arms"][1]["spec"])
    with pytest.raises(ValueError, match="beyond the warm floor"):
        capacity.compare(plan, [])


def test_pair_needs_separate_windows_and_consistent_cost_basis():
    plan = capacity.make_plan(controls())
    left, right = [observed(a) for a in plan["arms"][:2]]
    report = capacity.compare(plan, [left, right])
    assert report["pairs"][0]["comparable"] is False
    assert "overlap" in report["pairs"][0]["problems"][0]

    def shift(value):
        if isinstance(value, dict):
            return {k: shift(v) for k, v in value.items()}
        if isinstance(value, list):
            return [shift(v) for v in value]
        if isinstance(value, str) and value.startswith("2026-11-29T"):
            return (datetime.fromisoformat(value) + timedelta(seconds=2000)).isoformat()
        return value

    right = shift(right)
    report = capacity.compare(plan, [left, right])
    assert report["pairs"][0]["comparable"] is True, report["arms"][1]["problems"]
    point = report["arms"][0]["cost_wait_point"]
    assert point["admitted_wait_p95_ms"] == 10 and point["cost_basis"] == ["estimate"]
    assert point["total_cost_per_successful_minute_micros"] > 0
    right["economics_records"]["costs"][0]["source"] = "invoice"
    report = capacity.compare(plan, [left, right])
    assert report["pairs"][0]["comparable"] is False
    assert "bases differ" in report["pairs"][0]["problems"][0]
    right["economics_records"]["costs"][0]["source"] = "estimate"
    right["identity"]["artifact_digest"] = "different-artifact"
    report = capacity.compare(plan, [left, right])
    assert report["pairs"][0]["comparable"] is False
    assert "identity differs" in report["pairs"][0]["problems"][0]


def test_complete_but_unfrozen_cost_inventory_is_rejected():
    plan = capacity.make_plan(controls())
    obs = observed(plan["arms"][0])
    obs["economics_records"]["expected_cost_components"] = ["other"]
    obs["economics_records"]["costs"][0]["id"] = "other"
    arm = capacity.compare(plan, [obs])["arms"][0]
    assert arm["economics"]["complete_cost_inventory"] is True
    assert arm["comparable"] is False
    assert "cost inventory differs from frozen controls" in arm["problems"]


def test_price_waiver_keeps_waiting_evidence_and_economics_distinct():
    plan = capacity.make_plan(controls())
    left, right = [observed(a) for a in plan["arms"][:2]]
    for obs in (left, right):
        obs.pop("economics_records")

    def shift(value):
        if isinstance(value, dict):
            return {k: shift(v) for k, v in value.items()}
        if isinstance(value, list):
            return [shift(v) for v in value]
        if isinstance(value, str) and value.startswith("2026-11-29T"):
            return (datetime.fromisoformat(value) + timedelta(seconds=2000)).isoformat()
        return value

    right = shift(right)
    report = capacity.compare(plan, [left, right])
    pair = report["pairs"][0]
    assert pair["waiting_comparable"]
    assert not pair["comparable"]
    assert all(a["economics"] is None for a in report["arms"][:2])
    right["identity"]["app_id"] = "other-incarnation"
    pair = capacity.compare(plan, [left, right])["pairs"][0]
    assert not pair["waiting_comparable"]
    assert "identity differs" in pair["waiting_problems"][0]
    right["identity"]["app_id"] = left["identity"]["app_id"]
    right["observation_window"] = span(4000, 5001)
    assert not capacity.compare(plan, [left, right])["pairs"][0]["waiting_comparable"]
