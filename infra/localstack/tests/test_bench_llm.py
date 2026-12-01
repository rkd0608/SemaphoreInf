"""Plan-23 Phase 2: LLM time to first token and tokens/s, platform vs raw (simulated)."""

import json
import sys
from pathlib import Path
from types import SimpleNamespace

import pytest

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
sys.path.insert(0, str(Path(__file__).resolve().parents[2] / "validation"))
import gpu_workers as gpu
import llm_fixture

RAW = "https://89.169.1.2:8765/v1/completions"


def _session(i, ttft, rate, events=gpu.LLM_MAX_TOKENS):
    return {
        "index": i,
        "attempt": 1,
        "outcome": "ok",
        "queue_wait_ms": 100 + i,
        "timing": {"ttft_ms": ttft, "stream_events": events, "stream_events_per_s": rate},
    }


def _paired(
    path,
    *,
    n=gpu.LLM_SESSIONS,
    bound=False,
    comparison=True,
    short_stream=False,
    disjoint_losses=False,
):
    platform = [_session(i, 30 + i % 3, 200.0) for i in range(n)]
    if short_stream:
        platform[gpu.LLM_WARMUP + 5]["timing"]["stream_events"] = 3
    report = {"sessions": platform, "usage": {}}
    if comparison:
        report["direct_stream"] = {
            "expected_pairs": n,
            "generator_bound": bound,
            "direct_sessions": [_session(i, 25 + i % 3, 210.0) for i in range(n)],
            "platform_minus_direct_ttft_ms": {"samples": n, "p50": 5},
        }
        if disjoint_losses:
            start = gpu.LLM_WARMUP
            for row in platform[start : start + 10]:
                row["outcome"] = "failed"
            for row in report["direct_stream"]["direct_sessions"][start + 10 : start + 20]:
                row["outcome"] = "failed"
    path.write_text(json.dumps(report))


def _run(tmp_path, **report):
    stack = SimpleNamespace(load_client=lambda: {"instance_id": "i-c", "raw_endpoint": RAW})
    run = SimpleNamespace(app="llm", outcome={"steps": {}}, dir=tmp_path, stack=stack)
    deploys, calls = [], []
    run.deploy = lambda **kw: deploys.append(kw)
    run.begin = run.end = lambda: None

    def load(label, **kw):
        path = tmp_path / f"{label}.json"
        _paired(path, **report)
        calls.append((label, kw))
        return path

    run.load = load
    return run, deploys, calls


def test_phase2_workloads_are_registered():
    assert {"bench-llm", "bench-llm-recycle"} <= set(gpu.GPU_WORKLOADS)


def test_bench_llm_is_one_paired_stream_load_against_the_raw_vllm(tmp_path):
    run, deploys, calls = _run(tmp_path)
    gpu.bench_llm(run)
    assert run.fixture == "http_llm" and run.kind == "http_stream"
    # Steady state: the warm replica is reused, so TTFT excludes model load.
    assert deploys[0]["recycle"] == "reuse" and deploys[0]["warm"] == 1
    assert len(calls) == 1
    _, kw = calls[0]
    assert kw["direct_stream_url"] == RAW and kw["concurrency"] == 1
    probe = kw["probe"]
    request = json.loads(probe["request"]["text"])
    # Same output length every session, greedy, streamed: comparable TTFT and token rate.
    assert request["stream"] is True and request["temperature"] == 0
    assert request["max_tokens"] == gpu.LLM_MAX_TOKENS and request["ignore_eos"] is True
    # The exact request the raw container's smoke check sends.
    assert request == llm_fixture.BENCH_REQUEST
    assert probe["stream_timing"] is True
    # Unmeasured warm-up sessions, and slack so one failed session cannot sink the lane.
    assert kw["sessions"] >= gpu.LLM_WARMUP + 100 + 5
    summary = json.loads((tmp_path / "benchmark.json").read_text())
    assert summary["ttft_overhead_ms"]["p50"] == pytest.approx(5)
    measured = gpu.LLM_SESSIONS - gpu.LLM_WARMUP
    assert summary["direct_ttft_ms"]["n"] == summary["proxied_ttft_ms"]["n"] == measured
    assert summary["warmup_sessions"] == gpu.LLM_WARMUP
    assert summary["proxied_tokens_per_s"]["p50"] == 200.0
    assert summary["direct_tokens_per_s"]["p50"] == 210.0
    # Paired deltas are recomputed over the measured (post-warm-up) indices only.
    assert summary["paired"]["platform_minus_direct_ttft_ms"]["n"] == measured
    assert summary["paired"]["platform_minus_direct_ttft_ms"]["p50"] == 5


@pytest.mark.parametrize(
    "report, message",
    [
        ({"comparison": False}, "no direct_stream"),
        ({"bound": True}, "bound"),
        ({"short_stream": True}, "tokens"),
        ({"n": 40}, "need >="),
        ({"disjoint_losses": True}, "paired arm collected 90 samples; need >= 100"),
    ],
)
def test_bench_llm_refuses_an_invalid_comparison(tmp_path, report, message):
    """A warm-up session's short answer is ignored; a measured one fails the lane."""
    run, _, _ = _run(tmp_path, **report)
    with pytest.raises(ValueError, match=message):
        gpu.bench_llm(run)
    assert not (tmp_path / "benchmark.json").exists()


def test_bench_llm_refuses_without_the_in_region_client(tmp_path):
    run = SimpleNamespace(stack=SimpleNamespace(load_client=lambda: None), dir=tmp_path)
    run.deploy = lambda **kw: pytest.fail("deployed without the in-region client")
    with pytest.raises(RuntimeError, match="in-region load client"):
        gpu.bench_llm(run)


def test_bench_llm_recycle_measures_weights_present_restarts(tmp_path):
    stack = SimpleNamespace(load_client=lambda: {"instance_id": "i-c"})
    run = SimpleNamespace(app="llm", outcome={"steps": {}}, dir=tmp_path, stack=stack)
    deploys, calls = [], []
    run.deploy = lambda **kw: deploys.append(kw)
    run.begin = run.end = lambda: None

    def load(label, **kw):
        path = tmp_path / f"{label}.json"
        waits = [9000] + [40000 + i for i in range(gpu.RECYCLE_SESSIONS - 1)]
        sessions = [{"index": i, "outcome": "ok", "queue_wait_ms": w} for i, w in enumerate(waits)]
        path.write_text(json.dumps({"sessions": sessions}))
        calls.append(kw)
        return path

    run.load = load
    gpu.bench_llm_recycle(run)
    assert run.fixture == "http_llm" and deploys[0]["recycle"] == "restart_after_session"
    kw = calls[0]
    assert "direct_stream_url" not in kw and "arrival_interval_ms" not in kw
    assert kw["per_session_allowance_s"] == gpu.LLM_RECYCLE_ALLOWANCE_S
    summary = json.loads((tmp_path / "benchmark.json").read_text())
    assert summary["recycle_hangup_to_admitted_ms"]["n"] == gpu.RECYCLE_SESSIONS - 1
    assert summary["fixture"] == "http_llm"


def test_a_short_answer_during_warm_up_does_not_fail_the_lane(tmp_path):
    run, _, _ = _run(tmp_path)
    path = tmp_path / "w.json"
    _paired(path)
    report = json.loads(path.read_text())
    report["sessions"][0]["timing"]["stream_events"] = 2
    assert gpu.stream_samples(report["sessions"], "ttft_ms")  # warm-up index 0 is skipped
