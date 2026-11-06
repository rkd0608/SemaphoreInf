"""Actual private generation/HiFT/CFM lifecycle with CPU tensors and CUDA collaborators."""

import gc
import importlib.util
import logging
import sys
import time
import weakref
from contextlib import contextmanager, nullcontext
from types import SimpleNamespace
from unittest.mock import Mock

import pytest
import torch

from infra.engine.tests.test_private_codec_graph_retirement import Graph, Stream
from infra.engine.tests.test_quiesce import source_methods
from infra.engine.tests.test_state_inventory import MODEL, ast_module
from infra.engine.tests.test_vocoder_prompt_retirement import model as model
from infra.engine.tests.test_vocoder_prompt_retirement import native as native
from infra.engine.tests.test_vocoder_prompt_retirement import worker as worker


class CapturedGraph(Graph):
    def __init__(self):
        super().__init__()
        self.before_replay = lambda: None

    def replay(self):
        self.before_replay()


@pytest.fixture
def lifetime(source, monkeypatch):
    name = "vllm_omni.model_executor.models.minicpmo_4_5.private_graph_lifetime"
    spec = importlib.util.spec_from_file_location(
        name, source / (MODEL + "private_graph_lifetime.py")
    )
    module = importlib.util.module_from_spec(spec)
    monkeypatch.setitem(sys.modules, name, module)
    spec.loader.exec_module(module)
    current, captures, pools = Stream(), [], []

    @contextmanager
    def capture(graph, **kwargs):
        captures.append((graph, kwargs))
        yield

    def pool():
        result = (1, len(pools) + 1)
        pools.append(result)
        return result

    api = SimpleNamespace(
        graph=capture,
        graph_pool_handle=pool,
        current_stream=lambda *a: current,
        is_current_stream_capturing=lambda: False,
        Stream=lambda *a, **kw: Stream(),
        stream=lambda value: nullcontext(),
    )
    module.torch = SimpleNamespace(cuda=api)
    module.CUDAGraph = CapturedGraph
    new_stream = Mock(side_effect=lambda device: Stream())
    monkeypatch.setitem(
        sys.modules,
        "vllm_omni.model_executor.models.minicpmo_4_5.flow_encoder_graph",
        SimpleNamespace(_new_capture_stream=new_stream),
    )
    return SimpleNamespace(
        module=module,
        api=api,
        captures=captures,
        pools=pools,
        new_stream=new_stream,
        current=current,
    )


@pytest.fixture
def wrappers(source, lifetime, monkeypatch):
    sync = Mock()

    class Torch:
        accelerator = SimpleNamespace(synchronize=sync)

        def __getattr__(self, key):
            return getattr(torch, key)

        def zeros(self, *args, **kwargs):
            kwargs["device"] = "cpu"
            return torch.zeros(*args, **kwargs)

    path = MODEL + "cuda_graph_wrapper.py"
    module = ast_module(
        source,
        path,
        {"_check_graph_failure", "_retire_private_tables", "codec_frame_range"},
        "auxiliary_graph_helpers",
        monkeypatch,
        scope={
            "PrivateGraphLifetime": lifetime.module.PrivateGraphLifetime,
            "auxiliary_retirement_report": lifetime.module.auxiliary_retirement_report,
        },
    )
    scope = {
        **vars(module),
        "torch": Torch(),
        "time": time,
        "_graph_api": lambda device: lifetime.api,
        "_new_graph": lambda device: CapturedGraph(),
        "_graph_execution_context": lambda device: nullcontext(),
        "_raise_npu_capture_failure": Mock(),
        "logger": logging.getLogger(__name__),
        "current_platform": SimpleNamespace(get_global_graph_pool=lambda: "global"),
        "_memory_snapshot": lambda device: None,
        "_format_memory_delta": lambda *a: "",
    }
    htype = source_methods(
        source,
        path,
        "HiFTGraphWrapper",
        {
            "__init__",
            "_chunk_mel_frames",
            "derive_capture_bucket_size",
            "derive_exact_shapes",
            "_capture",
            "_capture_impl",
            "retire_idle_graphs",
            "replay",
            "_replay_key",
        },
        scope,
    )
    ctype = source_methods(
        source,
        path,
        "CFMGraphWrapper",
        {
            "__init__",
            "_capture",
            "_capture_impl",
            "_call_graph_fn",
            "retire_idle_graphs",
            "_flush",
            "_disable",
            "stats_snapshot",
            "_record_peak",
            "replay",
            "_eager",
        },
        {**scope, "_memory_peak": lambda device: None},
    )

    class HiFT(torch.nn.Linear):
        def inference(self, mel, source):
            return mel.sum(dim=1), source.clone()

        def _inference_pre_istft(self, mel, source):
            return mel.clone(), mel.clone(), source.clone()

        def _finalize_decode(self, magnitude, phase):
            return magnitude.sum(dim=1)

    class Estimator(torch.nn.Linear):
        def blocks_forward_chunk(self, *args):
            return args[0].clone()

    hift = HiFT(2, 2)
    hift.conv_pre = SimpleNamespace(in_channels=2)
    token2wav = SimpleNamespace(
        hift=hift,
        mel_cache_len=2,
        source_cache_len=4,
        flow=SimpleNamespace(token_mel_ratio=2, encoder=None),
    )
    h = htype(token2wav, {"codec_chunk_frames": 4, "codec_left_context_frames": 1}, [1])
    estimator = Estimator(2, 2)
    c = ctype(estimator.blocks_forward_chunk)
    # Constructors are real selected CPU constructors. CUDA metadata/APIs are
    # isolated after construction; all allocations and kernels below stay CPU.
    for value in (h, c):
        value.device = torch.device("cuda:0")
        value._private_lifetime = lifetime.module.PrivateGraphLifetime(value.device)
    c._record_peak = Mock()
    return SimpleNamespace(hift=h, cfm=c, htype=htype, ctype=ctype, helpers=module, sync=sync)


def capture_both(wrappers):
    h, c = wrappers.hift, wrappers.cfm
    h._capture(1, 4, 0)
    inputs = (*(torch.ones(1, 2, 4) for _ in range(6)), None)
    c._cache[("test",)] = c._capture(("test",), inputs)


def retire(owner, wrappers, idle=None):
    return owner.retire_idle_graphs(synchronize=wrappers.sync, require_idle=idle or Mock())


def test_actual_capture_tracks_private_generation_and_retires_all_static_tables(lifetime, wrappers):
    capture_both(wrappers)
    h, c = wrappers.hift, wrappers.cfm
    assert lifetime.captures[0][1]["pool"] != lifetime.captures[1][1]["pool"]
    assert lifetime.captures[0][1]["stream"] is not lifetime.captures[1][1]["stream"]
    href = weakref.ref(next(iter(h.static_speech_inputs.values())))
    cref = weakref.ref(next(iter(c._cache.values()))[0][0])
    graphs = [next(iter(h.graph.values())), next(iter(c._cache.values()))[2]]
    for graph, owner in zip(graphs, (h, c), strict=True):
        graph.before_reset = lambda value=owner: (
            (value.graph if value is h else value._cache) or pytest.fail("cleared before reset")
        )
    for owner, component in ((h, "hift"), (c, "cfm_step")):
        report = retire(owner, wrappers)
        lifetime.module.require_auxiliary_retirement_report(report, component)
        assert report["retired_graphs"] == 1 and not report["allocator_release_verified"]
    gc.collect()
    assert href() is None and cref() is None
    assert all(graph.resets == 1 for graph in graphs)
    assert not h.graph and not c._cache and not h.static_phase_outputs


def test_uncommitted_capture_cannot_be_mistaken_for_empty_cache(lifetime, wrappers):
    c = wrappers.cfm
    inputs = (*(torch.ones(1) for _ in range(6)), None)
    entry = c._capture(("not installed",), inputs)
    with pytest.raises(RuntimeError, match="ownership_incomplete"):
        retire(c, wrappers)
    assert entry[2].resets == 0 and c._private_lifetime._graphs


@pytest.mark.parametrize(
    "fault",
    [
        "static_missing",
        "static_wrong",
        "cache_replace",
        "value_replace",
        "busy",
        "reset",
        "sync",
        "orphan",
    ],
)
def test_hift_refuses_uncertain_or_incomplete_owners(wrappers, fault):
    h = wrappers.hift
    h._capture(1, 4, 0)
    graph = next(iter(h.graph.values()))
    idle = Mock()
    if fault == "static_missing":
        h.static_phase_outputs.clear()
    elif fault == "static_wrong":
        h.static_phase_outputs = []
    elif fault == "cache_replace":
        wrappers.sync.side_effect = lambda: setattr(h, "static_phase_outputs", {})
    elif fault == "value_replace":
        wrappers.sync.side_effect = lambda: h.static_phase_outputs.update(
            {(1, 4, 0): torch.ones(1)}
        )
    elif fault == "busy":
        idle.side_effect = RuntimeError("busy")
    elif fault == "reset":
        graph.before_reset = lambda: (_ for _ in ()).throw(RuntimeError("reset"))
    elif fault == "sync":
        wrappers.sync.side_effect = RuntimeError("sync")
    else:
        h._private_lifetime._graphs[0] = CapturedGraph()
    with pytest.raises((RuntimeError, NotImplementedError)):
        retire(h, wrappers, idle)
    assert h.graph
    if fault in ("reset", "sync"):
        assert h._private_lifetime._failed
        with pytest.raises(RuntimeError, match="unavailable"):
            h.replay(torch.ones(1, 2, 4), torch.ones(1, 1, 0))


def test_cfm_hot_flush_uses_its_private_generation_without_touching_hift(wrappers):
    capture_both(wrappers)
    hgraph = next(iter(wrappers.hift.graph.values()))
    wrappers.cfm._flush()
    assert not wrappers.cfm._cache and hgraph.resets == 0 and wrappers.hift.graph
    assert not wrappers.cfm._private_lifetime._graphs


@pytest.mark.parametrize("where", ["capture", "prime"])
def test_hift_capture_or_priming_failure_blocks_future_capture_and_replay(
    wrappers, lifetime, where
):
    if where == "capture":

        @contextmanager
        def failed(*args, **kwargs):
            raise RuntimeError("capture")
            yield

        lifetime.api.graph = failed
    else:

        def bad_graph(device):
            graph = CapturedGraph()
            graph.before_replay = lambda: (_ for _ in ()).throw(RuntimeError("prime"))
            return graph

        wrappers.hift._capture_impl.__func__.__globals__["_new_graph"] = bad_graph
    with pytest.raises(RuntimeError):
        wrappers.hift._capture(1, 4, 0)
    assert wrappers.hift._private_lifetime._failed
    with pytest.raises(RuntimeError, match="unavailable"):
        wrappers.hift._capture(1, 4, 0)


def test_cfm_capture_failure_has_no_private_eager_fallback(wrappers, lifetime):
    @contextmanager
    def failed(*args, **kwargs):
        raise RuntimeError("capture")
        yield

    lifetime.api.graph = failed
    wrappers.cfm._disable = Mock()
    inputs = (*(torch.ones(1) for _ in range(6)), None)
    with pytest.raises(RuntimeError):
        wrappers.cfm._capture(("key",), inputs)
    wrappers.cfm._disable.assert_not_called()
    assert wrappers.cfm._private_lifetime._failed


def test_generation_keeps_captured_graph_before_stream_creation_failure(lifetime):
    owner = lifetime.module.PrivateGraphLifetime(torch.device("cuda:0"))
    lifetime.new_stream.side_effect = KeyboardInterrupt("creation interrupted")
    graph = CapturedGraph()
    with pytest.raises(KeyboardInterrupt):
        with owner.capture(graph):
            pass
    assert owner._graphs == {id(graph): graph} and owner._failed
    with pytest.raises(RuntimeError):
        owner.retire((graph,), synchronize=Mock(), require_idle=Mock(), clear_owners=Mock())


def test_active_capture_and_retirement_exclude_each_other(lifetime):
    owner = lifetime.module.PrivateGraphLifetime(torch.device("cuda:0"))
    graph = CapturedGraph()
    with owner.capture(graph):
        with pytest.raises(RuntimeError):
            owner.retire((graph,), synchronize=Mock(), require_idle=Mock(), clear_owners=Mock())
    attempts = []

    def synchronized():
        with pytest.raises(RuntimeError):
            with owner.capture(CapturedGraph()):
                pass
        attempts.append(True)

    assert (
        owner.retire((graph,), synchronize=synchronized, require_idle=Mock(), clear_owners=Mock())
        == 1
    )
    assert attempts


@pytest.fixture
def attached(wrappers, model):
    model.backend.hift_graph_wrapper = wrappers.hift
    model.backend._cfm_graph_wrapper = wrappers.cfm
    scope = model.retire_idle_auxiliary_graphs.__func__.__globals__
    scope.update(
        HiFTGraphWrapper=wrappers.htype,
        CFMGraphWrapper=wrappers.ctype,
        __name__="vllm_omni.model_executor.models.minicpmo_4_5.minicpmo_4_5_code2wav",
        __package__="vllm_omni.model_executor.models.minicpmo_4_5",
    )
    return model


def test_native_worker_model_reaches_both_actual_graph_owners(
    native, worker, attached, wrappers, lifetime
):
    capture_both(wrappers)
    native.model_executor.collective_rpc.side_effect = lambda *a, **kw: [
        worker.retire_idle_vocoder_prompts(**kw.get("kwargs", {}))
    ]
    report = native.omni_retire_idle_vocoder_prompts(["retired"], retire_auxiliary_graphs=True)
    lifetime.module.require_auxiliary_codec_report(report["auxiliary_codec_graphs"])
    assert not report["admission_eligible"]
    assert not wrappers.hift.graph and not wrappers.cfm._cache
    native.model_executor.collective_rpc.assert_called_once_with(
        "retire_idle_vocoder_prompts", timeout=4, kwargs={"retire_auxiliary_graphs": True}
    )


@pytest.mark.parametrize(
    "fault",
    ["missing", "extra", "scope", "encoder", "allocator", "component", "count", "nested_overclaim"],
)
def test_native_refuses_bad_or_overclaiming_nested_ack(native, worker, attached, lifetime, fault):
    def result(*args, **kwargs):
        report = worker.retire_idle_vocoder_prompts(retire_auxiliary_graphs=True)
        nested = report["auxiliary_codec_graphs"]
        if fault == "missing":
            del report["auxiliary_codec_graphs"]
        elif fault == "extra":
            nested["extra"] = True
        elif fault == "scope":
            nested["scope"] = "all_codec"
        elif fault == "encoder":
            nested["encoder_owners_verified"] = True
        elif fault == "allocator":
            nested["allocator_release_verified"] = True
        elif fault == "component":
            nested["hift"]["component"] = "cfm_step"
        elif fault == "count":
            nested["hift"]["retired_graphs"] = True
        else:
            nested["cfm_step"]["worker_transfer_absence_verified"] = True
        return [report]

    native.model_executor.collective_rpc.side_effect = result
    with pytest.raises(RuntimeError, match="private_auxiliary"):
        native.omni_retire_idle_vocoder_prompts(["retired"], retire_auxiliary_graphs=True)


def test_default_capture_does_not_create_private_stream_or_registry(wrappers, lifetime):
    wrappers.hift._private_lifetime = None
    wrappers.cfm._private_lifetime = None
    capture_both(wrappers)
    assert all(kwargs == {"pool": "global"} for _, kwargs in lifetime.captures)
    lifetime.new_stream.assert_not_called()


@pytest.mark.parametrize("fault", ["clear", "reset", "synchronize", "late_idle"])
def test_generation_keeps_graphs_when_retirement_outcome_is_uncertain(lifetime, fault):
    owner = lifetime.module.PrivateGraphLifetime(torch.device("cuda:0"))
    graph = CapturedGraph()
    with owner.capture(graph):
        pass
    synchronize, idle, clear = Mock(), Mock(), Mock()
    if fault == "clear":
        clear.side_effect = RuntimeError("clear")
    elif fault == "reset":
        graph.before_reset = lambda: (_ for _ in ()).throw(RuntimeError("reset"))
    elif fault == "synchronize":
        synchronize.side_effect = RuntimeError("synchronize")
    else:
        graph.before_reset = lambda: setattr(idle, "side_effect", RuntimeError("late idle"))
    with pytest.raises(RuntimeError):
        owner.retire((graph,), synchronize=synchronize, require_idle=idle, clear_owners=clear)
    assert owner._failed and id(graph) in owner._graphs and not owner._retiring
    with pytest.raises(RuntimeError):
        owner.require_ready()


def test_busy_precondition_preserves_generation_without_poisoning_it(lifetime):
    owner = lifetime.module.PrivateGraphLifetime(torch.device("cuda:0"))
    graph = CapturedGraph()
    with owner.capture(graph):
        pass
    sync = Mock()
    with pytest.raises(RuntimeError, match="busy"):
        owner.retire(
            (graph,),
            synchronize=sync,
            require_idle=Mock(side_effect=RuntimeError("busy")),
            clear_owners=Mock(),
        )
    sync.assert_not_called()
    assert not owner._failed and graph.resets == 0
    assert owner.retire((graph,), synchronize=Mock(), require_idle=Mock(), clear_owners=Mock()) == 1


def test_generation_bound_refuses_capture_without_losing_existing_ownership(lifetime):
    owner = lifetime.module.PrivateGraphLifetime(torch.device("cuda:0"))
    graphs = tuple(CapturedGraph() for _ in range(256))
    for graph in graphs:
        with owner.capture(graph):
            pass
    with pytest.raises(RuntimeError, match="limit"):
        with owner.capture(CapturedGraph()):
            pass
    assert len(owner._graphs) == 256 and not owner._failed
    assert owner.retire(graphs, synchronize=Mock(), require_idle=Mock(), clear_owners=Mock()) == 256


def test_warmup_and_capture_use_the_same_owned_stream(lifetime, wrappers):
    streams = []

    @contextmanager
    def entered(stream):
        streams.append(stream)
        yield

    lifetime.api.stream = entered
    capture_both(wrappers)
    captured = [kwargs["stream"] for _, kwargs in lifetime.captures]
    assert all(stream in streams for stream in captured)
    assert lifetime.new_stream.call_count == 2


@pytest.mark.parametrize("target", ["native", "worker"])
def test_nonboolean_auxiliary_control_refuses_before_rpc(native, worker, target):
    with pytest.raises(ValueError):
        if target == "native":
            native.omni_retire_idle_vocoder_prompts(["retired"], retire_auxiliary_graphs=1)
        else:
            worker.retire_idle_vocoder_prompts(retire_auxiliary_graphs=1)
    native.model_executor.collective_rpc.assert_not_called()


def test_failed_warmup_cannot_qualify_an_empty_graph_cache(wrappers):
    wrappers.hift.graph_fn = Mock(side_effect=RuntimeError("warmup failed"))
    with pytest.raises(RuntimeError, match="warmup failed"):
        wrappers.hift._capture(1, 4, 0)
    assert not wrappers.hift.graph and not wrappers.hift._private_lifetime._graphs
    assert wrappers.hift._private_lifetime._failed
    with pytest.raises(RuntimeError, match="unavailable"):
        retire(wrappers.hift, wrappers)


def test_both_private_owner_types_are_required_before_pair_retirement(attached, wrappers):
    capture_both(wrappers)
    graph = next(iter(wrappers.hift.graph.values()))
    wrappers.cfm._private_lifetime = object()
    with pytest.raises(NotImplementedError, match="owners_unavailable"):
        attached.retire_idle_auxiliary_graphs(synchronize=Mock(), require_idle=Mock())
    assert graph.resets == 0 and wrappers.hift.graph
