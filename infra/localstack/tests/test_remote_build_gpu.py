"""The GPU companion requires an actual selected model/device path and metered output."""

import copy
import hashlib
import json
import sys
from datetime import UTC, datetime, timedelta
from pathlib import Path
from types import SimpleNamespace

import pytest

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
sys.path.insert(0, str(Path(__file__).resolve().parents[2] / "validation"))
import gpu_workers as gpu
import llm_fixture
from remote_build import gpu_reply, validate_gpu_controls
from staging_suite import unservable
from test_gpu_workers import evidence


def frozen_gpu(tmp_path):
    """Synthetic frozen model files with the existing real-device receipt shape."""
    e = evidence()
    pre = {**e["preflight"], "environment": "real GPU", "cleanup_verified": True}
    model = {"image": "docker.io/vllm/vllm-openai@sha256:" + "a" * 64}
    weights = tmp_path / "bundles/http_llm"
    weights.mkdir(parents=True)
    (weights / "model").write_bytes(b"model-fixture")
    spec = {
        "gpu": {"type": "L40S", "count": 1},
        "protocol": "http_stream",
        "command": llm_fixture.COMMAND,
        "env": llm_fixture.ENV,
        "artifacts": {
            "files": [
                {
                    "path": "model",
                    "size": 13,
                    "sha256": "sha256:" + hashlib.sha256(b"model-fixture").hexdigest(),
                }
            ]
        },
    }
    (tmp_path / "http_llm-spec.json").write_text(json.dumps(spec))
    (tmp_path / "model-manifest.json").write_text(json.dumps({"models": {"http_llm": model}}))
    artifacts = {
        n: hashlib.sha256((tmp_path / n).read_bytes()).hexdigest()
        for n in ("http_llm-spec.json", "model-manifest.json")
    }
    return {
        "inputs": {
            "capacity": {"nebius_gpu": True},
            "agent_sha256": pre["agent_sha256"],
            "r7_preflight": pre,
            "nebius": {
                "gpu": spec["gpu"],
                "image_id": pre["image_id"],
                "gpu_profile_sha256": pre["profile_sha256"],
            },
        },
        "fixtures": {
            "http_llm": {"spec": "http_llm-spec.json", "artifact_source": "bundles/http_llm"}
        },
        "artifacts": artifacts,
        "plan29_remote_build_gpu": {
            "base_image": model["image"],
            "fixture_spec_sha256": artifacts["http_llm-spec.json"],
            "model_manifest_sha256": artifacts["model-manifest.json"],
        },
    }


@pytest.mark.parametrize(
    "failure", [None, "cpu", "simulated", "device", "base", "spec", "weights", "model"]
)
def test_remote_gpu_preflight_refuses_fallback_or_drift(tmp_path, failure):
    plan = frozen_gpu(tmp_path)
    if failure == "cpu":
        plan["inputs"]["capacity"]["nebius_gpu"] = False
    elif failure == "simulated":
        plan["inputs"]["r7_preflight"]["environment"] = "simulated"
    elif failure == "device":
        plan["inputs"]["r7_preflight"]["cdi_uuid"] = "different"
    elif failure == "base":
        plan["plan29_remote_build_gpu"]["base_image"] = "vllm:latest"
    elif failure == "weights":
        (tmp_path / "bundles/http_llm/model").write_bytes(b"model-drift!!")
    elif failure in ("spec", "model"):
        (
            tmp_path / ("http_llm-spec.json" if failure == "spec" else "model-manifest.json")
        ).write_text("{}")
    if failure:
        with pytest.raises(ValueError):
            validate_gpu_controls(plan, tmp_path)
    else:
        assert validate_gpu_controls(plan, tmp_path) == plan["plan29_remote_build_gpu"]
        assert unservable(plan["inputs"], ["remote-build-gpu"]) is None
        plan["inputs"]["capacity"]["nebius_gpu"] = False
        assert unservable(plan["inputs"], ["remote-build-gpu"])[0] == "remote-build-gpu"


@pytest.mark.parametrize(
    "failure",
    [None, "simulated", "wrong-device", "events", "usage", "retry", "old-output", "moved"],
)
def test_model_receipt_requires_generated_output_exact_usage_and_stable_real_device(
    tmp_path, monkeypatch, failure
):
    started = datetime.now(UTC)
    e = evidence()
    e["environment"] = "real GPU"
    report = {
        "sessions": [
            {
                "outcome": "ok",
                "attempt": 1,
                "session_id": "session",
                "first_media_at": (started + timedelta(seconds=1)).isoformat(),
                "timing": {"stream_events": 128},
            }
        ],
        "usage": {"clean": True, "matched": 1},
    }
    if failure == "simulated":
        e["environment"] = "simulated"
    elif failure == "wrong-device":
        e["worker"]["gpu"]["gpus"][0]["name"] = "fake"
    elif failure == "events":
        report["sessions"][0]["timing"]["stream_events"] = 0
    elif failure == "usage":
        report["usage"]["matched"] = 0
    elif failure == "retry":
        report["sessions"][0]["attempt"] = 2
    elif failure == "old-output":
        report["sessions"][0]["first_media_at"] = (started - timedelta(seconds=1)).isoformat()
    path = tmp_path / "reply.json"
    path.write_text(json.dumps(report))
    samples = iter(
        [
            {"worker": "worker", "generation": 1},
            {"worker": "moved" if failure == "moved" else "worker", "generation": 1},
        ]
    )
    monkeypatch.setattr(gpu, "reader_for", lambda run: None)
    monkeypatch.setattr(gpu, "snapshot", lambda *a, **kw: next(samples))
    monkeypatch.setattr(gpu, "base_evidence", lambda *a: copy.deepcopy(e))
    run = SimpleNamespace(load=lambda *a, **kw: path)
    if failure:
        with pytest.raises(ValueError):
            gpu_reply(run, started)
    else:
        result = gpu_reply(run, started)
        assert result["session"]["session_id"] == "session"
        assert result["gpu_after"]["worker"] == "worker"
        assert result["invocation_to_useful_s"] == 1
