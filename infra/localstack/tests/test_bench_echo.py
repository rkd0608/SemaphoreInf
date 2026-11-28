"""Plan-23 bench-echo workload: direct-vs-proxied echo overhead (simulated)."""

import json
import sys
from pathlib import Path
from types import SimpleNamespace

import pytest

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
import gpu_workers as gpu


def _write_report(path, samples):
    path.write_text(
        json.dumps(
            {
                "sessions": [
                    {"session_id": f"s{i}", "outcome": "ok", "timing": {"matched_echo_ms": ms}}
                    for i, ms in enumerate(samples)
                ],
                "usage": {},
            }
        )
    )


def test_bench_echo_is_registered_as_a_suite_workload():
    assert "bench-echo" in gpu.GPU_WORKLOADS


def test_matched_echo_ms_extracts_only_served_sessions(tmp_path):
    path = tmp_path / "load.json"
    path.write_text(
        json.dumps(
            {
                "sessions": [
                    {"outcome": "ok", "timing": {"matched_echo_ms": 10}},
                    {"outcome": "refused", "timing": {}},
                    {"outcome": "ok", "timing": {"matched_echo_ms": 30}},
                ]
            }
        )
    )
    assert gpu.matched_echo_ms(path) == [10, 30]


def _paired_report(path, direct, proxied, *, bound=False, comparison=True):
    sessions = lambda xs: [  # noqa: E731
        {"index": i, "outcome": "ok", "timing": {"matched_echo_ms": ms}} for i, ms in enumerate(xs)
    ]
    report = {"sessions": sessions(proxied), "usage": {}}
    if comparison:
        report["direct_websocket"] = {
            "expected_pairs": len(proxied),
            "generator_bound": bound,
            "direct_sessions": sessions(direct),
            "platform_minus_direct_echo_ms": {"samples": len(proxied), "p50": 2},
        }
    path.write_text(json.dumps(report))


def _bench_run(tmp_path, **report):
    stack = SimpleNamespace(load_client=lambda: {"instance_id": "i-client"})
    run = SimpleNamespace(app="gpuecho", outcome={"steps": {}}, dir=tmp_path, stack=stack)
    run.deploy = lambda **kw: None
    run.begin = run.end = lambda: None
    calls = []

    def load(label, **kw):
        path = tmp_path / f"{label}.json"
        _paired_report(path, list(range(100)), [v + 2 for v in range(100)], **report)
        calls.append((label, kw))
        return path

    run.load = load
    return run, calls


def test_bench_echo_is_one_paired_load_and_writes_the_overhead(tmp_path, monkeypatch):
    monkeypatch.setattr(gpu, "raw_endpoint", lambda run: "wss://raw.example:8765/echo")
    run, calls = _bench_run(tmp_path)
    gpu.bench_echo(run)

    summary = json.loads((tmp_path / "benchmark.json").read_text())
    assert summary["overhead_ms"] == {"p50": 2, "p95": 2, "p99": 2}
    assert summary["direct_ms"]["n"] == 100 and summary["proxied_ms"]["n"] == 100
    assert summary["paired"]["platform_minus_direct_echo_ms"]["p50"] == 2
    # ONE load: the platform pass, then the same seeded schedule against the raw container.
    assert len(calls) == 1
    label, kw = calls[0]
    assert kw["direct_websocket_url"] == "wss://raw.example:8765/echo"
    assert "gateway_url" not in kw
    assert kw["profile"] == {"arrival": "fixed", "seed": gpu.BENCH_SEED}
    # Arrivals are spaced wider than a session at concurrency 1, so none is generator-limited.
    assert kw["arrival_interval_ms"] > kw["session_seconds"] * 1000 and kw["concurrency"] == 1


@pytest.mark.parametrize(
    "report, message", [({"comparison": False}, "no direct_websocket"), ({"bound": True}, "bound")]
)
def test_bench_echo_refuses_an_invalid_comparison(tmp_path, monkeypatch, report, message):
    monkeypatch.setattr(gpu, "raw_endpoint", lambda run: "wss://raw.example:8765/echo")
    run, _ = _bench_run(tmp_path, **report)
    with pytest.raises(ValueError, match=message):
        gpu.bench_echo(run)
    assert not (tmp_path / "benchmark.json").exists()


def test_bench_echo_refuses_to_measure_from_the_operator_machine(tmp_path):
    """Plan 23 rule 1: without the in-region client, nothing is deployed or measured."""
    stack = SimpleNamespace(load_client=lambda: None)
    run = SimpleNamespace(app="gpuecho", outcome={"steps": {}}, dir=tmp_path, stack=stack)
    run.deploy = lambda **kw: pytest.fail("deployed without the in-region client")
    with pytest.raises(RuntimeError, match="in-region load client"):
        gpu.bench_echo(run)


def test_the_direct_arm_dials_the_live_raw_container_the_client_recorded():
    frozen = SimpleNamespace(inputs={"benchmark": {"raw_endpoint": "ws://old:8765/echo"}})
    live = {"instance_id": "i", "raw_endpoint": "wss://new:8765/echo"}
    run = SimpleNamespace(stack=SimpleNamespace(load_client=lambda: live, runner=frozen))
    assert gpu.raw_endpoint(run) == "wss://new:8765/echo"
    run.stack.load_client = lambda: None
    assert gpu.raw_endpoint(run) == "ws://old:8765/echo"
