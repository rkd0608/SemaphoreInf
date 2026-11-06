"""Cloud-free regression tests for validation cost and upload boundaries."""

import importlib.util
import io
import sys
import zipfile
from pathlib import Path

import pytest


def launcher():
    path = Path(__file__).parents[1] / "run.py"
    spec = importlib.util.spec_from_file_location("validation_launcher", path)
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


def test_budget_rejects_before_any_cloud_call(monkeypatch):
    module = launcher()
    monkeypatch.setattr(sys, "argv", ["run.py", "--gpu-smoke", "--budget-usd", "0.01"])
    monkeypatch.setattr(
        module.modal.Client,
        "from_credentials",
        lambda *args: pytest.fail("budget failure reached cloud authentication"),
    )
    with pytest.raises(ValueError, match="exceeds budget"):
        module.main()


def test_bundle_excludes_credentials_and_environment_files():
    names = zipfile.ZipFile(io.BytesIO(launcher().bundle())).namelist()
    assert names
    assert all(
        name.startswith(("adapters/src/", "runner/src/", "protocol/python/", "infra/validation/"))
        for name in names
    )
    assert not any(
        part in {".env", ".git", ".venv", "__pycache__", ".modal.toml"}
        for name in names
        for part in Path(name).parts
    )


def test_failed_cpu_preflight_never_allocates_gpu(monkeypatch, tmp_path):
    from types import SimpleNamespace

    module = launcher()
    monkeypatch.setattr(module, "current_readiness", lambda: {"baseline_blockers": []})
    calls, stopped = [], []
    monkeypatch.setattr(
        sys,
        "argv",
        [
            "run.py",
            "--gpu-smoke",
            "--output",
            str(tmp_path / "report.json"),
            "--budget-ledger",
            str(tmp_path / "budget.json"),
        ],
    )
    monkeypatch.setenv("MODAL_TOKEN_ID", "test-only")
    monkeypatch.setenv("MODAL_TOKEN_SECRET", "test-only")
    monkeypatch.setattr(module.modal.Client, "from_credentials", lambda *args: object())
    monkeypatch.setattr(module.modal.App, "lookup", lambda *args, **kwargs: object())
    monkeypatch.setattr(
        module.modal.Image,
        "from_registry",
        lambda *args, **kwargs: SimpleNamespace(run_commands=lambda *a: object()),
    )
    monkeypatch.setattr(module.modal.Volume, "from_name", lambda *args, **kwargs: object())

    def create(*args, **kwargs):
        calls.append(kwargs.get("gpu"))
        return SimpleNamespace(
            object_id="owned-cpu-test", terminate=lambda **kw: stopped.append("owned-cpu-test")
        )

    monkeypatch.setattr(module.modal.Sandbox, "create", create)
    monkeypatch.setattr(module, "bundle", lambda: b"")
    monkeypatch.setattr(module, "upload", lambda *args: None)
    monkeypatch.setattr(module, "execute", lambda *args: {"status": "fail", "phase": "prepare"})
    with pytest.raises(SystemExit) as result:
        module.main()
    assert result.value.code == 1
    assert calls == [None] and stopped == ["owned-cpu-test"]


def test_repeated_runs_cannot_reset_budget(tmp_path):
    module = launcher()
    ledger = tmp_path / "ledger.json"
    module.reserve_budget(ledger, 5, 2.083333, True)
    module.reserve_budget(ledger, 5, 2.083333, True)
    with pytest.raises(ValueError, match="cumulative"):
        module.reserve_budget(ledger, 5, 2.083333, True)


def test_endurance_plan_is_offline_and_uses_longer_envelope(monkeypatch, tmp_path, capsys):
    import json

    module = launcher()
    ledger = tmp_path / "absent.json"
    monkeypatch.setattr(
        sys,
        "argv",
        [
            "run.py",
            "--gpu-endurance",
            "--plan-only",
            "--budget-usd",
            "7.10",
            "--budget-ledger",
            str(ledger),
        ],
    )
    monkeypatch.setattr(
        module.modal.Client, "from_credentials", lambda *a: pytest.fail("cloud call")
    )
    module.main()
    result = json.loads(capsys.readouterr().out)
    assert result["gpu_lifetime_seconds"] == 4800
    assert result["additional_compute_envelope_usd"] == pytest.approx(9.833333)
    assert not result["within_requested_ceiling"] and not ledger.exists()


@pytest.mark.parametrize("value", ["nan", "inf", "-1"])
def test_invalid_budget_rejected_without_reservation(monkeypatch, tmp_path, value):
    module = launcher()
    ledger = tmp_path / "absent.json"
    monkeypatch.setattr(
        sys, "argv", ["run.py", "--budget-usd", value, "--budget-ledger", str(ledger)]
    )
    with pytest.raises(ValueError, match="finite and positive"):
        module.main()
    assert not ledger.exists()


def test_qualification_plan_never_contacts_cloud_or_reserves_budget(monkeypatch, tmp_path, capsys):
    import json

    module = launcher()
    ledger = tmp_path / "ledger.json"
    monkeypatch.setattr(
        sys,
        "argv",
        [
            "run.py",
            "--gpu-qualification",
            "--plan-only",
            "--budget-usd",
            "9.20",
            "--budget-ledger",
            str(ledger),
        ],
    )
    monkeypatch.setattr(
        module.modal.Client, "from_credentials", lambda *a: pytest.fail("cloud call")
    )
    module.main()
    result = json.loads(capsys.readouterr().out)
    assert result["gpu_lifetime_seconds"] == 4800
    assert result["additional_compute_envelope_usd"] == pytest.approx(9.833333)
    assert not result["within_requested_ceiling"] and not ledger.exists()
    names = zipfile.ZipFile(io.BytesIO(module.bundle())).namelist()
    assert "infra/validation/qualification.py" in names


def test_cli_budget_cannot_raise_recorded_approval(tmp_path):
    import json

    module = launcher()
    ledger = tmp_path / "ledger.json"
    ledger.write_text(json.dumps({"approved_compute_allowance_usd": 9.20, "entries": []}))
    with pytest.raises(ValueError, match="recorded approval"):
        module.reserve_budget(ledger, 100, 9.833333, True)
    assert json.loads(ledger.read_text())["entries"] == []


def test_stale_cached_report_cannot_count_as_new_evidence():
    import json
    from types import SimpleNamespace

    module = launcher()

    class Sandbox:
        calls = 0

        def exec(self, *args, **kwargs):
            self.calls += 1
            stdout = (
                []
                if self.calls == 1
                else SimpleNamespace(
                    read=lambda: json.dumps({"status": "pass", "job_run_id": "older-paid-attempt"})
                )
            )
            return SimpleNamespace(stdout=stdout, wait=lambda: 0)

    with pytest.raises(RuntimeError, match="stale validation report"):
        module.execute(Sandbox(), "prepare")


def test_uploaded_probe_contract_imports_and_checks_on_cpu():
    from infra.validation.job import source_canary

    result = source_canary()
    assert result["cumulative_audio_ms"] == 2800
    assert result["probe_imported"] and result["history_fixture_passed"]


def test_interrupted_stream_retains_latest_checkpoint_without_progress_files():
    from types import SimpleNamespace

    module = launcher()

    def broken_stream():
        yield '{"phase":"single_session_soak","elapsed_s":1383,"audio_chunks":439}\n'
        raise RuntimeError("Sandbox is shutting down")

    sandbox = SimpleNamespace(exec=lambda *a, **kw: SimpleNamespace(stdout=broken_stream()))
    with pytest.raises(module.ValidationJobError) as failure:
        module.execute(sandbox, "gpu", qualification=True, invocation_id="current-job")
    assert failure.value.job_run_id == "current-job"
    assert failure.value.last_progress["elapsed_s"] == 1383
    assert failure.value.last_progress["audio_chunks"] == 439


def test_interrupted_report_fetch_retains_the_same_failure_context():
    from types import SimpleNamespace

    module = launcher()

    class Sandbox:
        calls = 0

        def exec(self, *args, **kwargs):
            self.calls += 1
            if self.calls > 1:
                raise RuntimeError("Sandbox is shutting down")
            return SimpleNamespace(
                stdout=['{"phase":"single_session_soak","elapsed_s":60,"audio_chunks":17}\n'],
                wait=lambda: 137,
            )

    with pytest.raises(module.ValidationJobError) as failure:
        module.execute(Sandbox(), "gpu", invocation_id="current-job")
    assert failure.value.last_progress["audio_chunks"] == 17


def test_failure_status_is_captured_before_cleanup(monkeypatch, tmp_path):
    import json
    from types import SimpleNamespace

    module = launcher()
    monkeypatch.setattr(module, "current_readiness", lambda: {"baseline_blockers": []})
    output = tmp_path / "result.json"
    monkeypatch.setattr(
        sys,
        "argv",
        [
            "run.py",
            "--gpu-qualification",
            "--budget-usd",
            "10",
            "--budget-ledger",
            str(tmp_path / "budget.json"),
            "--output",
            str(output),
        ],
    )
    monkeypatch.setenv("MODAL_TOKEN_ID", "test-only")
    monkeypatch.setenv("MODAL_TOKEN_SECRET", "test-only")
    monkeypatch.setattr(module.modal.Client, "from_credentials", lambda *a: object())
    monkeypatch.setattr(module.modal.App, "lookup", lambda *a, **kw: object())
    monkeypatch.setattr(
        module.modal.Image,
        "from_registry",
        lambda *a: SimpleNamespace(run_commands=lambda *a: object()),
    )
    monkeypatch.setattr(module.modal.Volume, "from_name", lambda *a, **kw: object())
    actions = []

    def create(*args, **kwargs):
        name = "gpu" if kwargs.get("gpu") else "cpu"
        return SimpleNamespace(
            object_id=name,
            poll=lambda: actions.append(name + ":poll") or 137,
            terminate=lambda **kw: actions.append(name + ":terminate"),
        )

    def execute(*args):
        if args[1] == "prepare":
            return {"status": "prepared"}
        raise module.ValidationJobError("shutting down", "gpu-job", {"elapsed_s": 1383})

    monkeypatch.setattr(module.modal.Sandbox, "create", create)
    monkeypatch.setattr(module, "upload", lambda *a: None)
    monkeypatch.setattr(module, "bundle", lambda: b"")
    monkeypatch.setattr(module, "execute", execute)
    with pytest.raises(SystemExit) as stopped:
        module.main()
    assert stopped.value.code == 1
    result = json.loads(output.read_text())["phases"][-1]
    assert result["sandbox_id"] == "gpu" and result["job_run_id"] == "gpu-job"
    assert result["pre_cleanup_exit_code"] == 137 and result["sandbox_terminated"]
    assert result["last_checkpoint"]["elapsed_s"] == 1383
    assert actions == ["cpu:terminate", "gpu:poll", "gpu:terminate"]
