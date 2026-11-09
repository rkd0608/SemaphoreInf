"""Release census accepts only source-derived identities (v0.54 H100 refusals, CPU only)."""

import ast
import sys
from collections import OrderedDict
from types import SimpleNamespace

import pytest

from infra.engine.tests.test_finished_model_state import talker as talker
from infra.engine.tests.test_idle_sampling_processors import sampling as sampling
from infra.engine.tests.test_idle_worker_feedback import feedback as feedback
from infra.engine.tests.test_session_release import release as release
from infra.engine.tests.test_session_release import worker as worker
from infra.engine.tests.test_session_release import worker_module as worker_module
from infra.engine.tests.test_state_inventory import inspection as inspection
from infra.engine.tests.test_vocoder_prompt_retirement import model as model
from infra.engine.tests.test_vocoder_prompt_retirement import seed

PROCESSORS = "vllm_omni.model_executor.stage_input_processors.minicpmo_4_5_omni"


def sender(*_args, **_kwargs):
    """Stand-in identity for the pinned tts2code2wav_async_chunk function."""


@pytest.fixture
def processors(monkeypatch):
    module = SimpleNamespace(tts2code2wav_async_chunk=sender)
    monkeypatch.setitem(sys.modules, PROCESSORS, module)
    return module


def _function_defined(path, name) -> bool:
    tree = ast.parse(path.read_text())
    return any(isinstance(n, ast.FunctionDef) and n.name == name for n in tree.body)


def test_verifier_imports_the_pinned_sender_module(source):
    """v0.54 H100: every stage refused chunk_adapter:ImportError (module is *_omni)."""
    path = source / (PROCESSORS.replace(".", "/") + ".py")
    assert _function_defined(path, "tts2code2wav_async_chunk")
    assert not (source / "vllm_omni/model_executor/stage_input_processors/minicpmo_4_5.py").exists()
    text = (source / "vllm_omni/engine/session_release.py").read_text()
    assert PROCESSORS in text and "stage_input_processors import minicpmo_4_5 " not in text


def _core(adapter):
    return SimpleNamespace(scheduler=SimpleNamespace(chunk_transfer_adapter=adapter))


def _adapter(callback):
    return SimpleNamespace(
        custom_process_next_stage_input_func=callback,
        custom_process_next_stage_input_batch_func=None,
    )


@pytest.mark.parametrize("callback", [None, sender])
def test_chunk_adapter_accepts_only_the_pinned_sender(release, processors, callback):
    release._inspect_chunk_adapter(_core(_adapter(callback)))


def test_chunk_adapter_refuses_another_callback(release, processors):
    with pytest.raises(RuntimeError, match=r"^session_release:chunk_custom_callback$"):
        release._inspect_chunk_adapter(_core(_adapter(lambda *a: None)))


def test_stage1_sender_is_the_configured_async_chunk_builder(source):
    """With async_chunk, stage 1's runner loads tts2code2wav_async_chunk from the pipeline."""
    pipeline = (source / "vllm_omni/model_executor/models/minicpmo_4_5/pipeline.py").read_text()
    assert (
        'async_chunk_process_next_stage_input_func=f"{_PROC}.tts2code2wav_async_chunk"' in pipeline
    )
    config = (source / "vllm_omni/config/stage_config.py").read_text()
    assert "if async_chunk and ps.async_chunk_process_next_stage_input_func:" in config
    path = source / (PROCESSORS.replace(".", "/") + ".py")
    assert not _function_defined(path, "tts2code2wav_async_chunk_batch")
    # Its per-request state goes to the caller's request_payload/code_prompt_token_ids,
    # which the worker runtime aliases to maps its own payload census already observes.
    transport = source / "vllm_omni/distributed/omni_connectors/model_runner"
    text = (transport / "omni_connector_payload_transport.py").read_text()
    assert "return self._send_side_request_payload" in text
    assert "return self._code_prompt_token_ids" in text
    runtime = (transport / "omni_connector_runtime.py").read_text()
    assert '"_send_side_request_payload",' in runtime and '"_code_prompt_token_ids",' in runtime


def _retired_worker(worker, stage):
    worker.vllm_config.model_config.stage_id = stage
    worker.model_runner.model = worker.models[stage]
    if stage == 2:
        seed(worker.models[2])
    worker.retire_finished_session_owners(["finished"])
    return worker


def test_stage1_worker_accepts_the_configured_sender(worker_module, worker, processors):
    runner = _retired_worker(worker, 1).model_runner
    runner._custom_process_func, runner._custom_process_batch_func = sender, None
    assert worker.verify_session_owner_absence(["finished"], {})["worker_session_owners_absent"]


@pytest.mark.parametrize(
    "stage,callback,batch",
    [(1, "other", None), (1, "sender", "other"), (0, "sender", None), (2, "sender", None)],
)
def test_worker_refuses_any_other_sender_layout(
    worker_module, worker, processors, stage, callback, batch
):
    other = lambda *a: None  # noqa: E731
    runner = _retired_worker(worker, stage).model_runner
    runner._custom_process_func = sender if callback == "sender" else other
    runner._custom_process_batch_func = other if batch else None
    with pytest.raises(RuntimeError, match="worker_custom_callback"):
        worker.verify_session_owner_absence(["finished"], {})


def _vocoder(model, worker_module, *pairs, normalized=None):
    model._default_prompt_id = "HT_ref_audio"
    type(model)._default_prompt_wav = property(lambda self: "/model/assets/default.wav")
    model._default_prompt_normalized = normalized
    model.backend._prompt_features = {pair: object() for pair in pairs}
    model.backend._setup_cache = OrderedDict(((pair, 64), object()) for pair in pairs)
    for key in ("_prompt_features", "_setup_cache"):
        worker_module._vocoder_cache_default_only(model, model.backend, key)


NORMALIZED = (
    "/tmp/prompts/default-ref-0123456789abcdef01234567-24000.wav",
    "default-ref-0123456789abcdef01234567-24000",
)


def test_both_model_derived_default_voices_are_accepted(model, worker_module):
    """v0.54 H100: startup precapture caches the normalized default as default-ref-*."""
    _vocoder(model, worker_module)
    _vocoder(model, worker_module, ("HT_ref_audio", "/model/assets/default.wav"))
    _vocoder(
        model,
        worker_module,
        ("HT_ref_audio", "/model/assets/default.wav"),
        (NORMALIZED[1], NORMALIZED[0]),
        normalized=NORMALIZED,
    )


@pytest.mark.parametrize(
    "pair,normalized",
    [
        ((NORMALIZED[1], NORMALIZED[0]), None),  # not memoized by this model
        ((NORMALIZED[1], "/elsewhere/default.wav"), NORMALIZED),  # right id, wrong file
        (("default-ref-ffffffffffffffffffffffff-24000", NORMALIZED[0]), NORMALIZED),  # prefix only
        (("HT_ref_audio", "/session/voice.wav"), NORMALIZED),  # configured id, other file
        (("runtime-ref-0123456789abcdef01234567-24000", "/tmp/x.wav"), NORMALIZED),
    ],
)
def test_any_other_voice_identity_still_refuses(model, worker_module, pair, normalized):
    with pytest.raises(RuntimeError, match=r"^session_release:nondefault_vocoder_cache$"):
        _vocoder(model, worker_module, pair, normalized=normalized)
