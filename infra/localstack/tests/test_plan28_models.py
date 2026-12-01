"""Refuse incomplete native model observations before joining campaign evidence."""

import copy
import hashlib
import json
import sys
from datetime import UTC, datetime, timedelta
from pathlib import Path

import pytest

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
from benchmark import recycle_steps_s, rounded
from plan28_campaign import DRAFT, compile_draft
from plan28_lifecycle import RECYCLE_STEPS
from plan28_models import join_model_run, model_receipt
from plan28_staging import plan_digest
from report import percentiles


@pytest.fixture
def native(tmp_path):
    directory = tmp_path / "bench-llm"
    directory.mkdir()
    sessions = [
        {
            "index": i,
            "attempt": 1,
            "session_id": "s" + str(i),
            "outcome": "ok",
            "timing": {"ttft_ms": 25, "stream_events": 128, "stream_events_per_s": 100},
        }
        for i in range(120)
    ]
    direct = copy.deepcopy(sessions)
    for row in direct:
        row.pop("session_id")
        row["timing"]["ttft_ms"] = 20
    load = {
        "sessions": sessions,
        "usage": {"matched": 120, "clean": True},
        "direct_stream": {
            "expected_pairs": 120,
            "generator_bound": False,
            "direct_sessions": direct,
        },
    }
    workload = {
        "transport": "http_stream",
        "concurrency": 1,
        "sessions": 120,
        "app": "llm",
        "org": "org",
    }
    load["workload_sha256"] = hashlib.sha256(json.dumps(workload).encode()).hexdigest()
    summary = {
        "warmup_sessions": 10,
        "max_tokens": 128,
        "paired": {"platform_minus_direct_ttft_ms": rounded(percentiles([5] * 110))},
    }
    row = {
        "status": "complete",
        "benchmark": summary,
        "observation": str(directory / "observation.json"),
        "release": {"verified_at": "2026-12-01T00:00:00Z", "last_status": {"verified": True}},
    }
    for name, value in (
        ("paired.json", load),
        ("paired-workload.json", workload),
        ("benchmark.json", summary),
    ):
        (directory / name).write_text(json.dumps(value))
    return directory, row


def mutate(directory, name, change):
    path = directory / name
    value = json.loads(path.read_text())
    change(value)
    path.write_text(json.dumps(value))


def test_model_timing_recomputes_pairs_and_keeps_broader_gates_open(native):
    directory, row = native
    plan = {"kind": "aws-staging-suite", "inputs": {"run_id": "run"}}
    plan["plan_sha256"] = plan_digest(plan)
    result = {
        "run_id": "run",
        "plan_sha256": plan["plan_sha256"],
        "workloads_requested": ["bench-llm"],
        "workloads": {"bench-llm": row},
        "teardown": {"verified_empty": True},
    }
    report = compile_draft(DRAFT.read_bytes())
    join_model_run(report, json.dumps(plan).encode(), json.dumps(result).encode(), directory.parent)
    case = next(c for c in report["cases"] if c["id"] == "P28-SESSION")
    assert case["model_benchmarks"]["bench-llm"]["paired_ttft_ms"]["n"] == 110
    assert all(c["hosted"]["status"] == "blocked" for c in report["cases"])
    assert not report["launch_ready"]


@pytest.mark.parametrize("fault", ["usage", "repeated_id", "summary", "short_pair", "release"])
def test_model_timing_refuses_false_passes(native, fault):
    directory, row = native
    if fault == "usage":
        mutate(directory, "paired.json", lambda d: d["usage"].update(clean=False))
    elif fault == "repeated_id":
        mutate(directory, "paired.json", lambda d: d["sessions"][1].update(session_id="s0"))
    elif fault == "summary":
        row["benchmark"]["paired"]["platform_minus_direct_ttft_ms"]["p50"] = 99
        (directory / "benchmark.json").write_text(json.dumps(row["benchmark"]))
    elif fault == "short_pair":

        def losses(d):
            for s in d["sessions"][10:20]:
                s["outcome"] = "failed"
            for s in d["direct_stream"]["direct_sessions"][20:30]:
                s["outcome"] = "failed"

        mutate(directory, "paired.json", losses)
    else:
        row["release"]["last_status"]["verified"] = False
    with pytest.raises(ValueError):
        model_receipt(directory, "bench-llm", row)


def test_model_recycle_requires_every_generation_and_accepted_device_release(tmp_path):
    origin = datetime(2026, 12, 1, tzinfo=UTC)
    sessions = [
        {"index": i, "session_id": "s" + str(i), "outcome": "ok", "queue_wait_ms": 1000}
        for i in range(31)
    ]
    for index, session in enumerate(sessions):
        session["first_media_at"] = (origin + timedelta(seconds=index * 2 + 1)).isoformat()
        session["timing"] = {"stream_events": 128}
    attempts = [
        {
            "replica_id": "r1",
            "started_at": (origin + timedelta(seconds=i * 2 + 2)).isoformat(),
            "generation": i + 2,
            "kind": "recycle",
            "outcome": "admittable",
            "ready_seconds": 5,
            "admittable_seconds": 6,
            "steps": [{"name": name, "seconds": 1} for name in RECYCLE_STEPS],
            "release_evidence": {
                "release_baseline_wait": {"accepted": True},
                "release_residue_mib": {"0": 0},
            },
        }
        for i in range(30)
    ]
    summary = {
        "recycle_policy": "restart_after_session",
        "fixture": "http_llm",
        "recycle_hangup_to_admitted_ms": rounded(percentiles([1000] * 30)),
        "recycle_steps_s": {"recycles": 30, "attempts": attempts},
    }
    starts = {"r1": [{k: v for k, v in row.items() if k != "replica_id"} for row in attempts]}
    summary["recycle_steps_s"] = recycle_steps_s(
        starts, since=origin, until=origin + timedelta(minutes=2)
    )
    row = {
        "status": "complete",
        "benchmark": summary,
        "release": {"verified_at": "now", "last_status": {"verified": True}},
    }
    files = {
        "replica-starts.json": starts,
        "recycle.json": {"sessions": sessions, "usage": {"matched": 31, "clean": True}},
        "recycle-workload.json": {
            "transport": "http_stream",
            "concurrency": 1,
            "sessions": 31,
            "org": "org",
            "app": "llm",
        },
        "benchmark.json": summary,
    }
    files["recycle.json"]["workload_sha256"] = hashlib.sha256(
        json.dumps(files["recycle-workload.json"]).encode()
    ).hexdigest()
    for name, value in files.items():
        (tmp_path / name).write_text(json.dumps(value))
    row["window"] = {
        "start": origin.isoformat(),
        "end": (origin + timedelta(minutes=2)).isoformat(),
    }
    assert len(model_receipt(tmp_path, "bench-llm-recycle", row)["generations"]) == 30
    attempts[10]["release_evidence"]["release_baseline_wait"]["accepted"] = False
    summary["recycle_steps_s"] = recycle_steps_s(
        starts, since=origin, until=origin + timedelta(minutes=2)
    )
    (tmp_path / "replica-starts.json").write_text(json.dumps(starts))
    (tmp_path / "benchmark.json").write_text(json.dumps(summary))
    with pytest.raises(ValueError, match="accepted GPU release"):
        model_receipt(tmp_path, "bench-llm-recycle", row)


@pytest.mark.parametrize("fault", [None, "missing_metric", "reuse_id", "reuse_digest"])
def test_model_soak_receipt_requires_resources_and_independent_reuse(tmp_path, fault):
    from concurrency import GROWTH, SERVICES
    from gpu_workers import LLM_SOAK_SESSIONS, llm_soak_observation
    from resilience_faults import BACKLOGS

    origin = datetime(2026, 12, 1, tzinfo=UTC)
    sessions = [
        {
            "index": i,
            "attempt": 1,
            "session_id": "s" + str(i),
            "outcome": "ok",
            "first_media_at": (origin + timedelta(seconds=i * 5)).isoformat(),
            "service_ended_at": (origin + timedelta(seconds=i * 5 + 1)).isoformat(),
            "timing": {"stream_events": 128, "stream_events_per_s": 128},
        }
        for i in range(LLM_SOAK_SESSIONS)
    ]
    workload = {
        "sessions": len(sessions),
        "concurrency": 1,
        "transport": "http_stream",
        "org": "org",
        "app": "llm",
        "probe": {"max_tokens": 128},
    }
    load = {
        "sessions": sessions,
        "generator": {"generator_bound": False},
        "usage": {"matched": len(sessions), "clean": True},
    }
    reuse_workload = {**workload, "sessions": 1}
    reuse = {
        "sessions": [{**sessions[0], "session_id": "reuse"}],
        "usage": {"matched": 1, "clean": True},
    }
    boundary = {
        "processes": {metric: dict.fromkeys(SERVICES, 1) for metric in GROWTH},
        "backlogs": dict.fromkeys(BACKLOGS, 0),
    }
    summary = {
        **llm_soak_observation(load),
        "resource_boundaries": {"before": boundary, "after": copy.deepcopy(boundary)},
    }
    if fault == "missing_metric":
        del summary["resource_boundaries"]["after"]["processes"][next(iter(GROWTH))]
    elif fault == "reuse_id":
        reuse["sessions"][0]["session_id"] = "s0"
    for label, control, result in (("soak", workload, load), ("reuse", reuse_workload, reuse)):
        raw = json.dumps(control).encode()
        (tmp_path / (label + "-workload.json")).write_bytes(raw)
        result["workload_sha256"] = hashlib.sha256(raw).hexdigest()
        if label == "reuse" and fault == "reuse_digest":
            result["workload_sha256"] = "incorrect"
        (tmp_path / (label + ".json")).write_text(json.dumps(result))
    (tmp_path / "model-soak.json").write_text(json.dumps(summary))
    row = {
        "status": "complete",
        "model_soak": summary,
        "release": {"verified_at": "now", "last_status": {"verified": True}},
    }
    if fault:
        with pytest.raises(ValueError):
            model_receipt(tmp_path, "bench-llm-soak", row)
    else:
        receipt = model_receipt(tmp_path, "bench-llm-soak", row)
        assert receipt["samples"] == LLM_SOAK_SESSIONS
        assert len(receipt["session_ids"]) == LLM_SOAK_SESSIONS + 1
