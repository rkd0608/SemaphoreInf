"""Actual scheduler census and paused-owner controls with pinned KV dataclasses.

No complete snapshot or native capacity-release proof is supplied by these checks.
"""

import importlib.util
import json
import sys
from collections import defaultdict, deque
from functools import cached_property
from types import SimpleNamespace
from unittest.mock import Mock

import pytest

from infra.engine.tests.test_finished_model_state import talker as talker
from infra.engine.tests.test_quiesce import source_methods
from infra.engine.tests.test_state_inventory import ast_module
from infra.engine.tests.test_state_inventory import inspection as inspection

torch = pytest.importorskip("torch")


@pytest.fixture
def census(source, vllm_source, monkeypatch, inspection):
    interface = ast_module(
        vllm_source,
        "vllm/v1/kv_cache_interface.py",
        {
            "KVCacheSpec",
            "AttentionSpec",
            "FullAttentionSpec",
            "KVCacheTensor",
            "KVCacheGroupSpec",
            "KVCacheConfig",
            "UniformTypeKVCacheSpecs",
            "SlidingWindowSpec",
        },
        "vllm.v1.kv_cache_interface",
        monkeypatch,
        scope={
            "cached_property": cached_property,
            "KVQuantMode": SimpleNamespace(NONE=object()),
            "KVCacheGroupRole": SimpleNamespace(DEFAULT=object()),
            "get_dtype_size": lambda dtype: torch.empty((), dtype=dtype).element_size(),
        },
    )
    blocks = ast_module(
        vllm_source,
        "vllm/v1/core/kv_cache_utils.py",
        {"KVCacheBlock"},
        "kv_block_under_test",
        monkeypatch,
    )
    name = "vllm_omni.core.sched.session_inventory"
    spec = importlib.util.spec_from_file_location(
        name, source / "vllm_omni/core/sched/session_inventory.py"
    )
    module = importlib.util.module_from_spec(spec)
    monkeypatch.setitem(sys.modules, name, module)
    spec.loader.exec_module(module)
    return module, interface, blocks.KVCacheBlock


def scheduler(census):
    _module, types, block = census
    spec = types.FullAttentionSpec(block_size=4, num_kv_heads=2, head_size=8, dtype=torch.float32)
    group = types.KVCacheGroupSpec(["private-layer-0", "private-layer-1"], spec)
    config = types.KVCacheConfig(
        16, [types.KVCacheTensor(8192, ["private-layer-0"], 4096, 512)], [group]
    )
    first, shared, null = block(1, 1), block(2, 2), block(0, 0, is_null=True)
    mapping = defaultdict(list, {"private-request": [first, shared, shared, null]})
    manager = SimpleNamespace(req_to_blocks=mapping)
    value = SimpleNamespace(
        requests={
            "private-request": SimpleNamespace(
                request_id="private-request",
                num_computed_tokens=4,
                num_in_flight_tokens=0,
                num_output_placeholders=0,
                num_stale_output_tokens=0,
                streaming_queue=deque(),
                prompt_token_ids=[892361],
            )
        },
        kv_cache_manager=SimpleNamespace(
            kv_cache_config=config, coordinator=SimpleNamespace(single_type_managers=(manager,))
        ),
        deferred_frees=deque(),
    )
    value.kv_cache_manager.get_blocks = Mock(
        side_effect=AssertionError("allocator API must not be called")
    )
    return value, mapping


def test_real_kv_dataclasses_preserve_alias_counts_without_installing_missing_keys(census):
    module, _, _ = census
    value, mapping = scheduler(census)
    before = dict(mapping)
    report = module.inspect_scheduler_ownership(value, ["private-request", "absent"])
    row = report["requests"][0]["kv_groups"][0]
    assert row == {
        "mapping_present": True,
        "page_references": 4,
        "unique_non_null_pages": 2,
        "null_page_references": 1,
        "exclusive_pages": 1,
        "shared_pages": 1,
        "logical_layer_page_bytes": 2048,
    }
    assert not report["requests"][1]["request_present"]
    assert not report["requests"][1]["kv_groups"][0]["mapping_present"]
    assert dict(mapping) == before and "absent" not in mapping
    value.kv_cache_manager.get_blocks.assert_not_called()
    encoded = json.dumps(report)
    assert (
        "private-request" not in encoded
        and "private-layer" not in encoded
        and "892361" not in encoded
    )
    assert not report["absence_verified"] and not report["checkpoint_supported"]
    assert not report["admission_eligible"] and not report["complete_session_inventory"]


@pytest.mark.parametrize(
    "change",
    [
        "group_mismatch",
        "opaque_map",
        "negative_ref",
        "bool_id",
        "out_of_range",
        "collision",
        "bool_count",
        "bad_queue",
        "too_many_pages",
    ],
)
def test_malformed_or_excessive_scheduler_state_cannot_return_partial_success(census, change):
    module, _, block = census
    value, mapping = scheduler(census)
    kv = value.kv_cache_manager
    if change == "group_mismatch":
        kv.coordinator.single_type_managers = ()
    elif change == "opaque_map":
        kv.coordinator.single_type_managers[0].req_to_blocks = object()
    elif change == "negative_ref":
        mapping["private-request"][0].ref_cnt = -1
    elif change == "bool_id":
        mapping["private-request"][0].block_id = True
    elif change == "out_of_range":
        mapping["private-request"][0].block_id = 20
    elif change == "collision":
        mapping["private-request"].append(block(1, 1))
    elif change == "bool_count":
        value.requests["private-request"].num_computed_tokens = True
    elif change == "bad_queue":
        value.requests["private-request"].streaming_queue = []
    else:
        mapping["private-request"] = [block(0, 0, is_null=True)] * 32769
    with pytest.raises((RuntimeError, NotImplementedError)):
        module.inspect_scheduler_ownership(value, ["private-request"])


def test_deferred_pages_survive_even_after_request_maps_disappear(census):
    module, _, _ = census
    value, mapping = scheduler(census)
    pages = mapping.pop("private-request")
    value.requests.clear()
    value.deferred_frees.append((9, pages))
    report = module.inspect_scheduler_ownership(value, ["private-request"])
    assert not report["requests"][0]["request_present"]
    assert report["deferred_page_references_global"] == 4
    assert not report["absence_verified"]


def core(source, census):
    cls = source_methods(
        source,
        "vllm_omni/engine/stage_engine_core_proc.py",
        "StageEngineCoreProc",
        {
            "_require_idle_local_state_control",
            "omni_inspect_scheduler_ownership",
            "omni_settle_finished_model_state",
        },
    )
    value = cls()
    value.vllm_config = SimpleNamespace(
        parallel_config=SimpleNamespace(
            tensor_parallel_size=1, pipeline_parallel_size=1, data_parallel_size=1
        ),
        model_config=SimpleNamespace(stage_id=1),
    )
    value.is_scheduler_paused = lambda: True
    value.has_work = lambda: False
    value.scheduler, _ = scheduler(census)
    value.model_executor = SimpleNamespace(collective_rpc=Mock(return_value=[None]))
    return value


@pytest.mark.parametrize("change", ["running", "inflight", "tp", "pp", "dp"])
def test_native_census_refuses_unsettled_or_distributed_core(source, census, change):
    value = core(source, census)
    if change == "running":
        value.is_scheduler_paused = lambda: False
    elif change == "inflight":
        value.has_work = lambda: True
    else:
        setattr(
            value.vllm_config.parallel_config,
            {
                "tp": "tensor_parallel_size",
                "pp": "pipeline_parallel_size",
                "dp": "data_parallel_size",
            }[change],
            2,
        )
    with pytest.raises(RuntimeError, match="idle_local_pause"):
        value.omni_inspect_scheduler_ownership(["private-request"])
    value.model_executor.collective_rpc.assert_not_called()


@pytest.mark.parametrize(
    "owner", ["live_request", "kv_pages", "deferred_pages", "not_ack", "reawakened", "reowned"]
)
def test_native_model_settlement_never_bypasses_known_ownership(source, census, owner):
    value = core(source, census)
    blocks = value.scheduler.kv_cache_manager.coordinator.single_type_managers[0].req_to_blocks
    if owner != "live_request":
        value.scheduler.requests.clear()
    if owner not in {"live_request", "kv_pages"}:
        pages = blocks.pop("private-request")
        if owner == "deferred_pages":
            value.scheduler.deferred_frees.append((1, pages))
    if owner == "not_ack":
        value.model_executor.collective_rpc.return_value = [True]
    elif owner == "reawakened":

        def worker(*_args, **_kwargs):
            value.has_work = lambda: True
            return [None]

        value.model_executor.collective_rpc.side_effect = worker
    elif owner == "reowned":

        def worker(*_args, **_kwargs):
            value.scheduler.requests["private-request"] = SimpleNamespace(
                request_id="private-request",
                num_computed_tokens=0,
                num_in_flight_tokens=0,
                num_output_placeholders=0,
                num_stale_output_tokens=0,
                streaming_queue=None,
            )
            return [None]

        value.model_executor.collective_rpc.side_effect = worker
    with pytest.raises(RuntimeError):
        value.omni_settle_finished_model_state(["private-request"])
    if owner in {"live_request", "kv_pages", "deferred_pages"}:
        value.model_executor.collective_rpc.assert_not_called()


def test_native_settlement_ack_stays_narrow(source, census):
    value = core(source, census)
    value.scheduler.requests.clear()
    value.scheduler.kv_cache_manager.coordinator.single_type_managers[0].req_to_blocks.clear()
    report = value.omni_settle_finished_model_state(["private-request"])
    assert report["finished_model_state_settled"]
    assert not report["worker_transfer_absence_verified"] and not report["admission_eligible"]
    value.model_executor.collective_rpc.assert_called_once_with(
        "settle_finished_model_state", timeout=4, args=(["private-request"],)
    )


def test_actual_core_worker_and_talker_settle_finished_state_without_new_forward(
    source, census, talker
):
    value = core(source, census)
    cls = source_methods(
        source, "vllm_omni/worker/base.py", "OmniGPUWorkerBase", {"settle_finished_model_state"}
    )
    worker = cls()
    worker.model_runner = SimpleNamespace(
        model=talker,
        requests={},
        input_batch=SimpleNamespace(req_id_to_index={}),
        execute_model_state=None,
    )
    worker.synchronize_device = Mock()
    talker.on_requests_finished(["finished"])

    def dispatch(method, *, timeout, args):
        assert method == "settle_finished_model_state" and timeout == 4
        return [worker.settle_finished_model_state(*args)]

    value.model_executor.collective_rpc.side_effect = dispatch
    result = value.omni_settle_finished_model_state(["finished"])
    worker.synchronize_device.assert_called_once()
    assert result["finished_model_state_settled"] and not result["worker_transfer_absence_verified"]
    assert "finished" not in talker._request_generators and "live" in talker._request_generators


@pytest.mark.parametrize(
    "change",
    ["valid", "wrong_stage", "huge", "false_claim", "lost_barrier", "unavailable", "no_barrier"],
)
def test_orchestrator_queries_paused_core_routes_and_validates_reports(source, census, change):
    import asyncio
    from unittest.mock import AsyncMock

    from infra.engine.tests.test_quiesce import stage_harness

    async def run():
        value = stage_harness(source)
        cls = source_methods(
            source,
            "vllm_omni/engine/duplex_orchestrator.py",
            "DuplexOrchestrator",
            {"inspect_scheduler_ownership"},
            {"json": json},
        )
        value.inspect_scheduler_ownership = cls.inspect_scheduler_ownership.__get__(value)
        for pool in value.stage_pools:
            report = {
                "stage_id": pool.stage_id,
                "schema_version": 1,
                "absence_verified": False,
                "checkpoint_supported": False,
                "admission_eligible": False,
                "complete_session_inventory": False,
                "observation_boundary": "idle_paused_local_core",
            }
            pool.clients = [SimpleNamespace(call_utility_async=AsyncMock(return_value=report))]
        first = value.stage_pools[0].clients[0]
        if change == "wrong_stage":
            first.call_utility_async.return_value["stage_id"] = 9
        elif change == "huge":
            first.call_utility_async.return_value["huge"] = "x" * 65536
        elif change == "false_claim":
            first.call_utility_async.return_value["admission_eligible"] = True
        elif change == "lost_barrier":

            async def query(*_args):
                value.session_manager._state_barrier_session = "replacement"
                return first.call_utility_async.return_value

            first.call_utility_async.side_effect = query
        elif change == "unavailable":
            first.call_utility_async = None
        elif change == "no_barrier":
            value.session_manager._state_barrier_session = None
        if change == "valid":
            report = await value.inspect_scheduler_ownership(["request"])
            assert len(report["stages"]) == 3
            for pool in value.stage_pools:
                pool.clients[0].call_utility_async.assert_awaited_once_with(
                    "omni_inspect_scheduler_ownership", ["request"]
                )
        else:
            with pytest.raises((RuntimeError, NotImplementedError)):
                await value.inspect_scheduler_ownership(["request"])

    asyncio.run(run())
