"""R8 release regressions with a recording target and no cloud calls."""

import json
import sys
from datetime import UTC, datetime
from pathlib import Path
from types import SimpleNamespace

import pytest

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
import report
import target
import workloads


def release_status(app="test", **changes):
    return {
        "app": app,
        "admission_mode": "suspended",
        "traffic_phase": "suspended",
        "open_sessions": 0,
        "ready_replicas": 0,
        "starting_replicas": 0,
        "runtime": {
            "allocations": None,
            "allocations_truncated": False,
            "cleanup_pending_allocations": 0,
        },
        **changes,
    }


def lost_response():
    return target.CommandFailed(
        "could not reach the organization API",
        {
            "class": "connect",
            "phase": "request",
        },
    )


def timed_release(monkeypatch, tmp_path, acknowledge, statuses):
    clock = [0]
    monkeypatch.setattr(
        workloads,
        "time",
        SimpleNamespace(
            monotonic=lambda: clock[0],
            sleep=lambda duration: clock.__setitem__(0, clock[0] + duration),
        ),
    )
    calls = []
    reads = iter(statuses)

    def api(_app, action, *_identity):
        calls.append(action)
        reply = acknowledge if action == "suspend" else next(reads)
        if isinstance(reply, Exception):
            raise reply
        return reply

    stack = SimpleNamespace(
        dir=tmp_path,
        api=api,
        seconds_left=lambda: 40,
        recover_release_access=lambda _, diagnose: {"diagnosed": diagnose},
    )
    run = workloads.Run(SimpleNamespace(stack=stack, org="org"), "test", {"steps": {"deploy": {}}})
    return run, calls


@pytest.mark.parametrize("acknowledge", [{}, lost_response()])
def test_release_recovers_with_reads_and_waits_for_provider_cleanup(
    monkeypatch, tmp_path, acknowledge
):
    run, calls = timed_release(
        monkeypatch,
        tmp_path,
        acknowledge,
        [
            lost_response(),
            release_status(traffic_phase="cleanup_pending"),
            release_status(),
        ],
    )
    run.release()
    assert calls == ["suspend", "status", "status", "status"]
    assert run.outcome["release"]["access"][0]["diagnosed"]
    assert run.outcome["release"]["last_status"]["verified"]


@pytest.mark.parametrize(
    "incomplete",
    [
        release_status(traffic_phase="serving"),
        release_status(app="wrong-app"),
        release_status(open_sessions=1),
        release_status(runtime={}),
        release_status(runtime={"allocations": [], "allocations_truncated": True}),
    ],
)
def test_release_rejects_an_empty_or_partial_read_without_positive_suspension(
    monkeypatch, tmp_path, incomplete
):
    run, calls = timed_release(monkeypatch, tmp_path, {}, [incomplete] * 10)
    with pytest.raises(TimeoutError, match="release was not verified"):
        run.release()
    assert calls.count("suspend") == 1
    assert not run.outcome["release"]["last_status"]["verified"]


def test_suite_stops_after_unverified_release(monkeypatch):
    started = []

    def attempt(_suite, _stack, name, result, **_):
        started.append(name)
        result.update(status="complete", release_error="status unavailable")

    monkeypatch.setattr(workloads, "prepare_workload", lambda _stack: {})
    monkeypatch.setattr(workloads, "run_workload", attempt)
    outcome = {}
    workloads.run_suite(
        SimpleNamespace(faults=frozenset()),
        ("release-canary-first", "release-canary-next"),
        outcome,
    )
    assert started == ["release-canary-first"]
    assert outcome["status"] == "partial"
    assert outcome["safety_stop"] == "workload release unverified"


def test_report_keeps_client_metrics_when_a_live_source_is_unavailable(tmp_path):
    def postgres():
        raise RuntimeError("offline")

    now = datetime.now(UTC).isoformat()
    stub = SimpleNamespace(
        name="test",
        run_id="r8",
        database_top=postgres,
        prometheus_url=lambda: None,
        cloud_metrics=lambda *_: {"test": 1},
        describe=lambda: {},
    )
    load = tmp_path / "load.json"
    load.write_text(
        json.dumps(
            {
                "sessions": [
                    {
                        "outcome": "ok",
                        "queue_wait_ms": 17,
                        "server_setup_ms": {"admission": 2, "total": 3},
                    }
                ],
                "usage": {"clean": True},
            }
        )
    )
    paths = report.write_report(
        stub,
        {
            "window": {"start": now, "end": now},
            "load_reports": [str(load)],
            "steps": {"release_s": 1.2},
        },
        tmp_path,
        "r8",
    )
    data = json.loads(Path(paths["json"]).read_text())
    assert data["client"]["queue_wait_ms"]["p95"] == 17
    assert data["source_errors"] == {"postgres_top": "RuntimeError"}
    assert data["cloud"] == {"test": 1}
    assert "release_s: 1.2" in Path(paths["markdown"]).read_text()
    assert data["client"]["server_setup_ms"]["admission"]["p95"] == 2
    text = Path(paths["markdown"]).read_text()
    assert "| setup.admission_ms | 1 | 2 | 2 | 2 | 2 |" in text
    assert "admission 1/1" in text and "connect 0/1" in text
