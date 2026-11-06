"""Actual encoder capture/retirement with CPU tensors and isolated CUDA APIs."""

import gc
import importlib.util
import logging
import math
import sys
import threading
import weakref
from collections import Counter, OrderedDict
from contextlib import contextmanager, nullcontext
from types import SimpleNamespace
from unittest.mock import Mock

import pytest
import torch

from infra.engine.tests.test_private_codec_graph_retirement import Graph, Stream
from infra.engine.tests.test_state_inventory import MODEL, ast_module
from infra.engine.tests.test_vocoder_prompt_retirement import model as model
from infra.engine.tests.test_vocoder_prompt_retirement import native as native
from infra.engine.tests.test_vocoder_prompt_retirement import worker as worker


class EncoderGraph(Graph):
    def replay(self):
        pass


class EncoderStream(Stream):
    def synchronize(self):
        pass


@pytest.fixture
def engine(source, monkeypatch):
    name = "vllm_omni.model_executor.models.minicpmo_4_5.encoder_graph_lifetime"
    spec = importlib.util.spec_from_file_location(
        name, source / (MODEL + "encoder_graph_lifetime.py")
    )
    lifetime = importlib.util.module_from_spec(spec)
    monkeypatch.setitem(sys.modules, name, lifetime)
    spec.loader.exec_module(lifetime)
    current, captures, pools = EncoderStream(), [], []

    @contextmanager
    def capture(graph, **kwargs):
        captures.append((graph, kwargs))
        yield

    def pool():
        result = (1, len(pools) + 1)
        pools.append(result)
        return result

    api = SimpleNamespace(
        CUDAGraph=EncoderGraph,
        current_stream=lambda *a: current,
        is_current_stream_capturing=lambda: False,
        graph_pool_handle=pool,
        graph=capture,
        stream=lambda stream: nullcontext(),
        synchronize=Mock(),
    )

    class Torch:
        cuda = api
        version = SimpleNamespace(hip=None)

        def __getattr__(self, key):
            return getattr(torch, key)

        def zeros(self, *args, **kwargs):
            kwargs["device"] = "cpu"
            return torch.zeros(*args, **kwargs)

        def autocast(self, *a, **kw):
            return nullcontext()

    # Actual tensor kernels stay CPU. Device metadata, capture/reset and streams
    # are collaborators; this is not CUDA runtime evidence.
    lifetime.torch = Torch()
    npu = ast_module(
        source,
        MODEL + "encoder_graph.py",
        {"NPUEncoderGraphRunners"},
        "vllm_omni.model_executor.models.minicpmo_4_5.encoder_graph",
        monkeypatch,
    )
    module = ast_module(
        source,
        MODEL + "flow_encoder_graph.py",
        {"FlowEncoderGraphs", "reachable_conformer_cache_frames", "_precision_state"},
        "vllm_omni.model_executor.models.minicpmo_4_5.flow_encoder_graph",
        monkeypatch,
        scope={
            "torch": Torch(),
            "math": math,
            "Counter": Counter,
            "OrderedDict": OrderedDict,
            "EncoderGraphLifetime": lifetime.EncoderGraphLifetime,
            "encoder_operation": lifetime.encoder_operation,
            "NPUEncoderGraphRunners": npu.NPUEncoderGraphRunners,
            "logger": logging.getLogger(__name__),
            "_new_capture_stream": lambda device: EncoderStream(),
            "_graph_api": lambda device: api,
            "_graph_execution_context": lambda device: nullcontext(),
        },
    )

    def body(tokens, *, cnn_cache, att_cache, last_chunk=False):
        return (
            tokens.float().unsqueeze(-1),
            cnn_cache.clone(),
            torch.cat((att_cache, att_cache), dim=3),
        )

    def new(private=True):
        owner = module.FlowEncoderGraphs(
            body, chunk_forward=body, private_graph_lifetime=private, upsample=1
        )
        if private:
            owner._encoder_lifetime.require_cuda = Mock()
        return owner

    return SimpleNamespace(module=module, lifetime=lifetime, api=api, new=new, captures=captures)


def shared(owner):
    return owner.capture(
        [(1, 2, 2)],
        cnn_shape=(1, 2),
        att_layout=(1, 1, 2),
        hidden_dim=1,
        dtype=torch.float32,
        device=torch.device("cpu"),
    )


def exact(owner):
    inputs = (torch.ones(1, 2), torch.ones(1, 1, 2), torch.ones(1, 1, 1, 2, 2))
    return owner._install_capture(("exact",), inputs, False, False, torch.float32, (torch.ones(2),))


def retire(owner, idle=None, sync=None):
    return owner.retire_idle_graphs(synchronize=sync or Mock(), require_idle=idle or Mock())


def test_all_three_graph_groups_reset_before_static_buffers_drop(engine):
    owner = engine.new()
    assert shared(owner) == 1
    exact(owner)
    graphs = tuple(owner._encoder_lifetime._graphs.values())
    assert len(graphs) == 3 and len(engine.captures) == 3
    shared_ref = weakref.ref(owner._storage["att"])
    exact_ref = weakref.ref(next(iter(owner.exact_graphs.values()))[1][0])
    sentinel_ref = weakref.ref(owner._slots[0][3])
    for graph in graphs:
        graph.before_reset = lambda: (
            (owner.graphs and owner.exact_graphs and owner._slots) or pytest.fail("early clear")
        )
    report = retire(owner)
    engine.lifetime.require_encoder_retirement_report(report)
    assert (
        report["retired_shared_graphs"]
        == report["retired_exact_graphs"]
        == report["retired_sentinel_graphs"]
        == 1
    )
    assert all(graph.resets == 1 for graph in graphs)
    gc.collect()
    assert shared_ref() is exact_ref() is sentinel_ref() is None
    assert not owner.graphs and not owner.exact_graphs and not owner._slots
    assert owner._encoder_lifetime._retired and len(owner._encoder_lifetime._streams) == 2


@pytest.mark.parametrize(
    "method",
    [
        "capture",
        "capture_now",
        "run",
        "__call__",
        "_record",
        "_capture",
        "_ensure_pool",
        "_install_capture",
    ],
)
def test_terminal_owner_refuses_all_execution_before_arguments_or_eager_fallback(engine, method):
    owner = engine.new()
    retire(owner)
    with pytest.raises(RuntimeError, match="rebuild_stage"):
        getattr(owner, method)()


def test_legacy_default_capture_preserved_and_retirement_refuses(engine):
    owner = engine.new(False)
    assert shared(owner) == 1
    exact(owner)
    with pytest.raises(NotImplementedError):
        retire(owner)
    assert owner.graphs and owner.exact_graphs


@pytest.mark.parametrize("group", ["shared", "sentinel", "exact"])
def test_capture_failure_keeps_partial_graph_registry_and_blocks_reuse(engine, group):
    owner = engine.new()
    original = engine.api.graph
    entered = 0

    @contextmanager
    def fail(graph, **kwargs):
        nonlocal entered
        entered += 1
        if group != "exact" or entered == 2:
            assert id(graph) in owner._encoder_lifetime._graphs
            raise RuntimeError("capture failed")
        with original(graph, **kwargs):
            yield

    engine.api.graph = fail
    with pytest.raises(RuntimeError, match="capture failed"):
        shared(owner) if group == "shared" else exact(owner)
    assert owner._encoder_lifetime._graphs and owner._encoder_lifetime._failed
    if group == "shared":
        assert owner._storage
    with pytest.raises(RuntimeError, match="rebuild_stage"):
        retire(owner)


@pytest.mark.parametrize(
    "fault",
    [
        "orphan",
        "slot_missing",
        "sentinel_alias",
        "stream_alias",
        "static_missing",
        "storage_unknown",
        "npu",
        "failed",
    ],
)
def test_incomplete_or_unknown_owner_refuses_before_reset(engine, fault):
    owner = engine.new()
    shared(owner)
    exact(owner)
    graphs = tuple(owner._encoder_lifetime._graphs.values())
    if fault == "orphan":
        owner.exact_graphs.clear()
        owner._slots.clear()
    elif fault == "slot_missing":
        owner._slots.clear()
    elif fault == "sentinel_alias":
        slot = owner._slots[0]
        owner._slots[0] = (*slot[:2], next(iter(owner.graphs.values()))[0], *slot[3:])
    elif fault == "stream_alias":
        owner._capture_stream = owner._slots[0][5]
    elif fault == "static_missing":
        next(iter(owner.graphs.values()))[1].pop("att")
    elif fault == "storage_unknown":
        owner._storage["att"] = object()
    elif fault == "npu":
        owner._npu_runners.runners["npu"] = object()
    else:
        owner._failed = True
    with pytest.raises(RuntimeError):
        retire(owner)
    assert all(graph.resets == 0 for graph in graphs)


@pytest.mark.parametrize("fault", ["sync", "reset", "late_busy", "owner_changed"])
def test_uncertain_retirement_blocks_retry_and_keeps_registry(engine, fault):
    owner = engine.new()
    shared(owner)
    graphs = tuple(owner._encoder_lifetime._graphs.values())
    sync, idle = Mock(), Mock()
    if fault == "sync":
        sync.side_effect = RuntimeError("sync failed")
    elif fault == "reset":
        graphs[0].before_reset = Mock(side_effect=RuntimeError("reset failed"))
    elif fault == "late_busy":
        idle.side_effect = [None, None, RuntimeError("late output")]
    else:
        sync.side_effect = lambda: owner._storage.update(unexpected=torch.ones(1))
    with pytest.raises(RuntimeError):
        retire(owner, idle, sync)
    assert owner.graphs and owner._encoder_lifetime._graphs and owner._encoder_lifetime._failed
    with pytest.raises(RuntimeError, match="rebuild_stage"):
        retire(owner)


def test_busy_precondition_can_settle_before_explicit_retry(engine):
    owner = engine.new()
    shared(owner)
    with pytest.raises(RuntimeError, match="busy"):
        retire(owner, Mock(side_effect=RuntimeError("busy")))
    assert not owner._encoder_lifetime._failed
    retire(owner)


def test_failed_warmup_with_no_graphs_cannot_claim_empty_retirement(engine):
    owner = engine.new()
    owner.encode_fn = Mock(side_effect=RuntimeError("warmup failed"))
    with pytest.raises(RuntimeError, match="warmup failed"):
        shared(owner)
    assert not owner.graphs and not owner._encoder_lifetime._graphs
    assert owner._encoder_lifetime._failed
    with pytest.raises(RuntimeError, match="rebuild_stage"):
        retire(owner)


def test_legacy_shared_capture_failure_cannot_retry_after_failure_latch(engine):
    owner = engine.new(False)
    owner._record = Mock(side_effect=RuntimeError("capture failed"))
    with pytest.raises(RuntimeError, match="capture failed"):
        shared(owner)
    assert owner._failed and not owner.graphs
    with pytest.raises(RuntimeError, match="restart the stage"):
        shared(owner)
    owner._record.assert_called_once()


def test_active_capture_or_retirement_excludes_other_operations(engine):
    owner = engine.new()
    lifetime = owner._encoder_lifetime
    errors = []

    def other_thread():
        try:
            with lifetime.operation():
                pytest.fail("concurrent operation entered")
        except RuntimeError as error:
            errors.append(str(error))

    with lifetime.operation():
        thread = threading.Thread(target=other_thread)
        thread.start()
        thread.join(2)
        assert not thread.is_alive() and errors == ["encoder_graph_operation_busy"]
        with pytest.raises(RuntimeError):
            retire(owner)
    assert not lifetime._failed


def test_active_cuda_capture_refuses_retirement_before_synchronization(engine):
    owner = engine.new()
    shared(owner)
    engine.api.is_current_stream_capturing = lambda: True
    sync = Mock()
    with pytest.raises(RuntimeError, match="during_capture"):
        retire(owner, sync=sync)
    sync.assert_not_called()
    assert not owner._encoder_lifetime._failed


@pytest.mark.parametrize("device,hip", [("cpu", None), ("npu", None), ("cuda", "rocm")])
def test_actual_private_device_guard_rejects_unsupported_platforms(engine, device, hip):
    owner = engine.lifetime.EncoderGraphLifetime()
    engine.lifetime.torch.version.hip = hip
    with pytest.raises(NotImplementedError):
        owner.require_cuda(SimpleNamespace(type=device))


@pytest.fixture
def attached(engine, model):
    model.backend._encoder_graphs = engine.new()
    model.backend._chunk_encoder_graph = model.backend._encoder_graphs
    scope = model.retire_idle_encoder_graphs.__func__.__globals__
    scope.update(
        __name__="vllm_omni.model_executor.models.minicpmo_4_5.minicpmo_4_5_code2wav",
        __package__="vllm_omni.model_executor.models.minicpmo_4_5",
    )
    return model


def test_actual_native_worker_model_deduplicates_encoder_aliases(native, worker, attached, engine):
    owner = attached.backend._encoder_graphs
    shared(owner)
    exact(owner)
    native.model_executor.collective_rpc.side_effect = lambda *a, **kw: [
        worker.retire_idle_vocoder_prompts(**kw.get("kwargs", {}))
    ]
    report = native.omni_retire_idle_vocoder_prompts(["retired"], retire_encoder_graphs=True)
    assert len(report["encoder_graphs"]) == 1 and owner._encoder_lifetime._retired
    assert report["admission_eligible"] is False


def test_unknown_second_encoder_refuses_before_any_reset(attached, engine):
    owner = attached.backend._encoder_graphs
    shared(owner)
    attached.backend._chunk_encoder_graph = engine.new(False)
    with pytest.raises(NotImplementedError, match="owners_unavailable"):
        attached.retire_idle_encoder_graphs(synchronize=Mock(), require_idle=Mock())
    assert all(graph.resets == 0 for graph in owner._encoder_lifetime._graphs.values())


def test_second_encoder_failure_returns_no_combined_receipt(native, worker, attached, engine):
    first = attached.backend._encoder_graphs
    second = attached.backend._chunk_encoder_graph = engine.new()
    shared(first)
    shared(second)
    graph = next(iter(second._encoder_lifetime._graphs.values()))
    graph.before_reset = Mock(side_effect=RuntimeError("second reset failed"))
    native.model_executor.collective_rpc.side_effect = lambda *a, **kw: [
        worker.retire_idle_vocoder_prompts(**kw.get("kwargs", {}))
    ]
    with pytest.raises(RuntimeError, match="second reset failed"):
        native.omni_retire_idle_vocoder_prompts(["retired"], retire_encoder_graphs=True)
    assert first._encoder_lifetime._retired
    assert second._encoder_lifetime._failed and second.graphs


@pytest.mark.parametrize("target", ["native", "worker"])
def test_nonboolean_control_refuses_before_rpc(native, worker, target):
    with pytest.raises(ValueError):
        if target == "native":
            native.omni_retire_idle_vocoder_prompts(["retired"], retire_encoder_graphs=1)
        else:
            worker.retire_idle_vocoder_prompts(retire_encoder_graphs=1)
    native.model_executor.collective_rpc.assert_not_called()


@pytest.mark.parametrize(
    "fault", ["scope", "missing", "overclaim", "bool_count", "sentinel_count", "empty", "extra"]
)
def test_native_refuses_malformed_or_overclaiming_reports(native, worker, attached, fault):
    def result(*a, **kw):
        report = worker.retire_idle_vocoder_prompts(retire_encoder_graphs=True)
        entry = report["encoder_graphs"][0]
        if fault == "scope":
            entry["scope"] = "whole_session"
        elif fault == "missing":
            del report["encoder_graphs"]
        elif fault == "overclaim":
            entry["allocator_release_verified"] = True
        elif fault == "bool_count":
            entry["retired_shared_graphs"] = False
        elif fault == "sentinel_count":
            entry["retired_sentinel_graphs"] = 1
        elif fault == "empty":
            report["encoder_graphs"] = []
        else:
            entry["extra"] = True
        return [report]

    native.model_executor.collective_rpc.side_effect = result
    with pytest.raises(RuntimeError, match="private_encoder"):
        native.omni_retire_idle_vocoder_prompts(["retired"], retire_encoder_graphs=True)
