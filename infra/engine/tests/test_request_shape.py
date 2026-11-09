"""Value-free native request shape diagnostic under a paused local core (stages 1 and 2 review)."""

import enum
import json
from collections import deque
from types import SimpleNamespace
from unittest.mock import Mock

import pytest

from infra.engine.tests.test_quiesce import source_methods
from infra.engine.tests.test_state_inventory import ast_module

torch = pytest.importorskip("torch")
RID = "duplex-s.bmF0aXZlLXRlc3Qtc2Vzc2lvbg.e.1.r.stage0"
SECRET_TOKENS = [151000, 4242, 31337]


@pytest.fixture
def shape(source, vllm_source, monkeypatch):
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
    import importlib.util
    import sys

    name = "vllm_omni.core.sched.request_shape"
    spec = importlib.util.spec_from_file_location(
        name, source / "vllm_omni/core/sched/request_shape.py"
    )
    module = importlib.util.module_from_spec(spec)
    monkeypatch.setitem(sys.modules, name, module)
    spec.loader.exec_module(module)
    request_class = ast_module(
        vllm_source, "vllm/v1/request.py", {"Request"}, "shape_native_request", monkeypatch
    ).Request
    request = request_class.__new__(request_class)
    status = enum.IntEnum("RequestStatus", ["WAITING_FOR_STREAMING_REQ", "RUNNING"])
    vars(request).update(
        request_id=RID,
        prompt_token_ids=list(SECRET_TOKENS),
        prompt_embeds=torch.zeros(3, 768, dtype=torch.bfloat16),
        num_computed_tokens=89,
        resumable=True,
        status=status.WAITING_FOR_STREAMING_REQ,
        streaming_queue=deque(),
        additional_information={"reference_wav_path": "/private/user/voice.wav", "codes": [1, 2]},
        sampling_params=SimpleNamespace(seed=987654321, temperature=0.7, stop=["private"]),
    )
    core_class = source_methods(
        source,
        "vllm_omni/engine/stage_engine_core_proc.py",
        "StageEngineCoreProc",
        {"omni_describe_native_requests", "_require_idle_local_state_control"},
    )
    core = core_class()
    core.vllm_config = SimpleNamespace(
        model_config=SimpleNamespace(stage_id=1, hf_text_config=SimpleNamespace(vocab_size=151748)),
        parallel_config=SimpleNamespace(
            tensor_parallel_size=1, pipeline_parallel_size=1, data_parallel_size=1
        ),
    )
    core.scheduler = SimpleNamespace(
        requests={RID: request}, pause_state=pause.PauseState.PAUSED_ALL
    )
    core.is_scheduler_paused = lambda: core.scheduler.pause_state != pause.PauseState.UNPAUSED
    core.has_work = Mock(return_value=False)
    return SimpleNamespace(core=core, pause=pause.PauseState)


def test_shape_names_fields_and_extents_without_any_values(shape):
    report = shape.core.omni_describe_native_requests([RID])
    text = json.dumps(report)
    assert report["scope"] == "native_request_shape_diagnostic" and report["stage_id"] == 1
    for secret in ("151000", "4242", "31337", "voice.wav", "private", "987654321", "0.7"):
        assert secret not in text
    fields = report["requests"][0]["fields"]
    assert fields["prompt_token_ids"] == {"kind": "list", "length": 3, "item_kinds": ["int"]}
    assert fields["prompt_embeds"] == {"kind": "tensor", "dtype": "bfloat16", "shape": [3, 768]}
    assert fields["num_computed_tokens"] == {"kind": "int", "value": 89}
    assert fields["resumable"] == {"kind": "bool", "value": True}
    assert fields["status"]["name"] == "WAITING_FOR_STREAMING_REQ"
    assert sorted(fields["additional_information"]["fields"]) == ["codes", "reference_wav_path"]
    assert fields["additional_information"]["fields"]["reference_wav_path"] == {
        "kind": "str",
        "length": 23,
    }
    assert sorted(fields["sampling_params"]["fields"]) == ["seed", "stop", "temperature"]
    assert report["requests"][0]["prompt_token_bounds"] == {
        "checked": True,
        "length": 3,
        "below_text_vocab": True,
        "below_int31": True,
    }


def test_shape_requires_the_paused_core_and_only_selected_requests(shape):
    shape.core.scheduler.pause_state = shape.pause.UNPAUSED
    with pytest.raises(RuntimeError, match="scheduler_inventory_requires_idle_local_pause"):
        shape.core.omni_describe_native_requests([RID])
    shape.core.scheduler.pause_state = shape.pause.PAUSED_ALL
    shape.core.scheduler.requests["other"] = object()
    with pytest.raises(RuntimeError, match="request_shape_unrelated_requests"):
        shape.core.omni_describe_native_requests([RID])


def test_shape_reports_absent_requests(shape):
    shape.core.scheduler.requests = {}
    assert shape.core.omni_describe_native_requests([RID])["requests"] == [{"present": False}]
