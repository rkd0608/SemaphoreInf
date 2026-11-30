"""Load time budgets (R5 staging rerun finding, 2026-11-22).

The harness ran every load with a fixed one-hour timeout. PL-12's two-hour soak was killed at
one hour, the timeout's text ("timed out") read as a network failure, and the soak ran again,
to be killed again. Budgets now come from the load's own plan, an overrun stops the generator
gracefully so its report survives, and an overrun is never retried as a connection failure.
"""

import os
import sys
import time
from pathlib import Path

import pytest

HERE = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(HERE))

import resilience_faults  # noqa: E402
import target  # noqa: E402
import workloads  # noqa: E402


def test_planned_length_follows_the_generators_schedule():
    # Fixed arrivals: the last starts after (n-1) intervals and runs one session.
    assert workloads.planned_load_seconds(
        sessions=7200, concurrency=4, session_seconds=2, arrival_interval_ms=1000
    ) == pytest.approx(7201)
    # Back to back: slots bound it, n / concurrency sessions in a row.
    assert workloads.planned_load_seconds(
        sessions=12, concurrency=2, session_seconds=4
    ) == pytest.approx(24)
    # A profile's length distribution counts its longest session.
    assert workloads.planned_load_seconds(
        sessions=10,
        concurrency=10,
        session_seconds=1,
        arrival_interval_ms=500,
        profile={"length": {"kind": "uniform", "min_seconds": 1, "max_seconds": 30}},
    ) == pytest.approx(4.5 + 30)


def test_the_budget_covers_the_plan_and_never_shrinks_below_an_hour():
    assert workloads.load_budget_seconds(planned=60, dial_timeout_s=240) == 3600
    soak = workloads.planned_load_seconds(
        sessions=resilience_faults.SOAK_S,
        concurrency=4,
        session_seconds=2,
        arrival_interval_ms=1000,
    )
    budget = workloads.load_budget_seconds(planned=soak, dial_timeout_s=120 + 360)
    assert budget > soak + 120 + 360 + 45
    assert budget < 4 * 3600  # still inside the suite's wall clock


def test_explicit_schedule_budget_does_not_stretch_to_generator_slots():
    assert (
        workloads.planned_load_seconds(
            sessions=3,
            concurrency=1,
            session_seconds=0,
            arrivals=[
                {"offset_ms": 0, "duration_ms": 30000},
                {"offset_ms": 0, "duration_ms": 180000},
                {"offset_ms": 2000, "duration_ms": 900000},
            ],
        )
        == 902
    )
    with pytest.raises(ValueError, match="one entry"):
        workloads.planned_load_seconds(sessions=3, concurrency=1, session_seconds=0, arrivals=[])


def test_an_overrun_is_stopped_gracefully_and_reported_as_such(tmp_path):
    # A stand-in for the load generator: on SIGTERM it writes its report and exits.
    script = tmp_path / "gen.py"
    report = tmp_path / "report.json"
    script.write_text(
        "import signal, sys, time\n"
        f"def stop(*_):\n    open({str(report)!r}, 'w').write('{{}}')\n    sys.exit(3)\n"
        "signal.signal(signal.SIGTERM, stop)\n"
        "time.sleep(60)\n"
    )
    started = time.monotonic()
    with pytest.raises(target.CommandOverran) as raised:
        target.run_command(
            [sys.executable, str(script)],
            cwd=tmp_path,
            env=dict(os.environ),
            timeout=1,
            stop_grace=10,
        )
    assert time.monotonic() - started < 10
    assert report.exists(), "the generator was killed before it could write its report"
    assert "budget" in str(raised.value)
    assert not isinstance(raised.value, RuntimeError)


def test_an_overrun_that_ignores_the_stop_is_killed(tmp_path):
    script = tmp_path / "stuck.py"
    script.write_text(
        "import signal, time\nsignal.signal(signal.SIGTERM, signal.SIG_IGN)\ntime.sleep(60)\n"
    )
    started = time.monotonic()
    with pytest.raises(target.CommandOverran):
        target.run_command(
            [sys.executable, str(script)],
            cwd=tmp_path,
            env=dict(os.environ),
            timeout=1,
            stop_grace=1,
        )
    assert time.monotonic() - started < 10


def test_a_command_that_finishes_returns_its_output_or_raises_its_error(tmp_path):
    assert (
        target.run_command(
            [sys.executable, "-c", "print('hi')"], cwd=tmp_path, env=dict(os.environ)
        )
        == "hi\n"
    )
    with pytest.raises(RuntimeError, match="exited 2"):
        target.run_command(
            [sys.executable, "-c", "import sys; sys.stderr.write('no'); sys.exit(2)"],
            cwd=tmp_path,
            env=dict(os.environ),
            label="sema-app load --workload",
        )


class Online:
    def online(self):
        return None


def test_an_overrun_is_not_retried_as_a_connection_failure():
    overran = {"error": "CommandOverran: sema-app load ran past its 3600 s budget (planned 7201 s)"}
    assert not workloads.connection_failure(Online(), overran)
    legacy = {"error": "TimeoutExpired: Command '[...]' timed out after 3600 seconds"}
    assert not workloads.connection_failure(Online(), legacy)
    network = {"error": "RuntimeError: sema-app org list exited 1: dial tcp: i/o timeout"}
    assert workloads.connection_failure(Online(), network)


def test_a_closed_loop_waiting_on_restarts_plans_its_allowance_per_session():
    """bench-recycle: each session also waits for the previous container's restart."""
    plain = workloads.planned_load_seconds(sessions=31, concurrency=1, session_seconds=2)
    waited = workloads.planned_load_seconds(
        sessions=31, concurrency=1, session_seconds=2, per_session_allowance_s=90
    )
    assert plain == 62 and waited == 31 * 92
    assert workloads.load_budget_seconds(planned=waited, dial_timeout_s=300) > 31 * 92


def test_a_model_artifact_upload_is_never_held_to_the_default_cli_timeout():
    """R7: a 1 GB weights upload from the operator Mac took about 22 minutes."""
    assert workloads.upload_options(observation_only=False, seconds_left=None) == {
        "timeout": workloads.ARTIFACT_UPLOAD_TIMEOUT_S,
        "stop_grace": 10,
    }
    assert workloads.ARTIFACT_UPLOAD_TIMEOUT_S >= 3600
    # Inside a run window it still never outlives the window.
    assert workloads.upload_options(observation_only=False, seconds_left=1200.7) == {
        "timeout": 1200,
        "stop_grace": 10,
    }
    assert workloads.upload_options(observation_only=True, seconds_left=900.2)["timeout"] == 900
    with pytest.raises(TimeoutError):
        workloads.upload_options(observation_only=True, seconds_left=0.5)
