"""Cloud-free guards for the bounded candidate integration checkpoint."""

import asyncio
import hashlib
import io
import json
import zipfile
from pathlib import Path
from types import SimpleNamespace

import modal
import pytest

from infra.validation import checkpoint, checkpoint_job
from infra.validation.checkpoint_hooks import capture_components
from infra.validation.checkpoint_probe import evaluate, require_capture_receipt
from infra.validation.checkpoint_server import describe_control


def sha(data):
    return hashlib.sha256(data).hexdigest()


def test_baseline_does_not_convert_a_failed_or_missing_capture_into_capture_success(monkeypatch):
    inventory = {"inventory": {"stages": [{"stage_id": 0}]}}
    reports = {}
    monkeypatch.delenv("SEMA_CHECKPOINT_SCENARIO", raising=False)
    with pytest.raises(RuntimeError, match="component_capture_failed"):
        require_capture_receipt(inventory, reports)
    monkeypatch.setenv("SEMA_CHECKPOINT_SCENARIO", "resident_baseline")
    require_capture_receipt(inventory, reports)
    assert reports["component_capture"]["status"] == "not_exercised"
    inventory["inventory"]["validation_capture"] = {"components": {"stage0": {"status": "fail"}}}
    with pytest.raises(RuntimeError, match="must_not_invoke_component_capture"):
        require_capture_receipt(inventory, reports)
    monkeypatch.setenv("SEMA_CHECKPOINT_SCENARIO", "component_capture")
    with pytest.raises(RuntimeError, match="component_capture_failed"):
        require_capture_receipt(inventory, reports)


def test_baseline_inventory_wrapper_never_dispatches_capture(monkeypatch):
    from infra.validation import checkpoint_hooks

    class Native:
        session_manager = SimpleNamespace(
            _state_barrier_session="native",
            runners={"native": SimpleNamespace(state_barrier=SimpleNamespace(phase="paused"))},
        )

        async def inspect_session_state(self, request_ids):
            return {"stages": [{"stage_id": 0}]}

    async def unexpected(*args):
        pytest.fail("baseline must not invoke capture")

    monkeypatch.setenv("SEMA_CHECKPOINT_SCENARIO", "resident_baseline")
    monkeypatch.setattr(checkpoint_hooks, "capture_components", unexpected)
    checkpoint_hooks.install(Native)
    assert asyncio.run(Native().inspect_session_state(["request"])) == {"stages": [{"stage_id": 0}]}


@pytest.mark.parametrize(
    "fault", [None, "source_changed", "gpu_failed", "cleanup_failed", "missing_case"]
)
def test_baseline_requires_complete_matching_cheap_gpu_evidence(tmp_path, fault):
    path = checkpoint.ROOT / "docs/verification/cuda-components-a10-20261106.json"
    report = json.loads(path.read_text())
    candidate = {k: report[k] for k in ("manifest_sha256", "profile_sha256")}
    if fault == "source_changed":
        candidate["manifest_sha256"] = "different"
    elif fault == "gpu_failed":
        report["phases"][-1]["status"] = "fail"
    elif fault == "cleanup_failed":
        report["phases"][-1]["sandbox_terminated"] = False
    elif fault == "missing_case":
        report["phases"][-1]["kv_components"].pop()
    staged = tmp_path / "evidence.json"
    staged.write_text(json.dumps(report))
    if fault:
        with pytest.raises(ValueError, match="component"):
            checkpoint.validate_component_gate(staged, candidate)
    else:
        assert checkpoint.validate_component_gate(staged, candidate)["status"] == "pass"


def test_fresh_process_matches_gpu_job_protocol_and_probe_imports():
    assert checkpoint_job.harness_canary() == {"fresh_process_job_probe_protocol_imports": True}


def test_bridge_preserves_typed_native_rejection_and_does_not_swallow_unexpected_errors():
    class Rejected(RuntimeError):
        code = "stale_generation"

    async def reject():
        raise Rejected("Session generation changed")

    async def crash():
        raise ValueError("unexpected bridge error")

    result = asyncio.run(describe_control(reject(), Rejected))
    assert result == {
        "ok": False,
        "error_code": "stale_generation",
        "error_message": "Session generation changed",
        "barrier": None,
        "inventory": None,
    }
    with pytest.raises(ValueError, match="unexpected"):
        asyncio.run(describe_control(crash(), Rejected))


def test_bridge_preserves_successful_native_control_receipt():
    async def accept():
        return SimpleNamespace(
            ok=True,
            error_code=None,
            error_message=None,
            state_barrier={"phase": "paused"},
            state_inventory={"stages": []},
        )

    result = asyncio.run(describe_control(accept(), RuntimeError))
    assert result["ok"] and result["barrier"] == {"phase": "paused"}
    assert result["inventory"] == {"stages": []}


def test_capture_binding_uses_named_rpc_and_primitive_arguments(monkeypatch):
    from unittest.mock import AsyncMock, Mock

    binding = {"session_id": "native"}
    component = b"test portable component"
    utility = AsyncMock(
        return_value={
            "component": component,
            "sha256": sha(component),
            "scope": "component_only",
            "checkpoint_supported": False,
            "admission_eligible": False,
            "target_installed": False,
        }
    )
    pool = SimpleNamespace(
        stage_id=0,
        collective_rpc=AsyncMock(return_value=[binding]),
        clients=[SimpleNamespace(call_utility_async=utility)],
    )
    orchestrator = SimpleNamespace(
        session_manager=SimpleNamespace(
            _state_barrier_session="native",
            runners={"native": SimpleNamespace(state_barrier=SimpleNamespace(phase="paused"))},
        ),
        stage_pools=[pool],
        _require_exclusive_state_control=Mock(),
    )
    monkeypatch.setenv("SEMA_CHECKPOINT_PROFILE_SHA256", "a" * 64)
    monkeypatch.setenv("SEMA_CHECKPOINT_MODEL_REVISION", "b" * 40)
    result = asyncio.run(capture_components(orchestrator, ["request"]))
    call = pool.collective_rpc.await_args.kwargs
    assert call["method"] == "semaphore_validation_binding"
    assert all(type(arg) is str for arg in call["args"])
    assert [c.args[0] for c in utility.await_args_list] == [
        "omni_capture_stage0_component",
        "omni_capture_ar_kv_component",
        "omni_capture_ar_request_component",
    ]
    assert all(part["status"] == "pass" for part in result["components"].values())
    assert result["all_stage_checkpoint"] is False


@pytest.fixture
def candidate(tmp_path):
    root = tmp_path / "bundle"
    installed = tmp_path / "installed"
    names = {
        "vllm_omni/engine/duplex_orchestrator.py": b"class DuplexOrchestrator: pass\n",
        "vllm_omni/worker/base.py": b"class OmniGPUWorkerBase: pass\n",
        "vllm_omni/worker/new.py": b"VALUE = 1\n",
    }
    original = b"class DuplexOrchestrator: old = True\n"
    manifest = {
        "files": [
            {
                "path": name,
                "base_sha256": sha(original) if i == 0 else None,
                "patched_sha256": sha(data),
            }
            for i, (name, data) in enumerate(names.items())
        ],
        "reviewed_vllm_dependency": {"files": {"vllm/dependency.py": sha(b"# native\n")}},
    }
    files = {
        "engine/manifest.json": json.dumps(manifest).encode(),
        "infra/engine/qualification/single-session-v1.resolved.json": b"{}\n",
    }
    lock = {
        "engine_manifest_sha256": sha(files["engine/manifest.json"]),
        "resolved_deploy_sha256": sha(b"{}\n"),
        "source_dependencies": {},
    }
    files["infra/engine/qualification/single-session-v1.lock.json"] = json.dumps(lock).encode()
    files.update({"engine-source/" + name: data for name, data in names.items()})
    files["checkpoint-bundle.json"] = json.dumps({n: sha(d) for n, d in files.items()}).encode()
    for name, data in files.items():
        path = root / name
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_bytes(data)
    for name, data in (
        ("vllm_omni/engine/duplex_orchestrator.py", original),
        ("vllm/dependency.py", b"# native\n"),
    ):
        path = installed / name
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_bytes(data)
    return root, installed, {"vllm": installed, "vllm_omni": installed}


def test_overlay_verifies_then_installs_exact_candidate_and_separate_instrumentation(candidate):
    root, installed, roots = candidate
    result = checkpoint_job.install_overlay(root, roots)
    data = (installed / "vllm_omni/engine/duplex_orchestrator.py").read_text()
    assert data == "class DuplexOrchestrator: pass\n" + checkpoint_job.POSTLUDE
    assert result["runtime_files"] == 3 and result["production_image_qualified"] is False
    assert result["validation_instrumentation_sha256"] == sha(data.encode())
    worker = (installed / "vllm_omni/worker/base.py").read_text()
    assert worker.endswith(checkpoint_job.WORKER_POSTLUDE)
    assert result["validation_worker_instrumentation_sha256"] == sha(worker.encode())


@pytest.mark.parametrize("fault", ["native", "base", "bundle", "unexpected_new_file"])
def test_overlay_refuses_all_mismatches_before_any_write(candidate, fault):
    root, installed, roots = candidate
    target = installed / "vllm_omni/engine/duplex_orchestrator.py"
    original = target.read_bytes()
    if fault == "native":
        (installed / "vllm/dependency.py").write_bytes(b"unknown native version")
    elif fault == "base":
        target.write_bytes(b"unknown engine version")
        original = target.read_bytes()
    elif fault == "bundle":
        (root / "engine-source/vllm_omni/worker/new.py").write_bytes(b"changed bundle")
    else:
        path = installed / "vllm_omni/worker/new.py"
        path.parent.mkdir(parents=True)
        path.write_bytes(b"unreviewed existing file")
    with pytest.raises(ValueError, match="checkpoint_"):
        checkpoint_job.install_overlay(root, roots)
    assert target.read_bytes() == original


def test_bundle_is_repeatable_and_allowlisted_without_credentials():
    source = Path("/tmp/semaphore-engine-v032-review")
    if not source.exists():
        pytest.skip("reviewed local candidate not supplied")
    first, evidence = checkpoint.build_bundle(source)
    assert first == checkpoint.build_bundle(source)[0]
    assert evidence["bundle_sha256"] == sha(first)
    names = zipfile.ZipFile(io.BytesIO(first)).namelist()
    assert "engine-source/vllm_omni/worker/ar_restore_install.py" in names
    assert not any(
        set(Path(name).parts) & {".env", ".git", ".venv", "__pycache__", ".modal.toml"}
        for name in names
    )
    assert not any(name.startswith("engine-source/tests/") for name in names)


def test_failed_cpu_phase_never_allocates_gpu_and_owned_container_is_terminated(
    monkeypatch, tmp_path
):
    ledger = tmp_path / "budget.json"
    ledger.write_text(json.dumps({"entries": [], "approved_compute_allowance_usd": 3}))
    monkeypatch.setenv("MODAL_TOKEN_ID", "test-only")
    monkeypatch.setenv("MODAL_TOKEN_SECRET", "test-only")
    monkeypatch.setattr(modal.Client, "from_credentials", lambda *a: object())
    monkeypatch.setattr(modal.App, "lookup", lambda *a, **k: object())
    monkeypatch.setattr(modal.Volume, "from_name", lambda *a, **k: object())
    monkeypatch.setattr(
        modal.Image, "from_registry", lambda *a: SimpleNamespace(run_commands=lambda *a: object())
    )
    created, stopped = [], []

    def create(*args, **kwargs):
        created.append(kwargs)
        return SimpleNamespace(object_id="owned", terminate=lambda **kw: stopped.append("owned"))

    monkeypatch.setattr(modal.Sandbox, "create", create)
    monkeypatch.setattr(checkpoint, "upload", lambda *a: None)
    monkeypatch.setattr(checkpoint, "execute", lambda *a: {"status": "fail", "phase": "prepare"})
    result = checkpoint.launch(b"", {}, ledger, 3, tmp_path / "out.json")
    assert result["status"] == "fail" and [c["gpu"] for c in created] == [None]
    assert stopped == ["owned"] and created[0]["timeout"] == 1200


def test_unapproved_budget_refuses_before_authentication(monkeypatch, tmp_path):
    ledger = tmp_path / "budget.json"
    ledger.write_text(json.dumps({"entries": [], "approved_compute_allowance_usd": 1}))
    monkeypatch.setenv("MODAL_TOKEN_ID", "test-only")
    monkeypatch.setenv("MODAL_TOKEN_SECRET", "test-only")
    monkeypatch.setattr(modal.Client, "from_credentials", lambda *a: pytest.fail("cloud reached"))
    with pytest.raises(ValueError, match="recorded approval"):
        checkpoint.launch(b"", {}, ledger, 3, tmp_path / "out.json")
    assert json.loads(ledger.read_text())["entries"] == []


@pytest.mark.parametrize(
    "change",
    [
        {"phases": [{"phase": "gpu", "status": "fail"}]},
        {"cloud_contacted": True},
        {"error_type": "RuntimeError"},
        {"manifest_sha256": "changed"},
    ],
)
def test_connection_continuation_cannot_reuse_a_possible_compute_attempt(
    monkeypatch, tmp_path, change
):
    ledger, output = tmp_path / "budget.json", tmp_path / "report.json"
    ledger.write_text(
        json.dumps(
            {
                "entries": [{"id": "old", "reserved_usd": round(checkpoint.ENVELOPE, 6)}],
                "approved_compute_allowance_usd": 3,
            }
        )
    )
    evidence = {
        "manifest_sha256": "reviewed",
        "profile_sha256": "profile",
        "cpu_timeout_s": 1200,
        "gpu_timeout_s": 1200,
    }
    output.write_text(
        json.dumps(
            {
                **evidence,
                "reservation_id": "old",
                "phases": [],
                "status": "fail",
                "error_type": "ConnectionError",
                "cloud_contacted": False,
                **change,
            }
        )
    )
    monkeypatch.setenv("MODAL_TOKEN_ID", "test-only")
    monkeypatch.setenv("MODAL_TOKEN_SECRET", "test-only")
    monkeypatch.setattr(modal.Client, "from_credentials", lambda *a: pytest.fail("cloud reached"))
    with pytest.raises(ValueError, match="cannot_resume"):
        checkpoint.launch(b"", evidence, ledger, 3, output, resume_before_allocation=True)
    assert len(json.loads(ledger.read_text())["entries"]) == 1


def test_narrow_result_preserves_unknown_release_and_cannot_promote_qualification():
    probe = {
        "audio_bytes": 100,
        "resumed": True,
        "truncate_confirmed": True,
        "late_ack_cannot_expand_history": True,
        "native_release_confirmed": False,
        "native_controls": {"post_resume_audio": {"status": "pass"}},
        "errors": ["native_close_unconfirmed:UnsupportedCapability"],
    }
    assert evaluate(probe)["status"] == "fail"  # ACK/audio alone is insufficient.
    probe["native_controls"]["live_continuation"] = {"status": "pass"}
    result = evaluate(probe)
    assert result["status"] == "pass" and result["native_release_status"] == "unverified"
    assert result["qualification_complete"] is False and probe["errors"]
    probe["errors"].append({"type": "RuntimeError", "detail": "native capture failed"})
    assert evaluate(probe)["status"] == "fail"
