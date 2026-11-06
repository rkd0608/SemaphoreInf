"""Real adapter loop frames and connector mappings at an idle native boundary."""

import ast
import gc
import logging
import subprocess
import sys
import threading
import types
import weakref
from collections import deque
from types import SimpleNamespace
from unittest.mock import Mock

import pytest

from infra.engine.tests.test_confirmed_shm_release import adapter as adapter
from infra.engine.tests.test_quiesce import source_methods
from infra.engine.tests.test_shm_mapping_ownership import (
    assert_scoped,
    key,
)
from infra.engine.tests.test_shm_mapping_ownership import (
    connector as connector,
)
from infra.engine.tests.test_shm_mapping_ownership import (
    ownership as ownership,
)
from infra.engine.tests.test_worker_payload_idle import fence_type

ROOT = "vllm_omni/distributed/omni_connectors/"


class Payload:
    request_id = "retired"


class ParkedCondition(threading.Condition):
    def __init__(self):
        super().__init__()
        self.parked = threading.Event()

    def wait(self, timeout=None):
        self.parked.set()
        # Hold the comparison at an actual idle wait until the test notifies it.
        return super().wait(timeout=5)


@pytest.mark.parametrize("loop", ["recv", "save"])
def test_original_idle_loop_retains_last_payload_but_candidate_retires_frame(source, loop):
    relative = ROOT + "transfer_adapter/base.py"
    original = subprocess.check_output(["git", "-C", str(source), "show", "HEAD:" + relative])
    for label, data in [("original", original), ("candidate", (source / relative).read_bytes())]:
        node = next(
            n
            for n in ast.parse(data).body
            if isinstance(n, ast.ClassDef) and n.name == "OmniTransferAdapterBase"
        )
        namespace = {
            "threading": SimpleNamespace(
                Thread=threading.Thread,
                Event=threading.Event,
                Lock=threading.Lock,
                Condition=ParkedCondition,
            ),
            "deque": deque,
            "Any": object,
            "PayloadIOFence": fence_type(source),
            "logger": logging.getLogger(__name__),
        }
        exec(compile(ast.Module(body=[node], type_ignores=[]), relative, "exec"), namespace)
        cls = namespace["OmniTransferAdapterBase"]
        value = cls.__new__(cls)
        value._poll_single_request = lambda request: True
        value._send_single_request = lambda task: None
        cls.__init__(value, None)
        try:
            assert value._recv_cond.parked.wait(timeout=2)
            assert value._save_cond.parked.wait(timeout=2)
            condition = value._recv_cond if loop == "recv" else value._save_cond
            queue = value._pending_load_reqs if loop == "recv" else value._pending_save_reqs
            payload = Payload()
            reference = weakref.ref(payload)
            with condition:
                condition.parked.clear()
                queue.append(payload if loop == "recv" else {"request": payload})
                del payload
                condition.notify()
            assert condition.parked.wait(timeout=2) and not queue
            gc.collect()
            assert (reference() is not None) == (label == "original")
        finally:
            value.shutdown()
            value.recv_thread.join(timeout=2)
            value.save_thread.join(timeout=2)
            assert not value.recv_thread.is_alive() and not value.save_thread.is_alive()
        gc.collect()
        assert reference() is None


@pytest.fixture
def idle_adapter(adapter, connector):
    # The historical fixture runs actual selected methods and the real base
    # constructor. Complete its known data-owner layout for the new observation.
    connector.stage_id = 0
    for name in (
        "_adaptive_states",
        "_pending_streaming_prefills",
        "_segment_generation",
        "code_prompt_token_ids",
        "put_req_chunk",
        "ramp_chunk_count",
        "request_payload",
        "requests_num_chunks_sent",
    ):
        setattr(adapter, name, {})
    assert adapter._recv_cond.parked.wait(timeout=2)
    assert adapter._save_cond.parked.wait(timeout=2)
    yield adapter
    # The historical adapter fixture isolates shutdown. Restore the real
    # connector finalizer so this fixture's real names/mappings are cleaned up.
    connector.close = types.MethodType(type(connector).close, connector)


def test_idle_adapter_reports_only_local_component_ownership(idle_adapter):
    report = idle_adapter.inspect_idle_transport()
    assert report["transport_loops_observed_idle"] and report["declared_transport_maps_empty"]
    assert report["tracked_shm_name_ledger_empty"]
    assert_scoped(report["local_shm_mappings"])
    for flag in (
        "custom_payload_callbacks_verified",
        "other_process_owners_verified",
        "worker_transfer_absence_verified",
        "admission_eligible",
    ):
        assert report[flag] is False


@pytest.mark.parametrize(
    "field,value",
    [
        ("_pending_load_reqs", deque([Payload()])),
        ("_pending_save_reqs", deque([{"request": Payload()}])),
        ("_registered_load_entries", {"retired": Payload()}),
        ("_receiver_draining_ids", {"retired": 1}),
        ("_sender_tokens", {"external": Payload()}),
        ("_release_confirmations", {object()}),
        ("_receiver_confirmations", {object()}),
        ("request_payload", {"external": Payload()}),
        ("_pending_ar_prompt_updates", {"retired": Payload()}),
        ("_pending_streaming_prefills", {"retired": Payload()}),
        ("_held_non_active", deque([Payload()])),
        ("_send_failures", {"retired": "failure"}),
        ("_receive_failures", {"retired": "failure"}),
        ("_finished_save_reqs", {"retired"}),
        ("_streaming_condition_seqs", {"retired": 0}),
    ],
)
def test_remaining_declared_owners_cannot_be_cleared_to_pass(idle_adapter, field, value):
    # Retain the loop fence while injecting/observing queues so the background
    # loops cannot consume test state. The native observation must refuse busy.
    if field in ("_pending_load_reqs", "_pending_save_reqs"):
        with idle_adapter._transport_io_fence.observe_idle():
            setattr(idle_adapter, field, value)
            with pytest.raises(RuntimeError, match="still_active"):
                idle_adapter.inspect_idle_transport()
            assert getattr(idle_adapter, field) is value
            setattr(idle_adapter, field, deque())
    else:
        original = getattr(idle_adapter, field)
        setattr(idle_adapter, field, value)
        try:
            with pytest.raises(RuntimeError, match="state_remaining"):
                idle_adapter.inspect_idle_transport()
            assert getattr(idle_adapter, field) is value
        finally:
            setattr(idle_adapter, field, original)


@pytest.mark.parametrize(
    "field,value",
    [
        ("request_payload", None),
        ("_held_non_active", []),
        ("_finished_save_reqs", {}),
        ("_cached_ic", {"external": Payload()}),
        ("_qwen3_tts_emitted_frames", None),
    ],
)
def test_unknown_or_optional_data_owners_refuse(idle_adapter, field, value):
    setattr(idle_adapter, field, value)
    with pytest.raises((RuntimeError, NotImplementedError)):
        idle_adapter.inspect_idle_transport()


def test_tracked_names_and_active_mappings_block_idle_adapter(idle_adapter, connector):
    name = key()
    assert connector.put("0", "1", name, b"payload")[0]
    with pytest.raises(RuntimeError, match="tracked_names"):
        idle_adapter.inspect_idle_transport()
    assert connector.cleanup(name)
    with connector._mapping_owner.open(key(), create=True, size=4) as segment:
        segment.unlink()
        with pytest.raises(RuntimeError, match="still_active"):
            idle_adapter.inspect_idle_transport()
    assert_scoped(idle_adapter.inspect_idle_transport()["local_shm_mappings"])


@pytest.mark.parametrize("loop", ["recv", "save"])
def test_empty_queue_during_blocked_callback_is_still_busy(idle_adapter, loop):
    entered, allow = threading.Event(), threading.Event()

    def blocked(task):
        entered.set()
        assert allow.wait(timeout=2)
        return True

    condition = idle_adapter._recv_cond if loop == "recv" else idle_adapter._save_cond
    queue = idle_adapter._pending_load_reqs if loop == "recv" else idle_adapter._pending_save_reqs
    setattr(
        idle_adapter, "_poll_single_request" if loop == "recv" else "_send_single_request", blocked
    )
    with condition:
        condition.parked.clear()
        queue.append(Payload() if loop == "recv" else {"request": Payload()})
        condition.notify()
    try:
        assert entered.wait(timeout=2) and not queue
        with pytest.raises(RuntimeError, match="still_active"):
            idle_adapter.inspect_idle_transport()
    finally:
        allow.set()
    assert condition.parked.wait(timeout=2)
    assert idle_adapter.inspect_idle_transport()["transport_loops_observed_idle"]


def test_closed_adapter_refuses_positive_observation(idle_adapter):
    idle_adapter.shutdown()
    with pytest.raises(RuntimeError, match="unavailable"):
        idle_adapter.inspect_idle_transport()


@pytest.fixture
def native(source, idle_adapter, ownership, monkeypatch):
    monkeypatch.setitem(
        sys.modules, "vllm_omni.distributed.omni_connectors.utils.shm_ownership", ownership
    )
    monkeypatch.setitem(
        sys.modules,
        "vllm_omni.distributed.omni_connectors.transfer_adapter.chunk_transfer_adapter",
        SimpleNamespace(OmniChunkTransferAdapter=type(idle_adapter)),
    )

    def require_empty(report):
        if report != "empty":
            raise RuntimeError("scheduler_pages_remain")

    monkeypatch.setitem(
        sys.modules,
        "vllm_omni.core.sched.session_inventory",
        SimpleNamespace(require_no_selected_scheduler_ownership=require_empty),
    )
    cls = source_methods(
        source,
        "vllm_omni/engine/stage_engine_core_proc.py",
        "StageEngineCoreProc",
        {"omni_inspect_chunk_transport_idle"},
    )
    core = cls()
    core.vllm_config = SimpleNamespace(model_config=SimpleNamespace(stage_id=0))
    core.scheduler = SimpleNamespace(requests={}, chunk_transfer_adapter=idle_adapter)
    core.omni_inspect_scheduler_ownership = Mock(return_value="empty")
    return core


def test_native_control_reaches_actual_adapter_loops_and_connector(native):
    report = native.omni_inspect_chunk_transport_idle(["retired"])
    assert_scoped(report["local_shm_mappings"])
    assert report["stage_id"] == 0 and not report["admission_eligible"]
    assert native.omni_inspect_scheduler_ownership.call_count == 2


@pytest.mark.parametrize(
    "fault",
    [
        "live",
        "missing_requests",
        "missing_adapter",
        "late_pages",
        "late_requests",
        "replace_adapter",
        "replace_requests",
        "replace_scheduler",
        "wrong_stage",
        "bool_stage",
        "overclaim",
        "missing_flag",
        "extra_flag",
        "mapping_overclaim",
        "bool_schema",
        "wrong_scope",
    ],
)
def test_native_control_refuses_changed_ownership_and_bad_reports(native, idle_adapter, fault):
    original = idle_adapter.inspect_idle_transport

    def altered():
        report = original()
        if fault == "late_pages":
            native.omni_inspect_scheduler_ownership.return_value = "busy"
        elif fault == "late_requests":
            native.scheduler.requests["late"] = Payload()
        elif fault == "replace_adapter":
            native.scheduler.chunk_transfer_adapter = None
        elif fault == "replace_requests":
            native.scheduler.requests = {}
        elif fault == "replace_scheduler":
            native.scheduler = SimpleNamespace(
                requests=native.scheduler.requests, chunk_transfer_adapter=idle_adapter
            )
        elif fault == "wrong_stage":
            report["stage_id"] = 1
        elif fault == "bool_stage":
            report["stage_id"] = False
        elif fault == "overclaim":
            report["worker_transfer_absence_verified"] = True
        elif fault == "mapping_overclaim":
            report["local_shm_mappings"]["other_process_readers_verified"] = True
        elif fault == "missing_flag":
            del report["declared_transport_maps_empty"]
        elif fault == "extra_flag":
            report["full_absence"] = True
        elif fault == "bool_schema":
            report["schema_version"] = True
        elif fault == "wrong_scope":
            report["scope"] = "whole_session"
        return report

    idle_adapter.inspect_idle_transport = altered
    if fault == "live":
        native.scheduler.requests["live"] = Payload()
    elif fault == "missing_requests":
        native.scheduler.requests = None
    elif fault == "missing_adapter":
        native.scheduler.chunk_transfer_adapter = None
    with pytest.raises((RuntimeError, NotImplementedError)):
        native.omni_inspect_chunk_transport_idle(["retired"])


def test_sender_failure_stays_visible_and_drops_its_payload_frame(idle_adapter):
    def failed(task):
        raise ValueError("injected connector failure")

    idle_adapter._send_single_request = failed
    payload = Payload()
    reference = weakref.ref(payload)
    with idle_adapter._save_cond:
        idle_adapter._save_cond.parked.clear()
        idle_adapter._pending_save_reqs.append({"request": payload})
        del payload
        idle_adapter._save_cond.notify()
    assert idle_adapter._save_cond.parked.wait(timeout=2)
    gc.collect()
    assert reference() is None
    assert "retired" in idle_adapter._send_failures
    with pytest.raises(RuntimeError, match="state_remaining"):
        idle_adapter.inspect_idle_transport()
    assert idle_adapter.collect_failed_send_request_ids() == {
        "retired": "ValueError: injected connector failure"
    }
    assert idle_adapter.inspect_idle_transport()["transport_loops_observed_idle"]


def test_completed_future_does_not_hide_still_running_sender_callback(idle_adapter):
    entered, allow_send, callback_entered, allow_callback = [threading.Event() for _ in range(4)]
    original_send = idle_adapter._send_single_request

    def send(task):
        if task.get("test_hold"):
            entered.set()
            assert allow_send.wait(timeout=2)
        else:
            original_send(task)

    idle_adapter._send_single_request = send
    with idle_adapter._save_cond:
        idle_adapter._save_cond.parked.clear()
        idle_adapter._pending_save_reqs.append({"test_hold": True})
        idle_adapter._save_cond.notify()
    assert entered.wait(timeout=2)
    future = idle_adapter.release_shm_resources_confirmed(
        request_id="retired", external_request_id="external"
    )

    def callback(completed):
        callback_entered.set()
        assert allow_callback.wait(timeout=2)

    future.add_done_callback(callback)
    try:
        allow_send.set()
        assert callback_entered.wait(timeout=2) and future.done()
        assert not idle_adapter._pending_save_reqs
        with pytest.raises(RuntimeError, match="still_active"):
            idle_adapter.inspect_idle_transport()
    finally:
        allow_send.set()
        allow_callback.set()
    assert idle_adapter._save_cond.parked.wait(timeout=2)
    assert idle_adapter.inspect_idle_transport()["transport_loops_observed_idle"]


@pytest.mark.parametrize("fault", ["unpaused", "work", "tp", "pp", "dp"])
def test_native_guard_refuses_unpaused_or_distributed_layout(source, native, fault):
    cls = source_methods(
        source,
        "vllm_omni/engine/stage_engine_core_proc.py",
        "StageEngineCoreProc",
        {"_require_idle_local_state_control"},
    )
    native.vllm_config.parallel_config = SimpleNamespace(
        tensor_parallel_size=2 if fault == "tp" else 1,
        pipeline_parallel_size=2 if fault == "pp" else 1,
        data_parallel_size=2 if fault == "dp" else 1,
    )
    native.is_scheduler_paused = lambda: fault != "unpaused"
    native.has_work = lambda: fault == "work"
    native.omni_inspect_scheduler_ownership = lambda request_ids: (
        cls._require_idle_local_state_control(native),
        "empty",
    )[1]
    with pytest.raises(RuntimeError, match="idle_local_pause"):
        native.omni_inspect_chunk_transport_idle(["retired"])
