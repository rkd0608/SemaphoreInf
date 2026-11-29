"""Plan 24 A1/B1: per-stage session setup and recycle step distributions."""

import sys
from datetime import UTC, datetime, timezone
from pathlib import Path

import pytest

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
import benchmark


def test_server_setup_ms_summarizes_each_stage_of_served_sessions_only():
    sessions = [
        {"outcome": "ok", "server_setup_ms": {"admission": 20.0, "total": 60.0}},
        {"outcome": "ok", "server_setup_ms": {"admission": 30.0, "total": 70.0}},
        {"outcome": "failed", "server_setup_ms": {"admission": 999.0}},
        {"outcome": "ok"},
    ]
    got = benchmark.server_setup_ms(sessions)
    assert list(got) == ["admission", "total"]
    assert got["admission"]["n"] == 2 and got["admission"]["max"] == 30.0
    assert benchmark.server_setup_ms([{"outcome": "ok"}]) is None


def _start(began, *, kind="recycle", steps=(("app_stop", 0.4), ("container_replacement", 1.0)), ready=2.5, admittable=4.0):
    return {
        "kind": kind,
        "started_at": began,
        "steps": [{"name": n, "seconds": s} for n, s in steps] + [{"name": "gateway_path_probe"}],
        "ready_seconds": ready,
        "admittable_seconds": admittable,
    }


def test_recycle_steps_keep_only_recycles_inside_the_window():
    since = datetime(2026, 11, 27, 23, 0, tzinfo=timezone.utc)
    until = datetime(2026, 11, 28, 0, 0, tzinfo=timezone.utc)
    starts = {
        "r1": [
            _start("2026-11-27T22:59:59.999999999Z"),  # before the window
            _start("2026-11-27T23:10:00.123456789Z"),
            _start("2026-11-27T23:20:00Z", ready=3.5, admittable=None),
            _start("2026-11-27T23:30:00.5+00:00", kind="cold_start"),
        ],
        "r2": None,
    }
    got = benchmark.recycle_steps_s(starts, since=since, until=until)
    assert got["recycles"] == 2
    assert set(got["steps"]) == {"app_stop", "container_replacement"}  # an untimed step is skipped
    assert got["steps"]["app_stop"]["n"] == 2
    assert got["ready_s"]["max"] == 3.5 and got["admittable_s"]["n"] == 1
    assert benchmark.recycle_steps_s({}, since=since, until=until) is None


def test_instant_refuses_a_non_timestamp():
    with pytest.raises(ValueError):
        benchmark._instant("yesterday")


@pytest.mark.parametrize("text, micros", [
    ("2026-11-27T23:10:00.5Z", 500000),
    ("2026-11-27T23:10:00.12Z", 120000),
    ("2026-11-27T23:10:00.123456789Z", 123456),
    ("2026-11-27T23:10:00Z", 0),
])
def test_instant_pads_short_fractions(text, micros):
    assert benchmark._instant(text).microsecond == micros


def test_recycle_steps_carry_the_split_device_release():
    """Plan 26 M2: GPU workers report device_processes after device_baseline."""
    since = datetime(2026, 11, 29, 0, 0, tzinfo=UTC)
    until = datetime(2026, 11, 29, 1, 0, tzinfo=UTC)
    split = (("app_stop", 0.4), ("device_baseline", 1.1), ("device_processes", 3.3))
    starts = {"r1": [_start("2026-11-29T00:10:00Z", steps=split)]}
    got = benchmark.recycle_steps_s(starts, since=since, until=until)
    assert got["steps"]["device_baseline"]["max"] == 1.1
    assert got["steps"]["device_processes"]["max"] == 3.3


def test_release_evidence_retains_failed_and_incomplete_attempts():
    since = datetime(2026, 11, 29, 0, 0, tzinfo=UTC)
    until = datetime(2026, 11, 29, 1, 0, tzinfo=UTC)
    first = _start("2026-11-29T00:10:00Z", ready=None, admittable=None)
    first.update(outcome="failed", generation=1, release_evidence={
        "release_baseline_wait": {"passes": 3, "accepted": False}
    })
    second = _start("2026-11-29T00:15:00Z")
    second.update(outcome="admittable", generation=2, release_evidence={
        "release_baseline_wait": {"passes": 1, "accepted": True},
        "release_residue_mib": {"0": 12},
    })
    third = _start("2026-11-29T00:20:00Z", ready=None, admittable=None)
    third.update(outcome="in_progress", generation=3)
    got = benchmark.recycle_steps_s({"r1": [first, second, third]}, since=since, until=until)
    assert got["recycles"] == 3
    assert got["release_evidence_samples"] == 2
    assert [a["outcome"] for a in got["attempts"]] == ["failed", "admittable", "in_progress"]
    assert got["attempts"][1]["release_evidence"]["release_residue_mib"]["0"] == 12
    assert got["admittable_s"]["n"] == 1
