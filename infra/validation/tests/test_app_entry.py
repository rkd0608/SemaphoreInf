"""Checks for the container-entry proof client, not a model protocol."""

import io

import pytest

from infra.validation.app_entry_probe import read_message


def test_streamed_websocket_fragments_preserve_message_bytes():
    """The gateway's streaming writer may fragment even a small message."""
    frames = bytes([1, 3]) + b"abc" + bytes([0, 2]) + b"de" + bytes([128, 1]) + b"f"
    assert read_message(None, io.BytesIO(frames)) == (1, b"abcdef")
    assert read_message(None, io.BytesIO(bytes([130, 3, 0, 255, 128]))) == (2, bytes([0, 255, 128]))


def test_continuation_without_message_is_refused():
    """Protocol errors must not turn into successful echo reports."""
    with pytest.raises(RuntimeError, match="invalid_message_fragment"):
        read_message(None, io.BytesIO(bytes([128, 1, 42])))


def test_offline_plan_does_not_claim_or_modify_budget(tmp_path, monkeypatch):
    """Preparation records the proposed envelope without renewing GPU permission."""
    import json
    from types import SimpleNamespace

    from infra.validation import app_plan

    root = app_plan.ROOT
    binary = tmp_path / "binary"
    data = bytearray(20)
    data[:6] = b"\x7fELF\x02\x01"
    data[18:20] = (62).to_bytes(2, "little")
    binary.write_bytes(data)
    ledger = tmp_path / "ledger.json"
    ledger.write_text(
        json.dumps({"entries": [{"reserved_usd": 10}], "approved_compute_allowance_usd": 10})
    )
    before = ledger.read_bytes()
    spec = root / "apps/examples/qwen3_omni.json"
    image = json.loads(spec.read_text())["image"]
    monkeypatch.setattr(
        app_plan.subprocess,
        "run",
        lambda *args, **kwargs: SimpleNamespace(
            stdout=json.dumps({"spec_sha256": "validated", "image": image})
        ),
    )
    result = app_plan.plan(
        spec,
        root / "apps/probes/qwen3_omni_voice.json",
        binary,
        root / "docs/verification/cpu-container-entry-20261108c.json",
        ledger,
    )
    assert result["cloud_contacted"] is False
    assert result["launch_ready"] is False
    assert result["budget"]["authorization_claimed"] is False
    assert result["budget"]["within_current_allowance"] is False
    assert result["budget"]["additional_proposed_compute_envelope_usd"] == 21.333333
    assert ledger.read_bytes() == before
    failed = tmp_path / "failed.json"
    failed.write_text(json.dumps({"status": "fail"}))
    with pytest.raises(ValueError, match="actual_cpu_container_entry_proof_required"):
        app_plan.plan(spec, root / "apps/probes/qwen3_omni_voice.json", binary, failed, ledger)
