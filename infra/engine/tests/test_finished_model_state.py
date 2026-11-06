"""Actual deferred Talker cleanup after worker ownership and device fences.

Only finished request maps/slots are settled; this does not prove all-stage absence.
"""

from types import SimpleNamespace
from unittest.mock import Mock

import pytest

from infra.engine.tests.test_quiesce import source_methods
from infra.engine.tests.test_state_inventory import inspection as inspection

torch = pytest.importorskip("torch")
MODEL = "vllm_omni/model_executor/models/minicpmo_4_5/"


@pytest.fixture
def talker(source, inspection):
    cls = source_methods(
        source,
        MODEL + "minicpmo_4_5_omni_tts.py",
        "MiniCPMO45OmniTTSForConditionalGeneration",
        {"on_requests_finished", "_flush_deferred_cleanup", "settle_finished_request_state"},
    )
    value = cls()
    value._deferred_cleanup_ids = set()
    for name in (
        "_request_audio_states",
        "_request_condition_states",
        "_decode_codec_ids",
        "_request_generators",
        "_request_codec_device_states",
        "_request_codec_device_inputs",
        "_request_codec_history",
    ):
        setattr(value, name, {"finished": torch.ones(1), "live": torch.ones(1)})
    slots = {"finished": 0, "live": 1}
    value._device_codec_state = SimpleNamespace(
        slots=slots, release=lambda key: slots.pop(key, None)
    )
    return value


def test_actual_finish_notification_defers_state_until_explicit_safe_settlement(talker):
    talker.on_requests_finished(["finished"])
    assert (
        "finished" in talker._request_audio_states
        and "finished" in talker._device_codec_state.slots
    )
    talker.settle_finished_request_state(["finished"])
    assert "finished" not in talker._request_audio_states
    assert "finished" not in talker._request_condition_states
    assert "finished" not in talker._request_generators
    assert "finished" not in talker._request_codec_history
    assert "finished" not in talker._device_codec_state.slots
    assert not talker._deferred_cleanup_ids
    assert "live" in talker._request_audio_states and "live" in talker._device_codec_state.slots
    talker.settle_finished_request_state(["finished"])


def test_settlement_refuses_live_owner_without_manufacturing_finish_notification(talker):
    with pytest.raises(RuntimeError, match="finished_notification"):
        talker.settle_finished_request_state(["live"])
    assert "live" in talker._request_audio_states and not talker._deferred_cleanup_ids


def test_selected_cleanup_does_not_consume_other_finished_owner(talker):
    talker.on_requests_finished(["finished", "live"])
    talker.settle_finished_request_state(["finished"])
    assert talker._deferred_cleanup_ids == {"live"}
    assert "live" in talker._request_generators
    # The existing forward-path call still settles all queued finished IDs.
    talker._flush_deferred_cleanup()
    assert not talker._deferred_cleanup_ids and not talker._request_generators


def test_slot_release_failure_retains_pending_cleanup_for_retry(talker):
    talker.on_requests_finished(["finished"])
    slots = talker._device_codec_state.slots
    talker._device_codec_state.release = Mock(side_effect=RuntimeError("slot busy"))
    with pytest.raises(RuntimeError, match="slot busy"):
        talker.settle_finished_request_state(["finished"])
    assert talker._deferred_cleanup_ids == {"finished"}
    talker._device_codec_state.release = lambda key: slots.pop(key, None)
    talker.settle_finished_request_state(["finished"])
    assert "finished" not in slots and not talker._deferred_cleanup_ids


@pytest.mark.parametrize("missing", ["map", "slot", "pending"])
def test_unobservable_talker_ownership_cannot_be_silently_empty(talker, missing):
    if missing == "map":
        talker._request_codec_history = object()
    elif missing == "slot":
        talker._device_codec_state.slots = object()
    else:
        talker._deferred_cleanup_ids = []
    with pytest.raises(RuntimeError):
        talker.settle_finished_request_state(["finished"])


def test_architecture_wrapper_only_delegates_supported_stage(source, inspection):
    cls = source_methods(
        source,
        MODEL + "minicpmo_4_5_omni.py",
        "MiniCPMO45OmniForConditionalGeneration",
        {"settle_finished_request_state"},
    )
    value = cls()
    value.model_stage = "llm"
    value.talker = SimpleNamespace(settle_finished_request_state=Mock())
    with pytest.raises(NotImplementedError):
        value.settle_finished_request_state(["finished"])
    value.talker.settle_finished_request_state.assert_not_called()
    value.model_stage = "tts"
    value.settle_finished_request_state(["finished"])
    value.talker.settle_finished_request_state.assert_called_once_with(["finished"])


@pytest.mark.parametrize(
    "failure",
    ["none", "request", "slot", "sampling", "sync", "unknown", "model_missing", "sync_reoccupied"],
)
def test_actual_worker_fences_precede_any_model_cleanup(source, talker, failure):
    cls = source_methods(
        source,
        "vllm_omni/worker/base.py",
        "OmniGPUWorkerBase",
        {"settle_finished_model_state"},
    )
    value = cls()
    talker.on_requests_finished(["finished"])
    value.model_runner = SimpleNamespace(
        model=talker,
        requests={},
        input_batch=SimpleNamespace(req_id_to_index={}),
        execute_model_state=None,
    )
    order = []
    value.synchronize_device = Mock(side_effect=lambda: order.append("device_fence"))
    original = talker.settle_finished_request_state
    talker.settle_finished_request_state = Mock(
        side_effect=lambda ids: (order.append("settle"), original(ids))[-1]
    )
    if failure == "request":
        value.model_runner.requests["finished"] = object()
    elif failure == "slot":
        value.model_runner.input_batch.req_id_to_index["finished"] = 0
    elif failure == "sampling":
        value.model_runner.execute_model_state = object()
    elif failure == "sync":
        value.synchronize_device.side_effect = RuntimeError("device fence failed")
    elif failure == "unknown":
        value.model_runner.requests = object()
    elif failure == "model_missing":
        value.model_runner.model = object()
    elif failure == "sync_reoccupied":
        value.synchronize_device.side_effect = lambda: value.model_runner.requests.update(
            {"finished": object()}
        )
    if failure == "none":
        value.settle_finished_model_state(["finished"])
        assert order == ["device_fence", "settle"]
        assert not talker._deferred_cleanup_ids and "finished" not in talker._request_generators
    else:
        with pytest.raises((RuntimeError, NotImplementedError)):
            value.settle_finished_model_state(["finished"])
        talker.settle_finished_request_state.assert_not_called()
        assert talker._deferred_cleanup_ids == {"finished"}
