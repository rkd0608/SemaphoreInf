"""Actual KV manager construction and source routing; disabled-only, CPU/no device I/O."""

import importlib.util
import sys
import threading
from concurrent.futures import Future, ThreadPoolExecutor
from types import MethodType, SimpleNamespace
from unittest.mock import Mock

import pytest

from infra.engine.tests.test_async_output_ownership import deferred, output_value
from infra.engine.tests.test_quiesce import source_methods
from infra.engine.tests.test_state_inventory import ast_module

BASE = "vllm_omni/distributed/omni_connectors/"


@pytest.fixture
def transfers(source, monkeypatch):
    topology = ast_module(
        source, BASE + "utils/kv_utils.py", {"KVTPTopology"}, BASE + "actual_topology", monkeypatch
    ).KVTPTopology
    factory = Mock()
    factory.create_connector.side_effect = AssertionError("inspection created a connector")
    manager = ast_module(
        source,
        BASE + "kv_transfer_manager.py",
        {"OmniKVCacheConfig", "OmniKVTransferManager", "_drop_prefetch_result"},
        "vllm_omni.distributed.omni_connectors.kv_transfer_manager",
        monkeypatch,
        scope={
            "get_local_tp_rank": lambda: 0,
            "get_tp_world_size": lambda: 1,
            "KVTPTopology": topology,
            "OmniConnectorFactory": factory,
            "logger": Mock(),
            "ThreadPoolExecutor": ThreadPoolExecutor,
        },
    )
    runtime = ast_module(
        source,
        BASE + "model_runner/omni_connector_runtime.py",
        {"_OmniConnectorRuntimeMixin"},
        "vllm_omni.distributed.omni_connectors.model_runner.omni_connector_runtime",
        monkeypatch,
        scope={"TYPE_CHECKING": False},
    )
    topology_module = SimpleNamespace(KVTPTopology=topology)
    monkeypatch.setitem(
        sys.modules, "vllm_omni.distributed.omni_connectors.utils.kv_utils", topology_module
    )
    name = "vllm_omni.worker.transfer_inventory"
    spec = importlib.util.spec_from_file_location(
        name, source / "vllm_omni/worker/transfer_inventory.py"
    )
    inventory = importlib.util.module_from_spec(spec)
    monkeypatch.setitem(sys.modules, name, inventory)
    spec.loader.exec_module(inventory)
    return inventory, manager, runtime, factory


def owner(transfers, mode="ar", *, initialized=True, raw=None):
    _inventory, manager, runtime, _factory = transfers
    config = SimpleNamespace(
        model_config=SimpleNamespace(worker_type=mode, stage_id=1, omni_kv_config=raw),
        kv_transfer_config=None,
    )
    runner = SimpleNamespace()
    if mode == "ar":
        runner.kv_transfer_manager = manager.OmniKVTransferManager.from_vllm_config(
            config, config.model_config
        )
    if initialized:
        runner._omni_connector_initialized = True
        runner._kv_transfer_manager = runner.kv_transfer_manager if mode == "ar" else None
        if mode == "ar":
            for name, method in (
                ("kv_send_key_builder", "get_rank_aware_kv_send_keys"),
                ("kv_recv_key_builder", "get_rank_aware_kv_keys"),
                ("kv_payload_merger", "_merge_rank_sharded_kv_payloads"),
                ("kv_payload_slicer", "_slice_rank_sharded_kv_payload"),
            ):
                function = getattr(runtime._OmniConnectorRuntimeMixin, method)
                setattr(
                    runner.kv_transfer_manager,
                    name,
                    function
                    if method == "_merge_rank_sharded_kv_payloads"
                    else MethodType(function, runner),
                )
    return runner, config


@pytest.mark.parametrize(
    "mode,initialized", [("ar", False), ("ar", True), ("generation", False), ("generation", True)]
)
def test_actual_constructor_layouts_have_observable_disabled_native_kv(
    transfers, mode, initialized
):
    inventory, _manager, _runtime, factory = transfers
    runner, config = owner(transfers, mode, initialized=initialized)
    report = inventory.inspect_disabled_kv_transfer(runner, config)
    assert report["native_kv_transfer_disabled_verified"] is True
    assert report["manager_instances"] == (1 if mode == "ar" else 0)
    assert (
        report["worker_transfer_absence_verified"] is False
        and report["admission_eligible"] is False
    )
    factory.create_connector.assert_not_called()


def test_actual_stage_routing_injection_does_not_enable_kv_or_initialize_resources(
    source, monkeypatch, transfers
):
    inventory, _manager, _runtime, factory = transfers
    resolve = ast_module(
        source,
        BASE + "utils/initialization.py",
        {"resolve_omni_kv_config_for_stage"},
        "actual_stage_transfer_route",
        monkeypatch,
        scope={"logger": Mock()},
    )
    inject = ast_module(
        source,
        "vllm_omni/engine/stage_init_utils.py",
        {"inject_omni_kv_connector_config"},
        "actual_stage_kv_injection",
        monkeypatch,
    )
    transfer_config = SimpleNamespace(
        connectors={
            ("1", "2"): SimpleNamespace(
                name="SharedMemoryConnector",
                extra={"codec_chunk_frames": 25, "enable_hift_graph": True},
            ),
        }
    )
    args = {}
    inject.inject_omni_kv_connector_config(
        args, resolve.resolve_omni_kv_config_for_stage(transfer_config, 1), 1
    )
    assert args["omni_kv_config"]["connector_config"]["role"] == "sender"
    runner, config = owner(transfers, raw=args["omni_kv_config"])
    assert runner.kv_transfer_manager.config.connector_config
    assert inventory.inspect_disabled_kv_transfer(runner, config)["manager_instances"] == 1
    assert (
        runner.kv_transfer_manager._connector is None
        and runner.kv_transfer_manager._topo_config is None
    )
    factory.create_connector.assert_not_called()


def test_actual_discard_removes_future_before_running_prefetch_finishes(transfers):
    inventory, manager, _runtime, _factory = transfers
    runner, config = owner(transfers)
    retained = manager.OmniKVTransferManager(manager.OmniKVCacheConfig(), async_prefetch=True)
    runner.kv_transfer_manager = runner._kv_transfer_manager = retained
    entered, allow = threading.Event(), threading.Event()

    def io():
        entered.set()
        assert allow.wait(timeout=2)
        return None, 0

    executor = retained._prefetch_executor
    future = executor.submit(io)
    retained._prefetch_futures["r"] = future
    try:
        assert entered.wait(timeout=2)
        retained._discard_future("r")
        assert not retained._prefetch_futures and not future.done() and not future.cancelled()
        with pytest.raises(RuntimeError, match="prefetch_was_enabled"):
            inventory.inspect_disabled_kv_transfer(runner, config)
        allow.set()
        assert future.result(timeout=2) == (None, 0)
        retained.shutdown_prefetch()
        assert retained._prefetch_executor is None
        with pytest.raises(RuntimeError, match="prefetch_was_enabled"):
            inventory.inspect_disabled_kv_transfer(runner, config)
    finally:
        allow.set()
        executor.shutdown(wait=True, cancel_futures=True)


@pytest.mark.parametrize(
    "fault",
    [
        "declared_send",
        "declared_recv",
        "declared_prefetch",
        "effective_send",
        "effective_recv",
        "effective_prefetch",
        "prefetch_executor",
        "copy_stream",
        "connector",
        "closed_connector",
        "sender",
        "topology_cache",
        "pending_future",
        "unknown_future_map",
        "prefetch_flag",
        "unknown_manager_field",
        "unknown_config_field",
        "unknown_topology_field",
        "rank",
        "wrong_callback",
        "unbound_callback",
        "wrong_bound_owner",
        "opaque_configuration",
        "upstream_kv",
        "missing_manager",
        "alias_mismatch",
        "partial_runtime",
        "missing_alias",
        "unknown_mode",
        "generation_manager",
        "stage_binding",
        "prefetch_ratio",
    ],
)
def test_enabled_unknown_or_remaining_state_cannot_count_as_disabled(transfers, fault):
    inventory, manager, runtime, factory = transfers
    runner, config = owner(transfers)
    owned = runner.kv_transfer_manager
    future = Future()
    if fault.startswith("declared_"):
        field = {
            "declared_send": "need_send_cache",
            "declared_recv": "need_recv_cache",
            "declared_prefetch": "enable_kv_async_prefetch",
        }[fault]
        config.model_config.omni_kv_config = {field: True}
    elif fault.startswith("effective_"):
        field = {
            "effective_send": "need_send_cache",
            "effective_recv": "need_recv_cache",
            "effective_prefetch": "enable_kv_async_prefetch",
        }[fault]
        setattr(owned.config, field, True)
    elif fault == "prefetch_executor":
        owned._prefetch_executor = object()
    elif fault == "copy_stream":
        owned._bg_copy_stream = object()
    elif fault == "connector":
        owned._connector = object()
    elif fault == "closed_connector":
        owned._connector = False
    elif fault == "sender":
        owned._sender_base_host = "localhost"
    elif fault == "topology_cache":
        owned._topo_config = object()
    elif fault == "pending_future":
        owned._prefetch_futures["r"] = future
    elif fault == "unknown_future_map":
        owned._prefetch_futures = []
    elif fault == "prefetch_flag":
        owned._async_prefetch = True
    elif fault == "unknown_manager_field":
        owned.opaque_owner = object()
    elif fault == "unknown_config_field":
        owned.config.opaque_owner = object()
    elif fault == "unknown_topology_field":
        object.__setattr__(owned._tp_topo, "opaque_owner", object())
    elif fault == "rank":
        object.__setattr__(owned._tp_topo, "local_rank", 1)
    elif fault == "wrong_callback":
        owned.kv_payload_merger = lambda value: value
    elif fault == "unbound_callback":
        owned.kv_send_key_builder = runtime._OmniConnectorRuntimeMixin.get_rank_aware_kv_send_keys
    elif fault == "wrong_bound_owner":
        owned.kv_send_key_builder = MethodType(
            runtime._OmniConnectorRuntimeMixin.get_rank_aware_kv_send_keys, object()
        )
    elif fault == "opaque_configuration":
        owned.config.connector_config = {"data": object()}
    elif fault == "upstream_kv":
        config.kv_transfer_config = object()
    elif fault == "missing_manager":
        del runner.kv_transfer_manager
    elif fault == "alias_mismatch":
        runner._kv_transfer_manager = manager.OmniKVTransferManager(manager.OmniKVCacheConfig())
    elif fault == "partial_runtime":
        runner._omni_connector_initialized = False
    elif fault == "missing_alias":
        del runner._kv_transfer_manager
    elif fault == "unknown_mode":
        config.model_config.worker_type = "unknown"
    elif fault == "generation_manager":
        config.model_config.worker_type = "generation"
    elif fault == "stage_binding":
        owned.send_stages = []
    elif fault == "prefetch_ratio":
        owned._prefetch_min_free_mem_ratio = None
    with pytest.raises((RuntimeError, NotImplementedError)):
        inventory.inspect_disabled_kv_transfer(runner, config)
    assert not future.cancelled() and not future.done()
    factory.create_connector.assert_not_called()


@pytest.mark.parametrize("value", [float("nan"), {1: "bad key"}, "a" * 8193, [0] * 1025, 1 << 64])
def test_configuration_bounds_and_types_refuse_without_resource_creation(transfers, value):
    inventory, _manager, _runtime, factory = transfers
    runner, config = owner(transfers)
    runner.kv_transfer_manager.config.connector_config = {"metadata": value}
    with pytest.raises(NotImplementedError):
        inventory.inspect_disabled_kv_transfer(runner, config)
    factory.create_connector.assert_not_called()


def test_cyclic_or_opaque_metadata_never_executes_user_object_operations(transfers):
    inventory, _manager, _runtime, _factory = transfers
    runner, config = owner(transfers)

    class Opaque:
        def __bool__(self):
            raise AssertionError("queried an opaque owner")

    runner.kv_transfer_manager.config.connector_config = {"metadata": Opaque()}
    with pytest.raises(NotImplementedError, match="opaque"):
        inventory.inspect_disabled_kv_transfer(runner, config)
    cycle = {}
    cycle["self"] = cycle
    runner.kv_transfer_manager.config.connector_config = cycle
    with pytest.raises(NotImplementedError, match="limit"):
        inventory.inspect_disabled_kv_transfer(runner, config)


@pytest.mark.parametrize("fault", ["none", "busy", "new_alias", "new_registry", "late_config"])
def test_worker_control_fences_output_payload_and_aliases(source, monkeypatch, transfers, fault):
    _inventory, manager, _runtime, _factory = transfers
    runner, config = owner(transfers)
    cls = source_methods(
        source,
        "vllm_omni/worker/base.py",
        "OmniGPUWorkerBase",
        {
            "inspect_disabled_native_kv_transfer",
        },
    )
    worker = cls()
    worker.model_runner, worker.vllm_config = runner, config
    worker.rank = 0
    worker._async_output_registry = object()
    worker.inspect_payload_transport_idle = Mock()
    if fault == "busy":
        worker.inspect_payload_transport_idle.side_effect = RuntimeError("busy")
    elif fault == "new_alias":
        worker.inspect_payload_transport_idle.side_effect = [None, lambda: None]
    if fault in {"new_alias", "new_registry", "late_config"}:
        count = [0]

        def change():
            count[0] += 1
            if count[0] != 2:
                return
            if fault == "new_alias":
                replacement = manager.OmniKVTransferManager(manager.OmniKVCacheConfig())
                runner.kv_transfer_manager = runner._kv_transfer_manager = replacement
            elif fault == "new_registry":
                worker._async_output_registry = object()
            else:
                runner.kv_transfer_manager.config.need_recv_cache = True

        worker.inspect_payload_transport_idle.side_effect = change
    if fault == "none":
        report = worker.inspect_disabled_native_kv_transfer()
        assert report["stage_id"] == 1 and report["native_kv_transfer_disabled_verified"] is True
        assert worker.inspect_payload_transport_idle.call_count == 2
    else:
        with pytest.raises((RuntimeError, NotImplementedError)):
            worker.inspect_disabled_native_kv_transfer()


def test_actual_worker_output_registry_blocks_disabled_transfer_observation(
    source, transfers, output_ownership
):
    m = output_ownership
    runner, config = owner(transfers)
    runner.requests = {}
    runner.input_batch = SimpleNamespace(req_id_to_index={})
    runner.model_intermediate_buffer = {}
    runner.execute_model_state = None
    runner.inspect_payload_transport_idle = Mock(return_value={})
    cls = source_methods(
        source,
        "vllm_omni/worker/base.py",
        "OmniGPUWorkerBase",
        {
            "inspect_payload_transport_idle",
            "inspect_disabled_native_kv_transfer",
        },
        {"OutputWorkRegistry": m.OutputWorkRegistry},
    )
    worker = cls()
    worker.model_runner, worker.vllm_config = runner, config
    worker.rank = 0
    worker._async_output_registry = m.OutputWorkRegistry()
    wrapped = worker._async_output_registry.track_call(lambda: deferred(m, output_value(m)))
    with pytest.raises(RuntimeError, match="not_settled"):
        worker.inspect_disabled_native_kv_transfer()
    wrapped.get_output()
    assert (
        worker.inspect_disabled_native_kv_transfer()["native_kv_transfer_disabled_verified"] is True
    )


@pytest.mark.parametrize(
    "fault",
    [
        "none",
        "generation",
        "unpaused",
        "live_scheduler",
        "late_scheduler",
        "late_pages",
        "worker_error",
        "missing_worker",
        "wrong_stage",
        "bool_rank",
        "wrong_scope",
        "missing_ack",
        "wrong_count",
        "wrong_mode",
        "overclaim",
    ],
)
def test_native_utility_checks_stage_scheduler_and_disabled_only_ack(
    source, monkeypatch, transfers, fault
):
    def require_empty(report):
        if report != "empty":
            raise RuntimeError("pages remain")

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
            "omni_inspect_disabled_native_kv_transfer",
        },
    )
    core = cls()
    mode = "generation" if fault == "generation" else "ar"
    runner, core.vllm_config = owner(transfers, mode)
    core.scheduler = SimpleNamespace(requests={})
    core.omni_inspect_scheduler_ownership = Mock(return_value="empty")
    report = transfers[0].inspect_disabled_kv_transfer(runner, core.vllm_config)
    report.update(stage_id=1, worker_rank=0)
    rpc = Mock(return_value=[report])
    core.model_executor = SimpleNamespace(collective_rpc=rpc)
    if fault == "unpaused":
        core.omni_inspect_scheduler_ownership.side_effect = RuntimeError("not paused")
    elif fault == "live_scheduler":
        core.scheduler.requests["r"] = object()
    elif fault == "late_scheduler":
        rpc.side_effect = lambda *a, **kw: (core.scheduler.requests.update(r=object()), [report])[1]
    elif fault == "late_pages":
        core.omni_inspect_scheduler_ownership.side_effect = ["empty", "pages"]
    elif fault == "worker_error":
        rpc.side_effect = RuntimeError("worker failed")
    elif fault == "missing_worker":
        rpc.return_value = []
    elif fault == "wrong_stage":
        report["stage_id"] = 2
    elif fault == "bool_rank":
        report["worker_rank"] = False
    elif fault == "wrong_scope":
        report["scope"] = "whole_worker"
    elif fault == "missing_ack":
        del report["native_kv_transfer_disabled_verified"]
    elif fault == "wrong_count":
        report["manager_instances"] = 0
    elif fault == "wrong_mode":
        report["manager_mode"] = "no_manager_generation"
    elif fault == "overclaim":
        report["admission_eligible"] = True
    if fault in {"none", "generation"}:
        assert core.omni_inspect_disabled_native_kv_transfer(["retired"]) is report
        rpc.assert_called_once_with("inspect_disabled_native_kv_transfer", timeout=2)
    else:
        with pytest.raises(RuntimeError):
            core.omni_inspect_disabled_native_kv_transfer(["retired"])
        if fault in {"unpaused", "live_scheduler"}:
            rpc.assert_not_called()
