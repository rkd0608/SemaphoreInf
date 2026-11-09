"""Actual native/worker RPC methods through pinned UniProc; no serving image or CUDA."""

import enum
import importlib.util
import sys
from dataclasses import asdict
from functools import cached_property
from types import SimpleNamespace
from unittest.mock import Mock

import pytest

from infra.engine.tests.test_executor_future_ownership import execution as execution
from infra.engine.tests.test_quiesce import source_methods
from infra.engine.tests.test_stage0_state_codec import codec as codec
from infra.engine.tests.test_stage0_state_codec import state
from infra.engine.tests.test_state_inventory import MODEL, ast_module

torch = pytest.importorskip("torch")


@pytest.fixture
def capture(source, vllm_source, codec, execution, output_ownership, monkeypatch):
    model_module = ast_module(
        source,
        MODEL + "minicpmo_4_5_omni.py",
        {
            "MiniCPMO45OmniForConditionalGeneration",
            "_MiniCPMO45PendingSamples",
            "_generator_rewind",
        },
        "vllm_omni.model_executor.models.minicpmo_4_5.minicpmo_4_5_omni",
        monkeypatch,
        scope={
            "nn": torch.nn,
            "SupportsMultiModal": type("SupportsMultiModal", (), {}),
            "SupportsPP": type("SupportsPP", (), {}),
            "SupportsMRoPE": type("SupportsMRoPE", (), {}),
            "cached_property": cached_property,
            "MULTIMODAL_REGISTRY": SimpleNamespace(
                register_processor=lambda *a, **kw: lambda cls: cls
            ),
            "MiniCPMO45OmniLLMMultiModalProcessor": object,
            "MiniCPMO45OmniLLMProcessingInfo": object,
            "MiniCPMO45OmniLLMDummyInputsBuilder": object,
        },
    )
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
    monkeypatch.setitem(sys.modules, "vllm_omni.worker.async_output_ownership", output_ownership)
    name = "vllm_omni.worker.stage0_capture"
    spec = importlib.util.spec_from_file_location(
        name, source / "vllm_omni/worker/stage0_capture.py"
    )
    module = importlib.util.module_from_spec(spec)
    monkeypatch.setitem(sys.modules, name, module)
    spec.loader.exec_module(module)
    worker_class = source_methods(
        source, "vllm_omni/worker/base.py", "OmniGPUWorkerBase", {"capture_stage0_component"}
    )
    core_class = source_methods(
        source,
        "vllm_omni/engine/stage_engine_core_proc.py",
        "StageEngineCoreProc",
        {"omni_capture_stage0_component", "_require_idle_local_state_control"},
    )
    worker, core = worker_class(), core_class()
    model = model_module.MiniCPMO45OmniForConditionalGeneration.__new__(
        model_module.MiniCPMO45OmniForConditionalGeneration
    )
    torch.nn.Module.__init__(model)
    model.model_stage = "llm"
    helper = codec.stage.MiniCPMO45Stage0DuplexRuntime.__new__(
        codec.stage.MiniCPMO45Stage0DuplexRuntime
    )
    helper.sessions, helper._prefetched_vision = {codec.binding.session_id: state(codec)}, {}
    helper.thinker = SimpleNamespace(
        apm=SimpleNamespace(
            layers=[object(), object()],
            config=SimpleNamespace(d_model=8, encoder_attention_heads=2),
            embed_positions=SimpleNamespace(weight=torch.empty(32, 8)),
        ),
        _duplex_audio_kv_page_positions=lambda: 8,
    )
    model._minicpmo45_duplex_data_plane_helper = helper
    model._minicpmo45_duplex_request_sessions = {
        "duplex-s.bmF0aXZlLXRlc3Qtc2Vzc2lvbg.e.1.r.stage0": codec.binding.session_id
    }
    model._minicpmo45_duplex_pending_samples = None
    # A settled duplex idle point: the turn is closed and the latest unit ended with `listen`.
    listen = 8
    model._minicpmo45_native_duplex_token_ids_cache = {"listen_token_id": listen}
    idle = helper.sessions[codec.binding.session_id]
    idle.current_turn_ended = True
    idle.pending_terminator_token = idle.last_terminator_token = listen
    config = SimpleNamespace(
        model_config=SimpleNamespace(
            stage_id=0,
            session_mode="duplex",
            use_v2_model_runner=False,
            duplex_max_sessions=1,
            enforce_eager=True,
            revision=codec.binding.model_revision,
            hf_text_config=SimpleNamespace(hidden_size=4, vocab_size=100),
        ),
        scheduler_config=SimpleNamespace(async_scheduling=False, max_num_seqs=1),
        parallel_config=SimpleNamespace(
            tensor_parallel_size=1, pipeline_parallel_size=1, data_parallel_size=1
        ),
    )
    worker.vllm_config, worker.rank = config, 0
    worker.model_runner = SimpleNamespace(
        model=model,
        requests={"duplex-s.bmF0aXZlLXRlc3Qtc2Vzc2lvbg.e.1.r.stage0": object()},
        input_batch=SimpleNamespace(
            req_id_to_index={"duplex-s.bmF0aXZlLXRlc3Qtc2Vzc2lvbg.e.1.r.stage0": 0}
        ),
        execute_model_state=None,
    )
    worker._async_output_registry = output_ownership.OutputWorkRegistry()
    worker.synchronize_device = Mock()
    worker.execute_model = execution.driver.execute_model
    core.vllm_config, core.model_executor = config, execution.executor
    execution.executor.driver_worker = worker
    core.scheduler = SimpleNamespace(
        requests={"duplex-s.bmF0aXZlLXRlc3Qtc2Vzc2lvbg.e.1.r.stage0": object()},
        pause_state=pause.PauseState.PAUSED_ALL,
    )
    core.batch_queue, core.batch_queue_size = None, 1
    core.is_scheduler_paused = lambda: core.scheduler.pause_state != pause.PauseState.UNPAUSED
    core.has_work = Mock(return_value=False)
    binding = asdict(codec.binding)
    binding["audio_kv_dimensions"] = list(binding["audio_kv_dimensions"])
    return SimpleNamespace(
        api=module,
        worker=worker,
        core=core,
        model=model,
        helper=helper,
        config=config,
        binding=binding,
        codec=codec,
        execution=execution,
        pause=pause.PauseState,
    )


def run(c):
    return c.core.omni_capture_stage0_component(
        ["duplex-s.bmF0aXZlLXRlc3Qtc2Vzc2lvbg.e.1.r.stage0"], c.binding
    )


def test_capture_uses_actual_native_uniproc_worker_codec_and_preserves_resident_state(capture):
    c = capture
    scheduler_requests = c.core.scheduler.requests.copy()
    worker_requests = c.worker.model_runner.requests.copy()
    source_state = c.helper.sessions[c.codec.binding.session_id]
    result = run(c)
    restored = c.codec.api.stage_stage0_restore(result["component"], binding=c.codec.binding)
    assert restored.prepared_append_identity == source_state.prepared_append_identity
    assert c.helper.sessions[c.codec.binding.session_id] is source_state
    assert c.core.scheduler.requests == scheduler_requests
    assert c.worker.model_runner.requests == worker_requests
    assert c.worker.model_runner.input_batch.req_id_to_index == {
        "duplex-s.bmF0aXZlLXRlc3Qtc2Vzc2lvbg.e.1.r.stage0": 0
    }
    assert all(
        result[key] is False
        for key in ("checkpoint_supported", "target_installed", "admission_eligible")
    )
    c.worker.synchronize_device.assert_called_once()


@pytest.mark.parametrize(
    "fault",
    [
        "unpaused",
        "wait_pause",
        "pending_native_work",
        "batch",
        "unrelated",
        "async",
        "pin",
        "parallel",
        "text",
    ],
)
def test_invalid_native_boundary_refuses_before_worker_capture(capture, fault):
    c = capture
    if fault == "unpaused":
        c.core.scheduler.pause_state = c.pause.UNPAUSED
    elif fault == "wait_pause":
        c.core.scheduler.pause_state = c.pause.PAUSED_NEW
    elif fault == "pending_native_work":
        c.core.has_work.return_value = True
    elif fault == "batch":
        c.core.batch_queue = []
    elif fault == "unrelated":
        c.core.scheduler.requests["other"] = object()
    elif fault == "async":
        c.config.scheduler_config.async_scheduling = True
    elif fault == "pin":
        c.config.model_config.revision = None
    elif fault == "parallel":
        c.config.parallel_config.tensor_parallel_size = 2
    else:
        c.config.model_config.hf_text_config.hidden_size = 8
    with pytest.raises(RuntimeError, match=r"stage0_capture|idle_local_pause"):
        run(c)
    c.worker.synchronize_device.assert_not_called()


@pytest.mark.parametrize(
    "fault",
    ["samples", "execute", "vision", "session", "request_map", "audio", "rank", "output", "turn"],
)
def test_worker_refuses_unsettled_or_wrong_owner_without_mutating_source(capture, fault):
    c = capture
    if fault == "samples":
        c.model._minicpmo45_duplex_pending_samples = object()
    elif fault == "execute":
        c.worker.model_runner.execute_model_state = object()
    elif fault == "vision":
        c.helper._prefetched_vision["inflight"] = object()
    elif fault == "session":
        c.helper.sessions["other"] = object()
    elif fault == "request_map":
        c.model._minicpmo45_duplex_request_sessions[
            "duplex-s.bmF0aXZlLXRlc3Qtc2Vzc2lvbg.e.1.r.stage0"
        ] = "other"
    elif fault == "audio":
        c.helper.thinker.apm.config.d_model = 16
    elif fault == "rank":
        c.worker.rank = 1
    elif fault == "output":
        c.worker._async_output_registry.fail()
    else:
        c.helper.sessions[c.codec.binding.session_id].current_turn_ended = False
    with pytest.raises(RuntimeError, match=r"stage0_capture|output_work"):
        run(c)
    c.worker.synchronize_device.assert_not_called()


@pytest.mark.parametrize(
    "fault", ["state", "slots", "requests", "helper", "config", "binding", "dims", "session_added"]
)
def test_owner_change_at_device_fence_refuses(capture, fault):
    c = capture

    def change():
        if fault == "state":
            c.helper.sessions[c.codec.binding.session_id] = state(c.codec)
        elif fault == "slots":
            c.worker.model_runner.input_batch.req_id_to_index[
                "duplex-s.bmF0aXZlLXRlc3Qtc2Vzc2lvbg.e.1.r.stage0"
            ] = 1
        elif fault == "requests":
            c.worker.model_runner.requests["duplex-s.bmF0aXZlLXRlc3Qtc2Vzc2lvbg.e.1.r.stage0"] = (
                object()
            )
        elif fault == "helper":
            c.model._minicpmo45_duplex_data_plane_helper = object()
        elif fault == "config":
            c.config.model_config.revision = "changed"
        elif fault == "binding":
            c.binding["profile_sha256"] = "b" * 64
        elif fault == "dims":
            c.binding["audio_kv_dimensions"][0] = 3
        else:
            c.helper.sessions["other"] = object()

    c.worker.synchronize_device.side_effect = change
    with pytest.raises(RuntimeError, match="stage0_capture"):
        run(c)


def test_retained_future_blocks_capture_until_actual_retirement(capture):
    c = capture
    # Actual native Future ownership cannot be replaced with a successful completion bit.
    future = c.execution.executor.execute_model(object(), non_block=True)
    with pytest.raises(RuntimeError, match="executor_future"):
        run(c)
    del future
    assert run(c)["scope"] == "stage0_host_component_only"


@pytest.mark.parametrize("fault", ["claim", "digest", "identity", "extra"])
def test_invalid_private_reply_cannot_be_promoted_or_published(capture, fault):
    c = capture
    result = run(c)
    if fault == "claim":
        result["checkpoint_supported"] = True
    elif fault == "digest":
        result["component"] += b"changed"
    elif fault == "identity":
        result["stage_id"] = 1
    else:
        result["unknown"] = True
    with pytest.raises(RuntimeError, match="stage0_capture"):
        c.api.validate_capture_result(result, c.binding)
