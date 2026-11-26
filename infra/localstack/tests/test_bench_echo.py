"""Plan-23 bench-echo workload: direct-vs-proxied echo overhead (simulated)."""

import json
import sys
from pathlib import Path
from types import SimpleNamespace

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


def test_bench_echo_writes_benchmark_json_with_overhead(tmp_path, monkeypatch):
    direct, proxied = list(range(100)), [v + 2 for v in range(100)]

    monkeypatch.setattr(gpu, "raw_endpoint", lambda run: "wss://raw.example:9000")
    run = SimpleNamespace(app="gpuecho", outcome={"steps": {}}, dir=tmp_path)
    run.deploy = lambda **kw: None
    run.begin = run.end = lambda: None
    seen = {}

    def load(label, **kw):
        path = tmp_path / f"{label}.json"
        _write_report(path, direct if label == "direct" else proxied)
        seen[label] = kw
        run.outcome.setdefault("load_reports", []).append(str(path))
        return path

    run.load = load
    gpu.bench_echo(run)

    summary = json.loads((tmp_path / "benchmark.json").read_text())
    assert summary["overhead_ms"] == {"p50": 2, "p95": 2, "p99": 2}
    assert summary["direct_ms"]["n"] == 100 and summary["proxied_ms"]["n"] == 100
    # The direct arm dials the raw same-GPU container; the proxied arm uses the gateway.
    assert seen["direct"]["gateway_url"] == "wss://raw.example:9000"
    assert "gateway_url" not in seen["proxied"]
