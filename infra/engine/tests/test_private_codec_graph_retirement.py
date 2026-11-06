"""Selected graph-owner source with CPU tensors; CUDA/stream/reset APIs are collaborators."""

import gc
import logging
import sys
import time
import weakref
from contextlib import contextmanager, nullcontext
from types import SimpleNamespace
from unittest.mock import Mock

import pytest
import torch

from infra.engine.tests.test_quiesce import source_methods
from infra.engine.tests.test_state_inventory import MODEL, ast_module
from infra.engine.tests.test_vocoder_prompt_retirement import (
    model as model,
)
from infra.engine.tests.test_vocoder_prompt_retirement import (
    native as native,
)
from infra.engine.tests.test_vocoder_prompt_retirement import (
    worker as worker,
)

PATH = MODEL + "cuda_graph_wrapper.py"


class Graph:
    def __init__(self):
        self.resets = 0
        self.before_reset = lambda: None

    def reset(self):
        self.before_reset()
        self.resets += 1


class Stream:
    def __init__(self):
        self.waits = []

    def wait_stream(self, stream):
        self.waits.append(stream)


@pytest.fixture
def graphs(source, monkeypatch):
    sync = Mock()

    class Torch:
        accelerator = SimpleNamespace(synchronize=sync)

        def __getattr__(self, key):
            return getattr(torch, key)

    actual = ast_module(
        source,
        PATH,
        {
            "WholeEulerExecutionArena",
            "AttSlotPool",
            "ResidentAttCache",
            "_copy_frame_segments",
            "_euler_timeline",
            "_check_graph_failure",
            "require_graph_retirement_report",
        },
        "vllm_omni.model_executor.models.minicpmo_4_5.cuda_graph_wrapper",
        monkeypatch,
        scope={"weakref": weakref},
    )
    current = Stream()
    captures = []
    pools = []

    def pool():
        value = (1, len(pools) + 1)
        pools.append(value)
        return value

    @contextmanager
    def capture(graph, **kwargs):
        captures.append((graph, kwargs))
        yield

    api = SimpleNamespace(
        graph_pool_handle=pool,
        current_stream=lambda *a: current,
        graph=capture,
        is_current_stream_capturing=lambda: False,
        Stream=lambda *a, **kw: Stream(),
        stream=lambda value: nullcontext(),
    )
    new_stream = Mock(side_effect=lambda device: Stream())
    monkeypatch.setitem(
        sys.modules,
        "vllm_omni.model_executor.models.minicpmo_4_5.flow_encoder_graph",
        SimpleNamespace(_new_capture_stream=new_stream),
    )
    cls = source_methods(
        source,
        PATH,
        "WholeEulerCFMGraphWrapper",
        {
            "__init__",
            "stats_snapshot",
            "_capture_graph",
            "retire_idle_graphs",
            "_flush",
            "_retire",
            "precapture",
            "replay",
            "_record",
            "_record_peak",
        },
        {
            **vars(actual),
            "torch": Torch(),
            "contextmanager": contextmanager,
            "CUDAGraph": Graph,
            "_graph_api": lambda device: api,
            "current_platform": SimpleNamespace(get_global_graph_pool=lambda: "global"),
            "_memory_snapshot": lambda device: None,
            "_memory_peak": lambda device: None,
            "_format_memory_delta": lambda *a: "",
            "_new_graph": lambda device: Graph(),
            "_graph_execution_context": lambda device: nullcontext(),
            "time": time,
            "logger": logging.getLogger(__name__),
        },
    )
    actual.WholeEulerCFMGraphWrapper = cls
    block = SimpleNamespace(
        conv=SimpleNamespace(
            in_channels=2, out_channels=2, block=[None, SimpleNamespace(causal_padding=(1,))]
        ),
        attn=SimpleNamespace(num_heads=1, head_dim=1),
    )
    estimator = torch.nn.Linear(2, 2)
    estimator.blocks = [block]
    value = cls(estimator, n_timesteps=1, private_graph_lifetime=True)
    # Constructor/arena tensors are genuinely CPU. CUDA device/API metadata is
    # isolated for lifecycle logic; no CUDA context, capture or reset runs.
    value.device = torch.device("cuda:0")
    return SimpleNamespace(
        owner=value,
        module=actual,
        api=api,
        sync=sync,
        captures=captures,
        pools=pools,
        current=current,
        new_stream=new_stream,
    )


def seed(graphs):
    value = graphs.owner
    tensor = torch.ones(8)
    reference = weakref.ref(tensor)
    value.arena._buffers[("payload",)] = tensor
    value.arena._att = tensor
    value._slot_arena._buffers[("payload",)] = tensor
    value._slot_arena._modulation = tensor
    for slot_group in (False, True):
        graph = Graph()
        with value._capture_graph(graph, slot_group=slot_group):
            pass
        cache = value._slot_graphs if slot_group else value._cache
        cache[("slot" if slot_group else "arena",)] = (tensor, tensor, tensor, tensor, graph)
    return reference


def retire(graphs, *, idle=None):
    return graphs.owner.retire_idle_graphs(synchronize=graphs.sync, require_idle=idle or Mock())


def assert_scoped(graphs, report):
    graphs.module.require_graph_retirement_report(report)
    assert report["declared_graph_owners_retired"] and report["slot_pool_owner_retired"]
    assert not report["allocator_release_verified"] and not report["other_codec_owners_verified"]
    assert not report["worker_transfer_absence_verified"] and not report["admission_eligible"]


def test_private_arena_and_slot_captures_have_distinct_pools_and_streams(graphs):
    seed(graphs)
    first, second = [kwargs for _, kwargs in graphs.captures]
    assert first["pool"] != second["pool"] and first["stream"] is not second["stream"]
    assert all("stream" in kwargs and kwargs["pool"] != "global" for _, kwargs in graphs.captures)
    assert graphs.new_stream.call_count == 2
    for _, kwargs in graphs.captures:
        assert kwargs["stream"].waits == [graphs.current]
        assert kwargs["stream"] in graphs.current.waits


def test_legacy_capture_keeps_default_pool_and_private_capture_is_lazy(graphs):
    assert not graphs.pools and not graphs.captures
    graphs.owner.private_graph_lifetime = False
    with graphs.owner._capture_graph(Graph()):
        pass
    assert graphs.captures[0][1] == {"pool": "global"}
    graphs.new_stream.assert_not_called()


def test_retirement_resets_both_groups_before_releasing_static_storage(graphs):
    reference = seed(graphs)
    value = graphs.owner
    entries = tuple(value._cache.values()) + tuple(value._slot_graphs.values())
    objects = [entry[4] for entry in entries]
    del entries
    for graph in objects:

        def check():
            assert value._cache and value._slot_graphs
            assert value.arena._buffers and value._slot_arena._buffers and reference() is not None

        graph.before_reset = check
    report = retire(graphs)
    gc.collect()
    assert_scoped(graphs, report)
    assert report["retired_graphs"] == 2 and all(graph.resets == 1 for graph in objects)
    assert reference() is None
    assert not value._cache and not value._slot_graphs and not value.arena._buffers
    assert not value._slot_arena._buffers and value.slot_pool is None
    assert retire(graphs)["retired_graphs"] == 0
    # Reuse is a new pool generation; exclusive capture streams stay owned.
    with value._capture_graph(Graph()):
        pass
    assert len(graphs.pools) == 3 and graphs.new_stream.call_count == 2


def test_ordinary_arena_flush_preserves_slot_group_and_its_payload(graphs):
    reference = seed(graphs)
    slot = next(iter(graphs.owner._slot_graphs.values()))[4]
    graphs.owner._flush()
    assert not graphs.owner._cache and graphs.owner._slot_graphs and slot.resets == 0
    assert reference() is not None
    assert_scoped(graphs, retire(graphs))
    assert reference() is None


def test_real_resident_handle_blocks_until_its_finalizer_returns_slot(graphs):
    pool = graphs.module.AttSlotPool(graphs.owner.arena, slots=2, frames=4, suffix=1)
    graphs.owner.slot_pool = pool
    handle = pool.adopt(torch.ones((1, 1, 2, 1, 3, 2)))
    assert handle is not None and pool.free_slots == 1
    with pytest.raises(RuntimeError, match="slot_owner"):
        retire(graphs)
    del handle
    gc.collect()
    assert pool.free_slots == 2
    assert_scoped(graphs, retire(graphs))
    # External references can retain the shared allocation; never claim bytes freed.
    assert pool.storage.numel() > 0


@pytest.mark.parametrize(
    "fault",
    ["legacy", "npu", "capture", "missing_pool", "cache_type", "entry", "arena", "metadata"],
)
def test_unknown_capture_ownership_refuses_before_graph_reset(graphs, fault):
    seed(graphs)
    value = graphs.owner
    graph = next(iter(value._cache.values()))[4]
    if fault == "legacy":
        value.private_graph_lifetime = False
    elif fault == "npu":
        value.device = torch.device("cpu")
    elif fault == "capture":
        graphs.api.is_current_stream_capturing = lambda: True
    elif fault == "missing_pool":
        value._private_graph_pool = None
    elif fault == "cache_type":
        value._slot_graphs = []
    elif fault == "entry":
        value._slot_graphs[("bad",)] = (object(),)
    elif fault == "arena":
        value._slot_arena = object()
    else:
        value._unsupported = {}
    with pytest.raises((RuntimeError, NotImplementedError)):
        retire(graphs)
    assert graph.resets == 0


@pytest.mark.parametrize("fault", ["reset", "sync", "flush"])
def test_uncertain_teardown_poison_retains_owners_and_prevents_retry_or_replay(graphs, fault):
    reference = seed(graphs)
    value = graphs.owner
    graph = next(iter(value._cache.values()))[4]

    def fail(*args):
        raise RuntimeError("injected graph teardown failure")

    if fault == "reset":
        graph.before_reset = fail
    else:
        graphs.sync.side_effect = fail
    with pytest.raises(RuntimeError):
        value._flush() if fault == "flush" else retire(graphs)
    assert value._retirement_failed and value._cache and reference() is not None
    graph.before_reset = Mock()
    with pytest.raises(RuntimeError, match="uncertain"):
        retire(graphs)
    graph.before_reset.assert_not_called()
    with pytest.raises(RuntimeError, match="uncertain"):
        value.precapture(offsets=[], steady=0, channels=0, spk_dim=0)
    with pytest.raises(RuntimeError, match="uncertain"):
        value.replay(
            x=None, mu_cfg=None, cond_cfg=None, speakers_cfg=None, cnn_cache=None, att_cache=None
        )


@pytest.mark.parametrize(
    "fault", ["late_busy", "cache_replace", "entry_replace", "slot_replace", "stream_replace"]
)
def test_post_device_fence_rechecks_ownership_before_reset(graphs, fault):
    seed(graphs)
    value = graphs.owner
    graph = next(iter(value._cache.values()))[4]
    idle = Mock()

    def changed():
        if fault == "late_busy":
            idle.side_effect = RuntimeError("late output")
        elif fault == "cache_replace":
            value._cache = {}
        elif fault == "entry_replace":
            value._cache[("arena",)] = (None,) * 5
        elif fault == "slot_replace":
            value.slot_pool = object()
        else:
            value._private_capture_stream = object()

    graphs.sync.side_effect = changed
    with pytest.raises(RuntimeError):
        retire(graphs, idle=idle)
    assert graph.resets == 0


@pytest.mark.parametrize("bad", [[0, 0], [False, 1], [0], [0, 2]])
def test_malformed_free_slot_ledger_is_not_absence(graphs, bad):
    graphs.owner.slot_pool = graphs.module.AttSlotPool(
        graphs.owner.arena, slots=2, frames=4, suffix=1
    )
    graphs.owner.slot_pool._free = bad
    with pytest.raises(RuntimeError, match="slot_owner"):
        retire(graphs)


def test_native_worker_model_path_returns_only_component_retirement(graphs, native, worker, model):
    seed(graphs)
    model.backend._whole_euler_graph_wrapper = graphs.owner
    model.retire_idle_whole_euler_graphs.__func__.__globals__["WholeEulerCFMGraphWrapper"] = type(
        graphs.owner
    )
    native.model_executor.collective_rpc.side_effect = lambda *a, **kw: [
        worker.retire_idle_vocoder_prompts(**kw.get("kwargs", {}))
    ]
    report = native.omni_retire_idle_vocoder_prompts(["retired"], retire_whole_euler_graphs=True)
    assert_scoped(graphs, report["whole_euler_graphs"])
    native.model_executor.collective_rpc.assert_called_once_with(
        "retire_idle_vocoder_prompts", timeout=4, kwargs={"retire_whole_euler_graphs": True}
    )


@pytest.mark.parametrize("fault", ["missing", "scope", "count", "allocator", "admission", "extra"])
def test_native_rejects_bad_graph_ack(graphs, native, worker, model, fault):
    model.backend._whole_euler_graph_wrapper = graphs.owner
    model.retire_idle_whole_euler_graphs.__func__.__globals__["WholeEulerCFMGraphWrapper"] = type(
        graphs.owner
    )

    def result(*args, **kwargs):
        report = worker.retire_idle_vocoder_prompts(retire_whole_euler_graphs=True)
        nested = report["whole_euler_graphs"]
        if fault == "missing":
            del report["whole_euler_graphs"]
        elif fault == "scope":
            nested["scope"] = "all_codec"
        elif fault == "count":
            nested["retired_graphs"] = True
        elif fault == "allocator":
            nested["allocator_release_verified"] = True
        elif fault == "admission":
            nested["admission_eligible"] = True
        else:
            nested["extra"] = True
        return [report]

    native.model_executor.collective_rpc.side_effect = result
    with pytest.raises(RuntimeError, match="graph_retirement_report_invalid"):
        native.omni_retire_idle_vocoder_prompts(["retired"], retire_whole_euler_graphs=True)


@pytest.mark.parametrize("slot_group", [False, True])
def test_actual_record_routes_capture_to_private_group(graphs, slot_group):
    value = graphs.owner
    value._run_euler_loop = lambda statics, *args, **kwargs: statics.x
    tensor = torch.ones(1)
    statics = SimpleNamespace(x=tensor, slot_rows=tensor if slot_group else None)
    entry = value._record(("test",), statics, tensor, tensor, graph_batch=1, where="cpu test")
    assert type(entry[4]) is Graph
    expected = value._private_slot_capture_stream if slot_group else value._private_capture_stream
    assert graphs.captures[-1][1]["stream"] is expected
    assert graphs.captures[-1][1]["pool"] != "global"


def test_private_capture_failure_poison_does_not_flush_existing_peers(graphs):
    seed(graphs)
    value = graphs.owner
    graph = next(iter(value._cache.values()))[4]
    value._run_euler_loop = lambda statics, *args, **kwargs: statics.x

    @contextmanager
    def failed_capture(*args, **kwargs):
        raise RuntimeError("injected capture failure")
        yield

    graphs.api.graph = failed_capture
    tensor = torch.ones(1)
    with pytest.raises(RuntimeError, match="capture failure"):
        value._record(
            ("test",),
            SimpleNamespace(x=tensor, slot_rows=None),
            tensor,
            tensor,
            graph_batch=1,
            where="cpu test",
        )
    assert value._retirement_failed and value._cache and graph.resets == 0
    with pytest.raises(RuntimeError, match="uncertain"):
        retire(graphs)


def test_duplicate_private_pool_identity_is_refused(graphs):
    value = graphs.owner
    with value._capture_graph(Graph()):
        pass
    graphs.api.graph_pool_handle = lambda: value._private_graph_pool
    with pytest.raises(RuntimeError, match="identity_collision"):
        with value._capture_graph(Graph(), slot_group=True):
            pass


@pytest.mark.parametrize("target", ["native", "worker"])
def test_nonboolean_graph_control_refuses_before_retirement(native, worker, target):
    with pytest.raises(ValueError, match="invalid_graph_retirement_control"):
        if target == "native":
            native.omni_retire_idle_vocoder_prompts(["retired"], retire_whole_euler_graphs=1)
        else:
            worker.retire_idle_vocoder_prompts(retire_whole_euler_graphs=1)
    native.model_executor.collective_rpc.assert_not_called()


def test_reset_completed_but_late_output_keeps_poisoned_generation(graphs):
    reference = seed(graphs)
    idle = Mock()
    last = next(iter(graphs.owner._slot_graphs.values()))[4]
    last.before_reset = lambda: setattr(idle, "side_effect", RuntimeError("late output"))
    with pytest.raises(RuntimeError, match="late output"):
        retire(graphs, idle=idle)
    assert graphs.owner._retirement_failed and reference() is not None


@pytest.mark.parametrize("error", [RuntimeError, KeyboardInterrupt])
def test_private_stream_creation_interruption_poison_blocks_capture_retry(graphs, error):
    graphs.new_stream.side_effect = error("injected stream creation failure")
    with pytest.raises(error):
        with graphs.owner._capture_graph(Graph()):
            pass
    assert graphs.owner._retirement_failed
    graphs.new_stream.reset_mock()
    with pytest.raises(RuntimeError, match="uncertain"):
        with graphs.owner._capture_graph(Graph()):
            pass
    graphs.new_stream.assert_not_called()


def test_private_lifetime_flag_is_exact_boolean_before_constructor_work(graphs):
    with pytest.raises(ValueError, match="boolean"):
        type(graphs.owner)(graphs.owner.estimator, private_graph_lifetime=1)
