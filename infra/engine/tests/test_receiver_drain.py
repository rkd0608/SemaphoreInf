"""Actual receiver loop, poll/cleanup methods and drain Futures without GPU inference."""

import gc
import threading
import weakref
from dataclasses import replace
from types import SimpleNamespace
from unittest.mock import Mock

import pytest

from infra.engine.tests.test_confirmed_shm_release import adapter as adapter
from infra.engine.tests.test_confirmed_shm_release import connector as connector
from infra.engine.tests.test_quiesce import source_methods


def request(identity="retired"):
    return SimpleNamespace(
        request_id=identity, external_req_id="external", payload_sender_info=None
    )


def block_receiver(adapter, connector, *, result=None):
    connector.stage_id = 1
    started, allow = threading.Event(), threading.Event()

    def get(*_args):
        started.set()
        assert allow.wait(timeout=2)
        return result() if result is not None else None

    connector.get = get
    adapter.load_async(request())
    assert started.wait(timeout=2)
    return allow


def test_native_receipt_waits_for_inflight_read_and_drops_its_late_payload(
    source, adapter, connector
):
    class Payload:
        pass

    payload = [Payload()]
    reference = weakref.ref(payload[0])
    allow = block_receiver(adapter, connector, result=lambda: ({"private-media": payload.pop()}, 1))
    try:
        adapter.cleanup_receiver("retired")
        cls = source_methods(
            source,
            "vllm_omni/engine/stage_engine_core_proc.py",
            "StageEngineCoreProc",
            {"omni_confirm_receiver_drain"},
        )
        core = cls()
        core.scheduler = SimpleNamespace(requests={}, chunk_transfer_adapter=adapter)
        future = core.omni_confirm_receiver_drain("retired")
        assert not future.done() and reference() is not None
        allow.set()
        report = future.result(timeout=2)
        gc.collect()
        assert reference() is None
        assert report["receiver_queue_prefix_drained"]
        assert not report["worker_transfer_absence_verified"] and not report["admission_eligible"]
        assert "retired" not in adapter._registered_load_entries
        assert "retired" not in adapter.request_ids_mapping
    finally:
        allow.set()


def test_pending_drain_fences_new_registration_and_callbacks_do_not_deadlock(adapter, connector):
    allow = block_receiver(adapter, connector)
    try:
        adapter.cleanup_receiver("retired")
        future = adapter.confirm_receiver_drain("retired")
        newcomer = request()
        with pytest.raises(RuntimeError, match="registration_blocked"):
            adapter.load_async(newcomer)
        assert not hasattr(newcomer, "additional_information")
        callback_done = threading.Event()

        def callback(_future):
            with pytest.raises(RuntimeError, match="registration_blocked"):
                adapter.load_async(request())
            callback_done.set()

        future.add_done_callback(callback)
        allow.set()
        future.result(timeout=2)
        assert callback_done.wait(timeout=2)
        # A second receiver-thread receipt is ordered after the first marker's
        # finally block, so the first generation gate must now be released.
        adapter.confirm_receiver_drain("other").result(timeout=2)
        connector.get = lambda *_args: None
        adapter.load_async(newcomer)
        assert "retired" in adapter._registered_load_entries
        adapter.cleanup_receiver("retired")
    finally:
        allow.set()


def test_stale_requeued_entries_are_purged_before_ack(adapter, connector):
    allow = block_receiver(adapter, connector)
    try:
        entry = adapter._registered_load_entries["retired"]
        adapter.cleanup_receiver("retired")
        future = adapter.confirm_receiver_drain("retired")
        # Emulate the old receive loop requeueing an entry after cleanup while
        # its earlier I/O was in flight. It must not keep this payload queued.
        with adapter._receiver_state_lock:
            adapter._pending_load_reqs.append(entry)
        allow.set()
        report = future.result(timeout=2)
        assert report["stale_queued_entries_removed"] == 1
        assert not any(
            getattr(item, "request_id", None) == "retired" for item in adapter._pending_load_reqs
        )
    finally:
        allow.set()


@pytest.mark.parametrize(
    "failure", ["registration", "state_map", "unknown_map", "parked", "unknown_queue", "deadline"]
)
def test_remaining_or_unobservable_receiver_state_cannot_ack(adapter, connector, failure):
    allow = block_receiver(adapter, connector)
    try:
        adapter.cleanup_receiver("retired")
        future = adapter.confirm_receiver_drain("retired")
        if failure == "registration":
            adapter._registered_load_entries["retired"] = object()
        elif failure == "state_map":
            adapter.get_req_chunk["retired"] = 1
        elif failure == "unknown_map":
            adapter._streaming_condition_lengths = None
        elif failure == "parked":
            adapter._held_non_active.append(request())
        elif failure == "unknown_queue":
            adapter.waiting_for_chunk_running_requests = object()
        else:
            with adapter._receiver_state_lock:
                marker = adapter._pending_load_reqs[-1]
                adapter._pending_load_reqs[-1] = replace(marker, deadline=0)
        allow.set()
        with pytest.raises((RuntimeError, TimeoutError)):
            future.result(timeout=2)
    finally:
        allow.set()


def test_live_registration_cannot_be_retired_by_confirmation_request(adapter, connector):
    allow = block_receiver(adapter, connector)
    try:
        with pytest.raises(RuntimeError, match="retired_registration"):
            adapter.confirm_receiver_drain("retired")
        assert "retired" in adapter._registered_load_entries
        assert not adapter._receiver_confirmations
        adapter.cleanup_receiver("retired")
    finally:
        allow.set()


def test_cancellation_does_not_allow_an_unbounded_marker_queue(adapter, connector):
    allow = block_receiver(adapter, connector)
    try:
        adapter.cleanup_receiver("retired")
        for _ in range(64):
            future = adapter.confirm_receiver_drain("retired")
            assert future.cancel()
        with pytest.raises(RuntimeError, match="confirmation_limit"):
            adapter.confirm_receiver_drain("retired")
        assert len(adapter._receiver_confirmations) == 64
        assert adapter._receiver_draining_ids["retired"] == 64
    finally:
        allow.set()


def test_shutdown_cancels_pending_receipt_and_refuses_more_drain_requests(adapter, connector):
    allow = block_receiver(adapter, connector)
    try:
        adapter.cleanup_receiver("retired")
        future = adapter.confirm_receiver_drain("retired")
        adapter.shutdown()
        assert future.cancelled()
        with pytest.raises(RuntimeError, match="thread_stopped"):
            adapter.confirm_receiver_drain("retired")
    finally:
        allow.set()


@pytest.mark.parametrize("invalid", [True, "", "x" * 257])
def test_invalid_receiver_identity_never_enters_queue(adapter, invalid):
    with pytest.raises(ValueError):
        adapter.confirm_receiver_drain(invalid)
    assert not adapter._receiver_confirmations


@pytest.mark.parametrize("state", ["live", "missing", "unsupported"])
def test_native_receiver_utility_requires_retired_observable_scheduler(source, state):
    cls = source_methods(
        source,
        "vllm_omni/engine/stage_engine_core_proc.py",
        "StageEngineCoreProc",
        {"omni_confirm_receiver_drain"},
    )
    core = cls()
    confirm = Mock()
    core.scheduler = SimpleNamespace(
        requests={"retired": object()} if state == "live" else None if state == "missing" else {},
        chunk_transfer_adapter=SimpleNamespace(confirm_receiver_drain=confirm)
        if state != "unsupported"
        else None,
    )
    with pytest.raises((RuntimeError, NotImplementedError)):
        core.omni_confirm_receiver_drain("retired")
    confirm.assert_not_called()
