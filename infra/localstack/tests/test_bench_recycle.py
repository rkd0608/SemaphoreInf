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
