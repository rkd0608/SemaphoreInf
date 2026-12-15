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


# -- Plan 25 L2 (Plan 31 M0) ---------------------------------------------------------------


def l2_session(outcome, admission=None, refusals=(), reason=""):
    row = {"outcome": outcome, "reason": reason, "capacity_refusals": list(refusals)}
    if admission is not None:
        row["server_setup_ms"] = {"admission": admission, "total": admission + 20}
    return row


def test_l2_step_reads_the_admission_stage_of_admitted_sessions_only():
    report = {
        "sessions": [l2_session("ok", a) for a in (1.0, 2.0, 3.0, 4.0)]
        + [l2_session("refused", 900.0), l2_session("ok")]
    }
    step = cm.l2_step(report, 4)
    assert step["offered_concurrency"] == 4
    assert step["admission_ms"]["n"] == 4
    assert step["admission_ms"]["max"] == 4.0
    assert step["admission_ms"]["p50"] <= step["admission_ms"]["p99"] <= 4.0
    assert step["server_setup_coverage"]["served"] == 5
    assert not cm.l2_admission_latency_ok(step)


@pytest.mark.parametrize("admission", [None, -1, float("nan"), float("inf"), True, "1", 3_600_001])
def test_l2_cannot_pass_with_a_missing_or_invalid_measurement(admission):
    rows = [l2_session("ok", 1.0)]
    rows.append({"outcome": "ok", "server_setup_ms": {"admission": admission}})
    step = cm.l2_step({"sessions": rows}, 2)
    assert step["admission_ms"]["n"] == 1
    assert not cm.l2_admission_latency_ok(step)


def test_l2_admission_latency_needs_complete_coverage_and_both_percentiles():
    def step(values):
        return cm.l2_step({"sessions": [l2_session("ok", a) for a in values]}, len(values))

    assert cm.l2_admission_latency_ok(step([0.0, 1.0, 2.0]))
    assert not cm.l2_admission_latency_ok(step([5.0]))
    assert not cm.l2_admission_latency_ok(step([1.0] * 98 + [15.0] * 2))
    assert not cm.l2_admission_latency_ok(step([]))


def test_l2_step_without_server_timing_has_no_admission_stage():
    assert cm.l2_step({"sessions": [l2_session("ok")]}, 1)["admission_ms"]["n"] == 0


def test_burst_refusals_accept_typed_refusals_with_retry_after():
    typed = {"status": 503, "retry_after_ms": 1000}
    report = {
        "sessions": [
            l2_session("ok"),
            l2_session("refused", refusals=[typed]),
            l2_session("ok", refusals=[{"status": 429, "retry_after_ms": 0}]),
        ]
    }
    out = cm.burst_refusals(report)
    assert out["ok"] == 2 and out["capacity_refusals"] == 2
    assert out["untyped_failures"] == [] and out["refusals_503_without_retry_after"] == 0


def test_burst_refusals_flag_untyped_failures_and_missing_retry_after():
    report = {
        "sessions": [
            l2_session("error", reason="connection reset"),
            l2_session("refused", refusals=[{"status": 503}]),
        ]
    }
    out = cm.burst_refusals(report)
    assert out["untyped_failures"] == ["error: connection reset"]
    assert out["refusals_503_without_retry_after"] == 1


def test_counter_growth_treats_an_absent_counter_as_zero():
    before = {"semaphore_agent_lease_lost_total": 2.0}
    after = {
        "semaphore_agent_lease_lost_total": 2.0,
        "semaphore_controller_lease_lost_total": 1.0,
    }
    growth = cm.counter_growth(before, after)
    assert growth == {
        "semaphore_agent_lease_lost_total": 0.0,
        "semaphore_agent_lease_renew_failures_total": 0,
        "semaphore_controller_lease_lost_total": 1.0,
    }


def test_rds_cpu_reads_the_peak_or_none():
    assert cm.rds_cpu({"rds CPUUtilization (Average)": {"avg": 12.5, "max": 30.0}}) == 30.0
    assert cm.rds_cpu({"rds CPUUtilization (Average)": "no data points in the window"}) is None
    assert cm.rds_cpu(None) is None
    assert cm.rds_cpu({"error": "denied"}) is None


def test_p25_l2_declares_the_faults_it_needs_and_stays_out_of_r4():
    assert workloads.WORKLOADS["p25-l2"].needs == {"restart-database", "restart-gateway"}
    assert "p25-l2" not in cm.R4


def test_every_burst_load_carries_a_positive_arrival_interval():
    """M0 p25-l2: the load generator refuses burst arrivals without arrival_interval_ms."""
    import ast
    import pathlib

    for name in ("concurrency.py", "workloads.py"):
        tree = ast.parse((pathlib.Path(__file__).resolve().parents[1] / name).read_text())
        for call in ast.walk(tree):
            if not isinstance(call, ast.Call):
                continue
            keywords = {k.arg: k.value for k in call.keywords}
            profile = keywords.get("profile")
            if not isinstance(profile, ast.Dict):
                continue
            arrival = dict(
                zip([ast.literal_eval(k) for k in profile.keys], profile.values, strict=True)
            )
            if (
                isinstance(arrival.get("arrival"), ast.Constant)
                and arrival["arrival"].value == "burst"
            ):
                assert "arrival_interval_ms" in keywords, f"{name}:{call.lineno}"


def test_p5_uses_attempt_maximum_not_capacity_queue_time():
    rows = [l2_session("ok", 6300.0)]
    rows[0]["server_setup_ms"]["admission_attempt_max"] = 12.0
    step = cm.l2_step({"sessions": rows}, 1)
    assert cm.l2_attempts_bounded(step)
    rows[0]["server_setup_ms"]["admission_attempt_max"] = 2001.0
    assert not cm.l2_attempts_bounded(cm.l2_step({"sessions": rows}, 1))
    del rows[0]["server_setup_ms"]["admission_attempt_max"]
    assert not cm.l2_attempts_bounded(cm.l2_step({"sessions": rows}, 1))
    assert not cm.l2_attempts_bounded(cm.l2_step({"sessions": []}, 0))
