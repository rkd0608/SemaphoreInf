"""Package-driven GPU harness (plan 10, M3): planning, bundling, claiming and launching on CPU."""

import copy
import io
import json
import subprocess
import sys
import sysconfig
import zipfile
from pathlib import Path
from types import SimpleNamespace

import modal
import pytest

from infra.validation import package_job, package_run

QWEN = package_run.ROOT / "adapters/packages/qwen3_omni.json"


def _ledger(tmp_path, *, allowance=200.0, prior=100.0) -> Path:
    path = tmp_path / "budget.json"
    path.write_text(
        json.dumps(
            {
                "approved_compute_allowance_usd": allowance,
                "entries": [{"id": "prior", "reserved_usd": prior, "gpu": True}],
                package_run.STANDING: {},
            }
        )
    )
    return path


def _authorize(ledger: Path, key: str, evidence: dict, **override) -> None:
    state = json.loads(ledger.read_text())
    state[key] = {
        "standing_authorization": package_run.STANDING,
        "maximum_attempts": 1,
        "prior_reserved_usd": evidence["prior_reserved_usd"],
        "additional_reserved_compute_cap_usd": evidence["additional_compute_envelope_usd"],
        **{
            name: evidence[name]
            for name in ("package_sha256", "scenario", "gpus", "cpu_timeout_s", "gpu_timeout_s")
        },
        **override,
    }
    ledger.write_text(json.dumps(state))


def test_envelopes_scale_with_the_package_gpu_count():
    assert package_run.envelope("smoke", 2) == 8.916667
    assert package_run.envelope("continuous", 2) == 11.25
    assert package_run.envelope("smoke", 1) == round(0.75 + 7 * 2100 / 3600, 6)


def test_plan_is_offline_and_pins_the_package(tmp_path):
    evidence = package_run.plan(QWEN, "smoke", _ledger(tmp_path), 120.0)
    assert evidence["cloud_contacted"] is False and evidence["gpu"] == "H100!:2"
    assert evidence["package_sha256"] == package_run.digest(QWEN.read_bytes())
    assert evidence["model"] == "Qwen/Qwen3-Omni-30B-A3B-Instruct"
    assert (
        evidence["cumulative_reserved_usd"] == 108.916667 and evidence["within_requested_ceiling"]
    )


def _bundle_files() -> dict[str, bytes]:
    payload = package_run.bundle(QWEN, b"\x7fELF-binary")
    archive = zipfile.ZipFile(io.BytesIO(payload))
    return {name: archive.read(name) for name in archive.namelist()}


def test_bundle_carries_the_package_the_supervisor_and_no_credentials():
    files = _bundle_files()
    assert (
        "adapters/packages/qwen3_omni.json" in files
        and files["bin/sema-enginectl"] == b"\x7fELF-binary"
    )
    assert {f"infra/validation/{name}" for name in package_run.HARNESS} <= set(files)
    assert not any(".venv" in name or "__pycache__" in name for name in files)
    inventory = json.loads(files["package-bundle.json"])
    assert inventory["adapters/packages/qwen3_omni.json"] == package_run.digest(QWEN.read_bytes())


def test_the_job_imports_from_the_bundle_like_the_image(tmp_path):
    """Our packages exist only in the bundle in the image; the job must add their paths itself."""
    for name, data in _bundle_files().items():
        target = tmp_path / name
        target.parent.mkdir(parents=True, exist_ok=True)
        target.write_bytes(data)
    site = sysconfig.get_paths()["purelib"]
    code = (
        "import sys, importlib.util; sys.path[:] = [sys.argv[1], sys.argv[2]] + "
        "[p for p in sys.path if 'site-packages' not in p]; "
        "job = sys.argv[1] + '/infra/validation/package_job.py'; "
        "spec = importlib.util.spec_from_file_location('job', job); "
        "module = importlib.util.module_from_spec(spec); spec.loader.exec_module(module); "
        "from infra.validation.probe import continuous_soak"
    )
    done = subprocess.run(
        [sys.executable, "-S", "-c", code, str(tmp_path), site],
        capture_output=True,
        text=True,
        timeout=60,
        check=False,
    )
    assert done.returncode == 0, done.stderr[-2000:]


def test_claim_is_single_use_and_package_pinned(tmp_path):
    ledger = _ledger(tmp_path)
    evidence = package_run.plan(QWEN, "smoke", ledger, 120.0)
    key = "campaign_qwen_smoke_authorization"
    _authorize(ledger, key, evidence)
    before = ledger.read_bytes()
    wrong = copy.deepcopy(evidence)
    wrong["package_sha256"] = "0" * 64
    with pytest.raises(ValueError, match="package_run_requires"):
        package_run.claim(ledger, key, wrong, 120.0)
    assert ledger.read_bytes() == before
    with pytest.raises(ValueError, match="package_run_requires"):
        package_run.claim(ledger, key, evidence, 300.0)  # above the recorded allowance
    identity = package_run.claim(ledger, key, evidence, 120.0)
    state = json.loads(ledger.read_text())
    assert state[key]["claimed_by"] == identity
    assert state["entries"][-1] == {
        "id": identity,
        "reserved_usd": 8.916667,
        "gpu": True,
        "purpose": "one qwen3-omni-30b-a3b-instruct smoke package run",
        "authorization_key": key,
        "no_retries": True,
    }
    with pytest.raises(ValueError, match="package_run_requires"):
        package_run.claim(ledger, key, evidence, 120.0)


def _fake_modal(monkeypatch, prepare_status="pass"):
    monkeypatch.setenv("MODAL_TOKEN_ID", "test")
    monkeypatch.setenv("MODAL_TOKEN_SECRET", "test")
    monkeypatch.setattr(modal.Client, "from_credentials", lambda *args: object())
    monkeypatch.setattr(modal.App, "lookup", lambda *args, **kwargs: object())
    monkeypatch.setattr(modal.Volume, "from_name", lambda *args, **kwargs: object())
    monkeypatch.setattr(modal.Image, "from_registry", lambda *args: object())
    created, order = [], []

    def create(*args, **kwargs):
        created.append(kwargs)
        return SimpleNamespace(
            object_id=f"sb-{len(created)}",
            poll=lambda: order.append("poll") or None,
            terminate=lambda **kw: order.append("terminate"),
        )

    def execute(sandbox, phase, run_id, timeout_s):
        order.append(("execute", phase, timeout_s))
        return {
            "run_id": run_id,
            "phase": phase,
            "status": prepare_status if phase == "prepare" else "pass",
        }

    monkeypatch.setattr(modal.Sandbox, "create", create)
    monkeypatch.setattr("infra.validation.run.upload", lambda *args: None)
    monkeypatch.setattr(package_run, "execute", execute)
    return created, order


def test_launch_runs_prepare_then_exact_gpus_and_records_status_before_cleanup(
    tmp_path, monkeypatch
):
    created, order = _fake_modal(monkeypatch)
    evidence = package_run.plan(QWEN, "smoke", _ledger(tmp_path), 120.0)
    report = package_run.launch(evidence, b"", "reservation", tmp_path / "result.json")
    assert report["status"] == "pass"
    assert [c["gpu"] for c in created] == [None, "H100!:2"]
    assert [c["timeout"] for c in created] == [1800, 2100]
    assert [c["env"]["SEMA_PACKAGE"] for c in created] == ["adapters/packages/qwen3_omni.json"] * 2
    assert order == [
        ("execute", "prepare", 1800),
        "poll",
        "terminate",
        ("execute", "gpu", 2100),
        "poll",
        "terminate",
    ]


def test_failed_prepare_never_allocates_a_gpu(tmp_path, monkeypatch):
    created, _order = _fake_modal(monkeypatch, prepare_status="fail")
    evidence = package_run.plan(QWEN, "smoke", _ledger(tmp_path), 120.0)
    report = package_run.launch(evidence, b"", "reservation", tmp_path / "result.json")
    assert report["status"] == "fail" and [c["gpu"] for c in created] == [None]


def test_gpu_phase_refuses_hardware_that_does_not_match_the_package(monkeypatch):
    monkeypatch.setenv("SEMA_PACKAGE", "adapters/packages/qwen3_omni.json")
    monkeypatch.setattr(
        package_job,
        "gpu_sample",
        lambda: [
            {"index": "0", "name": "NVIDIA H200", "memory_total_mib": 143000, "memory_used_mib": 4}
        ],
    )
    started = []
    monkeypatch.setattr(package_job.subprocess, "Popen", lambda *a, **k: started.append(a))
    result = package_job.gpu("a" * 32, "smoke")
    assert result["error"] == "package_hardware_mismatch" and started == []


def test_ready_line_is_found_among_engine_logs(tmp_path):
    log = tmp_path / "engine.log"
    log.write_text(
        "INFO loading\n"
        '{"baseline_mib":{"0":4,"1":4},"enginectl":"ready","startup_s":312.5}\n'
        "INFO serving\n"
    )
    process = SimpleNamespace(poll=lambda: None, returncode=None)
    assert package_job.wait_ready(log, process, 5)["startup_s"] == 312.5
    dead = SimpleNamespace(poll=lambda: 1, returncode=1)
    with pytest.raises(RuntimeError, match="enginectl_exit"):
        package_job.wait_ready(_empty(tmp_path), dead, 5)


def _empty(tmp_path) -> Path:
    path = tmp_path / "empty.log"
    path.write_text("")
    return path


def test_gpu_phase_makes_the_unpacked_supervisor_executable(tmp_path, monkeypatch):
    """Smoke 1 failed: the fresh GPU container unpacked the binary without its exec bit."""
    binary = tmp_path / "sema-enginectl"
    binary.write_bytes(b"#!/bin/sh\nexit 0\n")
    binary.chmod(0o644)
    monkeypatch.setattr(package_job, "ENGINECTL", binary)
    monkeypatch.setattr(package_job, "CACHE", tmp_path)
    monkeypatch.setenv("SEMA_PACKAGE", "adapters/packages/qwen3_omni.json")
    (tmp_path / f"pkg-{'a' * 32}-input.pcm").write_bytes(bytes(32000))
    h100 = {"name": "NVIDIA H100 80GB HBM3", "memory_total_mib": 81559, "memory_used_mib": 4}
    monkeypatch.setattr(
        package_job, "gpu_sample", lambda: [{"index": "0", **h100}, {"index": "1", **h100}]
    )
    launched = []

    def popen(argv, **kwargs):
        launched.append(argv[0])
        assert Path(argv[0]).stat().st_mode & 0o111, "supervisor not executable"
        raise OSError("stop after launch check")

    monkeypatch.setattr(package_job.subprocess, "Popen", popen)
    result = package_job.gpu("a" * 32, "smoke")
    assert launched == [str(binary)]
    assert result["status"] == "fail" and result["error_type"] == "OSError"
    assert result["engine_stopped"] is True and "hardware_after" in result
