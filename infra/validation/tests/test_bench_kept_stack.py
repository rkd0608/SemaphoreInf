"""Kept-stack bench iteration (user 2026-11-27): rerun and teardown attach to the live stack."""

import json
import os
import sys
import time
from contextlib import nullcontext
from pathlib import Path

import pytest

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
import bench_launch

RUN_ID = "s5-20261127-0100-abcd"


@pytest.fixture
def packet(tmp_path, monkeypatch):
    """A bench packet with a frozen plan, a registry and the harness lock stubbed."""
    root = tmp_path / "repo"
    packet = root / "dist" / "bench-20261126"
    packet.mkdir(parents=True)
    plan = {
        "plan_sha256": "p1",
        "inputs": {"run_id": RUN_ID},
        "bench": {"lane": "phase1", "workloads": ["bench-echo", "bench-recycle"]},
    }
    (packet / "plan-bench.json").write_text(json.dumps(plan))
    state = root / "state.json"
    state.write_text(json.dumps({"active_resources": [{"id": "ec2-run", "run_id": RUN_ID}]}))
    monkeypatch.setattr(bench_launch, "ROOT", root)
    monkeypatch.setattr(bench_launch.harness, "STATE", "state.json")
    monkeypatch.setattr(
        bench_launch.harness, "locked", lambda _root: nullcontext({"owner": "writer"})
    )
    return packet


def write_result(work, **extra):
    work.mkdir(parents=True, exist_ok=True)
    result = {"run_id": RUN_ID, "plan_sha256": "p1", "status": "failed", **extra}
    (work / "result.json").write_text(json.dumps(result))


def test_kept_work_picks_the_newest_numbered_run_of_the_registered_stack(packet):
    write_result(packet / "run-bench-2")
    write_result(packet / "run-bench-10")
    (packet / "run-bench-notanumber").mkdir()
    work, plan = bench_launch.kept_work(packet)
    assert work.name == "run-bench-10" and plan["inputs"]["run_id"] == RUN_ID


def test_kept_work_finds_a_stack_whose_suite_died_before_result_json(packet):
    (packet / "run-bench-3").mkdir()
    work, _ = bench_launch.kept_work(packet)
    assert work.name == "run-bench-3"


def test_kept_work_refuses_when_the_stack_is_not_registered(packet):
    state = bench_launch.ROOT / "state.json"
    state.write_text(json.dumps({"active_resources": []}))
    write_result(packet / "run-bench-1")
    with pytest.raises(RuntimeError, match="no kept bench stack"):
        bench_launch.kept_work(packet)


@pytest.mark.parametrize("teardown, last", [(False, "--keep"), (True, "--teardown-only")])
def test_attach_lane_runs_the_suite_attached(packet, monkeypatch, teardown, last):
    """--run is what makes the suite act: without it the suite only validates and exits 0."""
    write_result(packet / "run-bench-1")
    calls = []
    monkeypatch.setattr(bench_launch.subprocess, "call", lambda argv: calls.append(argv) or 0)
    assert bench_launch.attach_lane(packet, teardown=teardown) == 0
    argv = calls[0]
    assert "--run" in argv and "--attach" in argv and argv[-1] == last
    assert argv[argv.index("--work") + 1].endswith("run-bench-1")
    assert argv[argv.index("--workload") + 1] == "bench-echo,bench-recycle"


def test_attach_lane_refuses_a_stack_from_another_plan(packet, monkeypatch):
    write_result(packet / "run-bench-1", plan_sha256="other")
    monkeypatch.setattr(bench_launch.subprocess, "call", lambda argv: pytest.fail("ran"))
    with pytest.raises(RuntimeError, match="not the one the kept stack"):
        bench_launch.attach_lane(packet, teardown=False)


def test_report_reads_the_newest_rerun_and_the_workload_benchmark(packet):
    work = packet / "run-bench-1"
    write_result(work, teardown={"verified_empty": False, "kept": "live"})
    old = time.time() - 60
    os.utime(work / "result.json", (old, old))
    rerun = {
        "run_id": RUN_ID,
        "plan_sha256": "p1",
        "status": "complete",
        "teardown": {"verified_empty": False, "kept": "live"},
        "workloads": {"bench-echo": {"status": "complete"}},
    }
    (work / "result-resumed-010203.json").write_text(json.dumps(rerun))
    for name in ("bench-echo", "bench-recycle-resume-0a1b"):
        (work / name).mkdir()
        (work / name / "benchmark.json").write_text("{}")
    report = bench_launch.campaign_report(packet)
    assert report["status"] == "complete" and report["kept_live"] is True
    assert report["path"].endswith("result-resumed-010203.json")
    assert report["benchmark"].endswith("run-bench-1/bench-echo/benchmark.json")
    assert report["benchmarks"]["bench-echo"].endswith("run-bench-1/bench-echo/benchmark.json")
    assert report["benchmarks"]["bench-recycle"].endswith(
        "run-bench-1/bench-recycle-resume-0a1b/benchmark.json"
    )


@pytest.mark.parametrize(
    "disk_gib, minimum, ok",
    [(60, 60 * 1024**3, True), (120, 120 * 1024**3, True), (60, 120 * 1024**3, False)],
)
def test_freeze_refuses_a_worker_disk_below_the_baked_image(disk_gib, minimum, ok):
    """A pre-pull bake (120 GiB) needs a template at least that large, caught offline."""
    receipt = {"image_min_disk_size_bytes": minimum}
    if ok:
        bench_launch.check_worker_disk({"disk_gib": disk_gib}, receipt)
    else:
        with pytest.raises(RuntimeError, match="below the baked image"):
            bench_launch.check_worker_disk({"disk_gib": disk_gib}, receipt)


def test_freeze_refuses_a_bake_receipt_without_its_image_minimum():
    with pytest.raises(RuntimeError, match="image minimum"):
        bench_launch.check_worker_disk({"disk_gib": 120}, {})



def test_a_phase2_plan_runs_its_own_workloads(packet, monkeypatch):
    plan = json.loads((packet / "plan-bench.json").read_text())
    workloads = ["bench-llm", "bench-recycle", "bench-llm-recycle"]
    plan["bench"] = {"lane": "phase2", "workloads": workloads}
    (packet / "plan-bench.json").write_text(json.dumps(plan))
    write_result(packet / "run-bench-1")
    calls = []
    monkeypatch.setattr(bench_launch.subprocess, "call", lambda argv: calls.append(argv) or 0)
    bench_launch.attach_lane(packet, teardown=False)
    argv = calls[0]
    assert argv[argv.index("--workload") + 1] == "bench-llm,bench-recycle,bench-llm-recycle"


@pytest.mark.parametrize(
    "lane, endpoint, ok",
    [
        ("phase1", "wss://89.169.1.2:8765/echo", True),
        ("phase1", "https://89.169.1.2:8765/v1/completions", False),
        ("phase2", "https://89.169.1.2:8765/v1/completions", True),
        ("phase2", "wss://89.169.1.2:8765/echo", False),
    ],
)
def test_the_raw_endpoint_scheme_matches_the_lane(lane, endpoint, ok):
    if ok:
        bench_launch.check_raw_endpoint(lane, endpoint)
    else:
        with pytest.raises(ValueError, match="raw container"):
            bench_launch.check_raw_endpoint(lane, endpoint)
