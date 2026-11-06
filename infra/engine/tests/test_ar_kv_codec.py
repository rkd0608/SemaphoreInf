"""Pinned native paged KV views, actual CPU storage and attention continuation; no CUDA."""

import ast
import enum
import hashlib
import importlib.util
import math
import struct
import sys
from collections import defaultdict, deque
from types import MethodType, SimpleNamespace

import pytest

from infra.engine.tests.test_quiesce import source_methods
from infra.engine.tests.test_scheduler_ownership import census as census
from infra.engine.tests.test_stage0_worker_capture import capture as capture
from infra.engine.tests.test_stage0_worker_capture import codec as codec
from infra.engine.tests.test_stage0_worker_capture import execution as execution
from infra.engine.tests.test_state_inventory import ast_module
from infra.engine.tests.test_state_inventory import inspection as inspection

torch = pytest.importorskip("torch")
msgspec = pytest.importorskip("msgspec")


@pytest.fixture(
    params=[
        ("LBHNC", torch.float32),
        ("BLNHC", torch.float32),
        ("LHBNC", torch.float32),
        ("LBNHC", torch.bfloat16),
    ]
)
def kv(source, vllm_source, census, capture, monkeypatch, request):
    c = capture
    _inventory, interface, block_class = census
    # Bind the reviewed KV classes independently of fixture ordering.
    monkeypatch.setitem(sys.modules, "vllm.v1.kv_cache_interface", interface)
    layout_module = ast_module(
        vllm_source,
        "vllm/v1/kv_cache_layout.py",
        {"KVCacheLayout"},
        "native_kv_layout",
        monkeypatch,
        scope={"Enum": enum.Enum, "_DIM_L": 0, "_DIM_B": 1, "_DIM_H": 2, "_DIM_N": 3, "_DIM_C": 4},
    )
    layout_name, dtype = request.param
    layout = getattr(layout_module.KVCacheLayout, layout_name)
    interface.__dict__.update(
        {"_DIM_L": 0, "_DIM_B": 1, "prod": math.prod, "KVCacheLayout": layout_module.KVCacheLayout}
    )
    selected = {
        "compute_layer_kv_cache_shape_bytes",
        "compute_layout_strides",
        "create_kv_cache_views",
    }
    nodes = [
        node
        for node in ast.parse((vllm_source / "vllm/v1/kv_cache_interface.py").read_text()).body
        if isinstance(node, ast.FunctionDef) and node.name in selected
    ]
    assert len(nodes) == 3
    tree = ast.Module(body=nodes, type_ignores=[])
    exec(compile(tree, "native_kv_views", "exec"), interface.__dict__)
    ast_module(
        vllm_source,
        "vllm/model_executor/models/utils.py",
        {"extract_layer_index"},
        "vllm.model_executor.models.utils",
        monkeypatch,
    )
    module_name = "vllm_omni.worker.ar_kv_codec"
    spec = importlib.util.spec_from_file_location(
        module_name, source / "vllm_omni/worker/ar_kv_codec.py"
    )
    api = importlib.util.module_from_spec(spec)
    monkeypatch.setitem(sys.modules, module_name, api)
    spec.loader.exec_module(api)
    names = ["model.layers.0.self_attn", "model.layers.1.self_attn"]
    cache_spec = interface.FullAttentionSpec(block_size=4, num_kv_heads=2, head_size=3, dtype=dtype)
    group = interface.KVCacheGroupSpec(names, cache_spec)
    strides = interface.compute_layout_strides(cache_spec, 8, 2, layout)
    size = 8 * 2 * cache_spec.page_size_bytes
    allocation = interface.KVCacheTensor(size, names, strides[0], strides[1])
    config = interface.KVCacheConfig(8, [allocation], [group])
    raw = torch.empty(size, dtype=torch.int8)
    views = interface.create_kv_cache_views(raw, cache_spec, 8, layout, allocation)
    for index, view in enumerate(views):
        view.fill_(float("nan"))
        view[5] = torch.arange(48).reshape(2, 4, 6) / 10 + index
        view[2, :, :3] = torch.arange(36).reshape(2, 3, 6) / 10 + index + 1
    blocks = [block_class(5, 1), block_class(2, 1), block_class(7, 1)]
    mapping = defaultdict(list, {"resident-request": blocks})
    manager = SimpleNamespace(req_to_blocks=mapping)
    native_request_class = ast_module(
        vllm_source, "vllm/v1/request.py", {"Request"}, "native_kv_request", monkeypatch
    ).Request
    native_request = native_request_class.__new__(native_request_class)
    native_request.request_id, native_request.num_computed_tokens = "resident-request", 7
    native_request.num_in_flight_tokens = native_request.num_output_placeholders = (
        native_request.num_stale_output_tokens
    ) = 0
    native_request.streaming_queue = deque()
    c.core.scheduler.requests = {"resident-request": native_request}
    c.core.scheduler.kv_cache_manager = SimpleNamespace(
        kv_cache_config=config, coordinator=SimpleNamespace(single_type_managers=(manager,))
    )
    c.core.scheduler.deferred_frees = deque()
    cached = ast_module(
        vllm_source,
        "vllm/v1/worker/gpu_input_batch.py",
        {"CachedRequestState"},
        "native_kv_cached_request",
        monkeypatch,
        scope={"length_from_prompt_token_ids_or_embeds": lambda tokens, embeds: len(tokens)},
    ).CachedRequestState
    worker_request = cached("resident-request", list(range(8)), [], None, None, ([5, 2, 7],), 4, [])
    runner = c.worker.model_runner
    runner.requests = {"resident-request": worker_request}
    runner.kv_cache_config, runner.kv_caches = config, views
    runner.cache_config = SimpleNamespace(get_resolved_kv_cache_layout=lambda: layout)
    runner.shared_kv_cache_layers, runner._kernel_block_sizes = {}, [4]
    core_method = source_methods(
        source,
        "vllm_omni/engine/stage_engine_core_proc.py",
        "StageEngineCoreProc",
        {"omni_capture_ar_kv_component"},
    ).omni_capture_ar_kv_component
    c.core.omni_capture_ar_kv_component = MethodType(core_method, c.core)
    worker_method = source_methods(
        source, "vllm_omni/worker/base.py", "OmniGPUWorkerBase", {"capture_ar_kv_component"}
    ).capture_ar_kv_component
    c.worker.capture_ar_kv_component = MethodType(worker_method, c.worker)
    return SimpleNamespace(
        c=c,
        api=api,
        interface=interface,
        views=views,
        raw=raw,
        blocks=blocks,
        group=group,
        config=config,
        names=names,
        native_request=native_request,
        worker_request=worker_request,
        mapping=mapping,
    )


def capture_bytes(k):
    reply = k.c.core.omni_capture_ar_kv_component(["resident-request"], k.c.binding)
    assert reply["scope"] == "ar_full_attention_kv_component"
    assert (
        reply["checkpoint_supported"]
        is reply["target_installed"]
        is reply["admission_eligible"]
        is False
    )
    return reply["component"]


def logical(pages, tokens):
    return pages.permute(1, 0, 2, 3).reshape(pages.shape[1], -1, pages.shape[-1])[:, :tokens]


def test_native_page_capture_detached_restore_and_attention_continuation(kv):
    k = kv
    image = capture_bytes(k)
    restored = k.api.stage_ar_kv_restore(image, binding=k.c.binding)
    assert restored.header.computed_tokens == 7  # The actual cached worker count is still 4.
    assert k.worker_request.num_computed_tokens == 4
    assert k.mapping["resident-request"] is k.blocks
    for name, view in zip(k.names, k.views, strict=True):
        target = restored.layer_pages[name]
        expected = torch.cat([view[5], view[2, :, :3]], dim=1)
        assert torch.equal(logical(target, 7), expected)
        assert torch.count_nonzero(target[1, :, 3]) == 0
        assert target.untyped_storage()._cdata != view.untyped_storage()._cdata
        # Continue Torch attention after changing physical page order.
        next_kv = (torch.arange(12).reshape(2, 6) / 20).to(target.dtype)
        target[1, :, 3].copy_(next_kv)
        source_logical = torch.cat([expected, next_kv[:, None, :]], dim=1)
        restored_logical = logical(target, 8)
        query = torch.arange(6).reshape(1, 2, 1, 3).float() / 5

        def attend(values, query=query):
            return torch.nn.functional.scaled_dot_product_attention(
                query.to(values.dtype), values[:, :, :3][None], values[:, :, 3:][None]
            )

        assert torch.equal(attend(source_logical), attend(restored_logical))
        assert torch.isnan(view[2, :, 3]).all() and torch.isnan(view[7]).all()
    metadata_start = len(k.api.MAGIC) + 4
    length = struct.unpack(">I", image[len(k.api.MAGIC) : metadata_start])[0]
    metadata = msgspec.json.decode(image[metadata_start : metadata_start + length])
    assert "block_ids" not in metadata and "num_blocks" not in metadata


@pytest.mark.parametrize("tokens", [1, 4, 8])
def test_partial_first_page_exact_page_and_full_pages(kv, tokens):
    k = kv
    k.native_request.num_computed_tokens = tokens
    k.worker_request.num_computed_tokens = min(4, tokens)
    for view in k.views:
        if tokens == 8:
            view[2, :, 3].zero_()
    restored = k.api.stage_ar_kv_restore(capture_bytes(k), binding=k.c.binding)
    for name, view in zip(k.names, k.views, strict=True):
        expected = torch.cat([view[5], view[2]], dim=1)[:, :tokens]
        assert torch.equal(logical(restored.layer_pages[name], tokens), expected)


@pytest.mark.parametrize(
    "fault", ["shared", "null", "pending", "updates", "pages", "frontier", "deferred"]
)
def test_scheduler_plan_refuses_uncertain_owners_before_copy(kv, fault):
    k = kv
    if fault == "shared":
        k.blocks[0].ref_cnt = 2
    elif fault == "null":
        k.blocks[0].is_null = True
    elif fault == "pending":
        k.native_request.num_in_flight_tokens = 1
    elif fault == "updates":
        k.native_request.streaming_queue.append(object())
    elif fault == "pages":
        k.blocks[:] = k.blocks[:1]
    elif fault == "frontier":
        k.native_request.num_computed_tokens = 0
    else:
        k.c.core.scheduler.deferred_frees.append((1, [k.blocks[0]]))
    with pytest.raises(k.api.KVCodecError, match="kv_codec"):
        capture_bytes(k)
    k.c.worker.synchronize_device.assert_not_called()


@pytest.mark.parametrize("fault", ["view", "table", "split", "alias", "worker_ahead", "nonfinite"])
def test_worker_cannot_guess_layout_or_page_binding(kv, fault):
    k = kv
    if fault == "view":
        k.c.worker.model_runner.kv_caches = [v.clone() for v in k.views]
    elif fault == "table":
        k.worker_request.block_ids = ([2, 5, 7],)
    elif fault == "split":
        k.c.worker.model_runner._kernel_block_sizes = [2]
    elif fault == "alias":
        k.c.worker.model_runner.shared_kv_cache_layers["layer"] = "other"
    elif fault == "worker_ahead":
        k.worker_request.num_computed_tokens = 8
    else:
        k.views[0][5, 0, 0, 0] = float("nan")
    with pytest.raises(k.api.KVCodecError, match="kv_codec"):
        capture_bytes(k)


def test_native_frontier_is_rechecked_after_capture(kv):
    k = kv
    original = k.c.worker.capture_ar_kv_component

    def mutate(*args):
        result = original(*args)
        k.native_request.num_computed_tokens = 8
        return result

    k.c.worker.capture_ar_kv_component = mutate
    with pytest.raises(k.api.KVCodecError, match="frontier_changed"):
        capture_bytes(k)


def test_restore_rejects_digest_binding_and_forged_extent_before_allocation(kv, monkeypatch):
    k = kv
    image = capture_bytes(k)
    wrong = {**k.c.binding, "profile_sha256": "b" * 64}
    start = len(k.api.MAGIC) + 4
    length = struct.unpack(">I", image[len(k.api.MAGIC) : start])[0]
    metadata = msgspec.json.decode(image[start : start + length])
    metadata["num_heads"] = 65536
    encoded = msgspec.json.encode(metadata)
    body = k.api.MAGIC + struct.pack(">I", len(encoded)) + encoded + image[start + length : -32]
    forged = body + hashlib.sha256(body).digest()

    def must_not_allocate(*args, **kwargs):
        raise AssertionError("invalid snapshot must refuse before allocating pages")

    monkeypatch.setattr(torch, "frombuffer", must_not_allocate)
    for data, binding, reason in (
        (image[:-1] + bytes([image[-1] ^ 1]), k.c.binding, "digest"),
        (image, wrong, "identity"),
        (forged, k.c.binding, "extent"),
    ):
        with pytest.raises(k.api.KVCodecError, match=reason):
            k.api.stage_ar_kv_restore(data, binding=binding)
