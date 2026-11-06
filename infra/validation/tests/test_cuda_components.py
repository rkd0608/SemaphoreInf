"""Cost and sequencing guards for the weights-free CUDA gate; no cloud calls."""

import asyncio
import json
from types import SimpleNamespace

import modal
import pytest

from infra.validation import cuda_components as gate


@pytest.mark.parametrize("fault", ["cpu_failure", "success", "source_mismatch", "cleanup_failure"])
def test_cpu_gate_precedes_gpu_and_owned_containers_always_terminate(monkeypatch, tmp_path, fault):
    ledger = tmp_path / "budget.json"
    ledger.write_text(json.dumps({"entries": [], "approved_compute_allowance_usd": 0.10}))
    monkeypatch.setenv("MODAL_TOKEN_ID", "test-only")
    monkeypatch.setenv("MODAL_TOKEN_SECRET", "test-only")
    monkeypatch.setattr(modal.Client, "from_credentials", lambda *a: object())
    monkeypatch.setattr(modal.App, "lookup", lambda *a, **kw: object())
    monkeypatch.setattr(
        modal.Image, "from_registry", lambda *a: SimpleNamespace(run_commands=lambda *a: object())
    )
    allocations, stops = [], []

    def create(*args, **kwargs):
        allocations.append(kwargs)
        identity = str(len(allocations))

        def stop(**kwargs):
            stops.append(identity)
            if fault == "cleanup_failure":
                raise RuntimeError("cleanup failed")

        return SimpleNamespace(object_id=identity, terminate=stop)

    def execute(sandbox, phase, run_id):
        assert len(allocations) == (1 if phase == "cpu" else 2)
        return {
            "phase": phase,
            "status": "fail" if fault == "cpu_failure" else "pass",
            "attestation": {
                "source": "different" if fault == "source_mismatch" and phase == "cuda" else "same"
            },
        }

    from infra.validation import checkpoint

    monkeypatch.setattr(gate, "create_sandbox", create)
    monkeypatch.setattr(checkpoint, "upload", lambda *a: None)
    monkeypatch.setattr(gate, "execute", execute)
    report = gate.launch(b"", ledger, 0.10, tmp_path / "report.json", {})
    assert report["status"] == ("pass" if fault == "success" else "fail")
    assert len(allocations) == (1 if fault in ("cpu_failure", "cleanup_failure") else 2)
    assert stops == [str(i + 1) for i in range(len(allocations))]
    assert [a["gpu"] for a in allocations] == [None, "L4"][: len(allocations)]
    for allocation in allocations:
        assert allocation["timeout"] == 120 and allocation["block_network"] is True
        assert "volumes" not in allocation
    assert sum(e["reserved_usd"] for e in json.loads(ledger.read_text())["entries"]) == 0.10


def test_insufficient_budget_prevents_authentication_and_cloud_contact(monkeypatch, tmp_path):
    ledger = tmp_path / "budget.json"
    ledger.write_text(json.dumps({"entries": [], "approved_compute_allowance_usd": 0.05}))
    monkeypatch.setenv("MODAL_TOKEN_ID", "test-only")
    monkeypatch.setenv("MODAL_TOKEN_SECRET", "test-only")

    def unexpected(*args):
        raise AssertionError("cloud authentication must not be reached")

    monkeypatch.setattr(modal.Client, "from_credentials", unexpected)
    with pytest.raises(ValueError, match="budget exceeds recorded"):
        gate.launch(b"", ledger, 0.10, tmp_path / "report.json", {})
    assert not json.loads(ledger.read_text())["entries"]


def test_placement_timeout_cancels_the_pending_sdk_call(monkeypatch):
    cancelled = []

    async def never_scheduled(*args, **kwargs):
        try:
            await asyncio.Event().wait()
        finally:
            cancelled.append(True)

    monkeypatch.setattr(modal.Sandbox, "create", SimpleNamespace(aio=never_scheduled))
    monkeypatch.setattr(gate, "STARTUP_SECONDS", 0.01)
    with pytest.raises(TimeoutError):
        gate.create_sandbox("sleep", "infinity")
    assert cancelled == [True]


def test_queued_container_is_terminated_even_without_a_returned_handle(monkeypatch, tmp_path):
    from infra.validation import checkpoint

    ledger = tmp_path / "budget.json"
    ledger.write_text(json.dumps({"entries": [], "approved_compute_allowance_usd": 0.10}))
    monkeypatch.setenv("MODAL_TOKEN_ID", "test-only")
    monkeypatch.setenv("MODAL_TOKEN_SECRET", "test-only")
    monkeypatch.setattr(modal.Client, "from_credentials", lambda *a: object())
    monkeypatch.setattr(modal.App, "lookup", lambda *a, **kw: object())
    monkeypatch.setattr(
        modal.Image, "from_registry", lambda *a: SimpleNamespace(run_commands=lambda *a: object())
    )
    created_tags, queried_tags, stops = [], [], []

    def queued(*args, **kwargs):
        created_tags.append(kwargs["tags"])
        raise TimeoutError("not scheduled")

    def owned(**kwargs):
        queried_tags.append(kwargs["tags"])
        return [
            SimpleNamespace(object_id="pending-owned", terminate=lambda **kw: stops.append(True))
        ]

    monkeypatch.setattr(gate, "create_sandbox", queued)
    monkeypatch.setattr(modal.Sandbox, "list", owned)
    monkeypatch.setattr(checkpoint, "upload", lambda *a: pytest.fail("must not upload"))
    result = gate.launch(b"", ledger, 0.10, tmp_path / "result.json", {})
    assert result["status"] == "fail" and len(result["phases"]) == 1
    assert queried_tags == created_tags and len(created_tags) == 1
    assert len(created_tags[0]["semaphore_component_run"]) == 32
    assert stops == [True] and result["phases"][0]["sandbox_terminated"] is True
