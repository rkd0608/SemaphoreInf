"""Actual pinned UniProc/Future lifecycle; CPU outputs and no engine/CUDA initialization."""

import gc
import importlib.util
import inspect
import sys
import threading
import weakref
from collections import deque
from concurrent.futures import Future, wait
from contextlib import contextmanager, nullcontext
from types import SimpleNamespace
from typing import Any
from unittest.mock import Mock

import pytest

from infra.engine.tests.test_async_output_ownership import deferred, output_value
from infra.engine.tests.test_quiesce import source_methods
from infra.engine.tests.test_state_inventory import ast_module


@pytest.fixture
def execution(source, vllm_source, output_ownership, monkeypatch):
    class Base:
        def __init__(self, config):
            self.vllm_config = config
            self.driver_worker = config.driver

    def run_method(worker, name, args, kwargs):
        return getattr(worker, name)(*args, **kwargs)

    native = ast_module(
        vllm_source,
        "vllm/v1/executor/uniproc_executor.py",
        {"UniProcExecutor", "AsyncOutputFuture"},
        "vllm.v1.executor.uniproc_executor",
        monkeypatch,
        scope={
            "Executor": Base,
            "Future": Future,
            "Any": Any,
            "run_method": run_method,
            "AsyncModelRunnerOutput": output_ownership.AsyncModelRunnerOutput,
        },
    )
    name = "vllm_omni.engine.executor_ownership"
    spec = importlib.util.spec_from_file_location(
        name, source / "vllm_omni/engine/executor_ownership.py"
    )
    module = importlib.util.module_from_spec(spec)
    monkeypatch.setitem(sys.modules, name, module)
    spec.loader.exec_module(module)
    driver = SimpleNamespace(
        execute_model=Mock(return_value=output_value(output_ownership)),
        sample_tokens=Mock(return_value=output_value(output_ownership)),
        control=Mock(return_value={"control": True}),
    )
    config = SimpleNamespace(
        driver=driver,
        model_config=SimpleNamespace(stage_id=0, stage_connector_config={"extra": {}}),
    )
    executor = module.tracked_executor_class(native.UniProcExecutor)(config)
    return SimpleNamespace(
        module=module,
        native=native,
        executor=executor,
        driver=driver,
        config=config,
        outputs=output_ownership,
    )


def assert_idle(registry):
    with registry.observe_idle():
        pass


def test_registration_precedes_execution_and_cached_future_semantics_are_preserved(execution):
    e = execution
    registry = e.executor._execution_future_registry
    result = output_value(e.outputs)

    def run(*args):
        assert len(registry._entries) == 1
        with pytest.raises(RuntimeError):
            assert_idle(registry)
        return result

    e.driver.execute_model.side_effect = run
    future = e.executor.execute_model(object(), non_block=True)
    assert type(future) is Future
    assert future.result() is future.result() is result
    assert wait([future], timeout=0).done == {future}
    retained = weakref.ref(future)
    with pytest.raises(RuntimeError):
        assert_idle(registry)
    del future
    assert retained() is None
    assert_idle(registry)
    assert result.req_ids == ["r"]  # External result aliases remain outside the receipt.


def test_lazy_async_future_requires_completion_and_object_retirement(execution):
    e = execution
    raw = deferred(e.outputs, output_value(e.outputs))
    e.driver.execute_model.return_value = raw
    future = e.executor.execute_model(object(), non_block=True)
    assert type(future) is e.native.AsyncOutputFuture and not future.done() and raw.calls == 0
    with pytest.raises(RuntimeError):
        assert_idle(e.executor._execution_future_registry)
    first = future.result()
    assert future.result() is first and raw.calls == 1
    with pytest.raises(RuntimeError):
        assert_idle(e.executor._execution_future_registry)
    del future
    assert_idle(e.executor._execution_future_registry)


@pytest.mark.parametrize("fault", ["cancelled", "failed", "abandoned"])
def test_uncertain_future_cannot_turn_idle_when_collected(execution, fault):
    e = execution
    raw = deferred(
        e.outputs,
        output_value(e.outputs),
        error=RuntimeError("output failed") if fault == "failed" else None,
    )
    e.driver.sample_tokens.return_value = raw
    future = e.executor.sample_tokens(None, non_block=True)
    if fault == "cancelled":
        assert future.cancel()
    elif fault == "failed":
        with pytest.raises(RuntimeError, match="output failed"):
            future.result()
    del future
    gc.collect()
    registry = e.executor._execution_future_registry
    assert registry._failed
    with pytest.raises(RuntimeError):
        assert_idle(registry)
    with pytest.raises(RuntimeError):
        e.executor.execute_model(object(), non_block=True)
    e.driver.execute_model.assert_not_called()


def test_exception_before_returning_future_poison_is_not_lost(execution):
    e = execution
    e.driver.execute_model.side_effect = RuntimeError("worker failed")
    with pytest.raises(RuntimeError, match="worker failed"):
        e.executor.execute_model(object(), non_block=True)
    with pytest.raises(RuntimeError):
        assert_idle(e.executor._execution_future_registry)


def test_blocking_and_control_rpc_interfaces_remain_unchanged(execution):
    e = execution
    assert e.executor.execute_model(object()) is e.driver.execute_model.return_value
    assert_idle(e.executor._execution_future_registry)
    future = e.executor.collective_rpc("control", non_block=True)
    assert type(future) is Future and future.result() == [{"control": True}]
    assert_idle(e.executor._execution_future_registry)


def test_nested_future_in_blocking_worker_result_is_uncertain(execution):
    e = execution
    e.driver.execute_model.return_value = Future()
    with pytest.raises(RuntimeError, match="schema_unavailable"):
        e.executor.collective_rpc("execute_model", non_block=False, single_value=False)
    with pytest.raises(RuntimeError):
        assert_idle(e.executor._execution_future_registry)


def test_retained_callback_cycle_blocks_until_real_collection(execution):
    e = execution
    e.driver.execute_model.return_value = deferred(e.outputs, output_value(e.outputs))
    was_enabled = gc.isenabled()
    gc.disable()
    try:
        future = e.executor.execute_model(object(), non_block=True)
        future.add_done_callback(lambda done, retained=future: retained.done())
        future.result()
        ref = weakref.ref(future)
        del future
        assert ref() is not None
        with pytest.raises(RuntimeError):
            assert_idle(e.executor._execution_future_registry)
        gc.collect()
        assert ref() is None
        assert_idle(e.executor._execution_future_registry)
    finally:
        if was_enabled:
            gc.enable()


def test_observation_fences_new_launch_before_worker_call(execution):
    e = execution
    with e.executor._execution_future_registry.observe_idle():
        with pytest.raises(RuntimeError, match="unavailable"):
            e.executor.execute_model(object(), non_block=True)
    e.driver.execute_model.assert_not_called()
    assert e.executor.execute_model(object()) is e.driver.execute_model.return_value


def test_metadata_limit_refuses_before_launch_and_completed_live_futures_still_count(execution):
    e = execution
    futures = [e.executor.execute_model(object(), non_block=True) for _ in range(64)]
    with pytest.raises(RuntimeError, match="limit"):
        e.executor.execute_model(object(), non_block=True)
    assert e.driver.execute_model.call_count == 64
    futures.clear()
    assert_idle(e.executor._execution_future_registry)


@pytest.mark.parametrize("fault", ["custom_executor", "custom_future"])
def test_unreviewed_types_refuse(execution, fault):
    e = execution
    if fault == "custom_executor":
        with pytest.raises(NotImplementedError):
            e.module.tracked_executor_class(type("Custom", (e.native.UniProcExecutor,), {}))
    else:
        registry = e.module.ExecutionFutureRegistry()
        with pytest.raises(NotImplementedError):
            registry.attach(registry.reserve(), type("CustomFuture", (Future,), {})())
        with pytest.raises(RuntimeError):
            assert_idle(registry)


def test_phase_lock_wrapper_composes_without_losing_execution_tracking(
    execution, source, monkeypatch
):
    e = execution
    phases = []

    @contextmanager
    def shared():
        phases.append("start")
        yield
        phases.append("end")

    module = ast_module(
        source,
        "vllm_omni/engine/stage_phase_lock.py",
        {"wrap_executor_with_phase_locks"},
        "vllm_omni.engine.stage_phase_lock",
        monkeypatch,
    )
    phase_class = module.wrap_executor_with_phase_locks(
        e.native.UniProcExecutor, SimpleNamespace(shared=shared)
    )
    tracked = e.module.tracked_executor_class(phase_class)(e.config)
    assert phases == ["start", "end"]
    assert tracked.execute_model(object()) is e.driver.execute_model.return_value
    assert_idle(tracked._execution_future_registry)


def test_constructor_argument_binding_is_explicit_and_default_is_unchanged(execution):
    e = execution

    def constructor(self, config, first, executor_class, *, last=0):
        pass

    args, kwargs = ("first",), {"executor_class": e.native.UniProcExecutor, "last": 1}
    assert e.module.configure_executor_arguments(e.config, constructor, args, kwargs) == (
        args,
        kwargs,
    )
    e.config.model_config.stage_connector_config["extra"]["semaphore_executor_future_ownership"] = (
        True
    )
    modified_args, modified_kwargs = e.module.configure_executor_arguments(
        e.config, constructor, args, kwargs
    )
    bound = inspect.signature(constructor).bind(None, e.config, *modified_args, **modified_kwargs)
    assert issubclass(bound.arguments["executor_class"], e.module.ExecutorOwnershipMixin)
    assert bound.arguments["first"] == "first" and bound.arguments["last"] == 1


@pytest.fixture
def core(source, execution, monkeypatch):
    def require_empty(value):
        if value != "empty":
            raise RuntimeError("scheduler page owner remains")

    monkeypatch.setitem(
        sys.modules,
        "vllm_omni.core.sched.session_inventory",
        SimpleNamespace(require_no_selected_scheduler_ownership=require_empty),
    )
    cls = source_methods(
        source,
        "vllm_omni/engine/stage_engine_core_proc.py",
        "StageEngineCoreProc",
        {"omni_inspect_execution_futures"},
        {
            "ExecutionFutureRegistry": execution.module.ExecutionFutureRegistry,
            "ExecutorOwnershipMixin": execution.module.ExecutorOwnershipMixin,
            "executor_future_report": execution.module.executor_future_report,
            "deque": deque,
        },
    )
    value = cls()
    value.model_executor, value.vllm_config = execution.executor, execution.config
    value.scheduler = SimpleNamespace(requests={})
    value.batch_queue, value.batch_queue_size = None, 1
    value.omni_inspect_scheduler_ownership = Mock(return_value="empty")
    return value


def test_native_observation_tracks_future_lifetime_and_preserves_broader_false_claims(
    core, execution
):
    future = execution.executor.execute_model(object(), non_block=True)
    with pytest.raises(RuntimeError):
        core.omni_inspect_execution_futures(["closed"])
    del future
    report = core.omni_inspect_execution_futures(["closed"])
    assert report["tracked_execution_futures_retired"] and report["stage_id"] == 0
    assert report["admission_eligible"] is report["external_result_aliases_verified"] is False


@pytest.mark.parametrize(
    "fault",
    [
        "live_request",
        "pending_batch",
        "unknown_queue",
        "wrong_size",
        "unknown_executor",
        "stage_bool",
        "owner_changed",
    ],
)
def test_native_refuses_live_unknown_or_changed_owner(core, execution, fault):
    if fault == "live_request":
        core.scheduler.requests["live"] = object()
    elif fault == "pending_batch":
        core.batch_queue, core.batch_queue_size = deque([object()], maxlen=2), 2
    elif fault == "unknown_queue":
        core.batch_queue, core.batch_queue_size = [], 2
    elif fault == "wrong_size":
        core.batch_queue, core.batch_queue_size = deque(maxlen=3), 2
    elif fault == "unknown_executor":
        core.model_executor = object()
    elif fault == "stage_bool":
        core.vllm_config.model_config.stage_id = True
    else:
        calls = 0

        def inspect(*args):
            nonlocal calls
            calls += 1
            if calls == 2:
                core.model_executor = object()
            return "empty"

        core.omni_inspect_scheduler_ownership.side_effect = inspect
    with pytest.raises((RuntimeError, NotImplementedError)):
        core.omni_inspect_execution_futures(["closed"])


def test_native_empty_bounded_batch_queue_is_valid(core):
    core.batch_queue, core.batch_queue_size = deque(maxlen=2), 2
    assert core.omni_inspect_execution_futures(["closed"])["declared_batch_queue_empty"]


def engine_step(execution, source, batch=False):
    cls = source_methods(
        source,
        "vllm/v1/engine/core.py",
        "EngineCore",
        {"step_with_batch_queue" if batch else "step"},
    )
    core = cls()
    core.model_executor = execution.executor
    schedule = SimpleNamespace(total_num_scheduled_tokens=1, pending_structured_output_tokens=False)
    core.scheduler = SimpleNamespace(
        has_requests=Mock(return_value=True),
        schedule=Mock(return_value=schedule),
        get_grammar_bitmask=Mock(return_value=None),
        update_from_output=lambda scheduled, output: {0: output},
    )
    core._should_throttle_prefills = lambda: False
    core.capture_iteration_details = lambda output: nullcontext(None)
    core.log_error_detail = lambda output: nullcontext()
    core._process_aborts_queue = Mock()
    core._attach_iteration_details = Mock()
    core._attach_weight_version = Mock()
    if batch:
        core.batch_queue, core.batch_queue_size = deque(maxlen=2), 2
        core.is_mm_encoder_only = core.is_pooling_model = False
    return core


@pytest.mark.parametrize("lazy", [False, True])
def test_actual_core_step_retires_future_while_returned_cpu_result_remains(
    execution, vllm_source, lazy
):
    e = execution
    expected = output_value(e.outputs)
    e.driver.execute_model.return_value = deferred(e.outputs, expected) if lazy else expected
    core = engine_step(e, vllm_source)
    result, executed = core.step()
    assert executed and result[0] is expected
    assert_idle(e.executor._execution_future_registry)


def test_actual_core_batch_queue_retains_both_execute_and_sample_futures_until_pop(
    execution, vllm_source
):
    e = execution
    expected = output_value(e.outputs)
    e.driver.execute_model.return_value = None
    e.driver.sample_tokens.return_value = deferred(e.outputs, expected)
    core = engine_step(e, vllm_source, batch=True)
    assert core.step_with_batch_queue()[0] is None
    assert len(core.batch_queue) == 1 and len(e.executor._execution_future_registry._entries) == 2
    with pytest.raises(RuntimeError):
        assert_idle(e.executor._execution_future_registry)
    core.scheduler.has_requests.return_value = False
    assert core.step_with_batch_queue()[0][0] is expected
    assert not core.batch_queue
    assert_idle(e.executor._execution_future_registry)


def test_native_async_timeout_behavior_is_preserved_without_false_completion(execution):
    e = execution
    e.driver.sample_tokens.return_value = deferred(e.outputs, output_value(e.outputs))
    future = e.executor.sample_tokens(None, non_block=True)
    with pytest.raises(RuntimeError, match="timeout not implemented"):
        future.result(timeout=0)
    assert not future.done() and not e.executor._execution_future_registry._failed
    with pytest.raises(RuntimeError):
        assert_idle(e.executor._execution_future_registry)
    assert future.result() is future.result()
    del future
    assert_idle(e.executor._execution_future_registry)


def test_actual_native_constructor_wraps_executor_before_parent_initialization(
    execution, source, monkeypatch
):
    e = execution
    e.config.model_config.stage_connector_config["extra"]["semaphore_executor_future_ownership"] = (
        True
    )

    class Base:
        def __init__(self, config, local_client, handshake_address, executor_class, log_stats):
            self.model_executor = executor_class(config)
            assert isinstance(self.model_executor, e.module.ExecutorOwnershipMixin)
            self.model_executor.execute_model(object())
            self.output_queue = object()
            self.scheduler = object()

    module = ast_module(
        source,
        "vllm_omni/engine/stage_engine_core_proc.py",
        {"StageEngineCoreProc"},
        "executor_native_constructor",
        monkeypatch,
        scope={
            "EngineCoreProc": Base,
            "output_prefix_enabled": lambda config: False,
            "configure_executor_arguments": e.module.configure_executor_arguments,
            "_bind_first_audio_sink": Mock(),
            "_bind_native_data_plane_ready_sink": Mock(return_value=False),
        },
    )
    core = module.StageEngineCoreProc(e.config, False, "local", e.native.UniProcExecutor, False)
    assert_idle(core.model_executor._execution_future_registry)
    e.driver.execute_model.assert_called_once()


def test_gc_callback_can_reenter_registry_during_reservation(execution, monkeypatch):
    e = execution
    was_enabled = gc.isenabled()
    gc.disable()
    try:
        e.driver.sample_tokens.return_value = deferred(e.outputs, output_value(e.outputs))
        future = e.executor.sample_tokens(None, non_block=True)
        future.add_done_callback(lambda done, retained=future: retained.done())
        future.result()
        ref = weakref.ref(future)
        del future
        assert ref() is not None
        record_type = e.module.ExecutionFutureRecord

        def allocate_record():
            gc.collect()
            return record_type()

        monkeypatch.setattr(e.module, "ExecutionFutureRecord", allocate_record)
        completed, errors = threading.Event(), []

        def reserve_and_finish():
            try:
                e.executor.execute_model(object())
            except BaseException as error:
                errors.append(error)
            finally:
                completed.set()

        thread = threading.Thread(target=reserve_and_finish, daemon=True)
        thread.start()
        assert completed.wait(2), "weakref callback deadlocked the registry"
        thread.join(2)
        assert not errors and not thread.is_alive() and ref() is None
        assert_idle(e.executor._execution_future_registry)
    finally:
        if was_enabled:
            gc.enable()
