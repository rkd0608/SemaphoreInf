"""Nebius R7 GPU checks. Model protocols live in fixture clients, never in platform policy."""

from __future__ import annotations

import contextlib
import json
import math
import re
import threading
import time
from datetime import datetime
from itertools import pairwise
from pathlib import Path

from capacity_execution import bench_capacity

R7 = ["gpu-echo", "gpu-speaches", "gpu-http-llm"]
# Plan 31 M0's GPU workloads: like R7 they need a frozen single-GPU Nebius capacity and a
# real-device bake receipt, so the suite refuses them before creating anything otherwise.
M0_GPU = [
    "bench-llm-soak",
    "m0-llm-soak-declared",
    "m0-curve-echo",
    "m0-curve-llm",
    "m0-curve-haru",
    "m0-gpu-cold-start",
]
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
        warm=1,
        max_replicas=1,
        recycle="restart_after_session",
        placement=["nebius"],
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
    return matched_echo_ms_of(report.get("sessions", []))


def raw_endpoint(run):
    """The raw same-GPU container's WebSocket endpoint for the direct arm.

    The direct arm dials a separate raw container (the echo app deployed outside the
    platform, reachable directly) to get the "no platform" baseline; its endpoint is
    pinned at freeze time in inputs["benchmark"]["raw_endpoint"].
    """
    # A combined freeze pins each transport independently. A load-client receipt
    # for the other transport must not replace this workload's frozen control.
    endpoints = (
        getattr(getattr(run.stack, "runner", None), "inputs", {})
        .get("benchmark", {})
        .get("raw_endpoints")
    )
    if endpoints is not None:
        return endpoints[run.name]
    # The in-region client records the LIVE raw container (it may have been re-provisioned,
    # e.g. to serve wss, since the freeze); fall back to the frozen endpoint.
    client = getattr(run.stack, "load_client", lambda: None)() or {}
    return client.get("raw_endpoint") or run.stack.runner.inputs["benchmark"]["raw_endpoint"]


def bench_echo(run):
    """Plan-23 Phase 1: direct vs through-gateway echo overhead, n>=100 per arm."""
    from benchmark import direct_vs_proxied, server_setup_ms, write_benchmark

    # Plan-23 fairness rule 1: the load client is in-region, never the operator's Mac. Refuse
    # before deploying anything, so no number is ever measured from the wrong place.
    if getattr(run.stack, "load_client", lambda: None)() is None:
        raise RuntimeError(
            "bench-echo needs the in-region load client (plan 23 rule 1); add it to the kept "
            "stack with bench_launch.py --client-up, then --rerun"
        )
    run.fixture = "gpu_echo"
    run.deploy(warm=1, max_replicas=1, placement=["nebius"], wait_timeout_s=1800)
    run.begin()
    # One paired load (pkg/loadtest CompareDirectWebSocket): the platform pass, then the SAME
    # seeded schedule against the raw container with no credential, grant, session ID or usage
    # reconciliation - a bare app cannot speak the platform session contract (run-bench-6).
    # A seeded fixed profile spaces arrivals wider than a session, so none is generator-limited.
    paired = run.load(
        "paired",
        sessions=BENCH_SESSIONS,
        concurrency=1,
        session_seconds=BENCH_SESSION_S,
        dial_timeout_s=120,
        arrival_interval_ms=BENCH_ARRIVAL_MS,
        profile={"arrival": "fixed", "seed": BENCH_SEED},
        direct_websocket_url=raw_endpoint(run),
    )
    run.end()
    report = json.loads(Path(paired).read_text())
    comparison = report.get("direct_websocket")
    if not comparison:
        raise ValueError("the load report has no direct_websocket comparison (client too old?)")
    if comparison.get("generator_bound"):
        raise ValueError("the load generator was bound; the paired comparison is not valid")
    summary = direct_vs_proxied(
        matched_echo_ms_of(comparison.get("direct_sessions", [])), matched_echo_ms(paired)
    )
    summary["proxied_setup_ms"] = server_setup_ms(report.get("sessions", []))
    summary["paired"] = {
        "expected_pairs": comparison.get("expected_pairs"),
        "platform_minus_direct_echo_ms": comparison.get("platform_minus_direct_echo_ms"),
        "direct_endpoint": raw_endpoint(run),
        "load_binary_sha256": (getattr(run.stack, "load_client", lambda: None)() or {}).get(
            "load_binary_sha256"
        ),
    }
    write_benchmark(run.dir / "benchmark.json", summary)
    run.outcome["benchmark"] = summary


BENCH_SESSIONS = 100
BENCH_SESSION_S = 2
# Wider than one session's slot hold (2 s service + dial + close: max 2.29 s in-region on
# run-bench-6) with margin, at concurrency 1: an overlap marks the pass generator-bound.
BENCH_ARRIVAL_MS = 4500
BENCH_SEED = 23


def matched_echo_ms_of(sessions):
    """Each served session's matched echo latency (ms) from a list of load results."""
    values = [
        (session.get("timing") or {}).get("matched_echo_ms")
        for session in sessions
        if session.get("outcome") == "ok"
    ]
    # A served session without a matched echo is a missing sample, not a zero.
    return [value for value in values if value is not None]


# The first session follows deploy; each later one starts when the previous hangs up.
RECYCLE_SESSIONS = 31
RECYCLE_MIN_SAMPLES = 30
# A restart replaces the container and re-runs the GPU baseline check before readmission.
RECYCLE_DIAL_TIMEOUT_S = 300
# Generator budget per session for the restart it waits on. Recycles slower than this on
# average stop the load: a finding, since plan 23 targets about 1 s.
RECYCLE_ALLOWANCE_S = 90


def recycle_wait_ms(path):
    """Return (first session's admission wait, later sessions' hang-up -> admitted waits)."""
    report = json.loads(Path(path).read_text())
    sessions = sorted(report.get("sessions", []), key=lambda s: s["index"])
    failed = [s["index"] for s in sessions if s.get("outcome") != "ok"]
    if failed:
        raise ValueError(f"recycle load has failed sessions {failed}; report them, not a gap")
    waits = [s["queue_wait_ms"] for s in sessions]
    if not waits:
        raise ValueError("recycle load served no sessions")
    return waits[0], waits[1:]


def require_client(run, name):
    """Plan-23 fairness rule 1: measure only from the in-region client, never this Mac."""
    client = getattr(run.stack, "load_client", lambda: None)()
    if client is None:
        raise RuntimeError(
            f"{name} needs the in-region load client (plan 23 rule 1); add it to the kept "
            "stack with bench_launch.py --client-up, then --rerun"
        )
    return client


def recycle_lane(run, *, name, fixture, allowance_s, dial_timeout_s, session_s, **load_extra):
    """Hang-up -> next admitted session under restart_after_session, n>=30.

    A closed loop (concurrency 1, no arrival schedule) starts each session the moment the
    previous one hangs up, so its queue wait is the recycle (restart + GPU baseline check)
    plus admission. For a model app that restart reloads weights already on disk, so the
    same number is its weights-present cold start.
    """
    from benchmark import require_minimum, rounded, server_setup_ms, write_benchmark
    from report import percentiles

    client = require_client(run, name)
    run.fixture = fixture
    run.deploy(
        warm=1,
        max_replicas=1,
        placement=["nebius"],
        wait_timeout_s=1800,
        recycle="restart_after_session",
        **({"startup_timeout_s": LLM_STARTUP_TIMEOUT_S} if fixture == "http_llm" else {}),
    )
    run.begin()
    captured = {}
    capture_errors = []
    stop_capture = threading.Event()

    def capture_starts():
        # Worker status retains four recent starts. Capture while the measured
        # workload runs so the last status read cannot discard earlier cycles.
        while not stop_capture.wait(2):
            try:
                collect_recycle_steps(run, captured=captured)
            except (OSError, ValueError, TypeError) as error:
                capture_errors.append(type(error).__name__)

    observer = None
    if callable(getattr(run.stack, "operator", None)) and callable(
        getattr(run.stack, "allocations", None)
    ):
        observer = threading.Thread(target=capture_starts, daemon=True)
        observer.start()
    try:
        path = run.load(
            "recycle",
            sessions=RECYCLE_SESSIONS,
            concurrency=1,
            session_seconds=session_s,
            dial_timeout_s=dial_timeout_s,
            per_session_allowance_s=allowance_s,
            **load_extra,
        )
    finally:
        stop_capture.set()
        if observer is not None:
            observer.join()
    run.end()
    first, waits = recycle_wait_ms(path)
    distribution = percentiles(waits)
    require_minimum(distribution, arm="recycle", minimum_samples=RECYCLE_MIN_SAMPLES)
    summary = {
        "recycle_hangup_to_admitted_ms": rounded(distribution),
        "first_session_admission_ms": first,
        "recycle_policy": "restart_after_session",
        "fixture": fixture,
        "minimum_samples": RECYCLE_MIN_SAMPLES,
        "load_binary_sha256": client.get("load_binary_sha256"),
        "setup_ms": server_setup_ms(json.loads(Path(path).read_text()).get("sessions", [])),
    }
    # Plan 24 B1: where each recycle's seconds went. Diagnostic only: a failed read is
    # recorded in the summary and never fails the measured lane.
    if capture_errors:
        summary["recycle_capture_errors"] = capture_errors
    summary["recycle_steps_s"], error = collect_recycle_steps(
        run, expected=len(waits), captured=captured
    )
    if error:
        summary["recycle_steps_error"] = error
    write_benchmark(run.dir / "benchmark.json", summary)
    run.outcome["benchmark"] = summary


def collect_recycle_steps(run, *, expected=None, captured=None):
    """Read every recorded start of the run's workers and summarize the window's recycles.

    Returns (summary or None, error or None). The raw starts are kept as replica-starts.json,
    even when some allocation cannot be read. Fewer recycles than expected (the directory keeps
    a bounded recent timeline) is reported as an error, never silently.
    """
    from benchmark import recycle_steps_s

    window = run.outcome.get("window") or {}
    operator = getattr(run.stack, "operator", None)
    allocations = getattr(run.stack, "allocations", None)
    if not window.get("start") or operator is None or allocations is None:
        return None, "no measured window or no operator access on this stack"
    starts, errors = captured if captured is not None else {}, []
    try:
        rows = allocations()
    except Exception as error:  # Diagnostic reads retain their failures.
        return None, f"allocations: {type(error).__name__}: {str(error)[-300:]}"
    for row in rows:
        allocation = row.get("allocation_id", "")
        if not re.fullmatch(r"[A-Za-z0-9_.-]{1,128}", allocation):
            continue
        try:
            read = operator("GET", f"/v1/worker-enrollment/{allocation}/starts") or {}
        except Exception as error:  # One allocation never hides the others.
            errors.append(f"{allocation}: {type(error).__name__}: {str(error)[-200:]}")
            continue
        for replica, replica_starts in read.items():
            identity = f"{allocation}/{replica}"
            known = {
                (start.get("kind"), start.get("started_at")): start
                for start in starts.get(identity, [])
            }
            for start in replica_starts:
                known[(start.get("kind"), start.get("started_at"))] = start
            starts[identity] = sorted(known.values(), key=lambda start: start["started_at"])
    (run.dir / "replica-starts.json").write_text(json.dumps(starts, indent=2))
    try:
        since = datetime.fromisoformat(window["start"])
        until = datetime.fromisoformat(window.get("end") or datetime.now().astimezone().isoformat())
        summary = recycle_steps_s(starts, since=since, until=until)
    except Exception as error:
        return None, "; ".join([*errors, f"summary: {type(error).__name__}: {str(error)[-200:]}"])
    found = (summary or {}).get("recycles", 0)
    if expected is not None and found < expected:
        errors.append(
            f"found {found} of {expected} expected recycles (bounded timeline or unread allocation)"
        )
    return summary, "; ".join(errors) or None


def bench_recycle(run):
    """Plan-23 Phase 1: the echo app's recycle, n>=30."""
    recycle_lane(
        run,
        name="bench-recycle",
        fixture="gpu_echo",
        allowance_s=RECYCLE_ALLOWANCE_S,
        dial_timeout_s=RECYCLE_DIAL_TIMEOUT_S,
        session_s=BENCH_SESSION_S,
    )


# Phase 2: the HTTP LLM fixture (vLLM, Qwen2.5-0.5B) streamed over the platform and raw.
# The first LLM_WARMUP indices of each arm are unmeasured (first-request lazy init and the
# prefix cache); the rest leave slack over the n>=100 floor for a failed session.
LLM_WARMUP = 10
LLM_SESSIONS = 120
LLM_MAX_TOKENS = 128
# A whole 128-token answer streams in about a second on L40S; this bounds one session.
LLM_SESSION_S = 30
# Wider than one session at concurrency 1, so each request meets an idle server.
LLM_ARRIVAL_MS = 5000
# The baked image holds the runtime; the margin covers an un-reused layer pull.
LLM_STARTUP_TIMEOUT_S = 1200
LLM_RECYCLE_ALLOWANCE_S = 180
LLM_RECYCLE_DIAL_TIMEOUT_S = 600


def llm_probe():
    """One greedy streamed completion of a fixed length: comparable TTFT and token rate.

    The request is llm_fixture.BENCH_REQUEST, the one the raw container's smoke check proved
    streams exactly LLM_MAX_TOKENS events (ignore_eos), so events per second is tokens/s.
    """
    import llm_fixture  # infra/validation, on the suite's path

    if llm_fixture.BENCH_MAX_TOKENS != LLM_MAX_TOKENS:
        raise ValueError("the bench request and the collector disagree on the answer length")
    return {
        "request": {"text": json.dumps(llm_fixture.BENCH_REQUEST)},
        "first_media": {"text_contains": '"text"'},
        "max_gap_ms": 2000,
        "stream_timing": True,
    }


def measured(sessions):
    """Served first attempts after the warm-up, by index."""
    return {
        s["index"]: s
        for s in sessions
        if s.get("outcome") == "ok" and s.get("attempt", 1) == 1 and s["index"] >= LLM_WARMUP
    }


def stream_samples(sessions, field):
    """A stream timing field from measured sessions, refusing any answer of the wrong length."""
    values = []
    for session in measured(sessions).values():
        timing = session.get("timing") or {}
        if not stream_is_complete(timing.get("stream_events")):
            raise ValueError(
                f"session {session.get('index')} streamed {timing.get('stream_events')} "
                f"events, not {LLM_MAX_TOKENS} tokens; the comparison needs equal answers"
            )
        if timing.get(field) is not None:
            values.append(timing[field])
    return values


def bench_llm(run):
    """Plan-23 Phase 2: TTFT and tokens/s, warm platform replica vs raw vLLM, n>=100."""
    from benchmark import (
        direct_vs_proxied,
        require_minimum,
        rounded,
        server_setup_ms,
        write_benchmark,
    )
    from report import percentiles

    client = require_client(run, "bench-llm")
    run.kind, run.fixture = "http_stream", "http_llm"
    run.deploy(
        warm=1,
        max_replicas=1,
        placement=["nebius"],
        startup_timeout_s=LLM_STARTUP_TIMEOUT_S,
        wait_timeout_s=1800,
        recycle="reuse",
    )
    run.begin()
    paired = run.load(
        "paired",
        sessions=LLM_SESSIONS,
        concurrency=1,
        session_seconds=LLM_SESSION_S,
        dial_timeout_s=120,
        arrival_interval_ms=LLM_ARRIVAL_MS,
        probe=llm_probe(),
        direct_stream_url=raw_endpoint(run),
    )
    run.end()
    report = json.loads(Path(paired).read_text())
    comparison = report.get("direct_stream")
    if not comparison:
        raise ValueError("the load report has no direct_stream comparison (client too old?)")
    if comparison.get("generator_bound"):
        raise ValueError("the load generator was bound; the paired comparison is not valid")
    platform, direct = report.get("sessions", []), comparison.get("direct_sessions", [])
    ttft = direct_vs_proxied(stream_samples(direct, "ttft_ms"), stream_samples(platform, "ttft_ms"))
    rates = {}
    for arm, sessions in (("direct", direct), ("proxied", platform)):
        distribution = percentiles(stream_samples(sessions, "stream_events_per_s"))
        require_minimum(distribution, arm=arm, minimum_samples=ttft["minimum_samples"])
        rates[arm] = rounded(distribution)
    platform_by, direct_by = measured(platform), measured(direct)
    deltas = []
    for index in sorted(platform_by.keys() & direct_by.keys()):
        platform_ttft = platform_by[index]["timing"].get("ttft_ms")
        direct_ttft = direct_by[index]["timing"].get("ttft_ms")
        if platform_ttft is not None and direct_ttft is not None:
            deltas.append(platform_ttft - direct_ttft)
    paired_ttft = percentiles(deltas)
    require_minimum(paired_ttft, arm="paired", minimum_samples=ttft["minimum_samples"])
    summary = {
        "direct_ttft_ms": ttft["direct_ms"],
        "proxied_ttft_ms": ttft["proxied_ms"],
        "ttft_overhead_ms": ttft["overhead_ms"],
        "direct_tokens_per_s": rates["direct"],
        "proxied_tokens_per_s": rates["proxied"],
        # Plan 24 A1: where the TTFT overhead goes, when the gateway reports its stages.
        "proxied_setup_ms": server_setup_ms(list(platform_by.values())),
        "minimum_samples": ttft["minimum_samples"],
        "max_tokens": LLM_MAX_TOKENS,
        "warmup_sessions": LLM_WARMUP,
        "paired": {
            "expected_pairs": comparison.get("expected_pairs"),
            "platform_minus_direct_ttft_ms": rounded(paired_ttft),
            "direct_endpoint": raw_endpoint(run),
        },
        "deploy_to_ready_s": run.outcome["steps"].get("deploy", {}).get("deploy_to_ready_s"),
        "load_binary_sha256": client.get("load_binary_sha256"),
    }
    write_benchmark(run.dir / "benchmark.json", summary)
    run.outcome["benchmark"] = summary


def bench_llm_recycle(run):
    """Plan-23 Phase 2: vLLM restart with weights on disk (weights-present cold start), n>=30."""
    run.kind = "http_stream"
    recycle_lane(
        run,
        name="bench-llm-recycle",
        fixture="http_llm",
        allowance_s=LLM_RECYCLE_ALLOWANCE_S,
        dial_timeout_s=LLM_RECYCLE_DIAL_TIMEOUT_S,
        session_s=LLM_SESSION_S,
        probe=llm_probe(),
    )


# One request every five seconds with a 128-token output. The scheduled 3,610
# seconds leave ten seconds of boundary margin around one observed useful hour.
LLM_SOAK_SESSIONS = 723
LLM_SOAK_INTERVAL_MS = 5000
LLM_SOAK_SECONDS = 3600
LLM_SOAK_SESSION_S = 4
LLM_SOAK_MAX_OUTPUT_GAP_S = 10


# vLLM sometimes sends two tokens in one streamed delta (M0 soak: 1 of 723 streams carried
# 128 tokens in 127 events), so a complete answer is at most LLM_MAX_TOKENS events and at least
# this share of them; a stream cut short loses far more.
LLM_MIN_EVENT_SHARE = 0.95


def stream_is_complete(events):
    """True when a streamed answer's event count fits a full LLM_MAX_TOKENS answer."""
    return (
        isinstance(events, int)
        and LLM_MIN_EVENT_SHARE * LLM_MAX_TOKENS <= events <= LLM_MAX_TOKENS
    )


def llm_soak_observation(report, *, concurrency=1):
    """Qualify an hour of cadenced model output from native client timestamps.

    At concurrency N the schedule offers N times the sessions at N times the rate, so each of
    the N streams still asks every five seconds and the hour is covered the same way.
    """
    from benchmark import _instant

    expected = LLM_SOAK_SESSIONS * concurrency
    sessions = report.get("sessions") or []
    if (
        len(sessions) != expected
        or [row.get("index") for row in sessions] != list(range(expected))
        or (report.get("generator") or {}).get("generator_bound")
        or any(row.get("outcome") != "ok" or row.get("attempt", 1) != 1 for row in sessions)
    ):
        raise ValueError("Model soak lacks every successful first attempt on its schedule")
    firsts = []
    for row in sessions:
        timing = row.get("timing") or {}
        if (
            not stream_is_complete(timing.get("stream_events"))
            or not row.get("first_media_at")
            or not row.get("service_ended_at")
            or not finite(timing.get("stream_events_per_s"))
            or timing["stream_events_per_s"] <= 0
        ):
            raise ValueError("Model soak lacks complete fixture-qualified streams")
        first = _instant(row["first_media_at"])
        if _instant(row["service_ended_at"]) <= first:
            raise ValueError("Model soak lacks incremental useful output")
        firsts.append(first)
    firsts.sort()
    span = (firsts[-1] - firsts[0]).total_seconds()
    gaps = [(right - left).total_seconds() for left, right in pairwise(firsts)]
    if span < LLM_SOAK_SECONDS or any(
        (gap <= 0 and concurrency == 1) or gap > LLM_SOAK_MAX_OUTPUT_GAP_S for gap in gaps
    ):
        raise ValueError("Model soak does not cover an uninterrupted hour of cadenced output")
    return {
        "sessions": len(sessions),
        "concurrency": concurrency,
        "useful_output_span_s": span,
        "maximum_request_output_gap_s": max(gaps),
        "tokens_per_completion": LLM_MAX_TOKENS,
        "scope": (
            f"One hour of model service at concurrency {concurrency}, each stream asking for a "
            "useful completion every five seconds"
        ),
    }


def soak_progress(journal):
    """What a soak delivered before it stopped, from the load client's session journal.

    Plan 31 M0: attempt 6 stopped before the hour and lost its final probe report, so nothing
    said how far it got. The journal is written one synced line per finished session.
    """
    from benchmark import _instant

    rows = []
    if Path(journal).is_file():
        for line in Path(journal).read_text().splitlines():
            try:
                rows.append(json.loads(line))
            except ValueError:
                break  # A line cut by the kill; everything before it is intact.
    outcomes = {}
    for row in rows:
        outcomes[row.get("outcome") or "unknown"] = (
            outcomes.get(row.get("outcome") or "unknown", 0) + 1
        )
    ok = sorted(
        _instant(row["first_media_at"])
        for row in rows
        if row.get("outcome") == "ok" and row.get("first_media_at")
    )
    failed = [row for row in rows if row.get("outcome") != "ok"]
    return {
        "journal": str(journal),
        "sessions_finished": len(rows),
        "outcomes": outcomes,
        "useful_output_span_s": (ok[-1] - ok[0]).total_seconds() if len(ok) > 1 else 0,
        "last_useful_output_at": ok[-1].isoformat() if ok else None,
        "first_failures": [
            {key: row.get(key) for key in ("index", "outcome", "reason", "ended_at", "session_id")}
            for row in failed[:5]
        ],
    }


# Plan 31 M0: the declared concurrency for the soak's second hour. The vLLM fixture batches
# requests, so one replica declares this many sessions.
M0_LLM_DECLARED_CONCURRENCY = 8


def bench_llm_soak(run):
    """Plan 28 useful-output soak at concurrency 1, followed by a separate reuse probe."""
    _llm_soak(run, "bench-llm-soak", concurrency=1, observation="model_soak")


def m0_llm_soak_declared(run):
    """Plan 31 M0 soak hour two: the same hour at the replica's declared concurrency."""
    _llm_soak(
        run,
        "m0-llm-soak-declared",
        concurrency=M0_LLM_DECLARED_CONCURRENCY,
        observation="model_soak_declared",
    )


def _llm_soak(run, name, *, concurrency, observation):
    from concurrency import metric_boundary, metric_windows
    from report import write_observation
    from resilience_faults import backlog_window

    require_client(run, name)
    run.kind, run.fixture = "http_stream", "http_llm"
    run.deploy(
        warm=1,
        max_replicas=1,
        sessions_per_replica=concurrency,
        placement=["nebius"],
        startup_timeout_s=LLM_STARTUP_TIMEOUT_S,
        wait_timeout_s=1800,
        recycle="reuse",
    )
    run.begin()
    before = time.time()

    def boundary(at):
        return metric_boundary(
            at,
            processes=lambda stamp: metric_windows(run.stack, stamp, timeout=4),
            backlogs=lambda stamp: backlog_window(run.stack, stamp, timeout=4),
        )

    initial = boundary(before)
    try:
        path = run.load(
            "soak",
            sessions=LLM_SOAK_SESSIONS * concurrency,
            concurrency=concurrency,
            session_seconds=LLM_SOAK_SESSION_S,
            dial_timeout_s=120,
            arrival_interval_ms=LLM_SOAK_INTERVAL_MS // concurrency,
            probe=llm_probe(),
        )
        report = json.loads(Path(path).read_text())
        observed = llm_soak_observation(report, concurrency=concurrency)
    except Exception:
        # Keep how far the soak got and the state around the stop, then fail as before.
        progress = soak_progress(run.dir / "soak.sessions.jsonl")
        with contextlib.suppress(Exception):
            progress["resource_boundaries"] = {"before": initial, "after": boundary(time.time())}
        run.outcome[f"{observation}_progress"] = progress
        write_observation(run.dir / f"{observation.replace('_', '-')}-progress.json", progress)
        run.checkpoint()
        raise
    final = time.time()
    observed["resource_boundaries"] = {
        "before": initial,
        "after": boundary(final),
    }
    # This distinct request verifies that the same deployed service remains usable.
    reuse = run.load(
        "reuse",
        sessions=1,
        concurrency=1,
        session_seconds=LLM_SESSION_S,
        dial_timeout_s=120,
        probe=llm_probe(),
    )
    again = json.loads(Path(reuse).read_text()).get("sessions") or []
    if (
        len(again) != 1
        or again[0].get("outcome") != "ok"
        or not stream_is_complete((again[0].get("timing") or {}).get("stream_events"))
    ):
        raise ValueError("Model soak service failed its final reuse probe")
    run.end()
    run.outcome[observation] = observed
    write_observation(run.dir / f"{observation.replace('_', '-')}.json", observed)
    run.checkpoint()


# Plan 31 M0 concurrency curve: one replica declares CURVE_DECLARED sessions; the load offers
# 1, 2, 4 and 8 at a time, CURVE_WAVES times over, and every step is reported, including the
# one where success, first output or cadence breaks. A failed step never hides later steps.
CURVE_STEPS = (1, 2, 4, 8)
CURVE_DECLARED = 8
CURVE_WAVES = 6
CURVE_ECHO_SESSION_S = 20
CURVE_LLM_SESSION_S = LLM_SESSION_S


def curve_step(report, concurrency):
    """One step of the curve from the load client's report: success, first output, cadence."""
    from report import percentiles

    rows = report.get("sessions") or []
    ok = [row for row in rows if row.get("outcome") == "ok"]
    outcomes = {}
    for row in rows:
        outcomes[row.get("outcome") or "unknown"] = (
            outcomes.get(row.get("outcome") or "unknown", 0) + 1
        )
    tokens_per_s = [
        (row.get("timing") or {}).get("stream_events_per_s")
        for row in ok
        if finite((row.get("timing") or {}).get("stream_events_per_s"))
    ]
    return {
        "concurrency": concurrency,
        "offered": len(rows),
        "ok": len(ok),
        "success_rate": round(len(ok) / len(rows), 4) if rows else 0.0,
        "outcomes": outcomes,
        "queue_wait_ms": percentiles(row.get("queue_wait_ms") for row in ok),
        "first_media_ms": percentiles(row.get("first_media_ms") for row in ok),
        "max_gap_ms": percentiles(row.get("max_gap_ms") for row in ok),
        **({"stream_events_per_s": percentiles(tokens_per_s)} if tokens_per_s else {}),
        "generator_bound": bool((report.get("generator") or {}).get("generator_bound")),
    }


def concurrency_curve(
    run, name, *, fixture, kind, session_s, probe=None, deploy_extra=None, record=None
):
    """Run every curve step on one warm replica and record each, then fail if none passed."""
    from report import write_observation

    require_client(run, name)
    run.kind, run.fixture = kind, fixture
    run.deploy(
        warm=1,
        max_replicas=1,
        sessions_per_replica=CURVE_DECLARED,
        placement=["nebius"],
        wait_timeout_s=1800,
        recycle="reuse",
        **(deploy_extra or {}),
    )
    run.begin()
    steps = []
    for n in CURVE_STEPS:
        if n > CURVE_DECLARED:
            break
        try:
            path = run.load(
                f"curve-{n}",
                sessions=n * CURVE_WAVES,
                concurrency=n,
                session_seconds=session_s,
                dial_timeout_s=120,
                report_unclean=True,
                **({"probe": probe} if probe else {}),
            )
            steps.append(curve_step(json.loads(Path(path).read_text()), n))
        except (RuntimeError, ValueError, OSError) as error:
            steps.append({"concurrency": n, "error": f"{type(error).__name__}: {error}"[:300]})
        run.checkpoint()
    run.end()
    curve = {
        "fixture": fixture,
        "declared_sessions_per_replica": CURVE_DECLARED,
        "waves_per_step": CURVE_WAVES,
        "session_s": session_s,
        **(record or {}),
        "steps": steps,
        "highest_clean_step": max(
            (
                step["concurrency"]
                for step in steps
                if step.get("success_rate") == 1.0 and not step.get("generator_bound")
            ),
            default=None,
        ),
    }
    run.outcome["concurrency_curve"] = curve
    write_observation(run.dir / "concurrency-curve.json", curve)
    if curve["highest_clean_step"] is None:
        raise ValueError(f"{name}: no curve step served every offered session")


def m0_curve_echo(run):
    """Plan 31 M0: GPU Echo at 1/2/4/8 sessions on one replica (the platform's own overhead)."""
    concurrency_curve(
        run, "m0-curve-echo", fixture="gpu_echo", kind="websocket", session_s=CURVE_ECHO_SESSION_S
    )


def m0_curve_llm(run):
    """Plan 31 M0: the vLLM fixture at 1/2/4/8 streamed completions on one replica."""
    concurrency_curve(
        run,
        "m0-curve-llm",
        fixture="http_llm",
        kind="http_stream",
        session_s=CURVE_LLM_SESSION_S,
        probe=llm_probe(),
        deploy_extra={"startup_timeout_s": LLM_STARTUP_TIMEOUT_S},
    )


# Plan 31 M0 voice: Haru-4B full duplex. The probe replays the pinned synthesized speech as
# Ogg/Opus pages (80 ms each, header pages once), exactly as a caller's microphone would; Haru
# answers one 133 ms frame per user frame, so the gap between audio frames shows whether each
# conversation is still served in real time at that concurrency.
DUPLEX_SPEECH = Path(__file__).resolve().parents[1] / "validation/fixtures/duplex_speech_60s.json"
CURVE_VOICE_SESSION_S = 30
VOICE_PAGE_MS = 80
VOICE_MAX_GAP_MS = 1000


def duplex_speech_probe(path=DUPLEX_SPEECH):
    """The load client's probe for a Moshi-style full-duplex voice app (kind byte 0x01 audio)."""
    fixture = json.loads(Path(path).read_text())
    pages = len(fixture.get("media") or [])
    if len(fixture.get("setup") or []) != 2 or pages * VOICE_PAGE_MS < CURVE_VOICE_SESSION_S * 1000:
        raise ValueError("the duplex speech fixture is shorter than one voice session")
    return {
        "setup": fixture["setup"],
        "media": fixture["media"],
        "cadence_ms": VOICE_PAGE_MS,
        "first_media": {"binary_prefix_hex": "01"},
        "max_gap_ms": VOICE_MAX_GAP_MS,
    }


def m0_curve_haru(run):
    """Plan 31 M0: Haru-4B on vLLM-Omni at 1/2/4/8 full-duplex conversations on one GPU."""
    from workloads import fixture_spec_path

    if not Path(fixture_spec_path(run.stack, "haru")).is_file():
        raise RuntimeError(
            "m0-curve-haru needs the haru fixture in the pack: build and digest-pin "
            "apps/fixtures/haru-voice, set its image in apps/fixtures/r7-models.json, repack"
        )
    concurrency_curve(
        run,
        "m0-curve-haru",
        fixture="haru",
        kind="websocket",
        session_s=CURVE_VOICE_SESSION_S,
        probe=duplex_speech_probe(),
        record={"probe_input_sha256": digest_file(DUPLEX_SPEECH)},
    )


# Plan 31 M0 item 4: where a GPU cold start's seconds go. Each cycle waits for the app to be
# back at zero workers, then sends one session, so a fresh Nebius VM is launched, enrolled,
# given its artifacts and started. The directory already times every step: the allocation's
# launch milestones (intent -> provider running -> challenge -> credential -> agent joined ->
# artifact grants -> artifact verified -> replica claimed -> admittable) and the replica's
# cold_start phases. This workload only triggers real starts and summarizes them per step.
COLD_STARTS = 3
COLD_START_DIAL_TIMEOUT_S = 1800
COLD_START_SCALE_DOWN_S = 1200
COLD_START_SESSION_S = 10


def cold_start_breakdown(statuses):
    """Per-step distributions of the allocations' first launches and replica cold starts.

    statuses are GET /v1/worker-enrollment/{allocation}/status bodies. A launch that never
    became admittable is listed under incomplete with how far it got, never dropped.
    """
    from benchmark import rounded
    from report import percentiles

    milestones, admittable, replica_steps, incomplete = {}, [], {}, []
    for status in statuses:
        launch = status.get("launch") or {}
        for milestone in launch.get("milestones") or []:
            milestones.setdefault(milestone["name"], []).append(milestone["step_seconds"])
        if launch.get("admittable_seconds") is None:
            reached = [m["name"] for m in launch.get("milestones") or []]
            incomplete.append(
                {"allocation_id": status.get("allocation_id"), "reached": reached[-1:] or None}
            )
        else:
            admittable.append(launch["admittable_seconds"])
        for replica in status.get("replicas") or []:
            for start in replica.get("starts") or []:
                if start.get("kind") != "cold_start":
                    continue
                for step in start.get("steps") or []:
                    if step.get("seconds") is not None:
                        replica_steps.setdefault(step["name"], []).append(step["seconds"])

    def summarize(values):
        return {name: rounded(percentiles(v)) for name, v in values.items()}

    distribution = percentiles(admittable)
    return {
        "launches": len(statuses),
        "admittable_s": rounded(distribution) if distribution else None,
        "launch_steps_s": summarize(milestones),
        "replica_cold_start_steps_s": summarize(replica_steps),
        "incomplete": incomplete,
    }


def wait_for_zero_workers(run, timeout_s):
    """Wait until the app has no worker; return the seconds waited."""
    started = time.monotonic()
    while run.allocations():
        if time.monotonic() - started > timeout_s:
            raise TimeoutError(f"the app kept a worker for {timeout_s} s after its session")
        time.sleep(10)
    return round(time.monotonic() - started, 1)


def m0_gpu_cold_start(run):
    """Plan 31 M0: COLD_STARTS GPU cold starts from zero workers, broken down by step."""
    from workloads import Journey

    j = Journey(run)
    run.fixture = "gpu_echo"
    run.deploy(
        warm=0,
        max_replicas=1,
        placement=["nebius"],
        startup_timeout_s=COLD_START_DIAL_TIMEOUT_S,
        wait=False,
    )
    run.begin()
    cycles, seen = [], set()
    for i in range(COLD_STARTS):
        cycle = {"scale_down_wait_s": wait_for_zero_workers(run, COLD_START_SCALE_DOWN_S)}
        cycles.append(cycle)
        path = run.load(
            f"cold-{i}",
            sessions=1,
            concurrency=1,
            session_seconds=COLD_START_SESSION_S,
            dial_timeout_s=COLD_START_DIAL_TIMEOUT_S,
            report_unclean=True,
        )
        sessions = json.loads(Path(path).read_text()).get("sessions") or []
        cycle["outcome"] = sessions[0].get("outcome") if len(sessions) == 1 else None
        cycle["client_queue_wait_ms"] = sessions[0].get("queue_wait_ms") if sessions else None
        fresh = [a["allocation_id"] for a in run.allocations() if a["allocation_id"] not in seen]
        cycle["allocations"] = fresh
        seen.update(fresh)
        cycle["statuses"] = [
            run.stack.operator("GET", f"/v1/worker-enrollment/{allocation}/status")
            for allocation in fresh
        ]
        run.checkpoint()
    run.end()
    statuses = [status for cycle in cycles for status in cycle["statuses"]]
    breakdown = cold_start_breakdown(statuses)
    (run.dir / "cold-start-breakdown.json").write_text(
        json.dumps({"breakdown": breakdown, "cycles": cycles}, indent=2, default=str) + "\n"
    )
    run.outcome["cold_start_breakdown"] = breakdown
    j.expect(
        f"{COLD_STARTS} sessions each served from a fresh GPU worker",
        all(c["outcome"] == "ok" and len(c["allocations"]) == 1 for c in cycles),
        [{k: c[k] for k in ("outcome", "allocations")} for c in cycles],
    )
    j.expect(
        "every launch reached admittable with its steps recorded",
        not breakdown["incomplete"] and bool(breakdown["launch_steps_s"]),
        breakdown["incomplete"] or breakdown["launch_steps_s"],
    )


def digest_file(path):
    """SHA-256 of a file's bytes, so the report names the exact probe input."""
    import hashlib

    return hashlib.sha256(Path(path).read_bytes()).hexdigest()


GPU_WORKLOADS = {
    "bench-capacity": bench_capacity,
    "gpu-echo": echo_lifecycle,
    "gpu-speaches": speech,
    "gpu-http-llm": http_llm,
    "bench-echo": bench_echo,
    "bench-recycle": bench_recycle,
    "bench-llm": bench_llm,
    "bench-llm-recycle": bench_llm_recycle,
    "bench-llm-soak": bench_llm_soak,
    "m0-llm-soak-declared": m0_llm_soak_declared,
    "m0-curve-echo": m0_curve_echo,
    "m0-curve-llm": m0_curve_llm,
    "m0-curve-haru": m0_curve_haru,
    "m0-gpu-cold-start": m0_gpu_cold_start,
}
