"""Actual output-prefix ownership with real queues, trackers and local ZeroMQ frames."""

import gc
import importlib.util
import queue
import sys
import threading
import weakref
from dataclasses import dataclass
from types import SimpleNamespace
from unittest.mock import Mock

import msgspec
import pytest
import torch
import zmq

from infra.engine.tests.test_quiesce import source_methods
from infra.engine.tests.test_state_inventory import ast_module


@pytest.fixture
def prefix(source, monkeypatch):
    name = "vllm_omni.engine.output_prefix"
    spec = importlib.util.spec_from_file_location(
        name, source / "vllm_omni/engine/output_prefix.py"
    )
    module = importlib.util.module_from_spec(spec)
    monkeypatch.setitem(sys.modules, name, module)
    spec.loader.exec_module(module)
    return module


@dataclass
class Output:
    payload: object
    engine_index: int = 0


class Encoder:
    aux_buffers = None

    def encode_into(self, output, buffer):
        buffer[:] = b"header"
        return [buffer, memoryview(output.payload)]

    def encode(self, output):
        return [b"coordinator", memoryview(output.payload)]


class Socket:
    def __init__(self, *, error_at=None):
        self.calls = []
        self.error_at = error_at

    def send(self, frame, flags=0, **options):
        if self.error_at == len(self.calls):
            raise RuntimeError("send failed")
        event = threading.Event()
        tracker = zmq.MessageTracker(event)
        # Deliberately retain metadata only; payload ownership belongs to the transport.
        self.calls.append((flags, options, event))
        event.set()
        return tracker


def start(prefix, *, socket=None, encoder=None, timeout=0.05, factory=None):
    transport = prefix.OutputPrefixTransport()
    output_queue = queue.Queue()
    ready, second_wait = threading.Event(), threading.Event()
    original_get, calls = output_queue.get, []

    def get():
        calls.append(True)
        ready.set()
        if len(calls) == 2:
            second_wait.set()
        return original_get()

    output_queue.get = get
    socket = socket or Socket()
    errors = []

    def run():
        actual = factory() if factory else socket
        try:
            transport.serve(
                output_queue, [actual], actual, encoder or Encoder(), 7, b"DEAD", timeout=timeout
            )
        except BaseException as error:
            errors.append(error)
        finally:
            if factory:
                actual.close(linger=0)

    thread = threading.Thread(target=run)
    thread.start()
    assert ready.wait(2)
    return SimpleNamespace(
        transport=transport,
        queue=output_queue,
        thread=thread,
        socket=socket,
        errors=errors,
        second_wait=second_wait,
    )


def stop(harness):
    harness.queue.put(b"DEAD")
    harness.thread.join(3)
    assert not harness.thread.is_alive()


def test_last_payload_is_not_retained_across_next_queue_wait_and_header_is_cleared(prefix):
    h = start(prefix)
    try:
        value = Output(torch.arange(8).numpy())
        output_ref, array_ref = weakref.ref(value), weakref.ref(value.payload)
        h.queue.put((0, value))
        del value
        assert h.second_wait.wait(2)
        report = h.transport.confirm(h.queue, 0).result(2)
        gc.collect()
        assert output_ref() is array_ref() is None
        assert report["sent_messages"] == 1 and report["local_prefix_drained"] is True
        assert not h.transport._reuse and not h.transport._pending
        assert report["heard_output_verified"] is report["peer_delivery_verified"] is False
        assert len(h.socket.calls) == 2
        assert [entry[0] for entry in h.socket.calls] == [zmq.SNDMORE, 0]
    finally:
        stop(h)


def test_first_frame_done_does_not_confirm_pending_payload_frame(prefix):
    class HeldPayload(Socket):
        def send(self, frame, flags=0, **options):
            tracker = super().send(frame, flags, **options)
            if len(self.calls) == 2:
                self.calls[-1][2].clear()
            return tracker

    h = start(prefix, socket=HeldPayload())
    try:
        h.queue.put((0, Output(torch.ones(8).numpy())))
        with pytest.raises(RuntimeError, match="not_drained"):
            h.transport.confirm(h.queue, 0).result(2)
        assert h.socket.calls[0][2].is_set() and not h.socket.calls[1][2].is_set()
        assert h.transport._pending and not h.transport._failed
        h.socket.calls[1][2].set()
        assert h.transport.confirm(h.queue, 0).result(2)["local_prefix_drained"]
    finally:
        stop(h)


def test_coordinator_frames_are_also_tracked(prefix):
    h = start(prefix)
    try:
        h.queue.put((-1, Output(torch.ones(4).numpy())))
        assert h.transport.confirm(h.queue, 0).result(2)["sent_messages"] == 1
        assert len(h.socket.calls) == 2 and not h.transport._pending
    finally:
        stop(h)


@pytest.mark.parametrize("error_at", [0, 1])
def test_partial_send_failure_keeps_owners_fails_waiters_and_prevents_new_confirmations(
    prefix, error_at
):
    allow = threading.Event()

    class FailAfterRegistration(Socket):
        def send(self, *args, **kwargs):
            if len(self.calls) == error_at:
                assert allow.wait(2)
            return super().send(*args, **kwargs)

    h = start(prefix, socket=FailAfterRegistration(error_at=error_at))
    value = Output(torch.ones(8).numpy())
    retained = weakref.ref(value)
    h.queue.put((0, value))
    future = h.transport.confirm(h.queue, 0)
    allow.set()
    del value
    with pytest.raises(RuntimeError, match="uncertain"):
        future.result(2)
    h.thread.join(2)
    assert not h.thread.is_alive() and h.errors
    assert retained() is not None and h.transport._active_item is not None
    with pytest.raises(RuntimeError, match="unavailable"):
        h.transport.confirm(h.queue, 0)


def test_queue_tail_is_outside_confirmation_scope(prefix):
    h = start(prefix)
    try:
        first = h.transport.confirm(h.queue, 0)
        h.queue.put((0, Output(torch.ones(4).numpy())))
        report = first.result(2)
        assert report["sent_messages"] == 0 and not report["queue_tail_absence_verified"]
        assert h.transport.confirm(h.queue, 0).result(2)["sent_messages"] == 1
    finally:
        stop(h)


def test_cancelled_marker_cannot_acknowledge_drain_or_exhaust_marker_registry(prefix):
    h = start(prefix)
    try:
        # Pause only the output thread's get until all markers have been registered.
        entered, allow = threading.Event(), threading.Event()
        original = h.transport._dispatch

        def held(*args):
            entered.set()
            assert allow.wait(2)
            return original(*args)

        h.transport._dispatch = held
        h.queue.put((0, Output(torch.ones(4).numpy())))
        assert entered.wait(2)
        futures = [h.transport.confirm(h.queue, 0) for _ in range(64)]
        assert all(future.cancel() for future in futures)
        with pytest.raises(RuntimeError, match="limit"):
            h.transport.confirm(h.queue, 0)
        h.transport._dispatch = original
        all_cancelled = threading.Event()
        original_finish = h.transport._finish

        def finish(marker, report):
            original_finish(marker, report)
            if not h.transport._confirmations:
                all_cancelled.set()

        h.transport._finish = finish
        allow.set()
        assert all_cancelled.wait(2)
        assert h.transport.confirm(h.queue, 0).result(2)["local_prefix_drained"]
        assert all(future.cancelled() for future in futures)
    finally:
        allow.set()
        stop(h)


@pytest.mark.parametrize("value", [True, False, "true", 1])
def test_opt_in_configuration_is_exact_boolean_and_defaults_off(prefix, value):
    assert not prefix.output_prefix_enabled(SimpleNamespace())
    config = SimpleNamespace(
        model_config=SimpleNamespace(
            stage_connector_config={"extra": {"semaphore_output_prefix_drain": value}}
        )
    )
    if type(value) is bool:
        assert prefix.output_prefix_enabled(config) is value
    else:
        with pytest.raises(ValueError):
            prefix.output_prefix_enabled(config)


@pytest.fixture
def native(prefix, source, monkeypatch):
    def require_empty(value):
        if value != "empty":
            raise RuntimeError("scheduler owns pages")

    monkeypatch.setitem(
        sys.modules,
        "vllm_omni.core.sched.session_inventory",
        SimpleNamespace(require_no_selected_scheduler_ownership=require_empty),
    )
    cls = source_methods(
        source,
        "vllm_omni/engine/stage_engine_core_proc.py",
        "StageEngineCoreProc",
        {"omni_confirm_output_prefix"},
        {"OutputPrefixTransport": prefix.OutputPrefixTransport},
    )
    value = cls()
    value.omni_inspect_scheduler_ownership = Mock(return_value="empty")
    value.scheduler = SimpleNamespace(requests={})
    value.vllm_config = SimpleNamespace(model_config=SimpleNamespace(stage_id=0))
    return value


def test_native_utility_returns_future_without_waiting_for_output_thread(prefix, native):
    h = start(prefix)
    try:
        native._output_prefix_transport, native.output_queue, native.output_thread = (
            h.transport,
            h.queue,
            h.thread,
        )
        assert native.omni_confirm_output_prefix(["closed"]).result(2)["stage_id"] == 0
        native.scheduler.requests["live"] = object()
        with pytest.raises(RuntimeError, match="not_empty"):
            native.omni_confirm_output_prefix(["closed"])
    finally:
        stop(h)


@pytest.mark.parametrize(
    "fault", ["encoder", "encoder_stash", "tracker", "pending_limit", "client"]
)
def test_unknown_or_failed_output_state_cannot_produce_a_confirmation(prefix, fault):
    class FaultEncoder(Encoder):
        def encode_into(self, output, buffer):
            if fault == "encoder":
                raise RuntimeError("encoding failed")
            result = super().encode_into(output, buffer)
            if fault == "encoder_stash":
                self.aux_buffers = result
            return result

    class FaultSocket(Socket):
        def send(self, *args, **kwargs):
            result = super().send(*args, **kwargs)
            return None if fault == "tracker" else result

    # Register the marker from the first queue wait, after the real serving
    # method binds the owner and before it processes the queued payload.
    transport = prefix.OutputPrefixTransport()
    q = queue.Queue()
    original_get, futures = q.get, []

    def get():
        if not futures:
            futures.append(transport.confirm(q, 0))
        return original_get()

    q.get = get
    if fault == "pending_limit":
        transport._pending_bytes = 256 * 1024 * 1024
    q.put((2 if fault == "client" else 0, Output(torch.ones(8).numpy())))
    with pytest.raises(RuntimeError):
        transport.serve(q, [FaultSocket()], None, FaultEncoder(), 0, b"DEAD")
    with pytest.raises(RuntimeError, match="uncertain"):
        futures[0].result(1)
    assert transport._failed and not transport._confirmations


@pytest.mark.parametrize("enabled", [False, True])
def test_native_constructor_initializes_transport_before_inherited_thread_start(
    prefix, source, monkeypatch, enabled
):
    calls = []

    class Base:
        def __init__(self, config, *args, **kwargs):
            self.output_queue = queue.Queue()
            self.scheduler = object()
            self.model_executor = object()
            self.process_output_sockets(["test"], None, 0)

        def process_output_sockets(self, *args):
            calls.append("legacy")

    def run(owner, *args):
        assert type(owner._output_prefix_transport) is prefix.OutputPrefixTransport
        calls.append("private")

    module = ast_module(
        source,
        "vllm_omni/engine/stage_engine_core_proc.py",
        {"StageEngineCoreProc"},
        "prefix_constructor",
        monkeypatch,
        scope={
            "EngineCoreProc": Base,
            "OutputPrefixTransport": prefix.OutputPrefixTransport,
            "output_prefix_enabled": prefix.output_prefix_enabled,
            "configure_executor_arguments": lambda config, ctor, args, kwargs: (args, kwargs),
            "run_output_sockets": run,
            "_bind_first_audio_sink": Mock(),
            "_bind_native_data_plane_ready_sink": Mock(return_value=False),
        },
    )
    config = SimpleNamespace(
        model_config=SimpleNamespace(
            stage_connector_config={"extra": {"semaphore_output_prefix_drain": enabled}}
        )
    )
    module.StageEngineCoreProc(config)
    assert calls == ["private" if enabled else "legacy"]


def test_private_output_failure_signals_native_core_failure(prefix, source, monkeypatch):
    cls = source_methods(
        source,
        "vllm_omni/engine/stage_engine_core_proc.py",
        "StageEngineCoreProc",
        {"process_output_sockets"},
        {
            "run_output_sockets": Mock(side_effect=RuntimeError("socket setup failed")),
            "EngineCoreRequestType": SimpleNamespace(EXECUTOR_FAILED="executor_failed"),
        },
    )
    value = cls()
    value._output_prefix_transport = prefix.OutputPrefixTransport()
    value.input_queue = queue.Queue()
    with pytest.raises(RuntimeError, match="socket setup failed"):
        value.process_output_sockets(["test"], None, 0)
    assert value._output_prefix_transport._failed
    assert value.input_queue.get_nowait() == ("executor_failed", b"")


def test_real_zeromq_and_actual_pinned_encoder_preserve_all_frames(
    prefix, source, vllm_source, monkeypatch
):
    helpers = ast_module(
        vllm_source, "vllm/v1/utils.py", {"tensor_data"}, "prefix_tensor_helper", monkeypatch
    )
    encoder_module = ast_module(
        vllm_source,
        "vllm/v1/serial_utils.py",
        {"MsgpackEncoder"},
        "prefix_actual_encoder",
        monkeypatch,
        scope={
            "envs": SimpleNamespace(
                VLLM_MSGPACK_ZERO_COPY_THRESHOLD=256, VLLM_ALLOW_INSECURE_SERIALIZATION=False
            ),
            "msgpack": msgspec.msgpack,
            "tensor_data": helpers.tensor_data,
            "CUSTOM_TYPE_RAW_VIEW": 3,
        },
    )

    class Packet(msgspec.Struct):
        engine_index: int
        payload: torch.Tensor

    with zmq.Context() as ctx:
        endpoint = "inproc://semaphore-output-prefix"

        def sender():
            socket = ctx.socket(zmq.PUSH)
            socket.copy_threshold = 0
            socket.bind(endpoint)
            return socket

        h = start(prefix, encoder=encoder_module.MsgpackEncoder(), factory=sender, timeout=2)
        receiver = ctx.socket(zmq.PULL)
        receiver.connect(endpoint)
        receiver.setsockopt(zmq.RCVTIMEO, 2000)
        try:
            tensor = torch.arange(131072, dtype=torch.int32)
            assert tensor.nbytes > zmq.COPY_THRESHOLD
            expected = tensor.numpy().tobytes()
            h.queue.put((0, Packet(0, tensor)))
            h.queue.put((0, Packet(0, tensor[:17])))
            del tensor
            frames = receiver.recv_multipart()
            assert len(frames) == 2 and frames[1] == expected
            assert msgspec.msgpack.decode(frames[0])["engine_index"] == 7
            inline = receiver.recv_multipart()
            assert len(inline) == 1
            assert msgspec.msgpack.decode(inline[0])["payload"][2].data == expected[: 17 * 4]
            report = h.transport.confirm(h.queue, 0).result(3)
            assert report["local_prefix_drained"] and report["sent_messages"] == 2
        finally:
            stop(h)
            receiver.close(linger=0)
