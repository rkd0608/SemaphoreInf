"""Paused-core routing for the stage-1 Talker component and stage-2 Code2Wav evidence (ADR-055).

Actual worker/core methods and the real Talker codec run with collaborator isolation on CPU tensors.
"""

import importlib.util
import re
import sys
import types
from types import SimpleNamespace
from unittest.mock import Mock

import pytest

from infra.engine.tests.test_quiesce import source_methods
from infra.engine.tests.test_state_inventory import ast_module
from infra.engine.tests.test_talker_state_component import (  # noqa: F401  (fixtures)
    RID,
    _binding,
    codec_state_cls,
    live,
    talker_codec,
)

torch = pytest.importorskip("torch")
REVISION = "eb4141de24550a3a1a4082f718be58f46b761728"
RID2 = RID  # Code2Wav sees the same pipeline request id
MODELS = "vllm_omni.model_executor.models.minicpmo_4_5."


def _config(stage_id, **overrides):
    model = {"stage_id": stage_id, "enforce_eager": True, "revision": REVISION}
    scheduler = {"async_scheduling": False, "max_num_seqs": 1}
    for key, value in overrides.items():
        (model if key in model else scheduler)[key] = value
    return SimpleNamespace(
        model_config=SimpleNamespace(**model),
        scheduler_config=SimpleNamespace(**scheduler),
        parallel_config=SimpleNamespace(
            tensor_parallel_size=1, pipeline_parallel_size=1, data_parallel_size=1
        ),
    )


@pytest.fixture
def routing(source, vllm_source, talker_codec, live, output_ownership, monkeypatch):  # noqa: F811
    import enum

    # The canonical request-id helpers split and base64-decode only; the CPU venv has no `regex`.
    monkeypatch.setitem(sys.modules, "regex", sys.modules.get("regex", re))
    contracts_name = "vllm_omni.engine.duplex.contracts"
    contracts_spec = importlib.util.spec_from_file_location(
        contracts_name, source / "vllm_omni/engine/duplex/contracts.py"
    )
    contracts = importlib.util.module_from_spec(contracts_spec)
    monkeypatch.setitem(sys.modules, contracts_name, contracts)
    contracts_spec.loader.exec_module(contracts)
    monkeypatch.setitem(sys.modules, "vllm_omni.worker.async_output_ownership", output_ownership)

    ast_module(
        source,
        "vllm_omni/model_executor/state_inventory.py",
        {"validate_request_ids"},
        "vllm_omni.model_executor.state_inventory",
        monkeypatch,
    )
    pause = ast_module(
        vllm_source,
        "vllm/v1/core/sched/interface.py",
        {"PauseState"},
        "vllm.v1.core.sched.interface",
        monkeypatch,
        scope={"enum": enum},
    )
    tts = types.ModuleType(MODELS + "minicpmo_4_5_omni_tts")
    tts.MiniCPMO45OmniTTSForConditionalGeneration = type(
        "MiniCPMO45OmniTTSForConditionalGeneration", (), {}
    )
    vocoder = types.ModuleType(MODELS + "minicpmo_4_5_code2wav")
    vocoder.MiniCPMO45Code2Wav = type("MiniCPMO45Code2Wav", (), {})
    monkeypatch.setitem(sys.modules, tts.__name__, tts)
    monkeypatch.setitem(sys.modules, vocoder.__name__, vocoder)
    name = "vllm_omni.worker.talker_capture"
    spec = importlib.util.spec_from_file_location(
        name, source / "vllm_omni/worker/talker_capture.py"
    )
    api = importlib.util.module_from_spec(spec)
    monkeypatch.setitem(sys.modules, name, api)
    spec.loader.exec_module(api)
    talker = tts.MiniCPMO45OmniTTSForConditionalGeneration()
    talker.__dict__.update(vars(live))
    talker.emb_code = [SimpleNamespace(weight=torch.zeros(1))]
    worker_class = source_methods(
        source,
        "vllm_omni/worker/base.py",
        "OmniGPUWorkerBase",
        {"capture_talker_component", "capture_talker_kv_component", "code2wav_boundary"},
    )
    core_class = source_methods(
        source,
        "vllm_omni/engine/stage_engine_core_proc.py",
        "StageEngineCoreProc",
        {
            "omni_capture_talker_component",
            "omni_capture_talker_kv_component",
            "omni_code2wav_boundary",
            "_require_idle_local_state_control",
        },
    )

    def build(stage_id, model, request_id=None):
        request_id = request_id or (RID if stage_id == 1 else RID2)
        worker, core = worker_class(), core_class()
        worker.rank, worker.vllm_config = 0, _config(stage_id)
        worker.model_runner = SimpleNamespace(
            model=model,
            requests={request_id: object()},
            input_batch=SimpleNamespace(req_id_to_index={request_id: 0}),
            execute_model_state=None,
        )
        worker._async_output_registry = output_ownership.OutputWorkRegistry()
        worker.synchronize_device = Mock()
        core.vllm_config = _config(stage_id)
        core.scheduler = SimpleNamespace(
            requests={request_id: object()}, pause_state=pause.PauseState.PAUSED_ALL
        )
        core.batch_queue = None
        core.is_scheduler_paused = lambda: core.scheduler.pause_state != pause.PauseState.UNPAUSED
        core.has_work = Mock(return_value=False)
        core.model_executor = SimpleNamespace(
            collective_rpc=lambda method, timeout, args: [getattr(worker, method)(*args)]
        )
        return worker, core

    binding = {
        **_binding(talker_codec).identity(),
        "max_condition_rows": _binding(talker_codec).max_condition_rows,
    }
    return SimpleNamespace(
        api=api,
        build=build,
        talker=talker,
        wrapper=SimpleNamespace(model_stage="tts", talker=talker),
        vocoder=vocoder.MiniCPMO45Code2Wav,
        binding=binding,
        pause=pause.PauseState,
        talker_codec=talker_codec,
        output_ownership=output_ownership,
    )


def test_paused_core_routes_a_read_only_talker_capture(routing):
    _worker, core = routing.build(1, routing.wrapper)
    result = core.omni_capture_talker_component([RID], routing.binding)
    assert result["scope"] == "talker_model_state_component" and result["stage_id"] == 1
    assert not any(
        result[k] for k in ("checkpoint_supported", "admission_eligible", "target_installed")
    )
    staged = routing.talker_codec.stage_talker_restore(
        result["component"], _binding(routing.talker_codec)
    )
    assert staged.codec_row is not None and staged.condition["condition_seq"] == 4


@pytest.mark.parametrize(
    ("change", "reason"),
    [
        (lambda r, w, c: setattr(w, "vllm_config", _config(0)), "stage_capture_stage"),
        (
            lambda r, w, c: setattr(w, "vllm_config", _config(1, max_num_seqs=2)),
            "stage_capture_execution_policy",
        ),
        (
            lambda r, w, c: setattr(c, "vllm_config", _config(1, revision="0" * 40)),
            "stage_capture_model_pin",
        ),
        (lambda r, w, c: setattr(w, "rank", 1), "talker_capture_rank"),
        (
            lambda r, w, c: setattr(w.model_runner, "model", SimpleNamespace(model_stage="tts")),
            "talker_capture_model_type",
        ),
        (
            lambda r, w, c: setattr(c.scheduler, "pause_state", r.pause.UNPAUSED),
            "scheduler_inventory_requires_idle_local_pause",
        ),
        (lambda r, w, c: c.scheduler.requests.update(other=object()), "unrelated_requests"),
    ],
)
def test_talker_capture_refuses_outside_the_frozen_paused_boundary(routing, change, reason):
    worker, core = routing.build(1, routing.wrapper)
    change(routing, worker, core)
    with pytest.raises(RuntimeError, match=reason):
        core.omni_capture_talker_component([RID], routing.binding)


def test_talker_capture_refuses_a_request_map_change_during_the_rpc(routing):
    _worker, core = routing.build(1, routing.wrapper)
    inner = core.model_executor.collective_rpc

    def racing(method, timeout, args):
        core.scheduler.requests[RID] = object()  # same key, different native request
        return inner(method, timeout, args)

    core.model_executor.collective_rpc = racing
    with pytest.raises(RuntimeError, match="native_boundary_changed_or_pending"):
        core.omni_capture_talker_component([RID], routing.binding)


@pytest.mark.parametrize("field", ["extra", None])
def test_talker_binding_requires_the_exact_fields(routing, field):
    _worker, core = routing.build(1, routing.wrapper)
    binding = dict(routing.binding)
    if field:
        binding[field] = 1
    else:
        binding.pop("penalty_window")
    with pytest.raises(RuntimeError, match="talker_capture_binding_fields"):
        core.omni_capture_talker_component([RID], binding)


@pytest.mark.parametrize("fault", ["digest", "claim", "scope"])
def test_talker_result_validation_never_accepts_false_claims(routing, fault):
    worker, _core = routing.build(1, routing.wrapper)
    result = worker.capture_talker_component([RID], routing.binding)
    if fault == "digest":
        result["sha256"] = "0" * 64
    elif fault == "claim":
        result["admission_eligible"] = True
    else:
        result["scope"] = "stage0_host_component_only"
    with pytest.raises(RuntimeError, match="talker_capture_"):
        routing.api.validate_talker_result(result, routing.binding)


def test_code2wav_evidence_routes_from_the_paused_vocoder_core(routing):
    model = routing.vocoder()
    model._states, model._prefetch_queue = {}, {}
    model._request_prompt_keys = {RID2: "c" * 64}
    _worker, core = routing.build(2, model)
    result = core.omni_code2wav_boundary([RID2], REVISION)
    assert result["stage_id"] == 2
    assert result["evidence"]["request_state_absent"] is True
    assert result["evidence"]["prompt_key"] == "c" * 64
    routing.talker_codec.require_code2wav_boundary(result["evidence"])


def test_code2wav_evidence_refuses_another_model_or_stage(routing):
    _worker, core = routing.build(2, SimpleNamespace())
    with pytest.raises(RuntimeError, match="code2wav_boundary_model_type"):
        core.omni_code2wav_boundary([RID2], REVISION)
    _worker, core = routing.build(1, routing.vocoder(), RID2)
    with pytest.raises(RuntimeError, match="stage_capture_stage"):
        core.omni_code2wav_boundary([RID2], REVISION)
    role = RID.removesuffix("stage0") + "stage2"
    _worker, core = routing.build(2, routing.vocoder(), role)
    with pytest.raises(RuntimeError, match="stage_capture_request_identity"):
        core.omni_code2wav_boundary([role], REVISION)


@pytest.mark.parametrize(
    ("change", "reason"),
    [
        (
            lambda r, w: w._async_output_registry.fail(),
            "output_work_not_settled",
        ),
        (lambda r, w: setattr(w.model_runner, "execute_model_state", object()), "owner_changed"),
        (lambda r, w: w.model_runner.input_batch.req_id_to_index.update({RID: 3}), "owner_changed"),
        (lambda r, w: setattr(w, "_async_output_registry", object()), "output_registry"),
    ],
)
def test_talker_worker_requires_an_idle_owner_thread(routing, change, reason):
    worker, core = routing.build(1, routing.wrapper)
    if reason == "owner_changed":
        original = worker.synchronize_device
        worker.synchronize_device = lambda: (change(routing, worker), original())
    else:
        change(routing, worker)
    with pytest.raises(RuntimeError, match=reason):
        core.omni_capture_talker_component([RID], routing.binding)


def test_talker_capture_refuses_another_session_or_role(routing):
    other = RID.replace("bmF0aXZlLXRlc3Qtc2Vzc2lvbg", "b3RoZXI")
    for request_id in (other, RID.removesuffix("stage0") + "stage1"):
        _worker, core = routing.build(1, routing.wrapper, request_id)
        with pytest.raises(RuntimeError, match="stage_capture_request_identity"):
            core.omni_capture_talker_component([request_id], routing.binding)


def test_code2wav_evidence_accepts_the_profiles_default_async_stage(routing):
    """H100 v0.45: the frozen profile leaves stage-2 async scheduling to the engine default."""
    from collections import deque

    model = routing.vocoder()
    model._states, model._prefetch_queue = {}, {}
    model._request_prompt_keys = {RID2: "c" * 64}
    _worker, core = routing.build(2, model)
    core.vllm_config.scheduler_config.async_scheduling = True
    core.batch_queue = deque()
    result = core.omni_code2wav_boundary([RID2], REVISION)
    assert result["evidence"]["request_state_absent"] is True
    core.batch_queue = deque([object()])
    with pytest.raises(RuntimeError, match="native_boundary_changed_or_pending"):
        core.omni_code2wav_boundary([RID2], REVISION)


def test_talker_routes_keep_async_scheduling_disabled(routing):
    _worker, core = routing.build(1, routing.wrapper)
    core.vllm_config.scheduler_config.async_scheduling = True
    with pytest.raises(RuntimeError, match="stage_capture_execution_policy:async_scheduling"):
        core.omni_capture_talker_component([RID], routing.binding)
