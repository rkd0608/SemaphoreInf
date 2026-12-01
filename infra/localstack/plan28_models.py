"""Join existing model benchmark artifacts to scoped Plan 28 assertions."""

import hashlib
import json
import math
from pathlib import Path

from benchmark import _instant, recycle_steps_s, require_minimum, rounded
from gpu_workers import (
    LLM_MAX_TOKENS,
    LLM_WARMUP,
    llm_soak_observation,
    measured,
    recycle_wait_ms,
    stream_samples,
)
from plan28_lifecycle import RECYCLE_STEPS, validate_start
from plan28_staging import _object
from report import percentiles


def _read(directory, name, hashes):
    raw = (directory / name).read_bytes()
    hashes[name] = hashlib.sha256(raw).hexdigest()
    return json.loads(raw)


def model_receipt(directory, name, row):
    """Recompute timing from native client records and require workload release."""
    if name not in ("bench-llm", "bench-llm-recycle", "bench-llm-soak"):
        raise ValueError("Unsupported model benchmark")
    directory = Path(directory)
    release = _object(row.get("release"))
    if (
        row.get("status") != "complete"
        or "attempts" in row
        or row.get("release_error")
        or not release.get("verified_at")
        or _object(release.get("last_status")).get("verified") is not True
    ):
        raise ValueError("Model workload needs one completed attempt and verified release")
    hashes = {}
    label = {"bench-llm": "paired", "bench-llm-recycle": "recycle", "bench-llm-soak": "soak"}[name]
    load = _read(directory, label + ".json", hashes)
    workload = _read(directory, label + "-workload.json", hashes)
    summary = _read(
        directory, "model-soak.json" if name == "bench-llm-soak" else "benchmark.json", hashes
    )
    if (
        workload.get("transport") != "http_stream"
        or workload.get("concurrency") != 1
        or not workload.get("org")
        or not workload.get("app")
        or workload.get("sessions") != len(load.get("sessions", []))
        or load.get("workload_sha256") != hashes[label + "-workload.json"]
        or summary != row.get("model_soak" if name == "bench-llm-soak" else "benchmark")
    ):
        raise ValueError("Model receipt differs from the executed workload")
    sessions = load["sessions"]
    indices = [s.get("index") for s in sessions]
    if indices != list(range(workload["sessions"])):
        raise ValueError("Model load lacks ordered distinct attempt indices")
    ids = [s.get("session_id") for s in sessions]
    usage = _object(load.get("usage"))
    if (
        not all(ids)
        or len(set(ids)) != len(ids)
        or usage.get("matched") != len(ids)
        or usage.get("clean") is not True
        or any(
            usage.get(k)
            for k in (
                "missing",
                "duplicate",
                "duplicate_attempt_ids",
                "unattributed",
                "unexpected_connected",
                "unexpected_unconnected",
                "read_failed",
            )
        )
    ):
        raise ValueError("Model session usage is incomplete")
    if name == "bench-llm":
        comparison = _object(load.get("direct_stream"))
        if comparison.get("generator_bound") or comparison.get("expected_pairs") != len(sessions):
            raise ValueError("Model comparison lacks unbound paired execution")
        direct = comparison.get("direct_sessions") or []
        if [s.get("index") for s in direct] != indices:
            raise ValueError("Model direct arm lacks the same attempt indices")
        # Apply the fixture's token-length checks to every measured successful stream.
        for arm in (sessions, direct):
            stream_samples(arm, "ttft_ms")
        platform_by, direct_by = measured(sessions), measured(direct)
        pairs = []
        for index in sorted(platform_by.keys() & direct_by.keys()):
            values = [by[index]["timing"].get("ttft_ms") for by in (platform_by, direct_by)]
            if all(type(v) in (int, float) and math.isfinite(v) and v >= 0 for v in values):
                pairs.append(values[0] - values[1])
        distribution = percentiles(pairs)
        require_minimum(distribution, arm="paired", minimum_samples=100)
        observed = rounded(distribution)
        if (
            summary.get("warmup_sessions") != LLM_WARMUP
            or summary.get("max_tokens") != LLM_MAX_TOKENS
            or _object(summary.get("paired")).get("platform_minus_direct_ttft_ms") != observed
        ):
            raise ValueError("Model summary differs from recomputed matched TTFT")
        evidence = {"paired_ttft_ms": observed}
    elif name == "bench-llm-soak":
        from concurrency import GROWTH, SERVICES
        from resilience_faults import BACKLOGS

        evidence = llm_soak_observation(load)
        if any(summary.get(key) != value for key, value in evidence.items()):
            raise ValueError("Model soak summary differs from the native client records")
        reuse = _read(directory, "reuse.json", hashes)
        reuse_workload = _read(directory, "reuse-workload.json", hashes)
        again = reuse.get("sessions") or []
        if (
            len(again) != 1
            or again[0].get("outcome") != "ok"
            or _object(again[0].get("timing")).get("stream_events") != LLM_MAX_TOKENS
            or _object(reuse.get("usage")).get("clean") is not True
            or _object(reuse.get("usage")).get("matched") != 1
            or reuse.get("workload_sha256") != hashes["reuse-workload.json"]
            or reuse_workload.get("sessions") != 1
            or any(
                reuse_workload.get(key) != workload.get(key)
                for key in ("org", "app", "transport", "probe")
            )
            or not again[0].get("session_id")
            or again[0]["session_id"] in ids
        ):
            raise ValueError("Model soak lacks a successful settled reuse probe")
        ids.append(again[0]["session_id"])
        boundaries = _object(summary.get("resource_boundaries"))
        for boundary in ("before", "after"):
            sample = _object(boundaries.get(boundary))
            if not sample.get("processes") or not sample.get("backlogs") or sample.get("errors"):
                raise ValueError("Model soak lacks resource and backlog observations")
            processes = sample["processes"]
            if (
                not set(GROWTH) <= processes.keys()
                or not set(BACKLOGS) <= sample["backlogs"].keys()
                or any(set(processes[metric]) != set(SERVICES) for metric in GROWTH)
                or any(
                    type(value) not in (int, float) or not math.isfinite(value) or value < 0
                    for value in [
                        *sample["backlogs"].values(),
                        *(value for metric in GROWTH for value in processes[metric].values()),
                    ]
                )
            ):
                raise ValueError("Model soak resource observations are incomplete")
        evidence["resource_boundaries"] = boundaries
    else:
        _, waits = recycle_wait_ms(directory / "recycle.json")
        distribution = percentiles(waits)
        require_minimum(distribution, arm="recycle", minimum_samples=30)
        steps = _object(summary.get("recycle_steps_s"))
        starts = _read(directory, "replica-starts.json", hashes)
        window = row.get("window") or {}
        recomputed = recycle_steps_s(
            starts, since=_instant(window["start"]), until=_instant(window["end"])
        )
        if steps != recomputed:
            raise ValueError("Model recycle summary differs from its raw generation records")
        attempts = steps.get("attempts") or []
        last_output = _instant(sessions[-1]["first_media_at"])
        measured_attempts = [
            attempt for attempt in attempts if _instant(attempt["started_at"]) <= last_output
        ]
        if (
            summary.get("recycle_policy") != "restart_after_session"
            or summary.get("fixture") != "http_llm"
            or summary.get("recycle_hangup_to_admitted_ms") != rounded(distribution)
            or summary.get("recycle_steps_error")
            or steps.get("recycles") != len(attempts)
            or len(measured_attempts) != len(waits)
            or any(
                _object(session.get("timing")).get("stream_events") != LLM_MAX_TOKENS
                for session in sessions
            )
        ):
            raise ValueError("Model recycle lacks complete phase evidence")
        identities = []
        for attempt in measured_attempts:
            identities.append((attempt.get("replica_id"), attempt.get("generation")))
            if (
                not attempt.get("replica_id")
                or type(attempt.get("generation")) is not int
                or attempt["generation"] < 2
                or attempt.get("outcome") != "admittable"
                or attempt.get("admittable_seconds") is None
                or not attempt.get("release_evidence")
            ):
                raise ValueError("Model recycle lacks generation or release evidence")
            validate_start(attempt, "recycle", attempt["generation"])
            phases = [step["name"] for step in attempt["steps"]]
            if phases not in (
                RECYCLE_STEPS,
                [*RECYCLE_STEPS[:3], "device_processes", *RECYCLE_STEPS[3:]],
            ):
                raise ValueError("Model recycle lacks the full cleanup phase sequence")
            release = attempt["release_evidence"]
            if _object(release.get("release_baseline_wait")).get(
                "accepted"
            ) is not True or not release.get("release_residue_mib"):
                raise ValueError("Model recycle lacks accepted GPU release and residue")
        if len(set(identities)) != len(identities):
            raise ValueError("Model recycle repeats a generation")
        evidence = {"recycle_wait_ms": rounded(distribution), "generations": identities}
    return {
        "workload": name,
        "scope": "Native HTTP LLM benchmark with checked output and verified workload release",
        "sha256": hashes,
        "samples": len(sessions),
        "session_ids": ids,
        **evidence,
    }


def join_model_run(report, plan_raw, result_raw, directory):
    """Attach exact-plan native artifacts while keeping broader hosted gates explicit."""
    from plan28_staging import plan_digest

    plan, result = json.loads(plan_raw), json.loads(result_raw)
    digest = plan_digest(plan)
    if (
        plan.get("kind") != "aws-staging-suite"
        or plan.get("plan_sha256") != digest
        or result.get("plan_sha256") != digest
        or result.get("run_id") != _object(plan.get("inputs")).get("run_id")
        or not result.get("run_id")
        or "attached" in result
    ):
        raise ValueError("Model artifacts need an original exact-plan suite receipt")
    retention = _object(result.get("teardown"))
    if not (
        retention.get("verified_empty") is True
        or (
            retention.get("kept")
            and retention.get("verified_empty") is False
            and isinstance(retention.get("local_left"), dict)
            and not any(retention["local_left"].values())
            and not retention.get("observer_error")
        )
    ):
        raise ValueError("Model receipt lacks verified cleanup or retained-stack ownership")
    rows = result.get("workloads") or {}
    selected = result.get("workloads_requested") or []
    if not set(rows) <= set(selected) or len(selected) != len(set(selected)):
        raise ValueError("Model workload selection is inconsistent")
    receipts = {}
    seen_sessions = set()
    for name, case_id in (
        ("bench-llm", "P28-SESSION"),
        ("bench-llm-recycle", "P28-RECYCLE"),
        ("bench-llm-soak", "P28-SOAK"),
    ):
        if name not in rows:
            continue
        row = rows[name]
        subdirectory = Path(row.get("observation", "")).parent.name
        if not subdirectory or not (
            subdirectory == name or subdirectory.startswith(name + "-resume-")
        ):
            raise ValueError("Model observation directory does not identify its workload")
        root = Path(directory).resolve()
        observed = (root / subdirectory).resolve()
        if observed.parent != root:
            raise ValueError("Model observation directory leaves the run directory")
        receipt = model_receipt(observed, name, row)
        if seen_sessions.intersection(receipt["session_ids"]):
            raise ValueError("Model workloads repeat platform session identities")
        seen_sessions.update(receipt["session_ids"])
        receipts[name] = receipt
        case = next(case for case in report["cases"] if case["id"] == case_id)
        case.setdefault("model_benchmarks", {})[name] = {"status": "passed", **receipt}
    if not receipts:
        raise ValueError("Suite receipt contains no supported model benchmark")
    report["model_receipt"] = {
        "plan_sha256": digest,
        "result_sha256": hashlib.sha256(result_raw).hexdigest(),
        "run_id": result["run_id"],
        "workloads": list(receipts),
    }
