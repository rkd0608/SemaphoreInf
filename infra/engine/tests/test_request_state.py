"""Native request/sampling construction, RNG continuation and KV target composition on CPU."""

import copy
import enum
import importlib.util
import math
import sys
from functools import cached_property
from types import SimpleNamespace
from unittest.mock import Mock

import pytest

from infra.engine.tests.test_native_kv_target import capture as capture
from infra.engine.tests.test_native_kv_target import census as census
from infra.engine.tests.test_native_kv_target import codec as codec
from infra.engine.tests.test_native_kv_target import execution as execution
from infra.engine.tests.test_native_kv_target import inspection as inspection
from infra.engine.tests.test_native_kv_target import kv as kv
from infra.engine.tests.test_native_kv_target import native_allocator as native_allocator
from infra.engine.tests.test_native_kv_target import target as target
from infra.engine.tests.test_quiesce import source_methods
from infra.engine.tests.test_state_inventory import ast_module

msgspec = pytest.importorskip("msgspec")
torch = pytest.importorskip("torch")


@pytest.fixture
def request_state(source, vllm_source, target, native_allocator, monkeypatch):
    import re

    # The functions used here split and base64-decode only; the CPU venv has no `regex` wheel.
    monkeypatch.setitem(sys.modules, "regex", sys.modules.get("regex", re))
    contracts_name = "vllm_omni.engine.duplex.contracts"
    contracts_spec = importlib.util.spec_from_file_location(
        contracts_name, source / "vllm_omni/engine/duplex/contracts.py"
    )
    contracts = importlib.util.module_from_spec(contracts_spec)
    monkeypatch.setitem(sys.modules, contracts_name, contracts)
    contracts_spec.loader.exec_module(contracts)
    mixin = ast_module(
        vllm_source,
        "vllm/v1/serial_utils.py",
        {"PydanticMsgspecMixin"},
        "native_sampling_mixin",
        monkeypatch,
    )
    sampling = ast_module(
        vllm_source,
        "vllm/sampling_params.py",
        {
            "SamplingParams",
            "SamplingType",
            "RequestOutputKind",
            "_verify_num_sequences",
            "validate_thinking_token_budget",
        },
        "vllm.sampling_params",
        monkeypatch,
        scope={
            "PydanticMsgspecMixin": mixin.PydanticMsgspecMixin,
            "msgspec": msgspec,
            "Enum": enum.Enum,
            "IntEnum": enum.IntEnum,
            "cached_property": cached_property,
            "_SAMPLING_EPS": 1e-5,
            "_MAX_TEMP": 0.01,
            "math": math,
            "copy": copy,
            "envs": SimpleNamespace(VLLM_BATCH_INVARIANT=False, VLLM_MAX_N_SEQUENCES=1),
            "logger": Mock(),
            "VLLMValidationError": ValueError,
        },
    )
    cached_api = ast_module(
        vllm_source,
        "vllm/v1/worker/gpu_input_batch.py",
        {"CachedRequestState"},
        "vllm.v1.worker.gpu_input_batch",
        monkeypatch,
        scope={"length_from_prompt_token_ids_or_embeds": lambda ids, embeds: len(ids)},
    )
    name = "vllm_omni.worker.request_state"
    spec = importlib.util.spec_from_file_location(
        name, source / "vllm_omni/worker/request_state.py"
    )
    api = importlib.util.module_from_spec(spec)
    monkeypatch.setitem(sys.modules, name, api)
    spec.loader.exec_module(api)
    t = target
    params = sampling.SamplingParams(
        temperature=0.7,
        seed=42,
        max_tokens=12,
        top_k=20,
        top_p=0.8,
        repetition_penalty=1.05,
        stop_token_ids=[9],
    )
    params._eos_token_id = 8
    params._all_stop_token_ids.add(8)
    request = native_allocator.request.Request(
        "duplex-s.bmF0aXZlLXRlc3Qtc2Vzc2lvbg.e.1.r.stage0",
        list(range(4)),
        params,
        None,
        resumable=True,
        session_id=t.c.codec.binding.session_id,
    )
    request.append_output_token_ids([4, 5, 6, 7])
    request._output_token_ids.clear()  # Native resumable stop clears only the segment output list.
    request.num_computed_tokens = 7
    request.status = native_allocator.request.RequestStatus.WAITING_FOR_STREAMING_REQ
    request.external_req_id = "external-session-request"
    request.payload_sender_info = None
    request.additional_information = {
        "duplex": {"data_plane": True, "session_id": request.session_id}
    }
    generator = torch.Generator().manual_seed(42)
    torch.rand(19, generator=generator)  # Already advanced; resetting the seed would be incorrect.
    cached = cached_api.CachedRequestState(
        request.request_id,
        list(range(4)),
        [],
        params.clone(),
        generator,
        ([5, 2, 7],),
        4,
        [4, 5, 6, 7],
    )
    runner = SimpleNamespace(device=torch.device("cpu"), requests={request.request_id: cached})
    t.c.worker.model_runner.device = torch.device("cpu")
    runner.model_intermediate_buffer = {
        request.request_id: {"duplex": {"data_plane": True}, "codes": torch.arange(4)}
    }
    cached.additional_information_cpu = runner.model_intermediate_buffer[request.request_id]
    return SimpleNamespace(
        api=api,
        t=t,
        request=request,
        cached=cached,
        runner=runner,
        sampling=sampling,
        cached_api=cached_api,
        native=native_allocator.request,
    )


def image(r, **kwargs):
    return r.api.export_request_state(
        r.request, r.cached, r.runner, binding=r.t.c.binding, require_idle=lambda: None, **kwargs
    )


def restore(r, data):
    return r.api.stage_request_restore(data, binding=r.t.c.binding, block_ids=([],))


def test_native_metadata_and_private_rng_roundtrip(request_state):
    r = request_state
    state = restore(r, image(r))
    assert type(state.request) is type(r.request) and state.request is not r.request
    assert state.request.status is r.native.RequestStatus.WAITING
    assert state.request.num_computed_tokens == 0 and state.computed_tokens == 7
    assert state.cached.num_computed_tokens == 4
    assert list(state.request.all_token_ids) == r.request._all_token_ids
    assert list(state.request.output_token_ids) == list(r.request.output_token_ids)
    assert state.request.sampling_params._all_stop_token_ids == {8, 9}
    assert state.request.sampling_params is not r.request.sampling_params
    assert state.cached.additional_information_cpu is state.intermediate
    assert torch.equal(state.intermediate["codes"], r.cached.additional_information_cpu["codes"])
    assert torch.equal(
        torch.rand(30, generator=state.cached.generator),
        torch.rand(30, generator=r.cached.generator),
    )
    assert not r.t.c.core.scheduler.requests and not r.t.c.worker.model_runner.requests


def test_process_rng_is_staged_without_changing_live_rng(request_state):
    r = request_state
    r.cached.generator = None
    for p in (r.request.sampling_params, r.cached.sampling_params):
        p.seed = None
    before = torch.get_rng_state().clone()
    data = image(r)
    torch.rand(5)  # Advance independently after capture.
    current = torch.get_rng_state().clone()
    state = restore(r, data)
    assert torch.equal(torch.get_rng_state(), current)
    assert torch.equal(state.cpu_rng, before)
    with torch.random.fork_rng(devices=[]):
        torch.set_rng_state(state.cpu_rng)
        a = torch.rand(8)
        torch.set_rng_state(before)
        assert torch.equal(a, torch.rand(8))


def test_embedding_aliases_masks_and_output_history_survive(request_state):
    r = request_state
    tensor = torch.arange(16, dtype=torch.bfloat16).reshape(4, 4)
    r.request.prompt_embeds = r.cached.prompt_embeds = tensor
    r.request.prompt_is_token_ids = r.cached.prompt_is_token_ids = [True, False] * 2
    # Mixed prompt positions are represented by placeholders in native all-token history.
    r.request._all_token_ids[:] = [
        i if is_id else 0 for i, is_id in enumerate(r.request.prompt_is_token_ids)
    ] + [4, 5, 6, 7]
    r.request._output_token_ids[:] = []
    state = restore(r, image(r))
    assert torch.equal(state.request.prompt_embeds, tensor)
    assert state.request.prompt_embeds is state.cached.prompt_embeds
    assert state.cached.prompt_is_token_ids == [True, False] * 2


def test_native_streaming_update_continues_from_restored_history(request_state, vllm_source):
    r = request_state
    state = restore(r, image(r))
    # Apply the existing native updater to both, including discarding the old sampled terminator.
    state.request.status = r.request.status
    state.request.num_computed_tokens = state.computed_tokens
    native = source_methods(
        vllm_source,
        "vllm/v1/core/sched/scheduler.py",
        "Scheduler",
        {"_update_request_as_session"},
        scope={"RequestStatus": r.native.RequestStatus},
    )
    for request in (r.request, state.request):
        scheduler = SimpleNamespace(
            hash_block_size=4, num_waiting_for_streaming_input=1, log_stats=False
        )
        update = SimpleNamespace(
            mm_features=[],
            prompt_token_ids=[13, 14],
            arrival_time=2.0,
            sampling_params=request.sampling_params,
            max_tokens=12,
        )
        native._update_request_as_session(scheduler, request, update)
        assert scheduler.num_waiting_for_streaming_input == 0
        assert request.prompt_token_ids == [0, 1, 2, 3, 4, 5, 6, 13, 14]
        assert request._all_token_ids == [0, 1, 2, 3, 4, 5, 6, 13, 14]
    assert state.request._all_token_ids == r.request._all_token_ids


def test_request_metadata_supplies_actual_native_kv_target(request_state):
    r = request_state
    t = r.t
    state, candidate = r.api.stage_native_ar_target(
        t.c.core,
        t.c.worker,
        image(r),
        t.image,
        binding=t.c.binding,
        require_isolated=t.isolated,
    )
    assert candidate.prepare(t.image)["kv_bytes_verified"]
    state.cached.block_ids = (candidate.block_ids.copy(),)
    assert state.request.num_computed_tokens == state.computed_tokens == 7
    assert state.cached.block_ids == ([1, 2],)
    assert candidate.receipt()["target_active"] is False
    candidate.discard()


@pytest.mark.parametrize("change", ["pending", "unknown", "mrope", "mm", "routing"])
def test_unsupported_native_owners_are_explicit(request_state, change):
    r = request_state
    if change == "pending":
        r.request.num_in_flight_tokens = 1
    if change == "unknown":
        r.request.hidden_runtime_state = object()
    if change == "mrope":
        r.cached.mrope_positions = torch.ones(3, 8)
    if change == "mm":
        r.request.mm_features = [object()]
    if change == "routing":
        r.request.payload_sender_info = {"worker": "old-process"}
    with pytest.raises(r.api.RequestStateError):
        image(r)


def test_corrupt_image_cannot_allocate_native_pages(request_state):
    r = request_state
    data = image(r)
    with pytest.raises(r.api.RequestStateError, match="digest"):
        restore(r, data[:-1] + bytes([data[-1] ^ 1]))
    assert not r.t.manager.coordinator.single_type_managers[0].req_to_blocks


def test_copy_time_rng_mutation_refuses_capture(request_state):
    r = request_state

    def copy_and_advance(tensor):
        torch.rand(1, generator=r.cached.generator)
        return tensor.clone()

    with pytest.raises(r.api.RequestStateError, match="changed_during_capture"):
        image(r, copy_to_host=copy_and_advance)


def forge(r, data, change):
    import hashlib

    values = r.api._decode(data, r.api._capture_binding(r.t.c.binding)[1])
    change(values)
    writer = r.api._Writer(None)
    component = r.api.RequestImage(
        1, r.api._capture_binding(r.t.c.binding)[1], writer.node(values), writer.tensors
    )
    body = r.api.MAGIC + msgspec.msgpack.encode(component)
    return body + hashlib.sha256(body).digest()


@pytest.mark.parametrize("key,value", [("request_id", "other-request"), ("num_computed_tokens", 6)])
def test_mixed_request_kv_components_refuse_before_native_reservation(request_state, key, value):
    r = request_state
    data = forge(r, image(r), lambda values: values["native"].__setitem__(key, value))
    free = r.t.manager.block_pool.get_num_free_blocks()
    with pytest.raises(r.api.RequestStateError, match="request_kv_frontier_mismatch"):
        r.api.stage_native_ar_target(
            r.t.c.core,
            r.t.c.worker,
            data,
            r.t.image,
            binding=r.t.c.binding,
            require_isolated=r.t.isolated,
        )
    assert r.t.manager.block_pool.get_num_free_blocks() == free


@pytest.mark.parametrize("kind", ["unknown", "counter_bool", "seed_bool", "rng_invalid", "mask"])
def test_forged_metadata_is_rejected(request_state, kind):
    r = request_state

    def change(v):
        if kind == "unknown":
            v["native"]["new_owner"] = None
        if kind == "counter_bool":
            v["native"]["num_computed_tokens"] = True
        if kind == "seed_bool":
            v["native"]["sampling"]["seed"] = True
        if kind == "rng_invalid":
            v["rng"]["cpu"] = torch.zeros(7, dtype=torch.uint8)
        if kind == "mask":
            v["worker"]["prompt_is_token_ids"] = [True]

    data = forge(r, image(r), change)
    before = torch.get_rng_state().clone()
    with pytest.raises(r.api.RequestStateError):
        restore(r, data)
    assert torch.equal(before, torch.get_rng_state())
    assert not r.t.manager.coordinator.single_type_managers[0].req_to_blocks


def test_native_keep_paused_route_reaches_request_codec(request_state, source):
    from types import MethodType

    from infra.engine.tests.test_stage0_state_codec import state

    r, t = request_state, request_state.t
    k, c = t.k, t.c
    c.core.scheduler.requests = {r.request.request_id: r.request}
    c.core.scheduler.kv_cache_manager = SimpleNamespace(
        kv_cache_config=k.config,
        coordinator=SimpleNamespace(
            single_type_managers=(SimpleNamespace(req_to_blocks=k.mapping),)
        ),
    )
    runner = c.worker.model_runner
    runner.requests = {r.cached.req_id: r.cached}
    runner.model_intermediate_buffer = r.runner.model_intermediate_buffer
    runner.kv_caches = k.views
    runner.input_batch.req_id_to_index = {r.cached.req_id: 0}
    idle = state(c.codec)
    idle.pending_terminator_token = idle.last_terminator_token = 8  # fixture `listen`: idle point
    c.helper.sessions = {r.request.session_id: idle}
    c.model._minicpmo45_duplex_request_sessions = {r.request.request_id: r.request.session_id}
    core = source_methods(
        source,
        "vllm_omni/engine/stage_engine_core_proc.py",
        "StageEngineCoreProc",
        {"omni_capture_ar_request_component"},
    )
    worker = source_methods(
        source, "vllm_omni/worker/base.py", "OmniGPUWorkerBase", {"capture_ar_request_component"}
    )
    c.worker.capture_ar_request_component = MethodType(
        worker.capture_ar_request_component, c.worker
    )
    result = core.omni_capture_ar_request_component(c.core, [r.request.request_id], c.binding)
    assert result["scope"] == "ar_request_metadata_component"
    assert result["checkpoint_supported"] is result["target_installed"] is False
    restored = restore(r, result["component"])
    assert restored.computed_tokens == 7 and restored.cached.num_computed_tokens == 4
    assert c.core.scheduler.requests[r.request.request_id] is r.request
    assert runner.requests[r.cached.req_id] is r.cached


def test_metadata_budget_refuses_before_tensor_host_copy(request_state, monkeypatch):
    r = request_state
    monkeypatch.setattr(r.api, "MAX_BYTES", 8192)
    r.request.additional_information = {"text": ["x" * 1000] * 20}
    copy_to_host = Mock(side_effect=AssertionError("oversized metadata must refuse first"))
    with pytest.raises(r.api.RequestStateError, match="metadata_byte_budget"):
        image(r, copy_to_host=copy_to_host)
    copy_to_host.assert_not_called()


def test_native_additional_information_payload_is_bounded_and_decoded(
    request_state, source, monkeypatch
):
    r = request_state
    payload = ast_module(
        source,
        "vllm_omni/engine/__init__.py",
        {"AdditionalInformationEntry", "AdditionalInformationPayload"},
        "vllm_omni.engine",
        monkeypatch,
        scope={"msgspec": msgspec},
    )
    decoder = ast_module(
        source,
        "vllm_omni/data_entry_keys.py",
        {"deserialize_payload", "_deserialize_tensor", "unflatten_payload"},
        "native_request_payload_decoder",
        monkeypatch,
    )
    ast_module(
        source,
        "vllm_omni/engine/serialization.py",
        {"deserialize_additional_information"},
        "vllm_omni.engine.serialization",
        monkeypatch,
        scope={"deserialize_payload": decoder.deserialize_payload},
    )
    codes = torch.arange(4)
    r.request.additional_information = payload.AdditionalInformationPayload(
        entries={
            "duplex.data_plane": payload.AdditionalInformationEntry(scalar_data=True),
            "codes.audio": payload.AdditionalInformationEntry(
                tensor_data=codes.numpy().tobytes(), tensor_shape=[4], tensor_dtype="int64"
            ),
        }
    )
    staged = restore(r, image(r))
    assert staged.request.additional_information["duplex"]["data_plane"] is True
    assert torch.equal(staged.request.additional_information["codes"]["audio"], codes)
    r.request.additional_information.entries["codes.audio"].tensor_shape = [65536, 65536]
    with pytest.raises(r.api.RequestStateError, match="tensor_extent"):
        image(r)


def test_omni_request_payload_field_and_window_bookkeeping_round_trip(request_state):
    """H100: the native OmniRequest always carries prompt_embeds_payload; trims add window state."""
    r = request_state
    r.request.prompt_embeds_payload = None
    r.request._minicpmo45_reanchor_count = 2
    r.request._minicpmo45_window_open_start = 96
    r.request._minicpmo45_window_units = [
        {"length": 40, "generated_token_ids": [5, 6]},
        {"length": 17, "generated_token_ids": []},
    ]
    state = restore(r, image(r))
    assert state.request.prompt_embeds_payload is None
    assert state.request._minicpmo45_reanchor_count == 2
    assert state.request._minicpmo45_window_open_start == 96
    assert state.request._minicpmo45_window_units == r.request._minicpmo45_window_units
    assert state.request._minicpmo45_window_units is not r.request._minicpmo45_window_units


@pytest.mark.parametrize(
    ("name", "value", "reason"),
    [
        ("prompt_embeds_payload", object(), "request_"),
        ("_minicpmo45_reanchor_count", -1, "request_window_reanchor_count"),
        ("_minicpmo45_window_open_start", "96", "request_window_open_start"),
        (
            "_minicpmo45_window_units",
            [{"length": 0, "generated_token_ids": []}],
            "request_window_units",
        ),
        (
            "_minicpmo45_window_units",
            [{"length": 3, "generated_token_ids": [1], "x": 1}],
            "request_window_units",
        ),
    ],
)
def test_invalid_omni_or_window_fields_refuse(request_state, name, value, reason):
    r = request_state
    setattr(r.request, name, value)
    with pytest.raises(r.api.RequestStateError, match=reason):
        image(r)


def test_unknown_native_fields_are_named_without_values(request_state):
    import json

    r = request_state
    r.request.hidden_runtime_state = {"secret": "content"}
    with pytest.raises(r.api.RequestStateError) as raised:
        image(r)
    report = json.loads(str(raised.value).split("request_native_owner_fields:", 1)[1])
    assert report["unexpected"] == ["hidden_runtime_state"] and report["missing"] == []
    assert "secret" not in str(raised.value) and "content" not in str(raised.value)


def test_native_streaming_session_id_is_captured_as_observed(request_state):
    r = request_state
    r.request.session_id = None
    state = restore(r, image(r))
    assert state.request.session_id is None
    r.request.session_id = r.t.c.binding["session_id"]
    assert restore(r, image(r)).request.session_id == r.t.c.binding["session_id"]


@pytest.mark.parametrize(
    ("change", "failed"),
    [
        ("foreign_session_id", "native_session_id"),
        ("worker_mismatch", "worker_request_match"),
    ],
)
def test_request_identity_refusal_names_the_failed_binding(request_state, change, failed):
    import json

    r = request_state
    if change == "foreign_session_id":
        r.request.session_id = "another-session"
    else:
        r.cached.req_id = "duplex-s.b3RoZXI.e.1.r.stage0"
    with pytest.raises(r.api.RequestStateError) as raised:
        image(r)
    report = json.loads(str(raised.value).split("request_native_identity:", 1)[1])
    expected_bad = (
        {"native_session_id": "other"} if failed == "native_session_id" else {failed: False}
    )
    assert {k: report[k] for k in expected_bad} == expected_bad
    assert "another-session" not in str(raised.value)


def test_duplex_audio_payload_scalar_fits_and_oversized_scalar_refuses(request_state):
    """H100: the last append's base64 float32 audio (85,336 chars) exceeded a 64 KiB scalar cap."""
    r = request_state
    r.request.external_req_id = "x"
    payload = "A" * 85_336
    r.cached.additional_information_cpu = {"duplex": {"payload": {"audio": payload}}}
    r.runner.model_intermediate_buffer[r.request.request_id] = r.cached.additional_information_cpu
    state = restore(r, image(r))
    assert state.intermediate["duplex"]["payload"]["audio"] == payload
    assert r.api.MAX_SCALAR_CHARS == 4 * -(-(640_000 * 4) // 3)
    huge = "A" * (r.api.MAX_SCALAR_CHARS + 1)
    r.cached.additional_information_cpu = {"duplex": {"payload": {"audio": huge}}}
    r.runner.model_intermediate_buffer[r.request.request_id] = r.cached.additional_information_cpu
    with pytest.raises(r.api.RequestStateError, match="request_scalar_size"):
        image(r)
