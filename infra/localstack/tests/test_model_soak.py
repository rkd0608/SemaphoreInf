"""Check the useful-output hour against client-observed streaming records."""

import sys
from datetime import UTC, datetime, timedelta
from pathlib import Path
from types import SimpleNamespace

import pytest

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
sys.path.insert(0, str(Path(__file__).resolve().parents[2] / "validation"))
import gpu_workers as gpu


@pytest.fixture
def hour():
    start = datetime(2026, 12, 1, tzinfo=UTC)
    return {
        "generator": {"generator_bound": False},
        "sessions": [
            {
                "index": i,
                "attempt": 1,
                "outcome": "ok",
                "first_media_at": (start + timedelta(seconds=i * 5)).isoformat(),
                "service_ended_at": (start + timedelta(seconds=i * 5 + 1)).isoformat(),
                "timing": {"stream_events": 128, "stream_events_per_s": 128},
            }
            for i in range(gpu.LLM_SOAK_SESSIONS)
        ],
    }


def test_model_soak_qualifies_full_cadenced_hour(hour):
    observed = gpu.llm_soak_observation(hour)
    assert observed["useful_output_span_s"] == 3610
    assert observed["maximum_request_output_gap_s"] == 5


@pytest.mark.parametrize(
    "fault", ["short", "stall", "missing", "failed", "retry", "tokens", "bound"]
)
def test_model_soak_refuses_incomplete_output(hour, fault):
    if fault == "short":
        start = datetime(2026, 12, 1, tzinfo=UTC)
        for i, row in enumerate(hour["sessions"]):
            row["first_media_at"] = (start + timedelta(seconds=i)).isoformat()
            row["service_ended_at"] = (start + timedelta(seconds=i + 0.5)).isoformat()
    elif fault == "stall":
        hour["sessions"][50]["first_media_at"] = hour["sessions"][52]["first_media_at"]
    elif fault == "missing":
        hour["sessions"].pop()
    elif fault == "failed":
        hour["sessions"][50]["outcome"] = "disconnected"
    elif fault == "retry":
        hour["sessions"][50]["attempt"] = 2
    elif fault == "tokens":
        hour["sessions"][50]["timing"]["stream_events"] = 12
    else:
        hour["generator"]["generator_bound"] = True
    with pytest.raises(ValueError):
        gpu.llm_soak_observation(hour)


def test_model_soak_refuses_without_in_region_client():
    run = SimpleNamespace(stack=SimpleNamespace(load_client=lambda: None))
    with pytest.raises(RuntimeError, match="in-region"):
        gpu.bench_llm_soak(run)


def test_registered_model_soak_runs_the_frozen_schedule_and_a_separate_reuse_probe(
    tmp_path, monkeypatch, hour
):
    import json

    import concurrency
    import resilience_faults

    monkeypatch.setattr(concurrency, "metric_windows", lambda *args, **kwargs: {"heap": {"api": 1}})
    monkeypatch.setattr(resilience_faults, "backlog_window", lambda *args, **kwargs: {"pending": 0})
    calls, deployments = [], []
    run = SimpleNamespace(
        stack=SimpleNamespace(load_client=lambda: {"instance_id": "client"}),
        dir=tmp_path,
        outcome={},
        begin=lambda: None,
        end=lambda: None,
        checkpoint=lambda: None,
        deploy=lambda **kwargs: deployments.append(kwargs),
    )

    def load(label, **kwargs):
        calls.append((label, kwargs))
        data = (
            hour
            if label == "soak"
            else {"sessions": [{"outcome": "ok", "timing": {"stream_events": 128}}]}
        )
        path = tmp_path / (label + ".json")
        path.write_text(json.dumps(data))
        return path

    run.load = load
    gpu.GPU_WORKLOADS["bench-llm-soak"](run)
    assert deployments[0]["recycle"] == "reuse"
    assert calls[0][1]["sessions"] == gpu.LLM_SOAK_SESSIONS
    assert calls[0][1]["session_seconds"] == 4
    assert calls[0][1]["arrival_interval_ms"] == 5000
    assert calls[1][0] == "reuse" and calls[1][1]["sessions"] == 1
    assert (tmp_path / "model-soak.json").is_file()
    assert run.outcome["model_soak"]["useful_output_span_s"] >= 3600


def declared_hour(concurrency):
    """N streams, each asking every five seconds, interleaved as the scheduler offers them."""
    start = datetime(2026, 12, 1, tzinfo=UTC)
    step = 5 / concurrency
    return {
        "generator": {"generator_bound": False},
        "sessions": [
            {
                "index": i,
                "attempt": 1,
                "outcome": "ok",
                "first_media_at": (start + timedelta(seconds=i * step)).isoformat(),
                "service_ended_at": (start + timedelta(seconds=i * step + 1)).isoformat(),
                "timing": {"stream_events": 128, "stream_events_per_s": 128},
            }
            for i in range(gpu.LLM_SOAK_SESSIONS * concurrency)
        ],
    }


def test_declared_concurrency_soak_scales_the_schedule_not_the_hour():
    observed = gpu.llm_soak_observation(declared_hour(8), concurrency=8)
    assert observed["concurrency"] == 8
    assert observed["sessions"] == gpu.LLM_SOAK_SESSIONS * 8
    assert observed["useful_output_span_s"] >= 3600
    # The concurrency-1 schedule is not enough sessions for the declared hour.
    with pytest.raises(ValueError):
        gpu.llm_soak_observation(declared_hour(1), concurrency=8)


def test_registered_declared_soak_deploys_and_loads_at_the_declared_concurrency(
    tmp_path, monkeypatch
):
    import json

    import concurrency
    import resilience_faults

    monkeypatch.setattr(concurrency, "metric_windows", lambda *args, **kwargs: {"heap": {"api": 1}})
    monkeypatch.setattr(resilience_faults, "backlog_window", lambda *args, **kwargs: {"pending": 0})
    n = gpu.M0_LLM_DECLARED_CONCURRENCY
    calls, deployments = [], []
    run = SimpleNamespace(
        stack=SimpleNamespace(load_client=lambda: {"instance_id": "client"}),
        dir=tmp_path,
        outcome={},
        begin=lambda: None,
        end=lambda: None,
        checkpoint=lambda: None,
        deploy=lambda **kwargs: deployments.append(kwargs),
    )

    def load(label, **kwargs):
        calls.append((label, kwargs))
        data = (
            declared_hour(n)
            if label == "soak"
            else {"sessions": [{"outcome": "ok", "timing": {"stream_events": 128}}]}
        )
        path = tmp_path / (label + ".json")
        path.write_text(json.dumps(data))
        return path

    run.load = load
    gpu.GPU_WORKLOADS["m0-llm-soak-declared"](run)
    assert deployments[0]["sessions_per_replica"] == n
    assert calls[0][1]["concurrency"] == n
    assert calls[0][1]["sessions"] == gpu.LLM_SOAK_SESSIONS * n
    assert calls[0][1]["arrival_interval_ms"] == 5000 // n
    assert (tmp_path / "model-soak-declared.json").is_file()
    assert run.outcome["model_soak_declared"]["concurrency"] == n


def test_a_soak_that_stops_early_keeps_how_far_it_got(tmp_path, monkeypatch):
    """Plan 31 M0: attempt 6 lost its final report; the journal now says what it delivered."""
    import json

    import concurrency
    import resilience_faults

    monkeypatch.setattr(concurrency, "metric_windows", lambda *args, **kwargs: {"heap": {"api": 1}})
    monkeypatch.setattr(resilience_faults, "backlog_window", lambda *args, **kwargs: {"pending": 0})
    start = datetime(2026, 12, 1, tzinfo=UTC)
    rows = [
        {
            "index": i,
            "outcome": "ok",
            "first_media_at": (start + timedelta(seconds=5 * i)).isoformat(),
        }
        for i in range(280)
    ] + [{"index": 280, "outcome": "disconnected", "reason": "stream ended", "session_id": "s-280"}]
    run = SimpleNamespace(
        stack=SimpleNamespace(load_client=lambda: {"instance_id": "client"}),
        dir=tmp_path,
        outcome={},
        begin=lambda: None,
        end=lambda: None,
        checkpoint=lambda: None,
        deploy=lambda **kwargs: None,
    )

    def load(label, **kwargs):
        # The client was killed: a journal, a half-written last line, and no report.
        lines = [json.dumps(row) for row in rows] + ['{"index": 281, "outc']
        (tmp_path / "soak.sessions.jsonl").write_text("\n".join(lines))
        raise RuntimeError("sema-app load exited 124")

    run.load = load
    with pytest.raises(RuntimeError, match="124"):
        gpu.bench_llm_soak(run)
    progress = run.outcome["model_soak_progress"]
    assert progress["sessions_finished"] == 281
    assert progress["outcomes"] == {"ok": 280, "disconnected": 1}
    assert progress["useful_output_span_s"] == 279 * 5
    assert progress["first_failures"][0]["session_id"] == "s-280"
    assert progress["resource_boundaries"]["after"]
    assert (tmp_path / "model-soak-progress.json").is_file()


def test_model_soak_accepts_a_stream_with_two_tokens_in_one_delta(hour):
    """M0: vLLM merged two tokens into one delta once in 723 streams (127 events, 128 tokens)."""
    hour["sessions"][208]["timing"]["stream_events"] = 127
    gpu.llm_soak_observation(hour)
    hour["sessions"][208]["timing"]["stream_events"] = 129
    with pytest.raises(ValueError, match="fixture-qualified"):
        gpu.llm_soak_observation(hour)
