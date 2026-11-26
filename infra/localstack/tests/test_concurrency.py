"""R4 concurrency checks without a target (run matrix CM-01..09)."""

import sys
from datetime import UTC, datetime, timedelta
from pathlib import Path
from types import SimpleNamespace

import pytest

HERE = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(HERE))

import concurrency as cm  # noqa: E402
import workloads  # noqa: E402

T0 = datetime(2026, 11, 21, 12, 0, tzinfo=UTC)


def at(seconds):
    return (T0 + timedelta(seconds=seconds)).isoformat().replace("+00:00", "Z")


def session(sid, replica, start, end):
    return {"session_id": sid, "replica_id": replica, "started_at": at(start), "ended_at": at(end)}


def passed(checks):
    return {name: ok for name, (ok, _) in checks.items()}


def test_peak_overlap_treats_touching_intervals_as_sequential():
    assert cm.peak_overlap([(1, 3), (3, 5)]) == 1
    assert cm.peak_overlap([(1, 4), (2, 5), (3, 6)]) == 3
    assert cm.peak_overlap([]) == 0


def test_capacity_checks_catch_an_overfull_replica_app_and_double_settlement():
    ok = {
        "sessions": [
            session("a", "w1-e1-r1", 0, 5),
            session("b", "w2-e1-r1", 1, 6),
            session("c", "w1-e1-r1", 5, 9),
        ]
    }
    assert all(passed(cm.capacity_checks(ok, per_replica=1, capacity=2)).values())
    bad = {
        "sessions": [*ok["sessions"], session("d", "w1-e1-r1", 2, 4), session("a", "w3", 20, 21)]
    }
    checks = passed(cm.capacity_checks(bad, per_replica=1, capacity=2))
    assert not checks["no replica serves more sessions than its slots"]
    assert not checks["the app never serves more sessions than its capacity"]
    assert not checks["no session is settled twice"]


def test_queue_observation_reports_percentiles_and_refusal_reasons():
    report = {
        "sessions": [{"outcome": "ok", "queue_wait_ms": w} for w in (10, 20, 30, 40, 1000)]
        + [
            {"outcome": "refused", "reason": "capacity"},
            {"outcome": "generator_limited", "reason": "limit", "queue_wait_ms": 0},
        ]
    }
    observed = cm.queue_observation(report)
    assert observed["queue_wait_p50_ms"] == 30 and observed["queue_wait_p95_ms"] == 1000
    assert observed["refusals"] == {"refused: capacity": 1, "generator_limited: limit": 1}
    assert observed["ok"] == observed["queue_samples"] == 5
    assert observed["generator_limited"] == 1 and observed["generator_bound"]


def test_churn_keeps_both_metric_boundaries_if_usage_fails(monkeypatch):
    clock = iter([0, 1800])
    monkeypatch.setattr(cm, "time", SimpleNamespace(time=lambda: next(clock)))
    monkeypatch.setattr(cm, "metric_windows", lambda _stack, at, **_: {"observed": at})
    checkpoints = []

    def end(*, measured_at):
        assert measured_at == 1800 and checkpoints
        raise RuntimeError("usage API unavailable")

    run = SimpleNamespace(
        deploy=lambda **_: None,
        begin=lambda: None,
        load=lambda *_, **__: None,
        checkpoint=lambda: checkpoints.append(run.outcome["stability"]),
        end=end,
        outcome={"steps": {}},
        stack=SimpleNamespace(prometheus_url=lambda: "http://test"),
    )
    with pytest.raises(RuntimeError, match="usage API unavailable"):
        cm.cm09_churn(run)
    assert checkpoints[0]["first"] == {"observed": 360}
    assert checkpoints[0]["last"] == {"observed": 1800}


def test_worker_of_prefers_the_longest_matching_worker_id():
    assert cm.worker_of("s5-x-abc-e1-r1", ["s5-x", "s5-x-abc"]) == "s5-x-abc"
    assert cm.worker_of("other-e1-r1", ["s5-x-abc"]) is None


def test_drain_allows_in_flight_admissions_but_not_later_ones():
    usage = {
        "sessions": [
            session("before", "w1-e1-r1", 0, 4),
            session("in-flight", "w1-e1-r1", 10.5, 14),
            session("late", "w1-e1-r1", 13, 17),
            session("elsewhere", "w2-e1-r1", 20, 24),
        ]
    }
    checks = cm.drain_checks(
        usage, drained="w1", drained_at=T0 + timedelta(seconds=10), workers=["w1", "w2"]
    )
    ok, detail = checks["a drained worker admits no new session"]
    assert not ok and detail == ["late"]
    assert checks["every settled session maps to a known worker"][0]
    unmapped = cm.drain_checks(usage, drained="w1", drained_at=T0, workers=["w2"])
    assert not unmapped["every settled session maps to a known worker"][0]


def test_replacement_must_launch_before_the_old_worker_stops():
    requested = T0 + timedelta(seconds=10)
    good = [
        {"id": "old", "launched_at": at(0), "stopped_at": at(90)},
        {"id": "new", "launched_at": at(20)},
    ]
    assert all(passed(cm.replace_checks(good, old="old", requested_at=requested)).values())
    late = [
        {"id": "old", "launched_at": at(0), "stopped_at": at(15)},
        {"id": "new", "launched_at": at(20)},
    ]
    assert not passed(cm.replace_checks(late, old="old", requested_at=requested))[
        "the replacement launches before the old worker stops"
    ]
    none = passed(cm.replace_checks(good[:1], old="old", requested_at=requested))
    assert not none["a replacement worker launches"]


def test_readers_must_see_the_same_events_once():
    a = [{"id": "1"}, {"id": "2"}]
    assert all(passed(cm.readers_agree(a, list(reversed(a)))).values())
    checks = passed(cm.readers_agree(a, [{"id": "1"}, {"id": "1"}]))
    assert not checks["each reader sees every event once"]
    assert not checks["both readers see the same events"]
    assert not passed(cm.readers_agree([], []))["both readers see the same events"]


def test_stability_allows_bounded_growth_only():
    first = {
        "go_goroutines": {"api": 40.0},
        "process_open_fds": {"api": 20.0},
        "go_memstats_heap_inuse_bytes": {"api": 10 * 2**20},
    }
    level = {
        "go_goroutines": {"api": 85.0},
        "process_open_fds": {"api": 38.0},
        "go_memstats_heap_inuse_bytes": {"api": 40 * 2**20},
    }
    assert all(passed(cm.stability_checks(first, level)).values())
    assert not any(passed(cm.stability_checks({}, level)).values())
    leak = {**level, "go_goroutines": {"api": 400.0}}
    checks = passed(cm.stability_checks(first, leak))
    assert not checks["go_goroutines stays stable under churn"]
    assert not passed(cm.stability_checks({}, {}))["process_open_fds stays stable under churn"]


def test_r4_names_registered_workloads():
    assert cm.R4 == [
        f"cm-0{i}-{n}"
        for i, n in enumerate(
            [
                "burst",
                "race",
                "fairness",
                "ramp",
                "orgs",
                "create",
                "lifecycle",
                "writers",
                "churn",
            ],
            start=1,
        )
    ]
    assert set(cm.R4) <= set(workloads.WORKLOADS)


def test_workers_reads_the_wrapped_list():
    class Client:
        def get(self, path, **query):
            assert path == "/workers" and query == {"app": "a"}
            return 200, {"workers": [{"id": "w1"}]}

    class Run:
        app = "a"

    assert cm.workers(Run(), Client()) == [{"id": "w1"}]
