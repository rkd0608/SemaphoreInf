"""Settled usage read in slices the API accepts (R4 staging CM-09 finding, 2026-11-21).

The staging CM-09 churn settled 2400 sessions in 30 minutes; the harness read them in one call
and the API refused the window (more than 1000 sessions). Long windows are now halved until
each slice fits, and the slices are merged into one report.
"""

import sys
from datetime import UTC, datetime, timedelta
from pathlib import Path

import pytest

HERE = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(HERE))

import workloads  # noqa: E402

T0 = datetime(2026, 11, 21, 12, 0, tzinfo=UTC)
CAP = 1000


def fake_api(ends):
    """A usage read over sessions ending at the given second offsets, capped like the API."""
    calls = []

    def fetch(start, end):
        calls.append((start, end))
        rows = [s for s in ends if start <= T0 + timedelta(seconds=s) < end]
        if len(rows) > CAP:
            raise RuntimeError(
                "sema-app app usage exited 1: sema-app: organization API returned HTTP 422: "
                "window contains more than 1000 sessions, narrow it or filter by app"
            )
        return {
            "from": start.isoformat(),
            "to": end.isoformat(),
            "app": "churn",
            "session_count": len(rows),
            "session_minutes": len(rows) / 60,
            "sessions": [{"session_id": f"s{s}"} for s in rows],
            "unconnected_count": 0,
            "unconnected": [],
        }

    return fetch, calls


def test_a_window_that_fits_is_read_once():
    fetch, calls = fake_api(range(10))
    report = workloads.usage_over(fetch, T0, T0 + timedelta(minutes=1))
    assert report["session_count"] == 10
    assert len(calls) == 1


def test_subsecond_run_usage_keeps_a_nonempty_window(monkeypatch):
    from types import SimpleNamespace

    class Clock:
        @staticmethod
        def now(zone):
            return T0 + timedelta(microseconds=900000)

        fromisoformat = staticmethod(datetime.fromisoformat)

    monkeypatch.setattr(workloads, "datetime", Clock)
    calls = []
    run = SimpleNamespace(
        org="org",
        app="stream",
        outcome={
            "window": {"start": (T0 + timedelta(microseconds=100000)).isoformat()},
            "steps": {"deploy": {}},
        },
        stack=SimpleNamespace(api=lambda *a: calls.append(a) or {}),
    )
    workloads.Run.end(run)
    args = calls[0]
    start = datetime.fromisoformat(args[args.index("--from") + 1])
    end = datetime.fromisoformat(args[args.index("--to") + 1])
    assert start == T0 + timedelta(microseconds=100000)
    assert end == T0 + timedelta(microseconds=900000)


def test_a_large_window_is_read_in_slices_with_every_session_once():
    # CM-09 on staging: 2400 sessions over 30 minutes.
    ends = [i * 0.75 for i in range(2400)]
    fetch, calls = fake_api(ends)
    report = workloads.usage_over(fetch, T0, T0 + timedelta(minutes=30))
    ids = [row["session_id"] for row in report["sessions"]]
    assert report["session_count"] == 2400 == len(ids) == len(set(ids))
    assert report["session_minutes"] == pytest.approx(2400 / 60)
    assert report["from"] == T0.isoformat()
    assert report["to"] == (T0 + timedelta(minutes=30)).isoformat()
    assert len(calls) > 1
    # Slices split on whole seconds, as the CLI stamps them.
    assert all(s.microsecond == 0 and e.microsecond == 0 for s, e in calls)


def test_other_errors_are_not_retried():
    def fetch(_start, _end):
        raise RuntimeError("organization API returned HTTP 403: forbidden")

    with pytest.raises(RuntimeError, match="403"):
        workloads.usage_over(fetch, T0, T0 + timedelta(minutes=5))


def test_a_one_second_window_over_the_cap_is_reported():
    fetch, _ = fake_api([0.0005 * i for i in range(1100)])
    with pytest.raises(RuntimeError, match="more than 1000 sessions"):
        workloads.usage_over(fetch, T0, T0 + timedelta(seconds=1))


def test_a_load_whose_usage_read_failed_is_recorded_not_raised(tmp_path):
    # R5 staging RS-04: the client's usage read got HTTP 503 after the database failover; the
    # report was saved with read_failed, but the workload stopped before its checks ran.
    report = tmp_path / "load.json"
    report.write_text('{"usage": {"read_failed": true, "missing": ["a"]}, "sessions": []}')
    failed_read = RuntimeError(
        "sema-app load --workload exited 1: sema-app: usage: organization API returned HTTP 503"
    )
    assert workloads.unclean_load_recorded(failed_read, report)
    flagged = RuntimeError("sema-app load exited 1: usage reconciliation found 2 missing")
    assert workloads.unclean_load_recorded(flagged, report)
    other = RuntimeError("sema-app load exited 2: invalid workload")
    clean = tmp_path / "clean.json"
    clean.write_text('{"usage": {"matched": 3}, "sessions": []}')
    assert not workloads.unclean_load_recorded(other, clean)
    assert not workloads.unclean_load_recorded(failed_read, tmp_path / "absent.json")
