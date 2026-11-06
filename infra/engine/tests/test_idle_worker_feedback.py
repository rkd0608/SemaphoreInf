"""Actual retired-batch lifecycle and selected reference retirement, with CPU tensors."""

import importlib.util
import sys
import weakref
from itertools import chain
from types import SimpleNamespace
from typing import cast
from unittest.mock import Mock

import pytest

from infra.engine.tests.test_async_output_ownership import deferred, output_value
from infra.engine.tests.test_quiesce import source_methods
from infra.engine.tests.test_state_inventory import ast_module

torch = pytest.importorskip("torch")


@pytest.fixture
def feedback(source, vllm_source, monkeypatch):
    interface = ast_module(
        vllm_source,
        "vllm/v1/sample/logits_processor/interface.py",
        {"BatchUpdate"},
        "actual_feedback_batch_update",
        monkeypatch,
    )
    builders = ast_module(
        vllm_source,
        "vllm/v1/sample/logits_processor/state.py",
        {"BatchUpdateBuilder", "LogitsProcessors"},
        "vllm.v1.sample.logits_processor.state",
        monkeypatch,
        scope={"BatchUpdate": interface.BatchUpdate, "chain": chain},
    )
    metadata = ast_module(
        vllm_source,
        "vllm/v1/sample/metadata.py",
        {"SamplingMetadata"},
        "vllm.v1.sample.metadata",
        monkeypatch,
    )
    batches = ast_module(
        vllm_source,
        "vllm/v1/worker/gpu_input_batch.py",
        {"InputBatch"},
        "vllm.v1.worker.gpu_input_batch",
        monkeypatch,
        scope={"cast": cast},
    )
    roles = ast_module(
        source,
        "vllm_omni/distributed/omni_connectors/utils/config.py",
        {"get_stage_connector_role"},
        "feedback_connector_role",
        monkeypatch,
    )
    predicate = ast_module(
        source,
        "vllm_omni/distributed/omni_connectors/model_runner/omni_connector_runtime.py",
        {"needs_omni_connector"},
        "feedback_constructor_predicate",
        monkeypatch,
        scope={"get_stage_connector_role": roles.get_stage_connector_role},
    )
    monkeypatch.setitem(
        sys.modules,
        "vllm_omni.distributed.omni_connectors.model_runner.omni_connector_runtime",
        predicate,
    )
    name = "vllm_omni.worker.idle_feedback"
    spec = importlib.util.spec_from_file_location(
        name, source / "vllm_omni/worker/idle_feedback.py"
    )
    module = importlib.util.module_from_spec(spec)
    monkeypatch.setitem(sys.modules, name, module)
    spec.loader.exec_module(module)
    return module, builders, metadata, batches


def owner(feedback):
    _module, builders, metadata, batches = feedback
    batch = batches.InputBatch.__new__(batches.InputBatch)
    for name in (
        "req_id_to_index",
        "generators",
        "req_prompt_embeds",
        "pooling_params",
        "pooling_states",
        "lora_id_to_request_ids",
        "lora_id_to_lora_request",
        "bad_words_token_ids",
        "num_logprobs",
        "logprob_token_ids",
    ):
        setattr(batch, name, {})
    for name in (
        "greedy_reqs",
        "random_reqs",
        "top_p_reqs",
        "top_k_reqs",
        "frequency_penalties_reqs",
        "presence_penalties_reqs",
        "repetition_penalties_reqs",
        "has_allowed_token_ids",
        "thinking_token_budget_reqs",
    ):
        setattr(batch, name, set())
    batch._req_ids = []
    batch.req_output_token_ids = []
    batch.spec_token_ids = [[], []]
    batch.prev_req_id_to_index = None
    batch.prev_sampled_token_ids = torch.ones(2, 1)
    batch.sampled_token_ids_cpu = None
    batch.async_copy_ready_event = None
    batch.batch_update_builder = builders.BatchUpdateBuilder()
    batch.thinking_budget_state_holder = None
    batch.is_pooling_model = False
    batch.logitsprocs = builders.LogitsProcessors()
    batch.allowed_token_ids_mask_cpu_tensor = None
    batch.request_lora_mapping = [0]
    batch.block_table = SimpleNamespace(clear_row=Mock())
    batch.token_ids_cpu = torch.ones(2, 4)  # fixed, shared allocation; never retired here

    def make_metadata():
        return metadata.SamplingMetadata(
            temperature=None,
            all_greedy=True,
            all_random=False,
            top_p=None,
            top_k=None,
            generators=batch.generators,
            max_num_logprobs=None,
            no_penalties=True,
            prompt_token_ids=None,
            frequency_penalties=torch.empty(0),
            presence_penalties=torch.empty(0),
            repetition_penalties=torch.empty(0),
            output_token_ids=batch.req_output_token_ids,
            allowed_token_ids_mask=None,
            bad_words_token_ids=batch.bad_words_token_ids,
            logitsprocs=batch.logitsprocs,
            spec_token_ids=batch.spec_token_ids,
        )

    batch._make_sampling_metadata = make_metadata
    batch.sampling_metadata = make_metadata()
    return SimpleNamespace(
        input_batch=batch,
        requests={},
        model_intermediate_buffer={},
        num_prompt_logprobs={},
        encoder_cache={},
        execute_model_state=None,
        _omni_last_model_output=torch.ones(3),
        _omni_num_scheduled_tokens_np=object(),
        _downstream_payload_cache={},
        _talker_mtp_generators={},
    )


def settle(feedback, runner, **kwargs):
    return feedback[0].settle_idle_feedback(
        runner,
        synchronize=kwargs.get("synchronize", Mock()),
        require_outputs_idle=kwargs.get("require_outputs_idle", Mock()),
    )


def test_actual_remove_condense_refresh_retains_feedback_until_explicit_fenced_retirement(feedback):
    runner = owner(feedback)
    batch = runner.input_batch
    batch.req_id_to_index["r"] = 0
    batch._req_ids = ["r"]
    batch.req_output_token_ids = [[7]]
    batch.spec_token_ids = [[]]
    batch.prev_req_id_to_index = {"r": 0}
    batch.sampling_metadata = batch._make_sampling_metadata()
    batch.set_async_sampled_token_ids(torch.ones(1, 1), object())
    previous = weakref.ref(batch.prev_sampled_token_ids)
    copied = weakref.ref(batch.sampled_token_ids_cpu)
    model_output = weakref.ref(runner._omni_last_model_output)
    fixed_buffer = batch.token_ids_cpu
    assert batch.remove_request("r") == 0
    batch.condense()
    batch.refresh_metadata()
    assert not batch.req_id_to_index and not batch._req_ids and not batch.generators
    # Original pinned methods leave these references alive after normal removal.
    assert previous() is not None and copied() is not None and model_output() is not None
    order = []

    def synchronize():
        order.append("device_fence")
        assert previous() is not None and model_output() is not None

    report = settle(
        feedback,
        runner,
        synchronize=synchronize,
        require_outputs_idle=lambda: order.append("output_idle"),
    )
    assert order == ["output_idle", "device_fence", "output_idle"]
    assert previous() is None and copied() is None and model_output() is None
    assert batch.async_copy_ready_event is None and batch.prev_req_id_to_index is None
    assert runner._omni_num_scheduled_tokens_np is None
    assert batch.token_ids_cpu is fixed_buffer and torch.equal(fixed_buffer, torch.ones(2, 4))
    assert report["worker_feedback_references_retired"] is True
    assert (
        report["admission_eligible"] is False and report["shared_batch_buffers_released"] is False
    )
    assert settle(feedback, runner) == report


@pytest.mark.parametrize(
    "fault",
    [
        "request",
        "slot",
        "orphan_slot",
        "generator",
        "prompt",
        "metadata_output",
        "metadata_generator",
        "speculative_row",
        "unknown_speculative_rows",
        "previous_binding",
        "pending_update",
        "sampling",
        "thinking",
        "unknown_batch",
        "unknown_metadata",
        "missing_reference",
        "encoder_owner",
        "optional_generator",
    ],
)
def test_live_pending_or_unobservable_owners_refuse_before_device_or_mutation(feedback, fault):
    runner = owner(feedback)
    batch = runner.input_batch
    retained = runner._omni_last_model_output
    if fault == "request":
        runner.requests["r"] = object()
    elif fault == "slot":
        batch.req_id_to_index["r"] = 0
    elif fault == "orphan_slot":
        batch._req_ids = ["r"]
    elif fault == "generator":
        batch.generators[0] = torch.Generator()
    elif fault == "prompt":
        batch.req_prompt_embeds[0] = torch.ones(1)
    elif fault == "metadata_output":
        batch.sampling_metadata.output_token_ids = [[7]]
    elif fault == "metadata_generator":
        batch.sampling_metadata.generators = {0: torch.Generator()}
    elif fault == "speculative_row":
        batch.spec_token_ids = [[7]]
    elif fault == "unknown_speculative_rows":
        batch.spec_token_ids = None
    elif fault == "previous_binding":
        batch.prev_req_id_to_index = {"r": 0}
    elif fault == "pending_update":
        batch.batch_update_builder.removed_append(0)
    elif fault == "sampling":
        runner.execute_model_state = object()
    elif fault == "thinking":
        batch.thinking_budget_state_holder = object()
    elif fault == "unknown_batch":
        runner.input_batch = object()
    elif fault == "unknown_metadata":
        batch.sampling_metadata = object()
    elif fault == "missing_reference":
        del batch.async_copy_ready_event
    elif fault == "encoder_owner":
        runner.encoder_cache["r"] = torch.ones(1)
    elif fault == "optional_generator":
        runner._talker_mtp_generators["r"] = torch.Generator()
    sync = Mock()
    with pytest.raises((RuntimeError, NotImplementedError)):
        settle(feedback, runner, synchronize=sync)
    sync.assert_not_called()
    assert runner._omni_last_model_output is retained


@pytest.mark.parametrize(
    "fault", ["device_failure", "new_request", "new_feedback", "new_batch", "late_output"]
)
def test_device_fence_failure_or_changed_ownership_retains_references(feedback, fault):
    runner = owner(feedback)
    retained = runner._omni_last_model_output
    before = runner.input_batch.prev_sampled_token_ids
    sync = Mock()
    output_idle = Mock()
    if fault == "device_failure":
        sync.side_effect = RuntimeError("device fence failed")
    elif fault == "new_request":
        sync.side_effect = lambda: runner.requests.update(r=object())
    elif fault == "new_feedback":
        sync.side_effect = lambda: setattr(
            runner.input_batch, "sampled_token_ids_cpu", torch.ones(1)
        )
    elif fault == "new_batch":
        sync.side_effect = lambda: setattr(runner, "input_batch", owner(feedback).input_batch)
    else:
        output_idle.side_effect = [None, RuntimeError("new output")]
    with pytest.raises(RuntimeError):
        settle(feedback, runner, synchronize=sync, require_outputs_idle=output_idle)
    assert runner._omni_last_model_output is retained
    if fault != "new_batch":
        assert runner.input_batch.prev_sampled_token_ids is before


def test_worker_control_checks_payload_and_output_ownership_on_both_sides(feedback, source):
    cls = source_methods(
        source,
        "vllm_omni/worker/base.py",
        "OmniGPUWorkerBase",
        {
            "settle_idle_worker_feedback",
        },
    )
    worker = cls()
    worker.model_runner = owner(feedback)
    worker._async_output_registry = object()
    worker.inspect_payload_transport_idle = Mock()
    worker.synchronize_device = Mock()
    worker.rank = 0
    worker.vllm_config = SimpleNamespace(model_config=SimpleNamespace(stage_id=2))
    report = worker.settle_idle_worker_feedback()
    assert worker.inspect_payload_transport_idle.call_count == 2
    worker.synchronize_device.assert_called_once()
    assert report["stage_id"] == 2 and report["worker_rank"] == 0
    worker.model_runner = owner(feedback)
    old = worker.model_runner._omni_last_model_output
    worker.synchronize_device.side_effect = lambda: setattr(
        worker, "_async_output_registry", object()
    )
    with pytest.raises(RuntimeError, match="registry_changed"):
        worker.settle_idle_worker_feedback()
    assert worker.model_runner._omni_last_model_output is old


@pytest.mark.parametrize("layout", ["initialized", "disabled"])
def test_actual_output_registry_blocks_retirement_until_consumption(
    feedback, source, output_ownership, layout
):
    m = output_ownership
    cls = source_methods(
        source,
        "vllm_omni/worker/base.py",
        "OmniGPUWorkerBase",
        {
            "inspect_payload_transport_idle",
            "settle_idle_worker_feedback",
        },
        {"OutputWorkRegistry": m.OutputWorkRegistry},
    )
    worker = cls()
    worker.model_runner = owner(feedback)
    worker.model_runner._omni_connector_initialized = True
    worker.model_runner.inspect_payload_transport_idle = Mock(return_value={})
    if layout == "disabled":
        del worker.model_runner._omni_connector_initialized
    worker._async_output_registry = m.OutputWorkRegistry()
    worker.synchronize_device = Mock()
    worker.rank = 0
    worker.vllm_config = SimpleNamespace(model_config=SimpleNamespace(stage_id=1))
    wrapped = worker._async_output_registry.track_call(lambda: deferred(m, output_value(m)))
    before = worker.model_runner._omni_last_model_output
    with pytest.raises(RuntimeError, match="not_settled"):
        worker.settle_idle_worker_feedback()
    worker.synchronize_device.assert_not_called()
    assert worker.model_runner._omni_last_model_output is before
    wrapped.get_output()
    assert worker.settle_idle_worker_feedback()["worker_feedback_references_retired"] is True


@pytest.mark.parametrize(
    "fault", ["none", "full_payload", "producer", "role", "partial_runtime", "thread"]
)
def test_disabled_payload_transport_uses_actual_constructor_predicate(feedback, fault):
    module = feedback[0]
    runner = owner(feedback)
    config = SimpleNamespace(
        requires_full_payload_input=False, custom_process_next_stage_input_func=None, role=None
    )
    if fault == "full_payload":
        config.requires_full_payload_input = True
    elif fault == "producer":
        config.custom_process_next_stage_input_func = "example.bridge"
    elif fault == "role":
        config.stage_connector_config = {"extra": {"role": "receiver"}}
    elif fault == "partial_runtime":
        runner._omni_connector_initialized = False
    elif fault == "thread":
        runner._recv_thread = object()
    if fault == "none":
        report = module.inspect_disabled_payload_transport(runner, config)
        assert report["payload_transport_disabled_by_configuration"] is True
        assert report["kv_transfer_manager_verified"] is False
        assert report["admission_eligible"] is False
    else:
        with pytest.raises((RuntimeError, NotImplementedError)):
            module.inspect_disabled_payload_transport(runner, config)


@pytest.mark.parametrize(
    "fault",
    [
        "none",
        "not_paused",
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
        "overclaim",
    ],
)
def test_native_retirement_rechecks_scheduler_and_validates_exact_partial_ack(
    source,
    feedback,
    monkeypatch,
    fault,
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
            "omni_settle_idle_worker_feedback",
        },
    )
    core = cls()
    core.vllm_config = SimpleNamespace(model_config=SimpleNamespace(stage_id=1))
    core.scheduler = SimpleNamespace(requests={})
    core.omni_inspect_scheduler_ownership = Mock(return_value="empty")
    report = settle(feedback, owner(feedback))
    report.update(stage_id=1, worker_rank=0)
    rpc = Mock(return_value=[report])
    core.model_executor = SimpleNamespace(collective_rpc=rpc)
    if fault == "not_paused":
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
        del report["worker_feedback_references_retired"]
    elif fault == "wrong_count":
        report["retired_reference_fields"] = 0
    elif fault == "overclaim":
        report["admission_eligible"] = True
    if fault == "none":
        assert core.omni_settle_idle_worker_feedback(["retired"]) is report
        rpc.assert_called_once_with("settle_idle_worker_feedback", timeout=4)
    else:
        with pytest.raises(RuntimeError):
            core.omni_settle_idle_worker_feedback(["retired"])
        if fault in {"not_paused", "live_scheduler"}:
            rpc.assert_not_called()
