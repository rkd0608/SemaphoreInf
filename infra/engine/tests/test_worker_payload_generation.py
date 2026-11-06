"""Pinned worker transport generation races: actual methods and controlled I/O threads."""

import logging
import subprocess
import threading
from collections import defaultdict
from types import SimpleNamespace
from unittest.mock import Mock

import pytest

from infra.engine.tests.test_quiesce import source_methods

ROOT = "vllm_omni/distributed/omni_connectors/model_runner/"
TRANSPORT = ROOT + "omni_connector_payload_transport.py"
RUNTIME = ROOT + "omni_connector_runtime.py"


def transport(source, *, async_chunk=True, mode="ar"):
    cls = source_methods(
        source,
        TRANSPORT,
        "_OmniConnectorPayloadTransportMixin",
        {"_poll_single_request", "register_chunk_recv", "_stage_payload_recv_spec"},
        {"logger": logging.getLogger(__name__)},
    )
    runtime = source_methods(
        source, RUNTIME, "_OmniConnectorRuntimeMixin", {"_clear_recv_delivery_state"}
    )
    value = cls()
    value._lock = threading.Lock()
    value._work_available = threading.Event()
    value._stage_id = 2
    value._async_chunk = async_chunk
    value._model_mode = mode
    value._omni_connector = object()
    value._pending_load_reqs = {}
    value._recv_registration_tokens = {}
    value._request_ids_mapping = {}
    value._get_req_chunk = defaultdict(int)
    value._local_stage_payload_cache = {}
    value._local_request_metadata = {}
    for name in (
        "_finished_load_reqs",
        "_chunk_ready_req_ids",
        "_chunk_finished_req_ids",
        "_chunk_stream_completed",
        "_stage_recv_req_ids",
        "_full_payload_pending_broadcast_req_ids",
        "_async_chunk_updated_req_ids",
    ):
        setattr(value, name, set())
    value._clear_recv_delivery_state = runtime._clear_recv_delivery_state.__get__(value)
    value._payload_is_consumable = bool
    value._payload_finished = lambda _: False
    value._payload_audio_codes = lambda _: [7]
    value._payload_value_has_content = bool
    value._accumulate_payload = Mock(side_effect=lambda _identity, payload: payload)
    value._extract_scheduling_metadata = lambda _: {"ready": True}
    value.put_local_request_metadata = lambda identity, metadata: (
        value._local_request_metadata.update({identity: metadata})
    )
    value._snapshot_payload = Mock(side_effect=lambda payload: dict(payload))
    value.publish_omni_connector_output_to_sink = Mock()
    return value


def clear(value, identity):
    with value._lock:
        value._request_ids_mapping.pop(identity, None)
        value._clear_recv_delivery_state(identity)


def registration(external="old"):
    return SimpleNamespace(request_id="slot", external_req_id=external, payload_sender_info=None)


def old_checkout(source, tmp_path):
    for path in (TRANSPORT, RUNTIME):
        target = tmp_path / path
        target.parent.mkdir(parents=True, exist_ok=True)
        target.write_bytes(
            subprocess.check_output(["git", "-C", str(source), "show", f"HEAD:{path}"])
        )
    return tmp_path


def race(value, change):
    started, allow = threading.Event(), threading.Event()
    old = registration()
    value.register_chunk_recv(old)
    stale_payload = {
        "stale-content": "old payload",
        "engine_inputs": {"stale-content": "old payload"},
    }

    def get(*_args):
        started.set()
        assert allow.wait(timeout=2)
        return stale_payload, 1

    value._recv_async_chunk_result = get
    value._recv_full_payload_result = get
    observed, errors = [], []

    def poll():
        try:
            observed.append(value._poll_single_request("slot"))
        except BaseException as exc:
            errors.append(exc)

    thread = threading.Thread(target=poll)
    thread.start()
    try:
        assert started.wait(timeout=2)
        clear(value, "slot")
        replacement = None
        if change != "cancel":
            replacement = old if change == "same_object" else registration("new")
            value.register_chunk_recv(replacement)
        allow.set()
        thread.join(timeout=2)
        assert not thread.is_alive() and not errors
        return observed[0], replacement
    finally:
        allow.set()
        thread.join(timeout=2)
        assert not thread.is_alive()


@pytest.mark.parametrize(
    "async_chunk,change", [(True, "replacement"), (False, "replacement"), (False, "cancel")]
)
def test_original_worker_poll_accepts_stale_payload_after_registration_change(
    source, tmp_path, async_chunk, change
):
    value = transport(old_checkout(source, tmp_path), async_chunk=async_chunk)
    accepted, _replacement = race(value, change)
    assert accepted and value._local_stage_payload_cache["slot"]["stale-content"] == "old payload"
    if not async_chunk:
        assert "slot" not in value._pending_load_reqs


@pytest.mark.parametrize("async_chunk,mode", [(True, "ar"), (True, "generation"), (False, "ar")])
@pytest.mark.parametrize("change", ["replacement", "same_object", "cancel"])
def test_candidate_rejects_late_payload_without_touching_replacement(
    source, async_chunk, mode, change
):
    value = transport(source, async_chunk=async_chunk, mode=mode)
    accepted, replacement = race(value, change)
    assert not accepted
    assert not value._local_stage_payload_cache and not value._local_request_metadata
    assert not value._get_req_chunk and not value._finished_load_reqs
    assert not value._full_payload_pending_broadcast_req_ids
    value._accumulate_payload.assert_not_called()
    value._snapshot_payload.assert_not_called()
    value.publish_omni_connector_output_to_sink.assert_not_called()
    if replacement is not None:
        assert value._pending_load_reqs["slot"] is replacement
    else:
        assert (
            "slot" not in value._pending_load_reqs and "slot" not in value._recv_registration_tokens
        )


@pytest.mark.parametrize("async_chunk", [True, False])
def test_absent_or_untagged_registration_never_starts_io_or_installs_counter(source, async_chunk):
    value = transport(source, async_chunk=async_chunk)
    value._recv_async_chunk_result = Mock(return_value=({"stale": True}, 1))
    value._recv_full_payload_result = Mock(return_value=({"stale": True}, 1))
    assert value._poll_single_request("unknown") is False
    value._pending_load_reqs["unknown"] = registration()
    assert value._poll_single_request("unknown") is False
    value._recv_async_chunk_result.assert_not_called()
    value._recv_full_payload_result.assert_not_called()
    assert not value._get_req_chunk and not value._local_stage_payload_cache


@pytest.mark.parametrize("async_chunk,mode", [(True, "ar"), (True, "generation"), (False, "ar")])
def test_active_registration_accepts_one_payload_and_no_data_poll_is_read_only(
    source, async_chunk, mode
):
    value = transport(source, async_chunk=async_chunk, mode=mode)
    owner = registration()
    value.register_chunk_recv(owner)
    token = value._recv_registration_tokens["slot"]
    value.register_chunk_recv(owner)
    assert value._recv_registration_tokens["slot"] is token
    value._recv_async_chunk_result = lambda *_args: None
    value._recv_full_payload_result = lambda *_args: None
    assert value._poll_single_request("slot") is False
    assert not value._get_req_chunk
    payload = {"current": True}
    value._recv_async_chunk_result = lambda *_args: (payload, 1)
    value._recv_full_payload_result = lambda *_args: (payload, 1)
    assert value._poll_single_request("slot") is True
    assert value._get_req_chunk["slot"] == 1
    assert value._local_stage_payload_cache["slot"] == payload
    if async_chunk:
        assert "slot" in value._finished_load_reqs
        value.publish_omni_connector_output_to_sink.assert_called_once()
    else:
        assert "slot" in value._full_payload_pending_broadcast_req_ids
    clear(value, "slot")
    assert "slot" not in value._recv_registration_tokens


@pytest.mark.parametrize("async_chunk", [True, False])
def test_binding_change_invalidates_inflight_poll_even_with_same_request_object(
    source, async_chunk
):
    value = transport(source, async_chunk=async_chunk)
    owner = registration()
    value.register_chunk_recv(owner)
    old_token = value._recv_registration_tokens["slot"]

    def get(*_args):
        owner.external_req_id = "new"
        value.register_chunk_recv(owner)
        return {"stale": True}, 1

    value._recv_async_chunk_result = get
    value._recv_full_payload_result = get
    assert value._poll_single_request("slot") is False
    assert value._recv_registration_tokens["slot"] is not old_token
    assert value._pending_load_reqs["slot"] is owner
    assert value._request_ids_mapping["slot"] == "new"
    assert not value._local_stage_payload_cache and not value._get_req_chunk


@pytest.mark.parametrize("finished", ["_stage_recv_req_ids", "_chunk_stream_completed"])
def test_ignored_registration_cannot_overwrite_existing_binding(source, finished):
    value = transport(source)
    value.register_chunk_recv(registration())
    token = value._recv_registration_tokens["slot"]
    getattr(value, finished).add("slot")
    value.register_chunk_recv(registration("different"))
    assert value._request_ids_mapping["slot"] == "old"
    assert value._recv_registration_tokens["slot"] is token


@pytest.mark.parametrize("mode", ["ar", "generation"])
def test_async_commit_rechecks_generation_after_payload_processing(source, mode):
    value = transport(source, mode=mode)
    value.register_chunk_recv(registration())
    replacement = registration("new")
    value._recv_async_chunk_result = lambda *_args: ({"stale": True}, 1)
    calls = [0]

    def finished(_payload):
        calls[0] += 1
        # The first call is log metadata before the first commit guard.
        # The second is payload processing outside the ownership lock.
        if calls[0] == 2:
            clear(value, "slot")
            value.register_chunk_recv(replacement)
        return False

    value._payload_finished = finished
    assert value._poll_single_request("slot") is False
    assert value._pending_load_reqs["slot"] is replacement
    assert not value._get_req_chunk and not value._local_stage_payload_cache
    value.publish_omni_connector_output_to_sink.assert_not_called()


def test_full_payload_commit_rechecks_generation_after_input_extraction(source):
    value = transport(source, async_chunk=False)
    value.register_chunk_recv(registration())
    replacement = registration("new")

    class InputPayload(dict):
        def get(self, name, default=None):
            if name == "engine_inputs":
                clear(value, "slot")
                value.register_chunk_recv(replacement)
            return super().get(name, default)

    value._recv_full_payload_result = lambda *_args: (
        InputPayload(engine_inputs={"stale": True}),
        1,
    )
    assert value._poll_single_request("slot") is False
    assert value._pending_load_reqs["slot"] is replacement
    assert not value._get_req_chunk and not value._local_stage_payload_cache
    value._snapshot_payload.assert_not_called()
