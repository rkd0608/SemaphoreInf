"""Native allocation/free algorithms and verified page install in an unscheduled CPU target."""

import enum
import importlib.util
import itertools
import sys
import time
from abc import ABC, abstractmethod
from collections import defaultdict
from collections.abc import Sequence
from types import SimpleNamespace
from typing import Generic, TypeVar, overload
from unittest.mock import Mock

import pytest

from infra.engine.tests.test_ar_kv_codec import capture as capture
from infra.engine.tests.test_ar_kv_codec import capture_bytes, logical
from infra.engine.tests.test_ar_kv_codec import census as census
from infra.engine.tests.test_ar_kv_codec import codec as codec
from infra.engine.tests.test_ar_kv_codec import execution as execution
from infra.engine.tests.test_ar_kv_codec import inspection as inspection
from infra.engine.tests.test_ar_kv_codec import kv as kv
from infra.engine.tests.test_state_inventory import ast_module

torch = pytest.importorskip("torch")


@pytest.fixture
def native_allocator(vllm_source, kv, monkeypatch):
    interface = kv.interface
    sentinel = type("UnsupportedSpec", (), {})
    interface.__dict__.update({"MambaSpec": sentinel, "iter_layer_specs": lambda spec: (spec,)})
    # Registry/config labels are isolated; allocation/free algorithms below are native.
    utils = ast_module(
        vllm_source,
        "vllm/v1/core/kv_cache_utils.py",
        {"KVCacheBlock", "FreeKVCacheBlockQueue"},
        "native_target_blocks",
        monkeypatch,
    )
    pool = ast_module(
        vllm_source,
        "vllm/v1/core/block_pool.py",
        {"BlockPool", "BlockHashToBlockMap"},
        "native_target_pool",
        monkeypatch,
        scope={
            "KVCacheBlock": utils.KVCacheBlock,
            "FreeKVCacheBlockQueue": utils.FreeKVCacheBlockQueue,
            "MEDIUM_GPU": "GPU",
        },
    )

    def manager_class(spec, role):
        assert type(spec) is interface.FullAttentionSpec
        return single.FullAttentionManager

    single = ast_module(
        vllm_source,
        "vllm/v1/core/single_type_kv_cache_manager.py",
        {"SingleTypeKVCacheManager", "FullAttentionManager", "get_manager_for_kv_cache_spec"},
        "vllm.v1.core.single_type_kv_cache_manager",
        monkeypatch,
        scope={
            "ABC": ABC,
            "abstractmethod": abstractmethod,
            "defaultdict": defaultdict,
            "cdiv": lambda a, b: (a + b - 1) // b,
            "AttentionSpec": interface.AttentionSpec,
            "FullAttentionSpec": interface.FullAttentionSpec,
            "CircularBufferSpec": sentinel,
            "SlidingWindowSpec": sentinel,
            "ChunkedLocalAttentionSpec": sentinel,
            "HiSparseResidentSpec": sentinel,
            "KVCacheSpecRegistry": SimpleNamespace(get_manager_class=manager_class),
        },
    )
    coordinator = ast_module(
        vllm_source,
        "vllm/v1/core/kv_cache_coordinator.py",
        {
            "KVCacheCoordinator",
            "KVCacheCoordinatorNoPrefixCache",
            "get_kv_cache_coordinator",
            "_validate_prefix_cache_retention_interval",
        },
        "vllm.v1.core.kv_cache_coordinator",
        monkeypatch,
        scope={
            "ABC": ABC,
            "abstractmethod": abstractmethod,
            "BlockPool": pool.BlockPool,
            "get_manager_for_kv_cache_spec": single.get_manager_for_kv_cache_spec,
            "MambaManager": sentinel,
            "CrossAttentionManager": sentinel,
        },
    )
    manager = ast_module(
        vllm_source,
        "vllm/v1/core/kv_cache_manager.py",
        {"KVCacheManager", "KVCacheBlocks"},
        "vllm.v1.core.kv_cache_manager",
        monkeypatch,
        scope={
            "get_kv_cache_coordinator": coordinator.get_kv_cache_coordinator,
            "MambaManager": sentinel,
            "itertools": itertools,
            "overload": overload,
            "get_kv_cache_spec_kind": lambda spec: SimpleNamespace(value="full_attention"),
            "get_kv_cache_spec_sliding_window": lambda spec: None,
        },
    )
    constant = ast_module(
        vllm_source,
        "vllm/v1/utils.py",
        {"ConstantList"},
        "native_target_constant",
        monkeypatch,
        scope={"Generic": Generic, "T": TypeVar("T"), "Sequence": Sequence, "overload": overload},
    )
    stats = ast_module(
        vllm_source,
        "vllm/v1/metrics/stats.py",
        {"PrefillStats"},
        "native_target_stats",
        monkeypatch,
    )
    request = ast_module(
        vllm_source,
        "vllm/v1/request.py",
        {"Request", "RequestStatus"},
        "vllm.v1.request",
        monkeypatch,
        scope={
            "enum": enum,
            "time": time,
            "ConstantList": constant.ConstantList,
            "PrefillStats": stats.PrefillStats,
            "StructuredOutputRequest": SimpleNamespace(from_sampling_params=lambda params: None),
            "length_from_prompt_token_ids_or_embeds": lambda tokens, embeds: len(tokens),
        },
    )
    manager.RequestStatus = request.RequestStatus
    return SimpleNamespace(manager=manager, request=request, single=single)


@pytest.fixture
def target(source, vllm_source, kv, native_allocator, monkeypatch):
    k = kv
    image = capture_bytes(k)
    c = k.c
    wrapper_api = ast_module(
        vllm_source,
        "vllm/v1/worker/worker_base.py",
        {"WorkerWrapperBase"},
        "vllm.v1.worker.worker_base",
        monkeypatch,
        scope={"instrument": lambda **kwargs: lambda method: method},
    )
    wrapper = wrapper_api.WorkerWrapperBase()
    wrapper.worker, wrapper.vllm_config = c.worker, c.core.vllm_config
    c.core.model_executor.driver_worker = wrapper
    c.core.scheduler.requests = {}
    c.worker.model_runner.requests = {}
    c.worker.model_runner.input_batch.req_id_to_index = {}
    c.helper.sessions = {}
    c.model._minicpmo45_duplex_request_sessions = {}
    c.worker.model_runner.kv_caches = k.interface.create_kv_cache_views(
        torch.full_like(k.raw, 17),
        k.group.kv_cache_spec,
        k.config.num_blocks,
        c.worker.model_runner.cache_config.get_resolved_kv_cache_layout(),
        k.config.kv_cache_tensors[0],
    )
    manager = native_allocator.manager.KVCacheManager(
        k.config, max_model_len=32, scheduler_block_size=4, hash_block_size=4, enable_caching=False
    )
    c.core.scheduler.kv_cache_manager = manager
    params = SimpleNamespace(max_tokens=64, extra_args=None, skip_reading_prefix_cache=False)
    request = native_allocator.request.Request(
        "duplex-s.bmF0aXZlLXRlc3Qtc2Vzc2lvbg.e.1.r.stage0",
        list(range(8)),
        params,
        None,
        resumable=True,
        session_id=c.codec.binding.session_id,
    )
    name = "vllm_omni.worker.kv_restore_target"
    spec = importlib.util.spec_from_file_location(
        name, source / "vllm_omni/worker/kv_restore_target.py"
    )
    api = importlib.util.module_from_spec(spec)
    monkeypatch.setitem(sys.modules, name, api)
    spec.loader.exec_module(api)
    isolated = Mock()
    candidate = api.NativeKVRestoreTarget(
        c.core, c.worker, request, c.binding, require_isolated=isolated
    )
    return SimpleNamespace(
        k=k,
        c=c,
        image=image,
        manager=manager,
        request=request,
        candidate=candidate,
        api=api,
        isolated=isolated,
    )


def test_native_reserve_copy_readback_and_verified_discard(target):
    t = target
    free = t.manager.block_pool.get_num_free_blocks()
    result = t.candidate.prepare(t.image)
    assert t.candidate.block_ids == [1, 2]  # Fresh native allocator IDs, source used [5, 2, 7].
    assert t.manager.block_pool.get_num_free_blocks() == free - 2
    assert t.request.num_computed_tokens == 7
    assert not t.c.core.scheduler.requests and not t.c.worker.model_runner.requests
    assert (
        result["kv_bytes_verified"]
        and result["target_active"] is result["checkpoint_restored"] is False
    )
    restored = t.k.api.stage_ar_kv_restore(t.image, binding=t.c.binding)
    for name, view in t.candidate.views.items():
        assert torch.equal(view[t.candidate.block_ids], restored.layer_pages[name])
        original = t.k.views[t.k.names.index(name)]
        expected = torch.cat([original[5], original[2, :, :3]], dim=1)
        actual = logical(view[t.candidate.block_ids], 7)
        query = (torch.arange(6).reshape(1, 2, 1, 3).float() / 5).to(actual.dtype)

        def attend(values, query=query):
            return torch.nn.functional.scaled_dot_product_attention(
                query, values[:, :, :3][None], values[:, :, 3:][None]
            )

        assert torch.equal(attend(expected), attend(actual))
    assert t.candidate.discard()["phase"] == "discarded"
    assert t.manager.block_pool.get_num_free_blocks() == free and t.request.num_computed_tokens == 0
    assert t.candidate.discard()["phase"] == "discarded"


def test_zero_queue_is_acknowledged_after_verified_copy(target):
    t = target
    single = t.manager.coordinator.single_type_managers[0]
    single._record_new_block_ids = True
    assert t.candidate.prepare(t.image)["phase"] == "kv_ready"
    assert single.new_block_ids == []
    t.candidate.discard()
    assert t.manager.take_new_block_ids() == []  # No restored pages await worker zeroing.


def test_invalid_image_is_rejected_before_native_reservation(target):
    t = target
    allocation = Mock(side_effect=AssertionError("must validate before allocating native pages"))
    t.manager.allocate_slots = allocation
    with pytest.raises(t.k.api.KVCodecError, match="digest"):
        t.candidate.prepare(t.image[:-1] + bytes([t.image[-1] ^ 1]))
    allocation.assert_not_called()
    assert t.candidate.phase == "new"


def test_failed_device_fence_retains_reservation_until_verified_discard(target):
    t = target
    free = t.manager.block_pool.get_num_free_blocks()
    t.c.worker.synchronize_device.side_effect = RuntimeError("device fence failed")
    with pytest.raises(RuntimeError, match="device fence failed"):
        t.candidate.prepare(t.image)
    assert t.candidate.phase == "uncertain"
    assert t.candidate.receipt()["native_pages_reserved"] is None
    assert t.manager.block_pool.get_num_free_blocks() == free - 2
    assert t.request.num_computed_tokens == 0
    t.c.worker.synchronize_device.side_effect = None
    assert t.candidate.discard()["phase"] == "discarded"
    assert t.manager.block_pool.get_num_free_blocks() == free


def test_partial_free_cannot_be_retried_as_confirmed_cleanup(target):
    t = target
    t.candidate.prepare(t.image)
    real_free = t.manager.free

    def lose_ack(request):
        real_free(request)
        raise RuntimeError("free outcome ambiguous")

    t.manager.free = lose_ack
    with pytest.raises(RuntimeError, match="ambiguous"):
        t.candidate.discard()
    assert t.candidate.phase == "discard_uncertain"
    with pytest.raises(t.api.KVTargetError, match="requires_reconciliation"):
        t.candidate.discard()


def test_full_request_capacity_refusal_has_no_reservation(target):
    t = target
    t.request._all_token_ids.extend(range(24))  # Eight pages exceed seven native free pages.
    free = t.manager.block_pool.get_num_free_blocks()
    with pytest.raises(t.api.KVTargetError, match="insufficient_capacity"):
        t.candidate.prepare(t.image)
    assert t.candidate.receipt()["native_pages_reserved"] is False
    assert not t.manager.coordinator.single_type_managers[0].req_to_blocks
    assert t.manager.block_pool.get_num_free_blocks() == free


def test_readback_detects_modified_pages_and_retains_reservation(target):
    t = target
    calls = 0

    def change_after_copy():
        nonlocal calls
        calls += 1
        if calls == 2:
            next(iter(t.candidate.views.values()))[t.candidate.block_ids[0]].fill_(91)

    t.c.worker.synchronize_device.side_effect = change_after_copy
    free = t.manager.block_pool.get_num_free_blocks()
    with pytest.raises(t.api.KVTargetError, match="readback_mismatch"):
        t.candidate.prepare(t.image)
    assert t.candidate.phase == "uncertain" and t.request.num_computed_tokens == 0
    assert t.manager.block_pool.get_num_free_blocks() == free - 2
    assert not t.candidate.receipt()["kv_bytes_verified"]
    t.c.worker.synchronize_device.side_effect = None
    assert t.candidate.discard()["phase"] == "discarded"


def test_rebound_native_owner_refuses_discard_without_returning_pages(target):
    t = target
    t.candidate.prepare(t.image)
    free = t.manager.block_pool.get_num_free_blocks()
    old = t.c.core.scheduler.kv_cache_manager
    t.c.core.scheduler.kv_cache_manager = object()
    with pytest.raises(t.api.KVTargetError, match="owner_changed"):
        t.candidate.discard()
    assert t.manager.block_pool.get_num_free_blocks() == free
    t.c.core.scheduler.kv_cache_manager = old
    t.candidate.discard()


def test_direct_worker_is_not_a_native_executor_wrapper(target):
    t = target
    t.c.core.model_executor.driver_worker = t.c.worker
    free = t.manager.block_pool.get_num_free_blocks()
    with pytest.raises(t.api.KVTargetError, match="worker_binding"):
        t.candidate.prepare(t.image)
    assert t.manager.block_pool.get_num_free_blocks() == free
    assert not t.manager.coordinator.single_type_managers[0].req_to_blocks
