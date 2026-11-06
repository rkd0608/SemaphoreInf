"""Actual worker payload-loop frames, real threads and controlled connector I/O."""

import importlib.util
import logging
import sys
import threading
import weakref
from collections import defaultdict, deque
from types import SimpleNamespace
from unittest.mock import Mock

import pytest

from infra.engine.tests.test_quiesce import source_methods
from infra.engine.tests.test_worker_payload_generation import ROOT, RUNTIME, TRANSPORT


def fence_type(source):
    path = source / (ROOT + "payload_io_fence.py")
    spec = importlib.util.spec_from_file_location("payload_fence_under_test", path)
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module.PayloadIOFence


def host(source):
    fence = fence_type(source)
    runtime = source_methods(
        source,
        RUNTIME,
        "_OmniConnectorRuntimeMixin",
        {"inspect_payload_transport_idle"},
        {"PayloadIOFence": fence, "threading": threading, "defaultdict": defaultdict},
    )
    transport = source_methods(
        source,
        TRANSPORT,
        "_OmniConnectorPayloadTransportMixin",
        {
            "_recv_loop",
            "_recv_iteration",
            "_save_loop",
            "_save_iteration",
            "_send_single_request",
            "_decrement_pending_save_count",
        },
        {"logger": logging.getLogger(__name__), "_RECV_POLL_S": 0.01},
    )
    value = type("ActualTransportMethods", (runtime, transport), {})()
    value._payload_io_fence = fence()
    value._lock = threading.Lock()
    value._stop_event = threading.Event()
    value._work_available = ParkedEvent(value._stop_event)
    value._save_work_available = ParkedEvent(value._stop_event)
    value._omni_connector_initialized = True
    value._synchronous_payload_transport = False
    value._stage_id = 1
    value._recv_thread = value._save_thread = None
    value._omni_connector = None
    for name in (
        "_put_req_chunk",
        "_get_req_chunk",
        "_ramp_chunk_count",
        "_adaptive_states",
        "_send_side_request_payload",
        "_code_prompt_token_ids",
        "_cached_ic",
        "_request_ids_mapping",
        "_pending_load_reqs",
        "_recv_registration_tokens",
        "_pending_save_reqs",
        "_pending_save_counts",
        "_local_stage_payload_cache",
        "_local_request_metadata",
        "_pending_full_payload_send",
        "_kv_pending_transfers",
    ):
        setattr(value, name, {})
    for name in (
        "_finished_load_reqs",
        "_deferred_send_cleanup",
        "_chunk_ready_req_ids",
        "_chunk_finished_req_ids",
        "_stage_recv_req_ids",
        "_full_payload_pending_broadcast_req_ids",
        "_async_chunk_updated_req_ids",
        "_chunk_stream_completed",
        "_kv_active_transfers",
        "_kv_completed_transfers",
        "_kv_triggered_requests",
    ):
        setattr(value, name, set())
    value._kv_sent_req_ids = []
    return value


def start(value):
    value._recv_thread = threading.Thread(target=value._recv_loop)
    value._save_thread = threading.Thread(target=value._save_loop)
    value._recv_thread.start()
    value._save_thread.start()


def stop(value):
    value._stop_event.set()
    value._payload_io_fence.close()
    value._work_available.set()
    value._save_work_available.set()
    for thread in (value._recv_thread, value._save_thread):
        if thread is not None:
            thread.join(timeout=2)
            assert not thread.is_alive()


class ParkedEvent:
    """Event collaborator that holds a test thread at its payload-free idle wait."""

    def __init__(self, stop_event):
        self.entered = threading.Event()
        self.stop_event = stop_event

    def wait(self, timeout):
        self.entered.set()
        return self.stop_event.wait(timeout=2)

    def clear(self):
        pass

    def set(self):
        pass


class Payload:
    pass


def test_sender_cannot_report_idle_between_count_decrement_and_completion(source):
    value = host(source)
    entered, allow, idle_wait = threading.Event(), threading.Event(), threading.Event()

    class Connector:
        def put(self, **kwargs):
            return True, 1, None

    class Completion:
        def mark_in_flight(self):
            return True

        def set_result(self):
            entered.set()
            assert allow.wait(timeout=2)

    class IdleEvent:
        def wait(self, timeout):
            idle_wait.set()
            return value._stop_event.wait(timeout=2)

        def clear(self):
            pass

        def set(self):
            pass

    value._omni_connector = Connector()
    value._save_work_available = IdleEvent()
    payload = Payload()
    retained = weakref.ref(payload)
    value._pending_save_reqs["r"] = deque(
        [
            {
                "request_id": "r",
                "stage_id": 0,
                "next_stage_id": 1,
                "put_key": "r_0_0",
                "data": payload,
                "completion": Completion(),
            }
        ]
    )
    value._pending_save_counts["r"] = 1
    del payload
    start(value)
    try:
        assert entered.wait(timeout=2)
        assert not value._pending_save_reqs and not value._pending_save_counts
        assert retained() is not None
        with pytest.raises(RuntimeError, match="still_active"):
            value.inspect_payload_transport_idle()
        allow.set()
        assert idle_wait.wait(timeout=2) and value._work_available.entered.wait(timeout=2)
        assert retained() is None
        # Both actual loops are now sleeping without retaining a task frame.
        report = value.inspect_payload_transport_idle()
        assert report["payload_loops_observed_idle"] is True
        assert report["worker_transfer_absence_verified"] is False
        assert report["async_model_outputs_verified"] is False
        assert report["admission_eligible"] is False
    finally:
        allow.set()
        stop(value)


def test_receive_poll_and_sink_frame_remain_busy_after_registration_removal(source):
    value = host(source)
    entered, allow, idle_wait = threading.Event(), threading.Event(), threading.Event()
    value._omni_connector = object()
    value._pending_load_reqs["r"] = object()
    retained = []

    def poll(ids):
        payload = Payload()
        retained.append(weakref.ref(payload))
        with value._lock:
            value._pending_load_reqs.clear()
        entered.set()
        assert allow.wait(timeout=2)
        return True

    class IdleEvent:
        def wait(self, timeout):
            idle_wait.set()
            return value._stop_event.wait(timeout=2)

        def clear(self):
            pass

        def set(self):
            pass

    value._poll_pending_requests_once = poll
    value._work_available = IdleEvent()
    start(value)
    try:
        assert entered.wait(timeout=2) and not value._pending_load_reqs
        assert retained[0]() is not None
        with pytest.raises(RuntimeError, match="still_active"):
            value.inspect_payload_transport_idle()
        allow.set()
        assert idle_wait.wait(timeout=2) and value._save_work_available.entered.wait(timeout=2)
        assert retained[0]() is None
        assert value.inspect_payload_transport_idle()["declared_payload_maps_empty"] is True
    finally:
        allow.set()
        stop(value)


def test_observation_parks_new_iterations_and_exception_releases_gate(source):
    fence = fence_type(source)()
    entered = threading.Event()

    def iterate():
        with fence.iteration() as allowed:
            assert allowed
            entered.set()

    with pytest.raises(ValueError):
        with fence.observe_idle():
            thread = threading.Thread(target=iterate)
            thread.start()
            assert not entered.wait(timeout=0.02)
            with pytest.raises(RuntimeError, match="still_active"):
                with fence.observe_idle():
                    pytest.fail("concurrent observation")
            raise ValueError("observation aborted")
    thread.join(timeout=2)
    assert entered.is_set() and not thread.is_alive()
    with fence.observe_idle():
        pass


@pytest.mark.parametrize("mode", ["closed", "failed"])
def test_closed_or_failed_loop_never_produces_positive_observation(source, mode):
    fence = fence_type(source)()
    if mode == "closed":
        fence.close()
        with fence.iteration() as allowed:
            assert not allowed
    else:
        with pytest.raises(ValueError):
            with fence.iteration():
                raise ValueError("worker loop failed")
    with pytest.raises(RuntimeError, match="unavailable"):
        with fence.observe_idle():
            pytest.fail("uncertain loop")


@pytest.mark.parametrize(
    "name,value",
    [
        ("_pending_save_counts", {"r": 0}),
        ("_pending_save_reqs", {"r": deque()}),
        ("_recv_registration_tokens", {"r": object()}),
        ("_local_request_metadata", {"r": {}}),
        ("_deferred_send_cleanup", {"r"}),
        ("_kv_sent_req_ids", ["r"]),
        ("_qwen3_tts_emitted_frames", {"r": 0}),
    ],
)
def test_idle_loops_cannot_hide_remaining_declared_state(source, name, value):
    worker = host(source)
    setattr(worker, name, value)
    with pytest.raises(RuntimeError, match="state_remaining"):
        worker.inspect_payload_transport_idle()
    assert getattr(worker, name) is value  # observation never clears evidence


@pytest.mark.parametrize("change", ["missing_map", "wrong_map", "dead_thread", "stopping", "sync"])
def test_unobservable_layouts_refuse(source, change):
    worker = host(source)
    if change == "missing_map":
        del worker._pending_save_counts
    elif change == "wrong_map":
        worker._pending_load_reqs = []
    elif change == "dead_thread":
        worker._omni_connector = object()
        worker._recv_thread = threading.Thread(target=lambda: None)
        worker._save_thread = threading.Thread(target=lambda: None)
    elif change == "stopping":
        worker._stop_event.set()
    else:
        worker._synchronous_payload_transport = True
    with pytest.raises((RuntimeError, NotImplementedError)):
        worker.inspect_payload_transport_idle()


def test_worker_rpc_requires_empty_request_batch_and_intermediate_owners(source, output_ownership):
    cls = source_methods(
        source,
        "vllm_omni/worker/base.py",
        "OmniGPUWorkerBase",
        {
            "inspect_payload_transport_idle",
        },
        {"OutputWorkRegistry": output_ownership.OutputWorkRegistry},
    )
    worker = cls()
    worker._async_output_registry = output_ownership.OutputWorkRegistry()
    worker.rank = 0
    worker.vllm_config = SimpleNamespace(model_config=SimpleNamespace(stage_id=1))
    worker.model_runner = SimpleNamespace(
        requests={},
        input_batch=SimpleNamespace(req_id_to_index={}),
        model_intermediate_buffer={},
        execute_model_state=None,
        _omni_connector_initialized=True,
        inspect_payload_transport_idle=Mock(return_value={}),
    )
    runner = worker.model_runner
    for owner in (
        runner.requests,
        runner.input_batch.req_id_to_index,
        runner.model_intermediate_buffer,
    ):
        owner["live"] = object()
        with pytest.raises(RuntimeError, match="not_idle"):
            worker.inspect_payload_transport_idle()
        owner.clear()
    runner.inspect_payload_transport_idle.assert_not_called()
    runner.execute_model_state = object()
    with pytest.raises(RuntimeError, match="not_idle"):
        worker.inspect_payload_transport_idle()
    runner.execute_model_state = None
    assert worker.inspect_payload_transport_idle() == {
        "worker_rank": 0,
        "stage_id": 1,
        "tracked_async_output_work_settled": True,
    }
    runner.inspect_payload_transport_idle.side_effect = lambda: runner.requests.update({"late": 1})
    with pytest.raises(RuntimeError, match="changed_at_fence"):
        worker.inspect_payload_transport_idle()


def test_shutdown_during_observation_invalidates_its_result(source):
    fence = fence_type(source)()
    with pytest.raises(RuntimeError, match="changed_during_observation"):
        with fence.observe_idle():
            fence.close()


@pytest.mark.parametrize(
    "fault",
    [
        "none",
        "live_scheduler",
        "late_scheduler",
        "late_pages",
        "unpaused",
        "worker_error",
        "wrong_stage",
        "wrong_rank",
        "bool_rank",
        "bool_schema",
        "overclaim",
        "missing_flag",
        "missing_output_work",
        "false_output_work",
        "missing_worker",
        "extra_worker",
        "wrong_scope",
    ],
)
def test_native_control_preserves_partial_scope_and_rechecks_scheduler(source, monkeypatch, fault):
    # Scheduler census itself is covered against real pinned dependency schemas
    # elsewhere. Here it is an ownership-fence collaborator for this actual utility.
    def require_empty(report):
        if report != "empty":
            raise RuntimeError("scheduler_pages_remain")

    monkeypatch.setitem(
        sys.modules,
        "vllm_omni.core.sched.session_inventory",
        SimpleNamespace(
            require_no_selected_scheduler_ownership=require_empty,
        ),
    )
    cls = source_methods(
        source,
        "vllm_omni/engine/stage_engine_core_proc.py",
        "StageEngineCoreProc",
        {
            "omni_inspect_worker_payload_idle",
        },
    )
    core = cls()
    core.scheduler = SimpleNamespace(requests={})
    core.vllm_config = SimpleNamespace(model_config=SimpleNamespace(stage_id=1))
    core.omni_inspect_scheduler_ownership = Mock(return_value="empty")
    report = host(source).inspect_payload_transport_idle()
    report.update(stage_id=1, worker_rank=0, tracked_async_output_work_settled=True)
    rpc = Mock(return_value=[report])
    core.model_executor = SimpleNamespace(collective_rpc=rpc)
    if fault == "live_scheduler":
        core.scheduler.requests["live"] = 1
    elif fault == "late_scheduler":
        rpc.side_effect = lambda *a, **kw: (core.scheduler.requests.update(late=1), [report])[1]
    elif fault == "late_pages":
        core.omni_inspect_scheduler_ownership.side_effect = ["empty", "pages"]
    elif fault == "unpaused":
        core.omni_inspect_scheduler_ownership.side_effect = RuntimeError("not paused")
    elif fault == "worker_error":
        rpc.side_effect = RuntimeError("worker unavailable")
    elif fault == "wrong_stage":
        report["stage_id"] = 2
    elif fault == "wrong_rank":
        report["worker_rank"] = 1
    elif fault == "bool_rank":
        report["worker_rank"] = False
    elif fault == "bool_schema":
        report["schema_version"] = True
    elif fault == "overclaim":
        report["admission_eligible"] = True
    elif fault == "missing_flag":
        del report["async_model_outputs_verified"]
    elif fault == "missing_output_work":
        del report["tracked_async_output_work_settled"]
    elif fault == "false_output_work":
        report["tracked_async_output_work_settled"] = False
    elif fault == "missing_worker":
        rpc.return_value = []
    elif fault == "extra_worker":
        rpc.return_value = [report, report]
    elif fault == "wrong_scope":
        report["scope"] = "complete_absence"
    if fault == "none":
        assert core.omni_inspect_worker_payload_idle(["retired"]) is report
        rpc.assert_called_once_with("inspect_payload_transport_idle", timeout=2)
        assert core.omni_inspect_scheduler_ownership.call_count == 2
    else:
        with pytest.raises(RuntimeError):
            core.omni_inspect_worker_payload_idle(["retired"])
        if fault in {"unpaused", "live_scheduler"}:
            rpc.assert_not_called()
