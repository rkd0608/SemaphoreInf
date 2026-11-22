"""R5 resilience and soak checks without a target (run matrix RS-05, RS-08, PL-12)."""

import sys
from pathlib import Path

HERE = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(HERE))

import resilience_faults as r5  # noqa: E402
import staging_suite  # noqa: E402
import workloads  # noqa: E402


def passed(checks):
    return {name: ok for name, (ok, _) in checks.items()}


def frame(n):
    return {"id": f"c{n}", "event": "event", "data": "{}"}


def test_analytics_outage_needs_service_through_it_and_equal_counts_after():
    ok = r5.analytics_outage_checks({"during": {"ok": 5}, "after": {"ok": 3}}, 20, 20)
    assert all(passed(ok).values())
    refused = r5.analytics_outage_checks({"during": {"ok": 4, "refused: HTTP 503": 1}}, 20, 20)
    assert not passed(refused)["sessions are served while ClickHouse is down"]
    behind = r5.analytics_outage_checks({"during": {"ok": 5}}, 18, 20)
    assert not passed(behind)["ClickHouse counts equal PostgreSQL after recovery"]
    # No session fell inside the outage: the workload did not test what it claims.
    empty = r5.analytics_outage_checks({"before": {"ok": 5}}, 5, 5)
    assert not passed(empty)["sessions are served while ClickHouse is down"]


def test_slow_reader_may_lose_events_only_with_a_gap_marker():
    fast = [frame(n) for n in range(10)]
    caught_up = [frame(n) for n in range(10)]
    assert all(passed(r5.slow_reader_checks(fast, caught_up)).values())
    gap = [frame(0), frame(1), {"event": "gap", "id": "c7"}, frame(8), frame(9)]
    assert all(passed(r5.slow_reader_checks(fast, gap)).values())
    silent = [frame(0), frame(1), frame(8), frame(9)]
    assert not passed(r5.slow_reader_checks(fast, silent))["the slow reader loses nothing silently"]
    twice = [*caught_up, frame(3)]
    assert not passed(r5.slow_reader_checks(fast, twice))["the slow reader sees no event twice"]
    fast_dup = [*fast, frame(2)]
    assert not passed(r5.slow_reader_checks(fast_dup, caught_up))[
        "the live reader sees every event once"
    ]
    assert not passed(r5.slow_reader_checks([], []))["the live reader sees every event once"]


def test_backlogs_must_not_grow_over_the_soak():
    first = dict.fromkeys(r5.BACKLOGS, 0.0)
    level = {**first, "semaphore_controller_unsettled_sessions": 1.0}
    assert all(passed(r5.backlog_checks(first, level)).values())
    grown = r5.backlog_checks(first, {**first, "semaphore_controller_unsettled_sessions": 7.0})
    assert not passed(grown)["semaphore_controller_unsettled_sessions does not grow over the soak"]
    missing = r5.backlog_checks({}, {})
    assert not all(passed(missing).values())


def test_r5_row_is_registered_for_both_targets():
    assert r5.R5 == [
        "gateway-restart",
        "controller-restart",
        "postgres-restart",
        "rs-05-analytics-outage",
        "turn-outage",
        "rs-08-slow-reader",
        "pl-12-soak",
        "worker-kill",
    ]
    assert set(r5.R5) <= set(workloads.WORKLOADS)
    assert staging_suite.ROWS["r5"] == r5.R5


def test_report_renders_a_step_that_is_a_bare_number():
    # PL-12 and CM-09 record their duration as a number, not a dict; the report crashed on it.
    import report

    steps = {"deploy": {"deploy_to_ready_s": 4.5, "status": "ok"}, "soak_s": 1804}
    assert report.clean_steps(steps) == {"deploy": {"deploy_to_ready_s": 4.5}, "soak_s": 1804}
    lines = report.step_lines(report.clean_steps(steps))
    assert lines == ["- deploy: deploy_to_ready_s 4.5", "- soak_s: 1804"]
