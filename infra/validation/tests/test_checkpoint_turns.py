"""The capture probe must create a live turn after its destructive history-cancel test."""

import asyncio
import base64
import json
from collections import deque
from types import SimpleNamespace
from unittest.mock import AsyncMock

import pytest
from semaphore.session.v0.session_pb2 import Envelope

from infra.validation import checkpoint_probe as probe


def event(kind, response_id, **extra):
    if kind == "response.output_audio.delta":
        extra.setdefault("metadata", {"audio_duration_ms": 10})
    return Envelope(
        kind=kind, payload_json=json.dumps({"response_id": response_id, **extra}).encode()
    )


def runner(events):
    queue = deque(events)

    async def next_output():
        if not queue:
            raise RuntimeError("test event sequence exhausted")
        return queue.popleft()

    return SimpleNamespace(
        session_id="platform",
        epoch=2,
        output={4: object()},
        generated_ms={"old": 1000},
        handle=AsyncMock(),
        acknowledge_event=AsyncMock(),
        next_output=next_output,
        queue=queue,
        sidecar=SimpleNamespace(acknowledge_playback=AsyncMock()),
    )


def test_new_turn_requires_its_own_audio_and_natural_completion():
    value = runner(
        [
            event(
                "response.output_audio.delta", "old", delta=base64.b64encode(b"old audio").decode()
            ),
            event("response.created", "new"),
            event(
                "response.output_audio.delta", "new", delta=base64.b64encode(b"new audio!").decode()
            ),
            event("response.done", "new", response={"id": "new", "status": "completed"}),
            event("playback.acknowledged", "new", played_ms=10, committed_ms=10, truncate=False),
        ]
    )
    result = {}
    reply = asyncio.run(probe.exercise_turn(value, result, bytes(32000), require_completion=True))
    assert reply["audio_bytes"] == len(b"new audio!")
    value.sidecar.acknowledge_playback.assert_awaited_once_with(
        response_id="new", played_ms=10, truncate=False
    )
    assert reply["completed_response_ids"] == ["new"] and not value.queue
    sent = [call.args[0] for call in value.handle.await_args_list]
    assert [e.kind for e in sent] == ["input_audio_buffer.append", "input_audio_buffer.commit"]
    assert sent[1].seq > sent[0].seq and json.loads(sent[1].payload_json) == {"final": True}
    assert result["checkpoint_input_seq"] == sent[-1].seq


@pytest.mark.parametrize("status", ["cancelled", "failed"])
def test_cancelled_or_failed_turn_cannot_be_the_capture_boundary(status):
    value = runner(
        [
            event("response.created", "new"),
            event("response.output_audio.delta", "new", delta=base64.b64encode(b"audio!").decode()),
            event("response.done", "new", response={"id": "new", "status": status}),
        ]
    )
    with pytest.raises(RuntimeError, match="not_naturally_completed"):
        asyncio.run(probe.exercise_turn(value, {}, bytes(32000), require_completion=True))


def test_old_audio_cannot_prove_post_resume_progress():
    value = runner(
        [
            event(
                "response.output_audio.delta", "old", delta=base64.b64encode(b"old audio").decode()
            ),
            event("error", "old"),
        ]
    )
    with pytest.raises(RuntimeError, match="engine_error"):
        asyncio.run(probe.exercise_turn(value, {}, bytes(32000), require_completion=False))


@pytest.mark.parametrize("blocked_append", [False, True])
def test_failed_turn_retains_whether_input_was_sent_or_output_was_missing(blocked_append):
    value, result = runner([]), {}

    async def wait_forever(*args):
        await asyncio.Event().wait()

    value.next_output = wait_forever
    if blocked_append:
        value.handle = wait_forever
    phase = "input_append" if blocked_append else "waiting_for_output"
    with pytest.raises(RuntimeError, match="checkpoint_turn_timeout:" + phase):
        asyncio.run(
            probe.exercise_turn(
                value, result, bytes(32000), require_completion=False, timeout_s=0.03
            )
        )
    progress = result["turn_attempts"][-1]
    assert progress["status"] == "timeout" and progress["phase"] == phase
    assert progress["input_chunks_sent"] == (0 if blocked_append else 1)
    assert progress["input_commit_sent"] is (not blocked_append)
    assert progress["audio_bytes"] == 0 and progress["fresh_response_count"] == 0


def test_pause_rechecks_unchanged_running_state_before_retrying_a_busy_owner(monkeypatch):
    operations = []
    count = 0

    async def control(action, **kwargs):
        nonlocal count
        operations.append(action)
        if action == "query":
            return {"ok": True, "barrier": {"phase": "running", "state_generation": 0}}
        count += 1
        if count == 1:
            return {
                "ok": False,
                "error_code": "failed_precondition",
                "error_message": "session_append_not_idle",
            }
        return {"ok": True, "barrier": {"phase": "paused", "state_generation": 1}}

    monkeypatch.setattr(probe.asyncio, "sleep", AsyncMock())
    reports = {}
    receipt = asyncio.run(probe.pause_when_idle(control, reports, "a" * 32, 0))
    assert receipt["ok"] and operations == ["pause", "query", "pause"]
    assert len(reports["pause_attempts"]) == 2


@pytest.mark.parametrize(
    "state",
    [{"phase": "uncertain", "state_generation": 0}, {"phase": "running", "state_generation": 1}],
)
def test_pause_does_not_retry_after_uncertain_or_changed_native_state(state):
    async def control(action, **kwargs):
        if action == "query":
            return {"ok": True, "barrier": state}
        return {
            "ok": False,
            "error_code": "failed_precondition",
            "error_message": "session_append_not_idle",
        }

    reports = {}
    with pytest.raises(RuntimeError, match="requires_reconciliation"):
        asyncio.run(probe.pause_when_idle(control, reports, "a" * 32, 0))
    assert len(reports["pause_attempts"]) == 1


@pytest.mark.parametrize(
    "scenario,failure",
    [
        ("component_capture", None),
        ("component_capture", "no_owners"),
        ("component_capture", "zero_frontier"),
        ("resident_baseline", None),
        ("resident_baseline", "no_owners"),
        ("resident_baseline", "zero_frontier"),
        ("resident_control", None),
        ("resident_control", "no_owners"),
    ],
)
def test_lifecycle_establishes_owned_turn_before_capture_and_preserves_input_frontier(
    monkeypatch, scenario, failure
):
    monkeypatch.setenv("SEMA_CHECKPOINT_SCENARIO", scenario)
    operations = []
    value = SimpleNamespace(engine_session_id="native")
    result = {
        "audio_bytes": 100,
        "resumed": True,
        "truncate_confirmed": True,
        "late_ack_cannot_expand_history": True,
        "errors": [],
    }

    async def turn(runner, result, stimulus, *, require_completion):
        assert stimulus == bytes(32000)
        assert require_completion is True
        operations.append("new_audio" if "completed_turn" in operations else "completed_turn")
        return {"status": "pass"}

    class Client:
        async def __aenter__(self):
            return self

        async def __aexit__(self, *args):
            return False

        async def post(self, url, *, headers, json):
            action = json["action"]
            label = action + ("_stale" if json.get("stale_lease") else "")
            operations.append(label)
            receipt = {
                "ok": True,
                "error_code": None,
                "barrier": {"phase": "running", "state_generation": 0},
            }
            if label == "query":
                count = operations.count("query")
                receipt["barrier"]["validation_live_progress"] = {
                    "status": "observed",
                    "phase": "running",
                    "session_id": "native",
                    "native_lease_generation": 1,
                    "frontier": {
                        "input_seq": count * 3,
                        "input_turn_seq": count,
                        "turn_epoch": 1,
                        "accepted_model_output_seq": count * 10,
                    },
                }
            if label == "query_stale":
                receipt.update(ok=False, error_code="stale_generation")
            if action == "inspect":
                receipt["inventory"] = {
                    "stages": [{}],
                    "validation_capture": {
                        "components": {
                            name: {"status": "pass"} for name in ("stage0", "ar_kv", "ar_request")
                        }
                    },
                }
                if scenario != "component_capture":
                    del receipt["inventory"]["validation_capture"]
                if failure == "no_owners":
                    receipt.update(
                        ok=False, inventory=None, error_code="state_inventory_unavailable"
                    )
            if action == "pause":
                receipt["barrier"] = {
                    "phase": "paused",
                    "state_generation": 1,
                    "frontier": {"input_seq": 0 if failure == "zero_frontier" else 3},
                }
            if action == "resume":
                receipt["barrier"]["state_generation"] = 1
            return SimpleNamespace(raise_for_status=lambda: None, json=lambda: receipt)

    monkeypatch.setattr(probe, "exercise_turn", turn)
    monkeypatch.setattr(probe.httpx, "AsyncClient", lambda **kw: Client())
    monkeypatch.setattr(
        probe, "Path", lambda value: SimpleNamespace(read_bytes=lambda: bytes(32000))
    )
    monkeypatch.setenv("SEMA_CHECKPOINT_TOKEN", "test-only")
    if failure is None:
        asyncio.run(probe.lifecycle(value, None, result))
        expected_operations = [
            "completed_turn",
            "query",
            "query_stale",
            "inspect",
        ]
        if scenario != "resident_control":
            expected_operations.extend(["pause", "inspect", "resume"])
        expected_operations.extend(["new_audio", "query"])
        assert operations == expected_operations
        assert result["native_controls"]["live_continuation"]["status"] == "pass"
        if scenario == "resident_control":
            assert "post_resume_audio" not in result["native_controls"]
            assert result["native_controls"]["pause_control"]["status"] == "not_exercised"
    else:
        expected = (
            "live_stage_owners_missing" if failure == "no_owners" else "initialized_input_frontier"
        )
        with pytest.raises(RuntimeError, match=expected):
            asyncio.run(probe.lifecycle(value, None, result))
        assert "resume" not in operations and "new_audio" not in operations
        if failure == "no_owners":
            assert "pause" not in operations
