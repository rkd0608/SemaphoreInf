"""Plan-23 Phase 1 recycle: hang-up to next admitted session on a restart_after_session app."""

import json
import sys
from pathlib import Path
from types import SimpleNamespace

import pytest

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
import gpu_workers as gpu


def _report(path, waits, *, outcomes=None):
    sessions = [
        {"index": i, "outcome": (outcomes or {}).get(i, "ok"), "queue_wait_ms": ms}
        for i, ms in enumerate(waits)
    ]
    path.write_text(json.dumps({"sessions": sessions, "usage": {}}))


def _run(tmp_path, waits, **report):
    stack = SimpleNamespace(load_client=lambda: {"instance_id": "i-client"})
    run = SimpleNamespace(app="gpuecho", outcome={"steps": {}}, dir=tmp_path, stack=stack)
    deploys, calls = [], []
    run.deploy = lambda **kw: deploys.append(kw)
    run.begin = run.end = lambda: None

    def load(label, **kw):
        path = tmp_path / f"{label}.json"
        _report(path, waits, **report)
        calls.append((label, kw))
        return path

    run.load = load
    return run, deploys, calls


def test_bench_recycle_is_registered():
    assert "bench-recycle" in gpu.GPU_WORKLOADS


def test_recycle_samples_skip_the_first_session_and_keep_index_order(tmp_path):
    path = tmp_path / "r.json"
    _report(path, [900, 30, 10, 20])
    assert gpu.recycle_wait_ms(path) == (900, [30, 10, 20])


def test_bench_recycle_is_a_closed_loop_on_a_restarting_app(tmp_path):
    waits = [5000] + [1000 + i for i in range(gpu.RECYCLE_SESSIONS - 1)]
    run, deploys, calls = _run(tmp_path, waits)
    gpu.bench_recycle(run)
    assert deploys[0]["recycle"] == "restart_after_session"
    assert deploys[0]["warm"] == 1 and deploys[0]["max_replicas"] == 1
    assert len(calls) == 1
    _, kw = calls[0]
    # No profile and no arrival interval: at concurrency 1 each session starts when the last
    # one hangs up, so its queue wait is hang-up -> next admitted.
    assert kw["concurrency"] == 1 and "profile" not in kw and "arrival_interval_ms" not in kw
    # The generator budget must cover the restarts it waits on, not just 31 x 2 s of service.
    assert kw["per_session_allowance_s"] == gpu.RECYCLE_ALLOWANCE_S > 0
    summary = json.loads((tmp_path / "benchmark.json").read_text())
    dist = summary["recycle_hangup_to_admitted_ms"]
    assert dist["n"] == gpu.RECYCLE_SESSIONS - 1 >= gpu.RECYCLE_MIN_SAMPLES
    assert summary["first_session_admission_ms"] == 5000
    assert summary["recycle_policy"] == "restart_after_session"


def test_bench_recycle_refuses_failed_sessions_and_short_runs(tmp_path):
    run, _, _ = _run(tmp_path, [1] * gpu.RECYCLE_SESSIONS, outcomes={7: "failed"})
    with pytest.raises(ValueError, match="failed"):
        gpu.bench_recycle(run)
    run, _, _ = _run(tmp_path, [1] * (gpu.RECYCLE_MIN_SAMPLES - 5))
    with pytest.raises(ValueError, match="need >="):
        gpu.bench_recycle(run)
    assert not (tmp_path / "benchmark.json").exists()


def test_bench_recycle_refuses_to_measure_from_the_operator_machine(tmp_path):
    run = SimpleNamespace(stack=SimpleNamespace(load_client=lambda: None), dir=tmp_path)
    run.deploy = lambda **kw: pytest.fail("deployed without the in-region client")
    with pytest.raises(RuntimeError, match="in-region load client"):
        gpu.bench_recycle(run)


def _windowed_run(tmp_path, operator):
    waits = [5000] + [1000] * (gpu.RECYCLE_SESSIONS - 1)
    run, _, _ = _run(tmp_path, waits)
    run.stack.allocations = lambda: [{"allocation_id": "alloc-1"}, {"allocation_id": "bad id;rm"}]
    run.stack.operator = operator

    def begin():
        run.outcome["window"] = {"start": "2026-11-27T23:00:00+00:00"}

    def end():
        run.outcome["window"]["end"] = "2026-11-28T00:00:00+00:00"

    run.begin, run.end = begin, end
    return run


def test_bench_recycle_records_where_each_recycle_spent_its_time(tmp_path):
    paths = []

    def operator(method, path):
        paths.append((method, path))
        return {
            "r1": [
                {
                    "kind": "recycle",
                    "started_at": "2026-11-27T23:30:00.000000001Z",
                    "steps": [{"name": "baseline_check", "seconds": 59.9}],
                    "ready_seconds": 61.0,
                    "admittable_seconds": 61.2,
                }
            ]
        }

    gpu.bench_recycle(_windowed_run(tmp_path, operator))
    # Only a well-formed allocation id is ever put in an operator path.
    assert paths == [("GET", "/v1/worker-enrollment/alloc-1/starts")]
    summary = json.loads((tmp_path / "benchmark.json").read_text())
    steps = summary["recycle_steps_s"]
    assert steps["recycles"] == 1 and steps["steps"]["baseline_check"]["p50"] == 59.9
    assert "found 1 of" in summary["recycle_steps_error"]  # one recycle in the fake, 30 expected
    assert json.loads((tmp_path / "replica-starts.json").read_text())["alloc-1/r1"]


def test_a_failed_recycle_step_read_is_reported_and_never_fails_the_lane(tmp_path):
    def operator(method, path):
        raise RuntimeError("operator call failed")

    gpu.bench_recycle(_windowed_run(tmp_path, operator))
    summary = json.loads((tmp_path / "benchmark.json").read_text())
    assert summary["recycle_steps_s"] is None
    assert "operator call failed" in summary["recycle_steps_error"]
    assert summary["recycle_hangup_to_admitted_ms"]["n"] == gpu.RECYCLE_SESSIONS - 1


def test_one_unreadable_allocation_keeps_the_others_and_flags_the_shortfall(tmp_path):
    def operator(method, path):
        if "alloc-1" in path:
            raise RuntimeError("404 allocation has no revision")
        return {
            "r1": [
                {
                    "kind": "recycle",
                    "started_at": "2026-11-27T23:30:00.5Z",
                    "steps": [],
                    "ready_seconds": 8.0,
                    "admittable_seconds": None,
                }
            ]
        }

    run = _windowed_run(tmp_path, operator)
    run.stack.allocations = lambda: [{"allocation_id": "alloc-1"}, {"allocation_id": "alloc-2"}]
    gpu.bench_recycle(run)
    summary = json.loads((tmp_path / "benchmark.json").read_text())
    assert summary["recycle_steps_s"]["recycles"] == 1
    assert summary["recycle_steps_s"]["admittable_s"] is None
    assert "alloc-1" in summary["recycle_steps_error"]
    assert f"found 1 of {gpu.RECYCLE_SESSIONS - 1}" in summary["recycle_steps_error"]
    assert "alloc-2/r1" in json.loads((tmp_path / "replica-starts.json").read_text())


def test_recycle_capture_keeps_all_generations_beyond_the_api_window(tmp_path):
    captured = {}
    latest = []
    run = _windowed_run(tmp_path, lambda _method, _path: {"r1": latest})
    run.begin()
    # An in-progress cycle initially carries the prior generation. Its stable
    # start timestamp must replace that snapshot when readiness increments it.
    latest[:] = [
        {
            "kind": "recycle",
            "generation": 1,
            "outcome": "in_progress",
            "started_at": "2026-11-27T23:01:00Z",
            "steps": [],
        }
    ]
    gpu.collect_recycle_steps(run, captured=captured)
    for index in range(30):
        start = {
            "kind": "recycle",
            "generation": index + 2,
            "outcome": "admittable",
            "started_at": f"2026-11-27T23:{index + 1:02d}:00Z",
            "steps": [{"name": "application_startup", "seconds": 1}],
            "ready_seconds": 1,
            "admittable_seconds": 1.1,
        }
        latest[:] = [*latest, start][-4:]
        # The API replaces the in-progress snapshot at this same started_at.
        if index == 0:
            latest[:] = [start]
        gpu.collect_recycle_steps(run, captured=captured)
    run.end()
    summary, error = gpu.collect_recycle_steps(run, captured=captured, expected=30)
    assert error is None
    assert summary["recycles"] == 30
    assert len(summary["attempts"]) == 30
    assert [row["generation"] for row in summary["attempts"]] == list(range(2, 32))
    saved = json.loads((tmp_path / "replica-starts.json").read_text())
    assert len(saved["alloc-1/r1"]) == 30
