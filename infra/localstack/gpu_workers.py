"""Nebius R7 GPU checks. Model protocols live in fixture clients, never in platform policy."""

from __future__ import annotations

import json
import math
import time
from datetime import datetime
from pathlib import Path

R7 = ["gpu-echo", "gpu-speaches", "gpu-http-llm"]
TIMING_ERROR_MS = 25  # ADR-107's accepted client/gateway error bound.
RECYCLES = 3
GPU_RUNTIME_PROFILES = Path(__file__).resolve().parents[2] / "infra/worker-ami/gpu"


def finite(value):
    """Whether a measurement is a finite number, including a genuine zero."""
    return isinstance(value, int | float) and not isinstance(value, bool) and math.isfinite(value)


def judge(e):
    """Missing observations fail their check; simulated evidence never becomes hardware proof."""
    env = e.get("environment", "unverified")
    pre, pins, worker = e.get("preflight") or {}, e.get("pins") or {}, e.get("worker") or {}
    gpu_type = pins.get("gpu_type", "L40S")
    profile = (
        json.loads((GPU_RUNTIME_PROFILES / f"{gpu_type.lower()}.json").read_text())
        if gpu_type in ("L40S", "H100")
        else None
    )
    exact_placement = profile and e.get("catalog_placement") == f"nebius-{gpu_type.lower()}"
    devices = (worker.get("gpu") or {}).get("gpus") or []
    p1 = bool(
        exact_placement
        and pre.get("passed") is True
        and pre.get("gpu_type", "L40S") == gpu_type
        and pre.get("gpu_uuid")
        and pre.get("gpu_uuid") == pre.get("cdi_uuid")
        and all(
            pre.get(k) and pre.get(k) == pins.get(k)
            for k in ("profile_sha256", "agent_sha256", "image_id")
        )
        and len(devices) == 1
        and devices[0].get("name") == profile["gpu_name"]
        and finite(devices[0].get("mem_total_mib"))
        and devices[0]["mem_total_mib"] >= profile["minimum_memory_mib"]
    )
    speech = e.get("speech") or {}
    idle, busy = speech.get("gpu_before") or {}, speech.get("gpu_during") or {}
    p2 = bool(
        str(speech.get("transcript", "")).strip()
        and speech.get("complete", True)
        and speech.get("session_id")
        and finite(speech.get("first_output_ms"))
        and speech["first_output_ms"] >= 0
        and speech.get("worker_id")
        and speech.get("worker_id") == worker.get("id")
        and speech.get("configured_cuda") is True
        and idle.get("worker") == busy.get("worker") == speech.get("worker_id")
        and finite(idle.get("mem_used_mib"))
        and finite(busy.get("mem_used_mib"))
        and busy["mem_used_mib"] >= idle["mem_used_mib"] + 128
        and finite(busy.get("util_pct"))
        and 0 <= busy["util_pct"] <= 100
        and exact_placement
    )
    cycles = e.get("cycles") or []
    p3 = len(cycles) == RECYCLES
    for cycle in cycles:
        a, b, c = (cycle.get(k) or {} for k in ("before", "during", "after"))
        p3 = p3 and bool(
            cycle.get("fresh_samples") is True
            and a.get("worker")
            and a.get("worker") == b.get("worker") == c.get("worker")
            and a.get("generation", 0) > 0
            and c.get("generation", 0) > a["generation"]
            and all(finite(x.get("mem_used_mib")) for x in (a, b, c))
            and b["mem_used_mib"] >= a["mem_used_mib"] + 768
            and c["mem_used_mib"] <= a["mem_used_mib"] + 64
        )
    pairs = e.get("timing_pairs") or []
    p4 = bool(pairs) and all(
        p.get("session_id")
        and finite(p.get("client_ms"))
        and finite(p.get("gateway_ms"))
        and min(p["client_ms"], p["gateway_ms"]) >= 0
        and abs(p["client_ms"] - p["gateway_ms"]) <= TIMING_ERROR_MS
        for p in pairs
    )
    checks = {"GPU-01": p1, "GPU-02": p2, "GPU-03": p3, "GPU-04": p4}
    return {
        k: {"pass": bool(v and e.get("reconciled") is True), "environment": env}
        for k, v in checks.items()
    }


def r7_requirement(inputs):
    """R7 may not fall back to CPU, AWS GPU or an unqualified image."""
    n = inputs.get("nebius") or {}
    gpu = n.get("gpu") or {}
    gpu_type = gpu.get("type")
    if (
        not inputs.get("capacity", {}).get("nebius_gpu")
        or gpu_type not in ("L40S", "H100")
        or gpu != {"type": gpu_type, "count": 1}
    ):
        return "R7 requires a frozen single-GPU Nebius capacity and profile"
    pre = inputs.get("r7_preflight") or {}
    if (
        pre.get("environment") != "real GPU"
        or pre.get("cleanup_verified") is not True
        or not pre.get("passed")
        or pre.get("gpu_type", "L40S") != gpu_type
    ) or any(
        pre.get(k) != v
        for k, v in {
            "image_id": n.get("image_id"),
            "agent_sha256": inputs.get("agent_sha256"),
            "profile_sha256": n.get("gpu_profile_sha256"),
        }.items()
    ):
        return "R7 requires a real-device bake receipt matching the frozen image, agent and profile"
    if not pre.get("gpu_uuid") or pre["gpu_uuid"] != pre.get("cdi_uuid"):
        return "R7 bake did not prove exact host/CDI device agreement"
    return None


def reader_for(run):
    """A tenant reader scoped to this fixture organization."""
    from mvp_data import api, org_key

    return api(run, org_key(run, f"{run.app}-gpu-reads", "apps:read,usage:read"))


def snapshot(run, reader, *, after=0, generation=None, timeout=90):
    """Wait for a ready replica and a fresh ten-second agent sample of its own worker."""
    deadline = time.monotonic() + timeout
    while time.monotonic() < deadline:
        replicas = (run.status().get("runtime") or {}).get("replicas") or []
        ready = [
            r
            for r in replicas
            if r.get("phase") == "ready"
            and r.get("allocation_id")
            and (generation is None or r.get("generation", 0) > generation)
        ]
        if len(ready) == 1:
            replica = ready[0]
            code, worker = reader.get("/workers/" + replica["allocation_id"])
            gpu = (worker or {}).get("gpu") or {}
            stamp = gpu.get("sampled_at")
            if code == 200 and stamp and len(gpu.get("gpus") or []) == 1:
                at = datetime.fromisoformat(stamp.replace("Z", "+00:00")).timestamp()
                if at > after and time.time() - at < 30:
                    device = gpu["gpus"][0]
                    return {
                        "worker": worker["id"],
                        "generation": replica["generation"],
                        "mem_used_mib": device["mem_used_mib"],
                        "sampled_at": stamp,
                        "util_pct": device["util_pct"],
                        "detail": worker,
                    }
        time.sleep(2)
    raise TimeoutError("R7 has no ready replica with a fresh GPU observation")


def base_evidence(run, sample):
    """Bind a real worker observation to the frozen image/profile/agent receipt."""
    inputs = run.stack.runner.inputs
    allocations = [r for r in run.stack.allocations() if r["allocation_id"] == sample["worker"]]
    return {
        "environment": getattr(run.stack, "gpu_evidence_environment", "unverified"),
        "preflight": inputs["r7_preflight"],
        "pins": {
            "profile_sha256": inputs["nebius"]["gpu_profile_sha256"],
            "agent_sha256": inputs["agent_sha256"],
            "image_id": inputs["nebius"]["image_id"],
            "gpu_type": inputs["nebius"].get("gpu", {}).get("type", "L40S"),
        },
        "worker": sample["detail"],
        "catalog_placement": allocations[0]["placement"] if len(allocations) == 1 else None,
    }


def finalize(run, evidence, names):
    """Persist observations even on a failed judgment; a failed check fails the workload."""
    checks = judge(evidence)
    run.outcome["gpu_evidence"] = evidence
    run.outcome.setdefault("checks", {}).update({k: checks[k] for k in names})
    failed = [k for k in names if not checks[k]["pass"]]
    if failed and not getattr(run, "observation_only", False):
        raise RuntimeError("R7 failed " + ", ".join(failed))


def echo_lifecycle(run):
    """GPU-01/03/04: exact device gate, three visible allocations/recycles and timing pairs."""
    from stack import log
    from workloads import Background, Journey, settle_checks

    run.fixture = "gpu_echo"
    run.deploy(
        warm=1, max_replicas=1, recycle="restart_after_session", placement=["nebius"],
        wait_timeout_s=1800,
    )
    reader = reader_for(run)
    before = snapshot(run, reader, after=time.time())
    e = run.outcome["gpu_evidence"] = base_evidence(run, before)
    e.update(cycles=[], timing_pairs=[])
    run.begin()
    for i in range(RECYCLES):
        started = time.time()
        load = Background(
            lambda i=i: run.load(
                f"cycle-{i}", sessions=1, concurrency=1, session_seconds=40, dial_timeout_s=120
            )
        )
        load.start()
        cycle = {"before": before, "fresh_samples": False}
        e["cycles"].append(cycle)
        try:
            time.sleep(15)
            cycle["during"] = snapshot(run, reader, after=started)
        except TimeoutError:
            cycle["during_error"] = "no fresh GPU sample during the session"
            if not getattr(run, "observation_only", False):
                raise
        finally:
            load.finish()
        report = json.loads(Path(run.outcome["load_reports"][-1]).read_text())
        if i == 0:
            sessions = report.get("sessions") or []
            echo = sessions[0] if len(sessions) == 1 else {}
            elapsed = (echo.get("timing") or {}).get("matched_echo_ms")
            if (
                echo.get("outcome") != "ok"
                or not echo.get("session_id")
                or not finite(elapsed)
                or elapsed < 0
            ):
                if not getattr(run, "observation_only", False):
                    raise RuntimeError("R7 GPU Echo smoke failed to return a measured echo")
            else:
                run.outcome["steps"]["gpu_echo_smoke"] = {
                    "session_id": echo["session_id"],
                    "matched_echo_ms": elapsed,
                    "worker": before["worker"],
                }
                log("GPU Echo smoke passed; continuing with the lifecycle observations")
        ended = time.time()
        for session in report["sessions"]:
            code, gateway = reader.get("/sessions/" + session.get("session_id", "missing"))
            e["timing_pairs"].append(
                {
                    "session_id": session.get("session_id"),
                    "client_ms": (session.get("timing") or {}).get("matched_echo_ms"),
                    **(
                        {
                            "client_peer_rtt_ms": (session.get("timing") or {}).get(
                                "websocket_peer_rtt_ms"
                            )
                        }
                        if getattr(run, "observation_only", False)
                        else {}
                    ),
                    "gateway_ms": (gateway.get("timing") or {}).get("first_response_ms")
                    if code == 200
                    else None,
                }
            )
        after = snapshot(run, reader, after=ended, generation=before["generation"])
        cycle.update(after=after, fresh_samples="during" in cycle)
        before = after
    run.end()
    j = Journey(run)
    settle_checks(run, j, fault_at=0, expected=1)
    reports = [json.loads(Path(p).read_text()) for p in run.outcome["load_reports"]]
    e["reconciled"] = all(c["pass"] for c in j.checks.values()) and all(
        len(r["sessions"]) == 1
        and r["sessions"][0]["outcome"] == "ok"
        and not any(
            (r.get("usage") or {}).get(k)
            for k in ("missing", "duplicate", "unattributed", "unexpected_connected", "read_failed")
        )
        for r in reports
    )
    finalize(run, e, ("GPU-01", "GPU-03", "GPU-04"))


def speech(run):
    """GPU-02: pinned offline CUDA STT produces nonempty text through hosted ingress."""
    from workloads import Background

    run.fixture = "speaches"
    run.deploy(
        warm=1, max_replicas=1, placement=["nebius"], startup_timeout_s=600, wait_timeout_s=1800
    )
    reader = reader_for(run)
    before = snapshot(run, reader, after=time.time())
    run.begin()
    result = {"gpu_before": before}
    e = run.outcome["gpu_evidence"] = {"speech": result}

    def probe():
        result.update(run.stack.r7_probe(run, "speech"))

    task = Background(probe)
    task.start()
    observed_after, deadline = time.time(), time.monotonic() + 120
    sample = None
    try:
        while True:
            if task.error is not None:
                task.finish()
            sample = snapshot(
                run,
                reader,
                after=observed_after,
                timeout=min(90, max(0, deadline - time.monotonic())),
            )
            if sample["mem_used_mib"] >= before["mem_used_mib"] + 128:
                break
            if time.monotonic() >= deadline:
                break
            observed_after = datetime.fromisoformat(
                sample["sampled_at"].replace("Z", "+00:00")
            ).timestamp()
    except TimeoutError:
        result["gpu_during_error"] = "no fresh GPU sample before the observation window ended"
        if not getattr(run, "observation_only", False):
            raise
    finally:
        task.finish()
    e.update(base_evidence(run, before))
    spec = json.loads((run.stack.assets / "speaches-spec.json").read_text())
    result.update(
        worker_id=before["worker"],
        configured_cuda="WHISPER__INFERENCE_DEVICE=cuda" in spec["env"],
        gpu_during=sample,
    )
    # The fixture client records its session; verify the settled tenant row and integrity.
    code, session, integrity = settle_probe(run, reader, result.get("session_id"))
    e["settlement"] = {"status": code, "state": session.get("state"), "integrity": integrity}
    run.end()
    e["reconciled"] = (
        code == 200
        and session.get("state") == "ended"
        and session.get("worker") == before["worker"]
        and all(
            integrity.get(k) == 0 for k in ("open_sessions", "held_slots", "duplicate_live_refs")
        )
    )
    finalize(run, e, ("GPU-02",))


def http_llm(run):
    """Additional black-box transport proof: real LLM output arrives incrementally."""
    run.kind, run.fixture = "http_stream", "http_llm"
    run.deploy(
        warm=1, max_replicas=1, placement=["nebius"], startup_timeout_s=600, wait_timeout_s=1800
    )
    run.begin()
    result = run.outcome["http_llm"] = run.stack.r7_probe(run, "llm")
    reader = reader_for(run)
    code, session, integrity = settle_probe(run, reader, result.get("session_id"))
    result["settlement"] = {"status": code, "state": session.get("state"), "integrity": integrity}
    run.end()
    arrivals = result.get("chunk_at_ms") or []
    passed = (
        bool(result.get("text", "").strip())
        and result.get("complete", True)
        and result.get("chunks", 0) >= 2
        and result.get("first_output_ms", math.inf) < result.get("total_ms", 0)
        and len(arrivals) >= 2
        and arrivals[-1] - arrivals[0] >= 25
        and code == 200
        and session.get("state") == "ended"
        and all(
            integrity.get(k) == 0 for k in ("open_sessions", "held_slots", "duplicate_live_refs")
        )
    )
    run.outcome["checks"] = {"HTTP-01": {"pass": passed, "environment": "real GPU"}}
    if not passed and not getattr(run, "observation_only", False):
        raise RuntimeError("R7 HTTP-01: no reconciled incremental LLM output")


def settle_probe(run, reader, session_id):
    """Wait for durable settlement after the client close handshake, before judging cleanup."""
    if not session_id:
        return None, {}, run.stack.integrity()
    deadline = time.monotonic() + 60
    while True:
        code, session = reader.get("/sessions/" + session_id)
        integrity = run.stack.integrity()
        if (
            code == 200
            and session.get("state") == "ended"
            and all(
                integrity.get(k) == 0
                for k in ("open_sessions", "held_slots", "duplicate_live_refs")
            )
        ):
            return code, session, integrity
        if time.monotonic() >= deadline:
            return code, session, integrity
        time.sleep(1)


def matched_echo_ms(report_path):
    """Extract each served session's matched echo latency (ms) from a load report."""
    report = json.loads(Path(report_path).read_text())
    return [
        (session.get("timing") or {}).get("matched_echo_ms")
        for session in report.get("sessions", [])
        if session.get("outcome") == "ok"
    ]


def raw_endpoint(run):
    """The raw same-GPU container's WebSocket endpoint for the direct arm.

    The direct arm dials a separate raw container (the echo app deployed outside the
    platform, reachable directly) to get the "no platform" baseline; its endpoint is
    pinned at freeze time in inputs["benchmark"]["raw_endpoint"].
    """
    return run.stack.runner.inputs["benchmark"]["raw_endpoint"]


def bench_echo(run):
    """Plan-23 Phase 1: direct vs through-gateway echo overhead, n>=100 per arm."""
    from benchmark import direct_vs_proxied, write_benchmark

    run.fixture = "gpu_echo"
    run.deploy(warm=1, max_replicas=1, placement=["nebius"], wait_timeout_s=1800)
    run.begin()
    proxied = run.load(
        "proxied", sessions=100, concurrency=1, session_seconds=2, dial_timeout_s=120
    )
    direct = run.load(
        "direct",
        sessions=100,
        concurrency=1,
        session_seconds=2,
        dial_timeout_s=120,
        gateway_url=raw_endpoint(run),
    )
    run.end()
    summary = direct_vs_proxied(matched_echo_ms(direct), matched_echo_ms(proxied))
    write_benchmark(run.dir / "benchmark.json", summary)
    run.outcome["benchmark"] = summary


GPU_WORKLOADS = {
    "gpu-echo": echo_lifecycle,
    "gpu-speaches": speech,
    "gpu-http-llm": http_llm,
    "bench-echo": bench_echo,
}
