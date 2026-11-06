"""Real pinned built-in processor lifecycle and local worker/native cleanup controls."""

import importlib.util
import sys
import weakref
from abc import ABC, abstractmethod
from enum import Enum, auto
from types import SimpleNamespace
from typing import TypeVar
from unittest.mock import Mock

import pytest
import torch

from infra.engine.tests.test_idle_worker_feedback import feedback as feedback
from infra.engine.tests.test_idle_worker_feedback import owner
from infra.engine.tests.test_quiesce import source_methods
from infra.engine.tests.test_state_inventory import ast_module


@pytest.fixture
def sampling(source, vllm_source, feedback, monkeypatch):
    interface = ast_module(
        vllm_source,
        "vllm/v1/sample/logits_processor/interface.py",
        {"LogitsProcessor", "MoveDirectionality"},
        "sampling_actual_interface",
        monkeypatch,
        scope={"ABC": ABC, "abstractmethod": abstractmethod, "Enum": Enum, "auto": auto},
    )
    builtins = ast_module(
        vllm_source,
        "vllm/v1/sample/logits_processor/builtin.py",
        {
            "MinPLogitsProcessor",
            "LogitBiasLogitsProcessor",
            "MinTokensLogitsProcessor",
            "process_dict_updates",
        },
        "vllm.v1.sample.logits_processor.builtin",
        monkeypatch,
        scope={
            "LogitsProcessor": interface.LogitsProcessor,
            "MoveDirectionality": interface.MoveDirectionality,
            "T": TypeVar("T"),
            # Constructor helpers allocate real CPU tensors, without pinned DMA.
            "async_tensor_h2d": lambda data, *, device, dtype=None: torch.tensor(
                data, device=device, dtype=dtype
            ),
        },
    )
    name = "vllm_omni.worker.idle_sampling"
    spec = importlib.util.spec_from_file_location(
        name, source / "vllm_omni/worker/idle_sampling.py"
    )
    module = importlib.util.module_from_spec(spec)
    monkeypatch.setitem(sys.modules, name, module)
    spec.loader.exec_module(module)
    runner = owner(feedback)
    config = SimpleNamespace(scheduler_config=SimpleNamespace(max_num_seqs=2))
    values = [
        cls(config, torch.device("cpu"), False)
        for cls in (
            builtins.MinPLogitsProcessor,
            builtins.LogitBiasLogitsProcessor,
            builtins.MinTokensLogitsProcessor,
        )
    ]
    processors = feedback[1].LogitsProcessors(values)
    runner.input_batch.logitsprocs = runner.input_batch.sampling_metadata.logitsprocs = processors
    return SimpleNamespace(
        module=module,
        runner=runner,
        processors=processors,
        values=values,
        builtins=builtins,
        update=feedback[1].BatchUpdateBuilder,
        feedback=feedback,
    )


def settle(sampling, *, idle=None, sync=None, uncertain=None):
    return sampling.module.settle_idle_sampling_processors(
        sampling.runner,
        synchronize=sync or Mock(),
        require_idle=idle or Mock(),
        mark_uncertain=uncertain or Mock(),
    )


def transition(sampling, *, minimum=0.2, remove=False):
    updates = sampling.update()
    if remove:
        updates.removed_append(0)
    else:
        params = SimpleNamespace(
            min_p=minimum,
            logit_bias={2: 1.5},
            min_tokens=2,
            all_stop_token_ids={3},
            structured_outputs=None,
        )
        updates.added.append((0, params, None, []))
    batch = updates.get_and_reset(0 if remove else 1)
    for value in sampling.values:
        value.update_state(batch)


def test_real_min_p_removal_keeps_previous_view_then_explicit_retirement_drops_it(sampling):
    transition(sampling)
    transition(sampling, remove=True)
    minimum, bias, tokens = sampling.values
    assert minimum.min_p_count == 0 and minimum.min_p.numel() == 1
    view = weakref.ref(minimum.min_p)
    fixed = minimum.min_p_device
    report = settle(sampling)
    sampling.module.require_sampling_retirement_report(report)
    assert report["processor_count"] == 3 and report["retired_reference_fields"] == 5
    assert minimum.min_p.numel() == 0 and minimum.min_p_device is fixed and view() is None
    assert bias.bias_tensor.numel() == 0 and tokens.neg_inf_tensor.numel() == 1
    assert report["allocator_release_verified"] is report["admission_eligible"] is False
    transition(sampling, minimum=0.3)
    assert minimum.min_p_count == 1 and minimum.min_p.shape == (1, 1)
    assert minimum.get_min_p_by_index(0) == pytest.approx(0.3)
    logits = torch.zeros(1, 4)
    assert bias.apply(logits)[0, 2] == 1.5
    assert torch.isneginf(tokens.apply(logits)[0, 3])


def test_external_alias_survives_and_is_not_claimed_absent(sampling):
    transition(sampling)
    transition(sampling, remove=True)
    alias = sampling.values[0].min_p
    report = settle(sampling)
    assert alias.numel() == 1 and not report["external_aliases_verified"]


def test_empty_typed_processor_container_is_observed_without_inventing_fields(sampling):
    processors = sampling.feedback[1].LogitsProcessors()
    sampling.runner.input_batch.logitsprocs = (
        sampling.runner.input_batch.sampling_metadata.logitsprocs
    ) = processors
    report = settle(sampling)
    assert report["processor_count"] == report["retired_reference_fields"] == 0
    sampling.module.require_sampling_retirement_report(report)


@pytest.mark.parametrize(
    "fault",
    [
        "request",
        "pending_update",
        "min_p_count",
        "min_p_cpu",
        "bias",
        "min_tokens",
        "custom",
        "extra_field",
        "duplicate",
        "partition",
        "metadata_alias",
        "numpy_alias",
        "bias_shape",
        "slice_dtype",
        "thinking",
    ],
)
def test_active_unknown_or_malformed_owners_refuse_before_sync(sampling, fault):
    minimum, bias, tokens = sampling.values
    if fault == "request":
        sampling.runner.requests["live"] = object()
    elif fault == "pending_update":
        sampling.runner.input_batch.batch_update_builder.removed_append(0)
    elif fault == "min_p_count":
        minimum.min_p_count = 1
    elif fault == "min_p_cpu":
        minimum.min_p_cpu[0] = 0.2
    elif fault == "bias":
        bias.biases[0] = {3: 1.0}
    elif fault == "min_tokens":
        tokens.min_toks[0] = (2, [], {1}, False)
    elif fault == "custom":
        sampling.processors.non_argmax_invariant[-1] = object()
    elif fault == "extra_field":
        minimum.unreviewed = torch.ones(1)
    elif fault == "duplicate":
        sampling.processors.non_argmax_invariant[-1] = bias
    elif fault == "partition":
        sampling.processors.argmax_invariant[:], sampling.processors.non_argmax_invariant[:] = (
            [bias],
            [minimum, tokens],
        )
    elif fault == "metadata_alias":
        sampling.runner.input_batch.sampling_metadata.logitsprocs = object()
    elif fault == "numpy_alias":
        minimum.min_p_cpu = minimum.min_p_cpu.copy()
    elif fault == "bias_shape":
        bias.bias_tensor = torch.ones(2)
    elif fault == "slice_dtype":
        tokens.logits_slice = (torch.empty(0), torch.empty(0))
    else:
        sampling.runner.input_batch.thinking_budget_state_holder = object()
    old = minimum.min_p
    sync, uncertain = Mock(), Mock()
    with pytest.raises((RuntimeError, NotImplementedError)):
        settle(sampling, sync=sync, uncertain=uncertain)
    sync.assert_not_called()
    uncertain.assert_not_called()
    assert minimum.min_p is old


@pytest.mark.parametrize(
    "fault",
    [
        "sync",
        "new_request",
        "changed_processor",
        "changed_numpy",
        "changed_view",
        "late_idle",
        "post_swap",
    ],
)
def test_fence_failure_or_changed_owner_marks_uncertain(sampling, fault):
    transition(sampling)
    transition(sampling, remove=True)
    minimum = sampling.values[0]
    old = minimum.min_p
    sync, idle, uncertain = Mock(), Mock(), Mock()
    if fault == "sync":
        sync.side_effect = RuntimeError("device failure")
    elif fault == "new_request":
        sync.side_effect = lambda: sampling.runner.requests.update(live=object())
    elif fault == "changed_processor":
        sync.side_effect = lambda: sampling.processors.argmax_invariant.clear()
    elif fault == "changed_numpy":
        sync.side_effect = lambda: minimum.min_p_cpu.fill(0.4)
    elif fault == "changed_view":
        sync.side_effect = lambda: setattr(minimum, "min_p", minimum.min_p_device[:0])
    elif fault == "late_idle":
        idle.side_effect = [None, RuntimeError("late output")]
    else:
        calls = 0

        def change_after_swap():
            nonlocal calls
            calls += 1
            if calls == 3:
                minimum.min_p = minimum.min_p_device[:1]

        idle.side_effect = change_after_swap
    with pytest.raises((RuntimeError, NotImplementedError)):
        settle(sampling, idle=idle, sync=sync, uncertain=uncertain)
    uncertain.assert_called_once()
    if fault != "post_swap":
        assert minimum.min_p is old or fault == "changed_view"


@pytest.fixture
def worker(source, sampling, output_ownership):
    Registry = output_ownership.OutputWorkRegistry
    cls = source_methods(
        source,
        "vllm_omni/worker/base.py",
        "OmniGPUWorkerBase",
        {"settle_idle_sampling_processors"},
        {"OutputWorkRegistry": Registry},
    )
    value = cls()
    value._async_output_registry = Registry()
    value._async_output_registry.fail = Mock(wraps=value._async_output_registry.fail)
    value.model_runner = sampling.runner
    value.vllm_config = SimpleNamespace(model_config=SimpleNamespace(stage_id=0))
    value.rank = 0
    value.synchronize_device = Mock()
    value.inspect_payload_transport_idle = Mock(
        side_effect=value._async_output_registry.require_idle
    )
    return value


@pytest.fixture
def native(source, worker, monkeypatch):
    def require_empty(report):
        if report != "empty":
            raise RuntimeError("scheduler owner remains")

    monkeypatch.setitem(
        sys.modules,
        "vllm_omni.core.sched.session_inventory",
        SimpleNamespace(require_no_selected_scheduler_ownership=require_empty),
    )
    cls = source_methods(
        source,
        "vllm_omni/engine/stage_engine_core_proc.py",
        "StageEngineCoreProc",
        {"omni_settle_idle_sampling_processors"},
    )
    value = cls()
    value.vllm_config = worker.vllm_config
    value.scheduler = SimpleNamespace(requests={})
    value.omni_inspect_scheduler_ownership = Mock(return_value="empty")
    value.model_executor = SimpleNamespace(
        collective_rpc=Mock(side_effect=lambda *a, **kw: [worker.settle_idle_sampling_processors()])
    )
    return value


def test_actual_native_worker_control_retires_actual_processors(native, worker, sampling):
    transition(sampling)
    transition(sampling, remove=True)
    report = native.omni_settle_idle_sampling_processors(["closed"])
    assert report["stage_id"] == report["worker_rank"] == 0
    assert report["retired_reference_fields"] == 5
    worker.synchronize_device.assert_called_once()
    worker._async_output_registry.fail.assert_not_called()


def test_worker_poison_is_reached_on_sync_failure(worker):
    worker.synchronize_device.side_effect = RuntimeError("uncertain")
    with pytest.raises(RuntimeError):
        worker.settle_idle_sampling_processors()
    worker._async_output_registry.fail.assert_called_once()
    with pytest.raises(RuntimeError, match="not_settled"):
        worker.settle_idle_sampling_processors()
    worker.synchronize_device.assert_called_once()


@pytest.mark.parametrize("binding", ["model_runner", "vllm_config", "_async_output_registry"])
def test_changed_worker_binding_blocks_cleanup_and_poisons_original_registry(worker, binding):
    registry = worker._async_output_registry
    worker.synchronize_device.side_effect = lambda: setattr(worker, binding, object())
    with pytest.raises(RuntimeError, match="worker_changed"):
        worker.settle_idle_sampling_processors()
    with pytest.raises(RuntimeError, match="not_settled"):
        registry.require_idle()


def test_live_scheduler_refuses_before_worker_cleanup(native):
    native.scheduler.requests["live"] = object()
    with pytest.raises(RuntimeError, match="scheduler_not_empty"):
        native.omni_settle_idle_sampling_processors(["closed"])
    native.model_executor.collective_rpc.assert_not_called()


@pytest.mark.parametrize(
    "fault",
    [
        "missing",
        "extra",
        "scope",
        "count_bool",
        "bad_count",
        "allocator",
        "stage",
        "rank",
        "scheduler",
    ],
)
def test_native_refuses_malformed_overclaiming_or_stale_report(native, worker, fault):
    def result(*a, **kw):
        report = worker.settle_idle_sampling_processors()
        if fault == "missing":
            del report["declared_cache_references_retired"]
        elif fault == "extra":
            report["unknown"] = True
        elif fault == "scope":
            report["scope"] = "whole_session"
        elif fault == "count_bool":
            report["processor_count"] = True
        elif fault == "bad_count":
            report["retired_reference_fields"] = 0
        elif fault == "allocator":
            report["allocator_release_verified"] = True
        elif fault == "stage":
            report["stage_id"] = 1
        elif fault == "rank":
            report["worker_rank"] = True
        else:
            native.scheduler = SimpleNamespace(requests={})
        return [report]

    native.model_executor.collective_rpc.side_effect = result
    with pytest.raises(RuntimeError):
        native.omni_settle_idle_sampling_processors(["closed"])
