"""Real worker output contracts, ownership, builders and snapshots isolated from CUDA."""

import ast
import gc
import threading
import weakref
from contextlib import nullcontext
from types import SimpleNamespace
from unittest.mock import Mock

import pytest

from infra.engine.tests.test_quiesce import source_methods
from infra.engine.tests.test_state_inventory import ast_module


def deferred(module, result, *, entered=None, allow=None, error=None):
    class Deferred(module.AsyncModelRunnerOutput):
        calls = 0

        def get_output(self):
            self.calls += 1
            if entered is not None:
                entered.set()
            if allow is not None:
                assert allow.wait(timeout=2)
            if error is not None:
                raise error
            return result

    return Deferred()


def consume_in_thread(output):
    observed, errors = [], []

    def consume():
        try:
            observed.append(output.get_output())
        except BaseException as exc:
            errors.append(exc)

    thread = threading.Thread(target=consume)
    thread.start()
    return thread, observed, errors


def output_value(module):
    return module.ModelRunnerOutput(req_ids=["r"], req_id_to_index={"r": 0})


def test_tracked_output_waits_for_consumption_and_drops_underlying_owner(output_ownership):
    m = output_ownership
    registry = m.OutputWorkRegistry()
    entered, allow = threading.Event(), threading.Event()
    result = output_value(m)
    raw = deferred(m, result, entered=entered, allow=allow)
    retained = weakref.ref(raw)
    wrapped = registry.track_call(lambda value=raw: value)
    del raw
    with pytest.raises(RuntimeError, match="not_settled"):
        registry.require_idle()
    thread, observed, errors = consume_in_thread(wrapped)
    try:
        assert entered.wait(timeout=2)
        with pytest.raises(RuntimeError, match="not_settled"):
            registry.require_idle()
        allow.set()
        thread.join(timeout=2)
        assert not thread.is_alive() and not errors and observed == [result]
        registry.require_idle()
        assert wrapped.get_output() is result and retained() is None
    finally:
        allow.set()
        thread.join(timeout=2)


def test_registration_precedes_model_call_even_before_an_async_output_exists(output_ownership):
    m = output_ownership
    registry = m.OutputWorkRegistry()
    entered, allow = threading.Event(), threading.Event()
    result = output_value(m)
    observed = []

    def execute():
        entered.set()
        assert allow.wait(timeout=2)
        return result

    thread = threading.Thread(target=lambda: observed.append(registry.track_call(execute)))
    thread.start()
    try:
        assert entered.wait(timeout=2)
        with pytest.raises(RuntimeError, match="not_settled"):
            registry.require_idle()
        allow.set()
        thread.join(timeout=2)
        assert not thread.is_alive() and observed == [result]
        registry.require_idle()
    finally:
        allow.set()
        thread.join(timeout=2)


@pytest.mark.parametrize("kind", [RuntimeError, KeyboardInterrupt])
@pytest.mark.parametrize("where", ["construct", "consume"])
def test_construction_and_consumption_errors_retain_uncertainty(output_ownership, kind, where):
    m = output_ownership
    registry = m.OutputWorkRegistry()
    error = kind("output failed")
    if where == "construct":
        operation = Mock(side_effect=error)
        with pytest.raises(kind):
            registry.track_call(operation)
    else:
        wrapped = registry.track_call(lambda: deferred(m, output_value(m), error=error))
        with pytest.raises(kind):
            wrapped.get_output()
        with pytest.raises(RuntimeError, match="uncertain"):
            wrapped.get_output()
    with pytest.raises(RuntimeError, match="not_settled"):
        registry.require_idle()
    next_operation = Mock()
    with pytest.raises(RuntimeError, match="uncertain"):
        registry.track_call(next_operation)
    next_operation.assert_not_called()


def test_abandoned_output_does_not_get_destructor_based_release(output_ownership):
    m = output_ownership
    registry = m.OutputWorkRegistry()
    raw = deferred(m, output_value(m))
    retained = weakref.ref(raw)
    wrapped = registry.track_call(lambda value=raw: value)
    del raw, wrapped
    gc.collect()
    assert retained() is None  # registry retains metadata, not the output payload
    with pytest.raises(RuntimeError, match="not_settled"):
        registry.require_idle()


def test_registry_bound_refuses_before_launch_and_successful_consumption_frees_slots(
    output_ownership,
):
    m = output_ownership
    registry = m.OutputWorkRegistry()
    values = [registry.track_call(lambda: deferred(m, output_value(m))) for _ in range(64)]
    operation = Mock()
    with pytest.raises(RuntimeError, match="limit"):
        registry.track_call(operation)
    operation.assert_not_called()
    for value in values:
        value.get_output()
    registry.require_idle()
    assert registry.track_call(lambda: None) is None
    registry.require_idle()


def test_concurrent_consumers_execute_the_underlying_output_once(output_ownership):
    m = output_ownership
    registry = m.OutputWorkRegistry()
    entered, allow = threading.Event(), threading.Event()
    raw = deferred(m, output_value(m), entered=entered, allow=allow)
    wrapped = registry.track_call(lambda: raw)
    first, result1, errors1 = consume_in_thread(wrapped)
    second = None
    try:
        assert entered.wait(timeout=2)
        second, result2, errors2 = consume_in_thread(wrapped)
        with pytest.raises(RuntimeError, match="not_settled"):
            registry.require_idle()
        allow.set()
        first.join(timeout=2)
        second.join(timeout=2)
        assert not first.is_alive() and not second.is_alive()
        assert not errors1 and not errors2 and result1 == result2 and raw.calls == 1
        registry.require_idle()
    finally:
        allow.set()
        first.join(timeout=2)
        if second is not None:
            second.join(timeout=2)


@pytest.mark.parametrize("async_result", [False, True])
@pytest.mark.parametrize("value", ["wrong type", None])
def test_invalid_output_results_do_not_clear_uncertainty(output_ownership, async_result, value):
    m = output_ownership
    registry = m.OutputWorkRegistry()
    if async_result:
        wrapped = registry.track_call(lambda: deferred(m, value))
        with pytest.raises(RuntimeError, match="result_type"):
            wrapped.get_output()
    elif value is None:
        assert registry.track_call(lambda: None) is None
        registry.require_idle()
        return
    else:
        with pytest.raises(RuntimeError, match="type_unavailable"):
            registry.track_call(lambda: value)
    with pytest.raises(RuntimeError, match="not_settled"):
        registry.require_idle()


def test_unknown_token_cannot_release_another_output(output_ownership):
    m = output_ownership
    registry = m.OutputWorkRegistry()
    value = registry.track_call(lambda: deferred(m, output_value(m)))
    with pytest.raises(RuntimeError, match="token_unknown"):
        registry.settle(object())
    value.get_output()
    with pytest.raises(RuntimeError, match="not_settled"):
        registry.require_idle()


@pytest.mark.parametrize("method", ["execute_model", "sample_tokens"])
def test_actual_worker_overrides_delegate_and_wrap_async_outputs(source, output_ownership, method):
    m = output_ownership
    raw = deferred(m, output_value(m))

    class ParentWorker:
        execute_model = Mock(return_value=raw)
        sample_tokens = Mock(return_value=raw)

    tree = ast.parse((source / "vllm_omni/worker/base.py").read_text())
    node = next(
        n for n in tree.body if isinstance(n, ast.ClassDef) and n.name == "OmniGPUWorkerBase"
    )
    node.bases = [ast.Name(id="ParentWorker", ctx=ast.Load())]
    node.body = [
        n for n in node.body if getattr(n, "name", "") in {"execute_model", "sample_tokens"}
    ]
    module = ast.Module(
        body=[
            ast.ImportFrom(module="__future__", names=[ast.alias(name="annotations")], level=0),
            node,
        ],
        type_ignores=[],
    )
    env = {"ParentWorker": ParentWorker}
    exec(compile(ast.fix_missing_locations(module), "actual_worker_overrides", "exec"), env)
    worker = env["OmniGPUWorkerBase"]()
    worker._async_output_registry = m.OutputWorkRegistry()
    argument = object()
    wrapped = getattr(worker, method)(argument)
    getattr(ParentWorker, method).assert_called_once_with(argument)
    with pytest.raises(RuntimeError, match="not_settled"):
        worker._async_output_registry.require_idle()
    assert wrapped.get_output() is not None
    worker._async_output_registry.require_idle()


def test_actual_generation_snapshot_wait_is_owned_until_copy_fence_returns(
    source,
    monkeypatch,
    output_ownership,
):
    m = output_ownership
    entered, allow = threading.Event(), threading.Event()

    class CopyEvent:
        def synchronize(self):
            entered.set()
            assert allow.wait(timeout=2)

    snapshot_type = ast_module(
        source,
        "vllm_omni/worker/gpu_ar_model_runner.py",
        {
            "_AsyncCPUPayloadSnapshot",
        },
        "actual_async_snapshot",
        monkeypatch,
    )._AsyncCPUPayloadSnapshot
    generation_type = ast_module(
        source,
        "vllm_omni/worker/gpu_generation_model_runner.py",
        {
            "_AsyncGenerationOutput",
        },
        "actual_generation_output",
        monkeypatch,
        scope={
            "AsyncModelRunnerOutput": m.AsyncModelRunnerOutput,
        },
    )._AsyncGenerationOutput
    sources = [object()]
    snapshot = snapshot_type({}, CopyEvent(), sources)
    registry = m.OutputWorkRegistry()
    result = output_value(m)
    wrapped = registry.track_call(lambda: generation_type(result, snapshot))
    thread, observed, errors = consume_in_thread(wrapped)
    try:
        assert entered.wait(timeout=2) and sources
        with pytest.raises(RuntimeError, match="not_settled"):
            registry.require_idle()
        allow.set()
        thread.join(timeout=2)
        assert not thread.is_alive() and not errors and observed == [result] and not sources
        registry.require_idle()
    finally:
        allow.set()
        thread.join(timeout=2)


@pytest.mark.parametrize("failure", ["none", "builder", "copy"])
def test_actual_ar_builder_and_upstream_token_copy_must_both_complete(
    source,
    vllm_source,
    monkeypatch,
    output_ownership,
    failure,
):
    m = output_ownership
    build_entered, build_allow = threading.Event(), threading.Event()
    copy_entered, copy_allow = threading.Event(), threading.Event()

    class CopyEvent:
        def record(self):
            pass

        def synchronize(self):
            copy_entered.set()
            assert copy_allow.wait(timeout=2)
            if failure == "copy":
                raise RuntimeError("copy fence failed")

    cuda = SimpleNamespace(
        current_stream=lambda: None,
        stream=lambda _: nullcontext(),
        set_device=lambda _: None,
    )
    torch_facade = SimpleNamespace(cuda=cuda, Event=CopyEvent)
    parent = ast_module(
        vllm_source,
        "vllm/v1/worker/gpu_model_runner.py",
        {
            "AsyncGPUModelRunnerOutput",
        },
        "actual_upstream_async_output",
        monkeypatch,
        scope={
            "AsyncModelRunnerOutput": m.AsyncModelRunnerOutput,
        },
    ).AsyncGPUModelRunnerOutput
    actual = ast_module(
        source,
        "vllm_omni/worker/gpu_ar_model_runner.py",
        {
            "OmniAsyncGPUModelRunnerOutput",
        },
        "actual_omni_async_output",
        monkeypatch,
        scope={
            "AsyncGPUModelRunnerOutput": parent,
            "torch": torch_facade,
            "threading": threading,
            "record_function_or_nullcontext": lambda _: nullcontext(),
        },
    ).OmniAsyncGPUModelRunnerOutput
    result = output_value(m)

    def build():
        build_entered.set()
        assert build_allow.wait(timeout=2)
        if failure == "builder":
            raise RuntimeError("builder failed")
        return result

    import torch

    registry = m.OutputWorkRegistry()
    stream = SimpleNamespace(wait_stream=lambda _: None)
    wrapped = registry.track_call(
        lambda: actual(
            model_runner_output_builder=build,
            sampled_token_ids=torch.tensor([[9]]),
            logprobs_tensors=None,
            invalid_req_indices=[],
            async_output_copy_stream=stream,
            vocab_size=32,
        )
    )
    thread, observed, errors = consume_in_thread(wrapped)
    try:
        assert build_entered.wait(timeout=2)
        with pytest.raises(RuntimeError, match="not_settled"):
            registry.require_idle()
        build_allow.set()
        if failure == "builder":
            thread.join(timeout=2)
            assert not thread.is_alive() and len(errors) == 1 and not observed
            with pytest.raises(RuntimeError, match="not_settled"):
                registry.require_idle()
            return
        assert copy_entered.wait(timeout=2)
        with pytest.raises(RuntimeError, match="not_settled"):
            registry.require_idle()
        copy_allow.set()
        thread.join(timeout=2)
        if failure == "copy":
            assert not thread.is_alive() and len(errors) == 1 and not observed
            with pytest.raises(RuntimeError, match="not_settled"):
                registry.require_idle()
            return
        assert not thread.is_alive() and not errors and observed == [result]
        assert result.sampled_token_ids == [[9]]
        registry.require_idle()
    finally:
        build_allow.set()
        copy_allow.set()
        thread.join(timeout=2)


def test_native_worker_observation_refuses_unconsumed_output_before_payload_inspection(
    source,
    output_ownership,
):
    m = output_ownership
    cls = source_methods(
        source,
        "vllm_omni/worker/base.py",
        "OmniGPUWorkerBase",
        {
            "inspect_payload_transport_idle",
        },
        {"OutputWorkRegistry": m.OutputWorkRegistry},
    )
    worker = cls()
    worker.rank = 0
    worker.vllm_config = SimpleNamespace(model_config=SimpleNamespace(stage_id=1))
    worker._async_output_registry = m.OutputWorkRegistry()
    inspect_payload = Mock(return_value={"worker_transfer_absence_verified": False})
    worker.model_runner = SimpleNamespace(
        requests={},
        input_batch=SimpleNamespace(req_id_to_index={}),
        model_intermediate_buffer={},
        execute_model_state=None,
        _omni_connector_initialized=True,
        inspect_payload_transport_idle=inspect_payload,
    )
    wrapped = worker._async_output_registry.track_call(lambda: deferred(m, output_value(m)))
    with pytest.raises(RuntimeError, match="not_settled"):
        worker.inspect_payload_transport_idle()
    inspect_payload.assert_not_called()
    wrapped.get_output()
    report = worker.inspect_payload_transport_idle()
    assert report["tracked_async_output_work_settled"] is True
    assert report["worker_transfer_absence_verified"] is False
    del worker._async_output_registry
    with pytest.raises(NotImplementedError, match="registry_unavailable"):
        worker.inspect_payload_transport_idle()
    worker._async_output_registry = m.OutputWorkRegistry()
    inspect_payload.side_effect = lambda: setattr(
        worker, "_async_output_registry", m.OutputWorkRegistry()
    )
    with pytest.raises(RuntimeError, match="changed_at_fence"):
        worker.inspect_payload_transport_idle()


def test_actual_executor_future_preserves_consumption_and_abandonment_semantics(
    vllm_source,
    monkeypatch,
    output_ownership,
):
    from concurrent.futures import Future

    m = output_ownership
    actual_future = ast_module(
        vllm_source,
        "vllm/v1/executor/uniproc_executor.py",
        {
            "AsyncOutputFuture",
        },
        "actual_output_future",
        monkeypatch,
        scope={"Future": Future},
    ).AsyncOutputFuture
    registry = m.OutputWorkRegistry()
    result = output_value(m)
    raw = deferred(m, result)
    future = actual_future(registry.track_call(lambda: raw), single_value=True)
    with pytest.raises(RuntimeError, match="not_settled"):
        registry.require_idle()
    assert future.result() is result and future.result() is result and raw.calls == 1
    registry.require_idle()
    abandoned = actual_future(registry.track_call(lambda: deferred(m, result)), single_value=True)
    assert abandoned.cancel()
    del abandoned
    gc.collect()
    with pytest.raises(RuntimeError, match="not_settled"):
        registry.require_idle()
