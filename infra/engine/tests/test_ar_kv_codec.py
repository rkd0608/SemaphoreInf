"""Pinned native paged KV views, actual CPU storage and attention continuation; no CUDA."""

import ast
import enum
import hashlib
import importlib.util
import json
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
    mapping = defaultdict(list, {"duplex-s.bmF0aXZlLXRlc3Qtc2Vzc2lvbg.e.1.r.stage0": blocks})
    manager = SimpleNamespace(req_to_blocks=mapping)
    native_request_class = ast_module(
        vllm_source, "vllm/v1/request.py", {"Request"}, "native_kv_request", monkeypatch
    ).Request
    native_request = native_request_class.__new__(native_request_class)
    native_request.request_id, native_request.num_computed_tokens = (
        "duplex-s.bmF0aXZlLXRlc3Qtc2Vzc2lvbg.e.1.r.stage0",
        7,
    )
    native_request.num_in_flight_tokens = native_request.num_output_placeholders = (
        native_request.num_stale_output_tokens
    ) = 0
    native_request.streaming_queue = deque()
    c.core.scheduler.requests = {"duplex-s.bmF0aXZlLXRlc3Qtc2Vzc2lvbg.e.1.r.stage0": native_request}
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
    worker_request = cached(
        "duplex-s.bmF0aXZlLXRlc3Qtc2Vzc2lvbg.e.1.r.stage0",
        list(range(8)),
        [],
        None,
        None,
        ([5, 2, 7],),
        4,
        [],
    )
    runner = c.worker.model_runner
    runner.requests = {"duplex-s.bmF0aXZlLXRlc3Qtc2Vzc2lvbg.e.1.r.stage0": worker_request}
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
    reply = k.c.core.omni_capture_ar_kv_component(
        ["duplex-s.bmF0aXZlLXRlc3Qtc2Vzc2lvbg.e.1.r.stage0"], k.c.binding
    )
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
    assert k.mapping["duplex-s.bmF0aXZlLXRlc3Qtc2Vzc2lvbg.e.1.r.stage0"] is k.blocks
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


def test_component_beyond_inline_transport_refuses_with_named_reason(kv, monkeypatch):
    k = kv
    monkeypatch.setattr(k.api, "MAX_BYTES", 256)
    with pytest.raises(Exception, match="kv_codec_requires_chunked_transport"):
        capture_bytes(k)


def _replace_group(k, spec, **flags):
    group = k.interface.KVCacheGroupSpec(list(k.names), spec)
    for name, value in flags.items():
        object.__setattr__(group, name, value)
    k.config.kv_cache_groups[0] = group
    return group


def test_uniform_type_wrapper_is_not_a_supported_layout(kv):
    """Only exact layouts observed on the selected path are accepted."""
    k = kv
    wrapper = k.interface.UniformTypeKVCacheSpecs(
        block_size=k.group.kv_cache_spec.block_size,
        kv_cache_specs=dict.fromkeys(k.names, k.group.kv_cache_spec),
    )
    _replace_group(k, wrapper)
    with pytest.raises(Exception, match=r'kv_codec_group:.*"inner_equal":true'):
        capture_bytes(k)


def _window_spec_class(k, source, monkeypatch):
    def keep(**kwargs):
        return lambda cls: cls

    chunk = ast_module(
        source,
        "vllm_omni/experimental/ar_diffusion/kv_cache/paged.py",
        {"ChunkWindowSpec"},
        "native_chunk_window_spec",
        monkeypatch,
        scope={
            "SlidingWindowSpec": k.interface.SlidingWindowSpec,
            "register_kv_cache_spec": keep,
            "ChunkWindowManager": object,
        },
    )
    return ast_module(
        source,
        "vllm_omni/model_executor/models/minicpmo_4_5/duplex/window_kv.py",
        {"MiniCPMO45DuplexWindowSpec"},
        "vllm_omni.model_executor.models.minicpmo_4_5.duplex.window_kv",
        monkeypatch,
        scope={
            "ChunkWindowSpec": chunk.ChunkWindowSpec,
            "register_kv_cache_spec": keep,
            "MiniCPMO45DuplexWindowManager": object,
        },
    ).MiniCPMO45DuplexWindowSpec


def _window(k, cls, *, window=16, **overrides):
    base = k.group.kv_cache_spec
    fields = {
        "block_size": base.block_size,
        "num_kv_heads": base.num_kv_heads,
        "head_size": base.head_size,
        "dtype": base.dtype,
        "sliding_window": window,
        "chunk_size": base.block_size,
        "window_chunks": window // base.block_size,
        "sink_chunks": 1,
        **overrides,
    }
    return cls(**fields)


def test_duplex_window_layout_captures_the_dense_full_attention_rows(kv, source, monkeypatch):
    """H100 Stage0 uses MiniCPMO45DuplexWindowSpec: a sizing-only window over a dense table."""
    k = kv
    exact = k.api.stage_ar_kv_restore(capture_bytes(k), binding=k.c.binding)
    cls = _window_spec_class(k, source, monkeypatch)
    _replace_group(k, _window(k, cls))
    windowed = k.api.stage_ar_kv_restore(capture_bytes(k), binding=k.c.binding)
    assert windowed.header.attention == "duplex_window" and windowed.header.window_tokens == 16
    assert exact.header.attention == "full_attention" and exact.header.window_tokens is None
    assert windowed.header.computed_tokens == exact.header.computed_tokens == 7
    for name in k.names:
        assert torch.equal(
            logical(windowed.layer_pages[name], 7), logical(exact.layer_pages[name], 7)
        )


@pytest.mark.parametrize(
    ("change", "reason"),
    [
        ({"window": 4}, "kv_codec_window_mask_active"),
        ({"reset_at_boundary": True}, "kv_codec_window_geometry"),
        ({"chunk_size": 8, "window_chunks": 2}, "kv_codec_window_geometry"),
    ],
)
def test_duplex_window_refuses_masked_or_unsupported_geometry(
    kv, source, monkeypatch, change, reason
):
    k = kv
    cls = _window_spec_class(k, source, monkeypatch)
    _replace_group(k, _window(k, cls, **change))
    with pytest.raises(Exception, match=reason):
        capture_bytes(k)


def test_duplex_window_refuses_an_unapplied_worker_reanchor(kv, source, monkeypatch):
    k = kv
    cls = _window_spec_class(k, source, monkeypatch)
    _replace_group(k, _window(k, cls))
    k.c.worker.model_runner.model_intermediate_buffer = {
        "duplex-s.bmF0aXZlLXRlc3Qtc2Vzc2lvbg.e.1.r.stage0": {
            "duplex": {"stage0_reanchor": {"delta": 16}}
        }
    }
    with pytest.raises(Exception, match="kv_codec_pending_window_reanchor"):
        capture_bytes(k)


def test_non_identical_or_flagged_groups_refuse_with_bounded_class_names(kv):
    k = kv
    base = k.group.kv_cache_spec
    other = k.interface.FullAttentionSpec(
        block_size=base.block_size,
        num_kv_heads=base.num_kv_heads + 1,
        head_size=base.head_size,
        dtype=base.dtype,
    )
    mixed = k.interface.UniformTypeKVCacheSpecs(
        block_size=base.block_size, kv_cache_specs={k.names[0]: base, k.names[1]: other}
    )
    _replace_group(k, mixed)
    with pytest.raises(Exception, match="kv_codec_group:") as raised:
        capture_bytes(k)
    report = json.loads(str(raised.value).split("kv_codec_group:", 1)[1])
    assert report == {
        "spec": "UniformTypeKVCacheSpecs",
        "host_resident": False,
        "eagle": False,
        "inner": ["FullAttentionSpec"],
        "inner_equal": False,
        "inner_layers_match": True,
    }
    _replace_group(k, base, host_resident=True)
    with pytest.raises(Exception, match=r'kv_codec_group:.*"host_resident":true'):
        capture_bytes(k)
