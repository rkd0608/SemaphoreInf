"""Stage-1 Talker KV component through the paused stage-1 core (ADR-055); CPU pages, no CUDA.

The pages, views, allocator records and native request come from the reviewed KV fixture (four
layouts, two dtypes). Only the request identity and binding move to the Talker stage, and the copy
must equal the proven Stage0 export of the same pages.
"""

from collections import defaultdict, deque
from types import SimpleNamespace

import pytest

from infra.engine.tests.test_ar_kv_codec import kv as kv
from infra.engine.tests.test_scheduler_ownership import census as census
from infra.engine.tests.test_stage0_worker_capture import capture as capture
from infra.engine.tests.test_stage0_worker_capture import codec as codec
from infra.engine.tests.test_stage0_worker_capture import execution as execution
from infra.engine.tests.test_state_inventory import inspection as inspection
from infra.engine.tests.test_talker_capture_routing import routing as routing
from infra.engine.tests.test_talker_state_component import (  # noqa: F401  (fixtures)
    RID,
    codec_state_cls,
    live,
    talker_codec,
)

torch = pytest.importorskip("torch")


@pytest.fixture
def talker_kv(kv, routing):
    worker, core = routing.build(1, routing.wrapper)
    k = kv
    k.native_request.request_id = RID
    k.worker_request.req_id = RID
    mapping = defaultdict(list, {RID: k.blocks})
    core.scheduler.requests = {RID: k.native_request}
    core.scheduler.kv_cache_manager = SimpleNamespace(
        kv_cache_config=k.config,
        coordinator=SimpleNamespace(single_type_managers=(SimpleNamespace(req_to_blocks=mapping),)),
    )
    core.scheduler.deferred_frees = deque()
    stage0_runner = k.c.worker.model_runner
    runner = worker.model_runner
    runner.requests = {RID: k.worker_request}
    runner.input_batch = SimpleNamespace(req_id_to_index={RID: 0})
    runner.kv_cache_config, runner.kv_caches = k.config, k.views
    runner.cache_config = stage0_runner.cache_config
    runner.shared_kv_cache_layers, runner._kernel_block_sizes = {}, [4]
    return SimpleNamespace(k=k, worker=worker, core=core, runner=runner, routing=routing)


def _capture(t):
    reply = t.core.omni_capture_talker_kv_component([RID], t.routing.binding)
    assert reply["scope"] == "talker_ar_kv_component" and reply["stage_id"] == 1
    assert not any(
        reply[key] for key in ("checkpoint_supported", "admission_eligible", "target_installed")
    )
    return reply["component"]


def test_talker_kv_equals_the_proven_stage0_export_of_the_same_pages(talker_kv):
    t = talker_kv
    data = _capture(t)
    restored = t.k.api.stage_ar_kv_restore(data, binding=t.routing.binding, binding_kind="talker")
    assert restored.header.request_id == RID and restored.header.computed_tokens == 7
    plan, _recheck = t.k.api.make_capture_plan(t.core.scheduler, RID)
    reference = t.k.api.export_ar_kv_component(
        t.runner, plan, t.k.c.binding, require_idle=lambda: None
    )
    expected = t.k.api.stage_ar_kv_restore(reference, binding=t.k.c.binding)
    assert set(restored.layer_pages) == set(expected.layer_pages) == set(t.k.names)
    for name in t.k.names:
        assert torch.equal(restored.layer_pages[name], expected.layer_pages[name])


def test_talker_kv_cannot_be_staged_as_another_stage_or_session(talker_kv):
    t = talker_kv
    data = _capture(t)
    with pytest.raises(t.k.api.KVCodecError, match="kv_codec_component_identity"):
        t.k.api.stage_ar_kv_restore(data, binding=t.k.c.binding)
    foreign = {**t.routing.binding, "session_id": "other-session"}
    with pytest.raises(t.k.api.KVCodecError, match="kv_codec_component_identity"):
        t.k.api.stage_ar_kv_restore(data, binding=foreign, binding_kind="talker")
    with pytest.raises(t.k.api.KVCodecError, match="kv_codec_binding_kind"):
        t.k.api.stage_ar_kv_restore(data, binding=t.routing.binding, binding_kind="talker2")


def test_talker_kv_refuses_a_frontier_change_during_the_copy(talker_kv):
    t = talker_kv
    inner = t.core.model_executor.collective_rpc

    def racing(method, timeout, args):
        reply = inner(method, timeout, args)
        t.k.native_request.num_computed_tokens = 8
        return reply

    t.core.model_executor.collective_rpc = racing
    with pytest.raises(t.k.api.KVCodecError, match="kv_codec_scheduler_frontier_changed"):
        t.core.omni_capture_talker_kv_component([RID], t.routing.binding)


def test_talker_kv_stops_when_the_worker_owner_thread_is_not_idle(talker_kv):
    t = talker_kv
    original = t.worker.synchronize_device

    def fail_output_work():
        original()
        t.worker._async_output_registry.fail()

    t.worker.synchronize_device = fail_output_work
    with pytest.raises(RuntimeError, match="output_work_not_settled"):
        t.core.omni_capture_talker_kv_component([RID], t.routing.binding)


def test_only_the_sessions_pipeline_request_can_be_captured(talker_kv):
    t = talker_kv
    for request_id in (
        RID.removesuffix("stage0") + "stage1",
        RID.replace("bmF0aXZlLXRlc3Qtc2Vzc2lvbg", "b3RoZXI"),
    ):
        t.core.scheduler.requests = {request_id: t.k.native_request}
        with pytest.raises(RuntimeError, match="stage_capture_request_identity"):
            t.core.omni_capture_talker_kv_component([request_id], t.routing.binding)
