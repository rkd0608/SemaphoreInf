"""Talker (stage 1) and Code2Wav (stage 2) request components (ADR-055) on CPU.

The native ``Request``, ``SamplingParams`` and ``CachedRequestState`` are the reviewed vLLM sources;
``OmniRequest`` is the engine's own class. Requests and buffers mirror the shapes observed on exact
H100 hardware (stage12-native-request-shapes-20261107.md). The routes run the actual worker and core
methods through the in-process ``UniProcExecutor``.
"""

import base64
import hashlib
import importlib.util
import struct
import sys
from concurrent.futures import Future
from types import MethodType, SimpleNamespace
from typing import Any
from unittest.mock import Mock

import pytest

from infra.engine.tests.test_quiesce import source_methods
from infra.engine.tests.test_request_state import capture as capture
from infra.engine.tests.test_request_state import census as census
from infra.engine.tests.test_request_state import codec as codec
from infra.engine.tests.test_request_state import execution as execution
from infra.engine.tests.test_request_state import inspection as inspection
from infra.engine.tests.test_request_state import kv as kv
from infra.engine.tests.test_request_state import native_allocator as native_allocator
from infra.engine.tests.test_request_state import request_state as request_state
from infra.engine.tests.test_request_state import target as target
from infra.engine.tests.test_state_inventory import ast_module
from infra.engine.tests.test_talker_capture_routing import routing as routing
from infra.engine.tests.test_talker_state_component import (  # noqa: F401  (fixtures)
    RID,
    codec_state_cls,
    live,
    talker_codec,
)

msgspec = pytest.importorskip("msgspec")
torch = pytest.importorskip("torch")
SESSION = "native-test-session"
REVISION = "eb4141de24550a3a1a4082f718be58f46b761728"
# Stage0 component of the request_state fixture under a fixed seed and arrival time, produced by
# the v0.46 (patch 47) codec. The stage profiles must leave Stage0 bytes unchanged.
STAGE0_GOLDEN = "971c28c9de5665785721a3226fd2bdbc46f8e7d4d414302bc8d3528af3908b7c"


def extend_status(cls, name: str, value: int) -> None:
    """What vllm_omni.patch does with aenum.extend_enum for the omni-only waiting statuses."""
    if hasattr(cls, name):
        return
    member = int.__new__(cls, value)
    member._name_, member._value_ = name, value
    member._sort_order_ = len(cls._member_names_)
    cls._member_map_[name] = member
    cls._value2member_map_[value] = member
    cls._member_names_.append(name)
    type.__setattr__(cls, name, member)


def _load(source, name: str, path: str, monkeypatch):
    spec = importlib.util.spec_from_file_location(name, source / path)
    module = importlib.util.module_from_spec(spec)
    monkeypatch.setitem(sys.modules, name, module)
    spec.loader.exec_module(module)
    return module


@pytest.fixture
def stage12(request_state, routing, source, vllm_source, output_ownership, monkeypatch):
    r = request_state

    def stub(name):
        return type(name, (), {})

    omni = ast_module(
        source,
        "vllm_omni/request.py",
        {"OmniRequest"},
        "vllm_omni.request",
        monkeypatch,
        scope={
            "Request": r.native.Request,
            "PromptEmbedsPayload": stub("PromptEmbedsPayload"),
            "AdditionalInformationPayload": stub("AdditionalInformationPayload"),
            "OmniEngineCoreRequest": stub("OmniEngineCoreRequest"),
        },
    )
    extend_status(r.native.RequestStatus, "WAITING_FOR_CHUNK", -1)
    buffers = _load(
        source, "vllm_omni.worker.request_buffer", "vllm_omni/worker/request_buffer.py", monkeypatch
    )

    class Base:
        def __init__(self, config):
            self.vllm_config = config
            self.driver_worker = config.driver

    def run_method(worker, name, args, kwargs):
        return getattr(worker, name)(*args, **kwargs)

    uniproc = ast_module(
        vllm_source,
        "vllm/v1/executor/uniproc_executor.py",
        {"UniProcExecutor", "AsyncOutputFuture"},
        "vllm.v1.executor.uniproc_executor",
        monkeypatch,
        scope={
            "Executor": Base,
            "Future": Future,
            "Any": Any,
            "run_method": run_method,
            "AsyncModelRunnerOutput": output_ownership.AsyncModelRunnerOutput,
        },
    )
    _load(
        source,
        "vllm_omni.engine.executor_ownership",
        "vllm_omni/engine/executor_ownership.py",
        monkeypatch,
    )
    _load(
        source, "vllm_omni.worker.stage0_capture", "vllm_omni/worker/stage0_capture.py", monkeypatch
    )
    plans = SimpleNamespace(make_capture_plan=Mock(), _runner_views=Mock(), recheck=Mock())
    plans.make_capture_plan.side_effect = lambda scheduler, request_id: (
        {"request_id": request_id},
        plans.recheck,
    )
    ar_kv = SimpleNamespace(
        make_capture_plan=plans.make_capture_plan, _runner_views=plans._runner_views
    )
    monkeypatch.setitem(sys.modules, "vllm_omni.worker.ar_kv_codec", ar_kv)
    worker_class = source_methods(
        source,
        "vllm_omni/worker/base.py",
        "OmniGPUWorkerBase",
        {"capture_talker_request_component", "capture_code2wav_request_component"},
    )
    core_class = source_methods(
        source,
        "vllm_omni/engine/stage_engine_core_proc.py",
        "StageEngineCoreProc",
        {"omni_capture_talker_request_component", "omni_capture_code2wav_request_component"},
    )
    return SimpleNamespace(
        r=r,
        api=r.api,
        omni=omni,
        buffers=buffers,
        routing=routing,
        uniproc=uniproc,
        plans=plans,
        worker_class=worker_class,
        core_class=core_class,
        talker_binding=dict(routing.binding),
        code2wav_binding={
            "session_id": SESSION,
            "profile_sha256": routing.binding["profile_sha256"],
            "model_revision": REVISION,
            "num_audio_tokens": routing.binding["num_audio_tokens"],
        },
    )


def session_config():
    return {
        "instructions": "be kind to the caller",
        "voice": "default",
        "ref_audio": None,
        "temperature": 0.7,
        "modalities": ["text", "audio"],
        "extra_body": {"window": {"mode": "off", "sizes": (4, 8)}},
    }


def reference_voice():
    return [((i % 13) - 6) / 7.0 for i in range(96)]


def runtime_config():
    data = base64.b64encode(struct.pack("<96f", *reference_voice())).decode()
    return {
        "instructions": "be kind to the caller",
        "ref_audio_data": data,
        "ref_audio_sample_rate_hz": 16000,
        "duplex_stage_sampling_params": {"0": {"temperature": 0.7}, "1": {"min_tokens": 0}},
        "duplex_window_config": {"sliding_window_mode": "off"},
    }


def talker_native_buffer(seq: int) -> dict:
    """The llm2tts payload the scheduler keeps on the stage-1 request (H100 shape)."""
    return {
        "global_request_id": [RID],
        "ids": {"prompt": list(range(1, 41)), "output": [5, 6, 7], "tts": [8]},
        "prompt_token_ids": list(range(1, 41)),
        "llm_output_token_ids": [5, 6, 7],
        "llm_output_text": ["a private reply"],
        "stream_output": True,
        "native_duplex": True,
        "meta": {
            "native_duplex_segment_text": "a private reply",
            "override_keys": ["llm_output_text", ["meta", "native_duplex_segment_text"]],
            "turn_eos_token_id": 151704,
            "turn_start": False,
            "ref_audio_sr": 16000,
            "turn_end": True,
            "turn_text_ends_sentence": True,
            "next_stage_prompt_len": 6,
            "next_stage_generation_tokens": 256,
            "streaming_condition_seq": seq,
            "streaming_prompt_recompute": False,
        },
        "duplex": {
            "data_plane": True,
            "session_id": SESSION,
            "epoch": 1,
            "turn_id": 4,
            "session_config": session_config(),
            "runtime_config": runtime_config(),
        },
        "codes": {"ref": reference_voice()},
        "hidden_states": {"tts": [[0.25 * i for i in range(12)]]},
    }


def talker_worker_buffer(native: dict) -> dict:
    """The runner's merged copy: residue, runner stamps and the Talker preprocess result."""
    merged = {key: dict(value) if type(value) is dict else value for key, value in native.items()}
    merged["meta"].update(
        segment_end=True, replace_streaming_prompt=True, num_processed_tokens=0, resumable=True
    )
    merged["codes"]["audio"] = torch.empty(0, dtype=torch.long)
    merged.update(
        request_id=RID,
        duplex_token_offset=8,
        duplex_prompt_len=6,
        _omni_prompt_len=6,
        _omni_num_computed_tokens=8,
        _omni_is_prefill=False,
        _omni_max_tokens=8192,
        _omni_seed=42,
        audio_state={
            "finished": True,
            "step": 3,
            "max_tokens": 256,
            "min_tokens": 0,
            "turn_end_drain": 2,
            "recent_codes": torch.arange(16),
        },
        generated_len=3,
    )
    return merged


def talker(s, *, seq: int = 4):
    r = s.r
    params = r.sampling.SamplingParams(
        temperature=0.8,
        seed=42,
        max_tokens=8192,
        min_tokens=0,
        top_k=25,
        top_p=0.85,
        repetition_penalty=1.05,
        stop_token_ids=[31],
        detokenize=False,
    )
    request = s.omni.OmniRequest(RID, [0] * 6, params, None, resumable=True, external_req_id=RID)
    request.append_output_token_ids([11, 12, 13])
    request._output_token_ids.clear()  # A resumable stop keeps the codec ids in the token frontier.
    request.num_computed_tokens = 8
    request.status = r.native.RequestStatus.WAITING_FOR_STREAMING_REQ
    request._omni_segment_generation = 2
    request.async_tokens_to_discard = 0
    request.drop_stale_output = True
    request.stop_reason = 31
    native = talker_native_buffer(seq)
    request.model_intermediate_buffer = native
    generator = torch.Generator().manual_seed(42)
    torch.rand(7, generator=generator)  # RANDOM_SEED sampling has advanced the request generator.
    cached = r.cached_api.CachedRequestState(
        RID, [0] * 6, [], params.clone(), generator, ([3, 4],), 8, [11, 12, 13]
    )
    worker = talker_worker_buffer(native)
    cached.additional_information_cpu = worker
    cached.prompt_embeds_cpu = None
    runner = SimpleNamespace(
        device=torch.device("cpu"), requests={RID: cached}, model_intermediate_buffer={RID: worker}
    )
    shared = [session_config(), runtime_config(), reference_voice(), 16000]
    return SimpleNamespace(
        request=request, cached=cached, runner=runner, worker=worker, shared=shared
    )


def code2wav(s, *, finished: bool = True):
    r = s.r
    params = r.sampling.SamplingParams(temperature=0.0, max_tokens=65536, detokenize=True)
    request = s.omni.OmniRequest(
        RID,
        [0],
        params,
        None,
        resumable=True,
        external_req_id=RID,
        payload_sender_info={"host": "10.1.2.3", "zmq_port": 5599},
    )
    chunk = [20, 20, 20, 1, 2, 3, 4, 5, 6, 7]
    request.prompt_token_ids = chunk  # The chunk adapter replaces the prompt with each chunk.
    request.num_prompt_tokens = request.num_computed_tokens = len(chunk)
    request.status = r.native.RequestStatus.WAITING_FOR_CHUNK
    flag = torch.tensor(finished)
    meta = {
        "is_segment_finished": flag,
        "stream_finished": flag,
        "request_id": RID,
        "chunk_seq": 4,
        "cache_epoch": 2,
        "last_chunk": finished,
        "req_id": [RID],
        "left_context_size": 3,
        "replace_runtime_additional_information": True,
        "codec_chunk_frames": 7,
        "codec_left_context_frames": 3,
        "code_flat_numel": 10,
        "llm_output_text_utf8": torch.empty(0, dtype=torch.uint8),
        "duplex_turn_id": 4,
        "duplex_epoch": 1,
        "turn_end": finished,
        "tts_is_last_chunk": finished,
    }
    request.model_intermediate_buffer = {"meta": meta, "request_id": RID}
    worker = {
        "meta": {**meta, "num_processed_tokens": 0, "resumable": True},
        "request_id": RID,
        "generated_len": 0,
    }
    cached = r.cached_api.CachedRequestState(RID, list(chunk), [], params.clone(), None, (), 10, [])
    # GPUGenerationModelRunner replaces the cached prompt per chunk and never recomputes its
    # length: the cached request keeps the pre-warm length (H100 v0.47 refusal).
    cached.num_prompt_tokens = 1
    cached.additional_information_cpu = worker
    cached.prompt_embeds_cpu = None
    runner = SimpleNamespace(
        device=torch.device("cpu"), requests={RID: cached}, model_intermediate_buffer={RID: worker}
    )
    return SimpleNamespace(request=request, cached=cached, runner=runner, worker=worker)


def export(s, case, profile, binding=None):
    binding = binding or (s.talker_binding if profile == "talker" else s.code2wav_binding)
    return s.api.export_request_state(
        case.request,
        case.cached,
        case.runner,
        binding=binding,
        require_idle=lambda: None,
        profile=profile,
    )


def stage_talker(s, data, shared, **kwargs):
    return s.api.stage_request_restore(
        data, binding=s.talker_binding, block_ids=([],), profile="talker", shared=shared, **kwargs
    )


def stage_code2wav(s, data, endpoint, **kwargs):
    kwargs.setdefault("block_ids", ())
    return s.api.stage_request_restore(
        data, binding=s.code2wav_binding, profile="code2wav", endpoint=endpoint, **kwargs
    )


def same(a, b) -> bool:
    """Exact equality: types, key order, tensor dtype/shape/values and float bit patterns."""
    if type(a) is not type(b):
        return False
    if type(a) is torch.Tensor:
        return a.dtype == b.dtype and a.shape == b.shape and torch.equal(a, b)
    if type(a) is dict:
        return list(a) == list(b) and all(same(a[key], b[key]) for key in a)
    if type(a) in (list, tuple):
        return len(a) == len(b) and all(same(x, y) for x, y in zip(a, b, strict=True))
    if type(a) is float:
        return struct.pack("<d", a) == struct.pack("<d", b)
    return a == b


def refused(s, reason: str, call, *args, **kwargs) -> None:
    with pytest.raises(s.api.RequestStateError) as error:
        call(*args, **kwargs)
    assert str(error.value) == reason


def test_stage0_component_bytes_are_unchanged_by_the_stage_profiles(request_state):
    r = request_state
    r.request.arrival_time = 1234.5
    torch.manual_seed(1234)
    data = r.api.export_request_state(
        r.request, r.cached, r.runner, binding=r.t.c.binding, require_idle=lambda: None
    )
    assert hashlib.sha256(data).hexdigest() == STAGE0_GOLDEN


def test_talker_request_round_trips_exactly_with_its_seeded_generator(stage12):
    s = stage12
    case = talker(s)
    data = export(s, case, "talker")
    assert data.startswith(b"SEMARQ1\x01")
    staged = stage_talker(s, data, case.shared)
    request, cached = staged.request, staged.cached
    assert type(request) is s.omni.OmniRequest and staged.profile == "talker"
    assert request.request_id == RID and request.external_req_id == RID
    assert request.prompt_token_ids == [0] * 6 and request._all_token_ids == [0] * 6 + [11, 12, 13]
    assert request._output_token_ids == [] and staged.computed_tokens == 8
    assert request.drop_stale_output is True and request.stop_reason == 31
    assert request._omni_segment_generation == 2 and request.payload_sender_info is None
    assert same(request.model_intermediate_buffer, case.request.model_intermediate_buffer)
    assert (
        same(cached.additional_information_cpu, case.worker)
        and staged.intermediate is cached.additional_information_cpu
    )
    assert cached.output_token_ids == [11, 12, 13] and cached.num_computed_tokens == 8
    assert cached.block_ids == ([],) and cached.sampling_params.seed == 42
    s.api.verify_staged_request(staged, binding=s.talker_binding, device=torch.device("cpu"))
    # The restored generator continues the source stream instead of reseeding it.
    assert torch.equal(
        torch.rand(5, generator=cached.generator), torch.rand(5, generator=case.cached.generator)
    )
    # Advancing it is a change to the staged owner, which verification must see.
    refused(
        s,
        "request_staged_component_changed",
        s.api.verify_staged_request,
        staged,
        binding=s.talker_binding,
        device=torch.device("cpu"),
    )


def test_derived_config_and_reference_voice_never_enter_the_bytes(stage12):
    s = stage12
    case = talker(s)
    data = export(s, case, "talker")
    for secret in (b"be kind to the caller", runtime_config()["ref_audio_data"][:64].encode()):
        assert secret not in data
    voice = struct.pack(f"<{len(reference_voice())}d", *reference_voice())
    assert voice not in data
    plan = s.api.describe_request_component(data, binding=s.talker_binding, profile="talker")
    assert plan["profile"] == "talker" and plan["endpoint_rebind"] is False
    assert sorted(item["class"] for item in plan["shared"]) == [
        "asset",
        "asset",
        "derived",
        "derived",
    ]
    assert plan["sha256"] == data[-32:].hex()


@pytest.mark.parametrize(
    "change,reason",
    [
        (lambda shared: shared[:-1], "request_shared_value_missing:asset"),
        (
            lambda shared: [*shared[:1], {**shared[1], "instructions": "other"}, *shared[2:]],
            "request_shared_value_missing:derived",
        ),
        (
            lambda shared: [dict(reversed(shared[0].items())), *shared[1:]],
            "request_shared_value_missing:derived",
        ),
        (lambda shared: [*shared, {"unused": True}], "request_shared_value_unused"),
        (lambda shared: [*shared, shared[0]], "request_shared_value_unused"),
    ],
)
def test_supplied_shared_values_must_match_every_commitment_exactly(stage12, change, reason):
    s = stage12
    case = talker(s)
    data = export(s, case, "talker")
    refused(s, reason, stage_talker, s, data, change(case.shared))


@pytest.mark.parametrize(
    "mutate,reason",
    [
        (lambda c: c.worker.__setitem__("surprise", 1), "request_buffer_key:surprise"),
        (
            lambda c: c.worker["audio_state"].__setitem__("_gpu_slot", 0),
            "request_buffer_key:audio_state._gpu_slot",
        ),
        (
            lambda c: c.worker["meta"].__setitem__("new_flag", True),
            "request_buffer_key:meta.new_flag",
        ),
        (lambda c: c.worker.__setitem__("generated_len", "3"), "request_buffer_step:generated_len"),
        (
            lambda c: c.request.model_intermediate_buffer.__setitem__(
                "global_request_id", ["other"]
            ),
            "request_buffer_identity:global_request_id",
        ),
        (
            lambda c: c.worker["duplex"].__setitem__("session_id", "other"),
            "request_buffer_identity:duplex.session_id",
        ),
        (
            lambda c: c.worker["meta"].__setitem__("streaming_condition_seq", 5),
            "request_buffer_unsettled:meta.streaming_condition_seq",
        ),
        (
            lambda c: [
                buffer["meta"].__setitem__("streaming_condition_seq", [4])
                for buffer in (c.worker, c.request.model_intermediate_buffer)
            ],
            "request_buffer_unsettled:meta.streaming_condition_seq",
        ),
    ],
)
def test_talker_buffer_keys_identity_and_settledness_refuse_by_name(stage12, mutate, reason):
    s = stage12
    case = talker(s)
    mutate(case)
    refused(s, reason, export, s, case, "talker")


@pytest.mark.parametrize(
    "mutate,reason",
    [
        (
            lambda c, n: setattr(c.request, "status", n.RequestStatus.WAITING_FOR_CHUNK),
            "request_not_waiting_for_input",
        ),
        (lambda c, n: setattr(c.request, "_minicpmo45_window_units", []), None),
        (
            lambda c, n: setattr(c.request, "payload_sender_info", {"host": "h", "zmq_port": 1}),
            "request_unsupported_native_state",
        ),
        (lambda c, n: c.request._all_token_ids.append(40), "request_token_ids"),
        # The AR runners keep the cached prompt length exact; only Code2Wav's runner does not.
        (lambda c, n: setattr(c.cached, "num_prompt_tokens", 5), "request_worker_prompt_length"),
        (
            lambda c, n: setattr(c.request, "prompt_embeds", torch.zeros(6, 8)),
            "request_prompt_embeds_unsupported",
        ),
    ],
)
def test_talker_native_request_rules(stage12, mutate, reason):
    s = stage12
    case = talker(s)
    mutate(case, s.r.native)
    with pytest.raises(s.api.RequestStateError) as error:
        export(s, case, "talker")
    if reason is None:  # Stage0 window bookkeeping is not a Talker field.
        assert str(error.value).startswith("request_native_owner_fields:")
        assert "_minicpmo45_window_units" in str(error.value)
    else:
        assert str(error.value) == reason


def test_profiles_and_sessions_cannot_be_crossed(stage12):
    s = stage12
    r = s.r
    case = talker(s)
    data = export(s, case, "talker")
    refused(
        s,
        "request_component_digest",
        r.api.stage_request_restore,
        data,
        binding=r.t.c.binding,
        block_ids=([],),
    )
    refused(s, "request_component_digest", stage_code2wav, s, data, {"host": "h", "zmq_port": 1})
    other = {**s.talker_binding, "session_id": "another-session"}
    refused(
        s,
        "request_component_binding",
        s.api.stage_request_restore,
        data,
        binding=other,
        block_ids=([],),
        profile="talker",
        shared=case.shared,
    )
    stage0 = r.api.export_request_state(
        r.request, r.cached, r.runner, binding=r.t.c.binding, require_idle=lambda: None
    )
    refused(s, "request_component_digest", stage_talker, s, stage0, ())
    refused(
        s,
        "request_profile",
        s.api.stage_request_restore,
        data,
        binding=s.talker_binding,
        block_ids=([],),
        profile="stage9",
    )


def test_code2wav_request_rebinds_its_endpoint_and_never_copies_it(stage12):
    s = stage12
    case = code2wav(s)
    data = export(s, case, "code2wav")
    assert data.startswith(b"SEMARQ2\x01") and b"10.1.2.3" not in data
    plan = s.api.describe_request_component(data, binding=s.code2wav_binding, profile="code2wav")
    assert plan["endpoint_rebind"] is True and plan["shared"] == []
    refused(s, "request_connector_endpoint", stage_code2wav, s, data, None)
    refused(s, "request_connector_endpoint", stage_code2wav, s, data, {"host": "h"})
    refused(
        s,
        "request_target_block_ids",
        stage_code2wav,
        s,
        data,
        {"host": "h", "zmq_port": 1},
        block_ids=([],),
    )
    endpoint = {"host": "10.9.9.9", "zmq_port": 6001}
    staged = stage_code2wav(s, data, endpoint)
    request = staged.request
    assert request.payload_sender_info == endpoint and request.payload_sender_info is not endpoint
    assert request.prompt_token_ids == [
        20,
        20,
        20,
        1,
        2,
        3,
        4,
        5,
        6,
        7,
    ] and request._all_token_ids == [0]
    assert request.num_prompt_tokens == staged.computed_tokens == 10 and request.max_tokens == 65536
    assert staged.cached.generator is None and staged.cached.block_ids == ()
    chunk = [20, 20, 20, 1, 2, 3, 4, 5, 6, 7]
    assert staged.cached.num_prompt_tokens == 1 and staged.cached.prompt_token_ids == chunk
    assert same(request.model_intermediate_buffer, case.request.model_intermediate_buffer)
    assert same(staged.cached.additional_information_cpu, case.worker)
    # The two buffers share their flag tensors in the source; the restored ones do too.
    restored = staged.cached.additional_information_cpu["meta"]["is_segment_finished"]
    assert restored is request.model_intermediate_buffer["meta"]["is_segment_finished"]
    s.api.verify_staged_request(staged, binding=s.code2wav_binding, device=torch.device("cpu"))
    # The endpoint is not in the image; verification compares it with the one supplied at staging.
    request.payload_sender_info = {"host": "10.9.9.9", "zmq_port": 6002}
    refused(
        s,
        "request_staged_endpoint_changed",
        s.api.verify_staged_request,
        staged,
        binding=s.code2wav_binding,
        device=torch.device("cpu"),
    )


@pytest.mark.parametrize(
    "mutate,reason",
    [
        (lambda c, n: None, "request_buffer_unsettled:meta.is_segment_finished"),
        (
            lambda c, n: c.request.model_intermediate_buffer["meta"].__setitem__(
                "is_segment_finished", torch.tensor(True)
            ),
            "request_buffer_unsettled:meta.last_chunk",
        ),
    ],
)
def test_code2wav_requires_a_closed_segment(stage12, mutate, reason):
    s = stage12
    case = code2wav(s, finished=False)
    mutate(case, s.r.native)
    refused(s, reason, export, s, case, "code2wav")


@pytest.mark.parametrize(
    "mutate,reason",
    [
        (
            lambda c, n: setattr(c.request, "status", n.RequestStatus.WAITING_FOR_STREAMING_REQ),
            "request_not_waiting_for_input",
        ),
        (lambda c, n: setattr(c.request, "num_computed_tokens", 9), "request_computed_frontier"),
        (lambda c, n: setattr(c.cached, "num_prompt_tokens", True), "request_worker_prompt_length"),
        (lambda c, n: setattr(c.cached, "num_prompt_tokens", -1), "request_worker_prompt_length"),
        (
            lambda c, n: setattr(c.request, "payload_sender_info", None),
            "request_connector_endpoint",
        ),
        (
            lambda c, n: setattr(c.request, "payload_sender_info", {"host": "h", "zmq_port": 0}),
            "request_connector_endpoint",
        ),
        (
            lambda c, n: c.request.model_intermediate_buffer.__setitem__("ref_audio", [0.0]),
            "request_buffer_key:ref_audio",
        ),
        (
            lambda c, n: c.request.model_intermediate_buffer["meta"].__setitem__(
                "req_id", ["other"]
            ),
            "request_buffer_identity:meta.req_id",
        ),
    ],
)
def test_code2wav_native_request_rules(stage12, mutate, reason):
    s = stage12
    case = code2wav(s)
    mutate(case, s.r.native)
    refused(s, reason, export, s, case, "code2wav")


def _forge(s, data, profile, change):
    """Rewrite a valid image's node graph, then re-seal it so only the graph rules can refuse."""
    api = s.api
    magic = api.PROFILES[profile].magic
    image = msgspec.msgpack.decode(data[len(magic) : -32], type=api.RequestImage)
    change(image)
    body = magic + msgspec.msgpack.encode(image)
    return body + hashlib.sha256(body).digest()


def _find(node, predicate):
    if predicate(node):
        return node
    for child in node.items or ():
        found = _find(child, predicate)
        if found is not None:
            return found
    return None


def test_packed_lists_are_exact_and_only_canonical_forms_decode(stage12):
    s = stage12
    case = talker(s)
    row = [0.1, -0.0, 1e-300, 2.5e10, -7.25, 3.0, 0.3333333333333333, 1.0]
    case.worker["hidden_states"] = {"tts": [row]}
    data = export(s, case, "talker")
    staged = stage_talker(s, data, case.shared)
    restored = staged.cached.additional_information_cpu["hidden_states"]["tts"][0]
    assert same(restored, row)

    def unpack(image):
        node = _find(image.state, lambda n: n.kind == "floats")
        values = torch.frombuffer(
            bytearray(image.tensors[node.index].data), dtype=torch.float64
        ).tolist()
        node.kind, node.index = "list", None
        node.items = [s.api.Node("scalar", scalar=value) for value in values]

    forged = _forge(s, data, "talker", unpack)
    refused(s, "request_noncanonical_list", stage_talker, s, forged, case.shared)


def test_commitments_outside_the_buffers_refuse_before_any_value_is_materialized(
    stage12, monkeypatch
):
    s = stage12
    case = talker(s)
    data = export(s, case, "talker")
    plan = s.api.describe_request_component(data, binding=s.talker_binding, profile="talker")
    target = next(item for item in plan["shared"] if item["class"] == "asset")

    def plant(image):
        native = image.state.items[image.state.keys.index("native")]
        sampling = native.items[native.keys.index("sampling")]
        bias = sampling.items[sampling.keys.index("logit_bias")]
        bias.kind, bias.scalar = "commitment", "asset:" + target["sha256"]

    forged = _forge(s, data, "talker", plant)
    monkeypatch.setattr(s.api, "_shared_value", Mock(side_effect=AssertionError("materialized")))
    for call, kwargs in (
        (stage_talker, {}),
        (s.api.describe_request_component, {"binding": s.talker_binding, "profile": "talker"}),
    ):
        args = (s, forged, case.shared) if call is stage_talker else (forged,)
        refused(s, "request_commitment_outside_buffer", call, *args, **kwargs)
    s.api._shared_value.assert_not_called()


def test_stage0_images_refuse_stage12_node_kinds(stage12):
    s = stage12
    r = s.r
    data = r.api.export_request_state(
        r.request, r.cached, r.runner, binding=r.t.c.binding, require_idle=lambda: None
    )

    def commit(image):
        node = _find(image.state, lambda n: n.kind == "scalar" and type(n.scalar) is str)
        node.kind, node.scalar = "commitment", "derived:" + "0" * 64

    def pack(image):
        node = _find(image.state, lambda n: n.kind == "tensor")
        node.kind = "floats"

    for change, reason in ((commit, "request_node_fields"), (pack, "request_container_node")):
        forged = _forge(s, data, "stage0", change)
        refused(
            s, reason, r.api.stage_request_restore, forged, binding=r.t.c.binding, block_ids=([],)
        )


def _talker_route(s):
    case = talker(s, seq=s.routing.talker._request_condition_states[RID]["condition_seq"])
    worker, core = s.routing.build(1, s.routing.wrapper)
    worker.capture_talker_request_component = MethodType(
        s.worker_class.capture_talker_request_component, worker
    )
    runner = worker.model_runner
    runner.requests, runner.model_intermediate_buffer = (
        case.runner.requests,
        case.runner.model_intermediate_buffer,
    )
    runner.device = torch.device("cpu")
    core.scheduler.requests = {RID: case.request}
    core.model_executor = s.uniproc.UniProcExecutor(SimpleNamespace(driver=worker))
    return case, worker, core


def test_paused_stage1_core_routes_the_talker_request_capture(stage12):
    s = stage12
    case, worker, core = _talker_route(s)
    result = s.core_class.omni_capture_talker_request_component(core, [RID], s.talker_binding)
    assert result["scope"] == "talker_request_metadata_component" and result["stage_id"] == 1
    assert not any(
        result[k] for k in ("checkpoint_supported", "admission_eligible", "target_installed")
    )
    assert hashlib.sha256(result["component"]).hexdigest() == result["sha256"]
    assert s.plans.recheck.call_count == 1 and s.plans._runner_views.call_count == 2
    worker.synchronize_device.assert_called_once()
    staged = stage_talker(s, result["component"], case.shared)
    assert staged.computed_tokens == 8 and core.scheduler.requests[RID] is case.request


def test_talker_request_route_requires_the_committed_condition(stage12):
    s = stage12
    case, _worker, core = _talker_route(s)
    for buffer in (case.request.model_intermediate_buffer, case.worker):
        buffer["meta"]["streaming_condition_seq"] += 1
    with pytest.raises(RuntimeError, match=r"^talker_request_condition_unsettled$"):
        s.core_class.omni_capture_talker_request_component(core, [RID], s.talker_binding)


def test_talker_request_route_refuses_a_talker_without_a_committed_condition(stage12):
    s = stage12
    _case, _worker, core = _talker_route(s)
    s.routing.talker._request_condition_states = {}
    with pytest.raises(RuntimeError, match=r"^talker_request_condition_unsettled$"):
        s.core_class.omni_capture_talker_request_component(core, [RID], s.talker_binding)


def test_request_routes_require_the_in_process_executor(stage12):
    s = stage12
    _case, worker, core = _talker_route(s)
    core.model_executor = SimpleNamespace(
        collective_rpc=lambda method, timeout, args: [getattr(worker, method)(*args)]
    )
    with pytest.raises(RuntimeError, match=r"^talker_request_executor$"):
        s.core_class.omni_capture_talker_request_component(core, [RID], s.talker_binding)


def _code2wav_route(s, case):
    vocoder = s.routing.vocoder()
    vocoder._states, vocoder._prefetch_queue, vocoder._request_prompt_keys = {}, {}, {RID: "a" * 64}
    worker, core = s.routing.build(2, vocoder)
    worker.capture_code2wav_request_component = MethodType(
        s.worker_class.capture_code2wav_request_component, worker
    )
    runner = worker.model_runner
    runner.requests, runner.model_intermediate_buffer = (
        case.runner.requests,
        case.runner.model_intermediate_buffer,
    )
    # H100: the waiting stage-2 request holds no batch slot.
    runner.input_batch.req_id_to_index = {}
    runner.device = torch.device("cpu")
    core.scheduler.requests = {RID: case.request}
    core.model_executor = s.uniproc.UniProcExecutor(SimpleNamespace(driver=worker))
    return vocoder, worker, core


def test_paused_stage2_core_routes_the_code2wav_request_capture(stage12):
    s = stage12
    case = code2wav(s)
    _vocoder, _worker, core = _code2wav_route(s, case)
    result = s.core_class.omni_capture_code2wav_request_component(core, [RID], s.code2wav_binding)
    assert result["scope"] == "code2wav_request_metadata_component" and result["stage_id"] == 2
    assert not any(
        result[k] for k in ("checkpoint_supported", "admission_eligible", "target_installed")
    )
    assert b"10.1.2.3" not in result["component"]
    staged = stage_code2wav(s, result["component"], {"host": "10.9.9.9", "zmq_port": 6001})
    assert staged.request.payload_sender_info == {"host": "10.9.9.9", "zmq_port": 6001}


def test_code2wav_request_route_refuses_live_vocoder_work(stage12):
    s = stage12
    case = code2wav(s)
    vocoder, _worker, core = _code2wav_route(s, case)
    vocoder._states[RID] = object()
    with pytest.raises(ValueError, match=r"^code2wav_request_state_present$"):
        s.core_class.omni_capture_code2wav_request_component(core, [RID], s.code2wav_binding)


def test_code2wav_request_route_checks_its_binding(stage12):
    s = stage12
    case = code2wav(s)
    _vocoder, _worker, core = _code2wav_route(s, case)
    for binding, reason in (
        ({**s.code2wav_binding, "extra": 1}, "code2wav_request_binding_fields"),
        ({**s.code2wav_binding, "model_revision": "x"}, "code2wav_request_binding"),
        ({**s.code2wav_binding, "session_id": "another-session"}, "stage_capture_request_identity"),
    ):
        with pytest.raises((ValueError, RuntimeError)) as error:
            s.core_class.omni_capture_code2wav_request_component(core, [RID], binding)
        assert str(error.value) == reason
