"""The capture probe must create a live turn after its destructive history-cancel test."""

import asyncio
import base64
import hashlib
import json
from collections import deque
from types import SimpleNamespace
from unittest.mock import AsyncMock

import pytest
from semaphore.session.v0.session_pb2 import Envelope

from infra.validation import checkpoint_probe as probe

ZERO_SECOND_SHA256 = hashlib.sha256(bytes(32000)).hexdigest()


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
    attempt = result["turn_attempts"][-1]
    assert attempt["event_kinds"]["response.created"] == 1
    assert attempt["event_kinds"]["response.output_audio.delta"] == 2
    assert type(attempt["first_fresh_audio_s"]) is float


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

    async def turn(runner, result, stimulus, *, require_completion, timeout_s=60):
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
    monkeypatch.setenv("SEMA_CHECKPOINT_FOLLOWUP_SHA256", ZERO_SECOND_SHA256)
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


def test_stream_silence_paces_non_speech_input_and_drains_continuation_output():
    value = runner(
        [
            event("response.created", "cont"),
            event("response.output_audio.delta", "cont", delta=base64.b64encode(b"tail").decode()),
            event("response.done", "cont", response={"id": "cont", "status": "completed"}),
            event("playback.acknowledged", "cont", played_ms=10, committed_ms=10, truncate=False),
        ]
    )

    async def idle_after_events():
        if value.queue:
            return value.queue.popleft()
        await asyncio.sleep(1)
        raise AssertionError("unreachable")

    value.next_output = idle_after_events
    result = {"checkpoint_response_ids": ["old"]}
    report = asyncio.run(probe.stream_silence(value, result, 1, timeout_s=10))
    assert report["silence_chunks"] >= 1 and report["responses"] == ["cont"]
    assert report["response_statuses"] == {"cont": "completed"} and report["audio_bytes"] > 0
    sent = json.loads(value.handle.await_args_list[0].args[0].payload_json)
    assert sent["is_speech"] is False and base64.b64decode(sent["audio"]) == bytes(32000)
    assert result["checkpoint_response_ids"] == ["cont", "old"]


@pytest.mark.parametrize(
    ("report", "expected"),
    [
        ({"ok": False, "worker_readiness_failure": {"phase": "settlement_precheck"}}, True),
        ({"ok": False, "worker_readiness_failure": {"phase": "settlement_initial"}}, False),
        ({"ok": False}, False),
        ({"ok": True, "worker_readiness_failure": {"phase": "settlement_precheck"}}, False),
    ],
)
def test_only_the_read_only_precheck_returns_the_session_to_serving(report, expected):
    assert probe.boundary_not_reached(report) is expected


@pytest.mark.parametrize(
    "phase", ["settlement_precheck", "settlement_initial", "sweep", "stage_component"]
)
def test_settlement_lifecycle_closes_the_model_turn_before_settling(monkeypatch, phase):
    monkeypatch.setenv("SEMA_CHECKPOINT_SCENARIO", "settlement_capture")
    operations, inspections = [], []
    value = SimpleNamespace(engine_session_id="native")
    result = {
        "audio_bytes": 100,
        "resumed": True,
        "truncate_confirmed": True,
        "late_ack_cannot_expand_history": True,
        "errors": [],
    }

    async def turn(runner, result, stimulus, *, require_completion, timeout_s=60):
        operations.append("turn")
        return {"status": "pass"}

    async def silence(runner, result, seconds):
        operations.append("silence")
        return {"silence_chunks": seconds}

    paused = {"phase": "paused", "state_generation": 1, "native_lease_generation": 1}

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
            if action == "pause":
                receipt["barrier"] = {**paused, "frontier": {"input_seq": 3}}
            if action == "resume":
                receipt["barrier"]["state_generation"] = 1
            if action == "inspect" and json.get("label") is None:
                inspections.append(1)
                if len(inspections) == 1:
                    receipt["inventory"] = {"stages": [{}]}
                elif len(inspections) == 2:
                    receipt = {
                        "ok": False,
                        "error_code": "failed_precondition",
                        "barrier": None,
                        "inventory": None,
                        "worker_readiness_failure": {
                            "phase": "settlement_precheck"
                            if phase in ("sweep", "stage_component")
                            else phase,
                            "reasons": ["turn_ended"],
                        },
                    }
                else:
                    receipt["inventory"] = {
                        "stages": [{}],
                        "validation_capture": {
                            "real_cuda_pending_owner_before": phase != "sweep" or "unverified",
                            "pending_owner_drained_after": phase != "sweep" or "unverified",
                            "host_settlement": {
                                "status": "settled",
                                "session_id": "native",
                                "operation_id": operations_ids[-1],
                                "state_generation": 1,
                                "native_lease_generation": 1,
                                "frontier": {"input_seq": 3},
                                "checkpoint_supported": False,
                                "admission_eligible": False,
                            },
                            "components": {
                                n: {"status": "pass"} for n in ("stage0", "ar_kv", "ar_request")
                            },
                            "stage_components": {
                                n: {
                                    "status": "fail"
                                    if phase == "stage_component" and n == "talker_kv"
                                    else "pass"
                                }
                                for n in probe.STAGE_COMPONENTS
                            },
                            "native_request_shapes": {"1": {"requests": []}, "2": {"requests": []}},
                        },
                    }
                    if phase == "sweep":
                        receipt["inventory"]["native_inventory_error"] = (
                            "state_inventory_scan_limit"
                        )
            if action == "pause":
                operations_ids.append(json["operation_id"])
            return SimpleNamespace(raise_for_status=lambda: None, json=lambda: receipt)

    operations_ids = []
    monkeypatch.setattr(probe, "exercise_turn", turn)
    monkeypatch.setattr(probe, "stream_silence", silence)
    monkeypatch.setattr(probe.httpx, "AsyncClient", lambda **kw: Client())
    monkeypatch.setattr(
        probe, "Path", lambda value: SimpleNamespace(read_bytes=lambda: bytes(32000))
    )
    monkeypatch.setenv("SEMA_CHECKPOINT_TOKEN", "test-only")
    monkeypatch.setenv("SEMA_CHECKPOINT_FOLLOWUP_SHA256", ZERO_SECOND_SHA256)
    if phase == "settlement_initial":
        with pytest.raises(RuntimeError, match="native_inventory_failed"):
            asyncio.run(probe.lifecycle(value, None, result))
        assert "resume" not in operations and "silence" not in operations
        return
    if phase == "stage_component":
        with pytest.raises(RuntimeError, match="checkpoint_stage_component_capture_failed"):
            asyncio.run(probe.lifecycle(value, None, result))
        # Judged only after resume and the follow-up turn: every other check still ran.
        assert operations.count("turn") == 2 and "resume" in operations[9:]
        controls = result["native_controls"]
        assert controls["stage_components"]["talker_kv"]["status"] == "fail"
        assert set(controls["native_request_shapes"]) == {"1", "2"}
        return
    if phase == "sweep":
        with pytest.raises(RuntimeError, match="checkpoint_native_inventory_failed"):
            asyncio.run(probe.lifecycle(value, None, result))
        assert operations.count("turn") == 2 and "resume" in operations[9:]
        assert result["native_controls"]["native_inventory"]["status"] == "fail"
        assert result["native_controls"]["host_settlement"]["status"] == "settled"
        return
    asyncio.run(probe.lifecycle(value, None, result))
    assert operations[:9] == [
        "turn",
        "query",
        "query_stale",
        "inspect",
        "pause",
        "inspect",
        "resume",
        "silence",
        "pause",
    ]
    assert len(set(operations_ids)) == 2
    cycles = result["native_controls"]["turn_close_cycles"]
    assert len(cycles) == 1 and cycles[0]["readiness"]["phase"] == "settlement_precheck"
    assert result["native_controls"]["host_settlement"]["operation_id"] == operations_ids[-1]


def test_stream_silence_keeps_streaming_until_a_unit_driven_response_finishes():
    """H100 A/B arm 0: the model answered pending speech, which needs input units to complete."""
    value = runner([])
    events = []

    async def next_output():
        appends = value.handle.await_count
        if appends >= 1 and not events:
            events.append("created")
            return event("response.created", "late")
        if appends >= 4 and len(events) == 1:
            events.append("done")
            return event("response.done", "late", response={"id": "late", "status": "completed"})
        if appends >= 4 and len(events) == 2:
            events.append("listen")
            return event("response.listen", "late")
        await asyncio.sleep(0.3)
        raise TimeoutError

    value.next_output = next_output
    result = {"checkpoint_response_ids": []}
    report = asyncio.run(probe.stream_silence(value, result, 1, timeout_s=15))
    assert report["silence_chunks"] >= 4
    assert report["response_statuses"] == {"late": "completed"}


def test_stream_silence_returns_when_the_model_only_listens():
    value = runner([])

    async def only_listening():
        await asyncio.sleep(0.3)
        raise TimeoutError

    value.next_output = only_listening
    report = asyncio.run(probe.stream_silence(value, {}, 2, timeout_s=10))
    assert report["silence_chunks"] >= 2 and report["responses"] == []


def test_turn_keeps_streaming_silence_until_an_end_of_speech_answer():
    """H100 control A/B: the model waited for end of speech; a stalled client starved it."""
    value = runner([])
    script = [
        event("response.created", "answer"),
        event("response.output_audio.delta", "answer", delta=base64.b64encode(b"late").decode()),
        event("response.done", "answer", response={"id": "answer", "status": "completed"}),
        event("playback.acknowledged", "answer", played_ms=10, committed_ms=10, truncate=False),
    ]

    async def answers_after_silence():
        # stimulus append + commit, then the reply only after two trailing silence units
        if value.handle.await_count >= 4 and script:
            return script.pop(0)
        await asyncio.sleep(0.3)
        raise TimeoutError

    value.next_output = answers_after_silence
    result = {}
    reply = asyncio.run(
        probe.exercise_turn(value, result, bytes(32000), require_completion=True, timeout_s=15)
    )
    assert reply["completed_response_ids"] == ["answer"]
    sent = [json.loads(c.args[0].payload_json) for c in value.handle.await_args_list]
    trailing = [p for p in sent[2:] if "audio" in p]
    assert sent[0]["is_speech"] is True and trailing and all(not p["is_speech"] for p in trailing)
    assert result["turn_attempts"][-1]["trailing_silence_chunks"] >= 2


def _lifecycle_client(operations):
    class Client:
        async def __aenter__(self):
            return self

        async def __aexit__(self, *args):
            return False

        async def post(self, url, *, headers, json):
            label = json["action"] + ("_stale" if json.get("stale_lease") else "")
            operations.append(label)
            receipt = {"ok": True, "barrier": {"phase": "running", "state_generation": 0}}
            if label == "query_stale":
                receipt.update(ok=False, error_code="stale_generation")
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
            if label == "inspect":
                receipt["inventory"] = {"stages": [{}]}
            return SimpleNamespace(raise_for_status=lambda: None, json=lambda: receipt)

    return Client()


@pytest.mark.parametrize("followup", ["same", "distinct"])
def test_unpaused_closure_streams_the_same_silence_without_any_pause(monkeypatch, followup):
    import hashlib

    monkeypatch.setenv("SEMA_CHECKPOINT_SCENARIO", "unpaused_closure")
    monkeypatch.setenv("SEMA_CHECKPOINT_TOKEN", "test-only")
    if followup == "same":
        monkeypatch.setenv("SEMA_CHECKPOINT_FOLLOWUP", followup)
    else:
        monkeypatch.delenv("SEMA_CHECKPOINT_FOLLOWUP", raising=False)  # the default
    distinct = b"\x01" * 64000
    monkeypatch.setenv("SEMA_CHECKPOINT_FOLLOWUP_SHA256", hashlib.sha256(distinct).hexdigest())
    files = {
        "/cache/qualification-input.pcm": bytes(32000),
        "/cache/checkpoint-followup-distinct.pcm": distinct,
    }
    monkeypatch.setattr(
        probe, "Path", lambda value: SimpleNamespace(read_bytes=lambda: files[value])
    )
    operations, stimuli, timeouts = [], [], []

    async def turn(runner, result, stimulus, *, require_completion, timeout_s=60):
        stimuli.append(stimulus)
        timeouts.append(timeout_s)
        operations.append("turn")
        return {"status": "pass"}

    async def silence(runner, result, seconds):
        assert seconds == probe.TURN_CLOSE_SILENCE_S
        operations.append("silence")
        return {"silence_chunks": 2}

    monkeypatch.setattr(probe, "exercise_turn", turn)
    monkeypatch.setattr(probe, "stream_silence", silence)
    monkeypatch.setattr(probe.httpx, "AsyncClient", lambda **kw: _lifecycle_client(operations))
    result = {
        "audio_bytes": 100,
        "resumed": True,
        "truncate_confirmed": True,
        "late_ack_cannot_expand_history": True,
        "errors": [],
    }
    asyncio.run(probe.lifecycle(SimpleNamespace(engine_session_id="native"), None, result))
    assert operations == ["turn", "query", "query_stale", "inspect", "silence", "turn", "query"]
    assert "pause" not in operations and "resume" not in operations
    reports = result["native_controls"]
    assert reports["unpaused_turn_close"] == {"silence_chunks": 2}
    assert reports["followup_stimulus"]["kind"] == followup
    assert stimuli[1] == (distinct if followup == "distinct" else bytes(32000))
    assert timeouts == [60, probe.FOLLOWUP_TURN_TIMEOUT_S] and probe.FOLLOWUP_TURN_TIMEOUT_S == 120
    assert "unpaused_followup_audio" in reports and "post_resume_audio" not in reports


def test_distinct_followup_refuses_an_unpinned_file(monkeypatch):
    monkeypatch.setenv("SEMA_CHECKPOINT_FOLLOWUP", "distinct")
    monkeypatch.setenv("SEMA_CHECKPOINT_FOLLOWUP_SHA256", "0" * 64)
    monkeypatch.setattr(
        probe, "Path", lambda value: SimpleNamespace(read_bytes=lambda: b"\x01" * 32000)
    )
    with pytest.raises(RuntimeError, match="checkpoint_followup_stimulus_mismatch"):
        probe.followup_stimulus(bytes(32000))
    monkeypatch.setenv("SEMA_CHECKPOINT_FOLLOWUP", "other")
    with pytest.raises(RuntimeError, match="checkpoint_unknown_followup"):
        probe.followup_stimulus(bytes(32000))


def test_unpaused_closure_is_evaluated_as_a_control_turn(monkeypatch):
    monkeypatch.setenv("SEMA_CHECKPOINT_SCENARIO", "unpaused_closure")
    result = probe.evaluate(
        {
            "audio_bytes": 1,
            "resumed": True,
            "truncate_confirmed": True,
            "late_ack_cannot_expand_history": True,
            "errors": [],
            "native_controls": {
                "unpaused_followup_audio": {"status": "pass"},
                "live_continuation": {"status": "pass"},
            },
        }
    )
    assert result["status"] == "pass"
    assert result["resident_pause_resume_status"] == "not_exercised"


def test_turn_and_silence_keep_bounded_fresh_transcripts():
    value = runner(
        [
            event("response.output_audio_transcript.delta", "old", delta="stale"),
            event("response.created", "new"),
            event("response.output_audio_transcript.delta", "new", delta="x" * 400),
            event("response.output_audio_transcript.delta", "new", delta="y" * 400),
            event(
                "response.output_audio.delta", "new", delta=base64.b64encode(b"new audio!").decode()
            ),
            event("response.done", "new", response={"id": "new", "status": "completed"}),
            event("playback.acknowledged", "new", played_ms=10, committed_ms=10, truncate=False),
        ]
    )
    result = {}
    asyncio.run(probe.exercise_turn(value, result, bytes(32000), require_completion=True))
    transcripts = result["turn_attempts"][-1]["transcripts"]
    assert set(transcripts) == {"new"}
    assert len(transcripts["new"]) == probe.TRANSCRIPT_CHARS
    assert transcripts["new"].startswith("x" * 400)
    queued = deque(
        [
            event("response.created", "cont"),
            event("response.output_audio_transcript.delta", "cont", delta="hello"),
            event("response.done", "cont", response={"id": "cont", "status": "completed"}),
        ]
    )

    async def then_listen():
        if queued:
            return queued.popleft()
        await asyncio.sleep(0.3)
        raise TimeoutError

    value = runner([])
    value.next_output = then_listen
    silence = asyncio.run(probe.stream_silence(value, {}, 1, timeout_s=10))
    assert silence["transcripts"] == {"cont": "hello"}


ALL_FIVE = ("talker_state", "talker_kv", "talker_request", "code2wav", "code2wav_request")


@pytest.mark.parametrize(
    ("components", "passed"),
    [
        ({k: {"status": "pass"} for k in ALL_FIVE}, True),
        ({k: {"status": "pass"} for k in ("talker_state", "talker_kv", "code2wav")}, False),
        ({k: {"status": "pass"} for k in ALL_FIVE[:-1]}, False),
        (None, False),
        ({k: {"status": "fail" if k == "code2wav_request" else "pass"} for k in ALL_FIVE}, False),
        ({k: {"status": "fail" if k == "talker_request" else "pass"} for k in ALL_FIVE}, False),
    ],
)
def test_stage_components_pass_only_when_all_five_passed(components, passed):
    assert probe.stage_components_passed(components) is passed
