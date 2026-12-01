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
