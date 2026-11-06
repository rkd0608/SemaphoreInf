"""Full Wave-2 qualification cannot be unlocked by baseline/fake evidence or budget."""

import json
import subprocess
import sys

import pytest

from infra.validation.preflight import current_readiness, readiness
from infra.validation.tests.test_cost_guards import launcher


def test_current_binding_cannot_seal_and_pin_changes_fail_closed():
    report = current_readiness()
    assert report["audit_pins_match"]
    assert not report["full_wave2_run_allowed"] and not report["full_wave2_sealed"]
    assert "checkpoint_export_import" in report["blockers"]
    assert "reversible_pause" in report["blockers"]
    assert not report["baseline_closes_full_wave2"]
    assert not report["baseline_run_allowed"]
    assert "explicit_native_resource_release_contract" in report["baseline_blockers"]
    assert "native_release_gpu_verification" not in report["blockers"]
    assert "native_release_and_slot_reuse" in report["pending_gpu_evidence"]
    assert "native_slot_reuse_probe" in report["blockers"]
    changed = readiness({"engine_commit": "new"}, {})
    assert "capability_audit_missing_or_pins_changed" in changed["blockers"]


def test_seal_block_precedes_any_reservation_or_cloud_auth(monkeypatch, tmp_path):
    module = launcher()
    ledger = tmp_path / "budget.json"
    monkeypatch.setattr(
        sys,
        "argv",
        ["run.py", "--gpu-seal", "--budget-usd", "1000", "--budget-ledger", str(ledger)],
    )
    monkeypatch.setattr(module, "reserve_budget", lambda *a: pytest.fail("seal reserved compute"))
    monkeypatch.setattr(
        module.modal.Client, "from_credentials", lambda *a: pytest.fail("seal used cloud")
    )
    with pytest.raises(ValueError, match="full Wave-2 GPU qualification blocked"):
        module.main()
    assert not ledger.exists()


def test_standalone_preflight_requires_no_cloud_sdk_and_returns_failure_for_seal():
    result = subprocess.run(
        [sys.executable, "infra/validation/preflight.py", "--require-seal-ready"],
        capture_output=True,
        text=True,
        check=False,
    )
    assert result.returncode == 1
    report = json.loads(result.stdout)
    assert report["cloud_contacted"] is False and report["compute_reserved_usd"] == 0


@pytest.mark.parametrize("flag", ["--gpu-smoke", "--gpu-endurance", "--gpu-baseline"])
def test_current_image_cannot_spend_on_unprovable_release(monkeypatch, tmp_path, flag):
    module = launcher()
    ledger = tmp_path / "budget.json"
    monkeypatch.setattr(
        sys, "argv", ["run.py", flag, "--budget-usd", "1000", "--budget-ledger", str(ledger)]
    )
    monkeypatch.setattr(module, "reserve_budget", lambda *a: pytest.fail("reserved compute"))
    monkeypatch.setattr(module.modal.Client, "from_credentials", lambda *a: pytest.fail("cloud"))
    monkeypatch.setattr(module, "bundle", lambda: pytest.fail("bundled source"))
    with pytest.raises(ValueError, match="explicit_native_resource_release_contract"):
        module.main()
    assert not ledger.exists()
