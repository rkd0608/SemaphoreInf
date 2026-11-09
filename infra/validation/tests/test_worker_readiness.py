"""Worker refusal metadata survives native utility string transport into failed reports."""

import asyncio
import json
from types import SimpleNamespace

import pytest

from infra.validation.checkpoint_server import describe_control, worker_readiness_failure


@pytest.mark.parametrize(
    "reason",
    [
        "execute_model_idle",
        "turn_ended",
        "staged_prefill_absent",
        "pending_samples_allowed_or_absent",
        "prefetch_empty_declared_dict",
        "idle_listening",
    ],
)
@pytest.mark.parametrize(
    "phase",
    [
        "capture_check",
        "settlement_initial",
        "settlement_fenced",
        "settlement_committed",
    ],
)
def test_failed_native_utility_report_retains_exact_reason_and_phase(reason, phase):
    readiness = dict.fromkeys(
        [
            "execute_model_idle",
            "turn_ended",
            "staged_prefill_absent",
            "pending_samples_allowed_or_absent",
            "prefetch_empty_declared_dict",
            "idle_listening",
        ],
        True,
    )
    readiness[reason] = False
    report = {"phase": phase, "readiness": readiness}
    if reason in ("turn_ended", "idle_listening"):
        report["latch"] = LATCH
    message = (
        "Call to omni_settle_deferred_samples method failed: stage0_capture_model_work_pending:"
        + json.dumps(report)
    )

    async def native_result():
        return SimpleNamespace(
            ok=False,
            error_code="failed_precondition",
            error_message=message,
            state_barrier=None,
            state_inventory=None,
        )

    result = asyncio.run(describe_control(native_result(), ValueError))
    assert result["ok"] is False and result["inventory"] is None
    expected = {"phase": phase, "readiness": readiness, "reasons": [reason]}
    if reason in ("turn_ended", "idle_listening"):
        expected["latch"] = LATCH
    assert result["worker_readiness_failure"] == expected


def test_turn_latch_failure_without_latch_evidence_is_not_current_schema():
    readiness = dict.fromkeys(
        [
            "execute_model_idle",
            "turn_ended",
            "staged_prefill_absent",
            "pending_samples_allowed_or_absent",
            "prefetch_empty_declared_dict",
            "idle_listening",
        ],
        True,
    )
    readiness["turn_ended"] = False
    payload = json.dumps({"phase": "settlement_initial", "readiness": readiness})
    assert worker_readiness_failure("stage0_capture_model_work_pending:" + payload) is None


@pytest.mark.parametrize(
    "payload",
    [
        "{}",
        "null",
        "[]",
        "broken",
        "x" * 1025,
        '{"phase":[],"readiness":{}}',
        '{"phase":"settlement_initial","readiness":{"turn_ended":0}}',
    ],
)
def test_unknown_or_malformed_diagnostics_cannot_become_evidence(payload):
    assert worker_readiness_failure("stage0_capture_model_work_pending:" + payload) is None


LATCH = {
    "current_turn_ended": "false",
    "pending_speech_response_open": "false",
    "pending_speech_context": "true",
    "pending_terminator": "none",
    "last_terminator": "none",
    "pending_sample": {
        "event": "complete",
        "readable": True,
        "final": "turn_eos",
        "raw": "text",
        "hit": False,
        "stage2": True,
        "force_listen": False,
        "speech": "false",
        "turn_ended_after_commit": "true",
    },
}


def _message(latch, readiness_override=None):
    readiness = dict.fromkeys(
        [
            "execute_model_idle",
            "turn_ended",
            "staged_prefill_absent",
            "pending_samples_allowed_or_absent",
            "prefetch_empty_declared_dict",
            "idle_listening",
        ],
        True,
    )
    readiness["turn_ended"] = False
    readiness.update(readiness_override or {})
    report = {"phase": "settlement_initial", "readiness": readiness, "latch": latch}
    return "stage0_capture_model_work_pending:" + json.dumps(report, separators=(",", ":"))


@pytest.mark.parametrize(
    "sample",
    [None, {"event": "incomplete", "readable": False}, {"event": "unavailable", "readable": False}],
)
def test_latch_evidence_variants_are_retained(sample):
    latch = {**LATCH, "pending_sample": sample}
    assert worker_readiness_failure(_message(latch))["latch"] == latch
    assert worker_readiness_failure(_message(LATCH))["latch"] == LATCH


@pytest.mark.parametrize(
    "latch",
    [
        {**LATCH, "current_turn_ended": True},
        {**LATCH, "last_terminator": "12345"},
        {**LATCH, "extra": "x"},
        {**LATCH, "pending_sample": {**LATCH["pending_sample"], "final": 13}},
        {**LATCH, "pending_sample": {**LATCH["pending_sample"], "payload": "x"}},
        {**LATCH, "pending_sample": {"event": "complete", "readable": False, "final": "text"}},
        {**LATCH, "pending_sample": {"event": "incomplete", "readable": True}},
    ],
)
def test_malformed_latch_evidence_is_rejected(latch):
    assert worker_readiness_failure(_message(latch)) is None


def test_latch_evidence_requires_failed_turn_latch():
    override = {"turn_ended": True, "execute_model_idle": False}
    assert worker_readiness_failure(_message(LATCH, override)) is None
