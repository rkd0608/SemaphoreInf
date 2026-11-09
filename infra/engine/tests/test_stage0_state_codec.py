"""Real source owners and processor methods; CPU component state, not model inference."""

import copy
import hashlib
import importlib.util
import math
import os
import struct
import sys
from dataclasses import replace
from pathlib import Path
from types import SimpleNamespace
from typing import Optional
from unittest.mock import Mock

import pytest

from infra.engine.tests.test_state_inventory import MODEL, ast_module

msgspec = pytest.importorskip("msgspec")
np = pytest.importorskip("numpy")
torch = pytest.importorskip("torch", reason="use the pinned engine CPU environment")


@pytest.fixture
def codec(source, monkeypatch):
    stage = ast_module(
        source,
        MODEL + "duplex/stage0.py",
        {"_MiniCPMO45Stage0SessionState", "_MiniCPMO45WindowUnit", "MiniCPMO45Stage0DuplexRuntime"},
        "vllm_omni.model_executor.models.minicpmo_4_5.duplex.stage0",
        monkeypatch,
    )
    cache = ast_module(
        source,
        MODEL + "streaming_audio_encoder.py",
        {"StreamingAudioKVCache"},
        "vllm_omni.model_executor.models.minicpmo_4_5.streaming_audio_encoder",
        monkeypatch,
        scope={"math": math, "DEFAULT_KV_PAGE_POSITIONS": 250},
    )
    name = "vllm_omni.model_executor.models.minicpmo_4_5.duplex.state_codec"
    spec = importlib.util.spec_from_file_location(name, source / (MODEL + "duplex/state_codec.py"))
    module = importlib.util.module_from_spec(spec)
    monkeypatch.setitem(sys.modules, name, module)
    spec.loader.exec_module(module)
    binding = module.Stage0Binding("native-test-session", "a" * 64, 4, 100, (2, 8, 2, 32, 8))
    return SimpleNamespace(
        api=module, stage=stage, cache=cache.StreamingAudioKVCache, binding=binding
    )


def state(c):
    owner = c.stage._MiniCPMO45Stage0SessionState(c.binding.session_id)
    first, second = torch.arange(4, dtype=torch.bfloat16), torch.ones(2, 4)
    owner.context_embeds = [first, second]
    owner.context_token_ids = [1, 2, 3]
    owner.context_prefix_embeds, owner.context_prefix_token_ids = [first], [1]
    owner.context_suffix_embeds, owner.context_suffix_token_ids = [second], [2, 3]
    owner.window_units = [c.stage._MiniCPMO45WindowUnit([first], [1])]
    owner.window_enabled = True
    owner.pending_window_unit = c.stage._MiniCPMO45WindowUnit([second], [2, 3])
    owner.pending_window_generated_tokens = [8, 9]
    owner.audio_chunk_idx, owner.audio_encoder_chunk_idx = 5, 4
    owner.audio_buffer = np.arange(100, dtype=np.float32)
    owner.prepared_append_identity = owner.attempted_append_identity = (2, 7)
    owner.pending_speech_append_identity = (2, 6)
    owner.prepared_inputs_embeds = torch.cat([first.unsqueeze(0), second])
    owner.prepared_input_token_ids = [1, 2, 3]
    owner.prepared_result = {"success": True, "cost_all": 0.01, "special_token_ids": {"listen": 9}}
    owner.pending_terminator_token, owner.last_terminator_token = 8, 9
    owner.generated_tokens = [8, 9]
    owner.audio_past_key_values = c.cache(*c.binding.audio_kv_dimensions)
    cache = owner.audio_past_key_values
    cache.reserve(3, dtype=torch.bfloat16, device=torch.device("cpu"))
    cache._buffer.fill_(float("nan"))  # Uncommitted capacity must never escape.
    cache.commit(0, torch.arange(96).reshape(2, 2, 3, 8))
    cache.length = 3
    return owner


def roundtrip(c, owner, **kwargs):
    data = c.api.export_stage0_state(owner, binding=c.binding)
    return data, c.api.stage_stage0_restore(data, binding=c.binding, **kwargs)


def test_actual_owner_roundtrip_preserves_values_aliases_and_next_kv_write(codec):
    c, owner = codec, state(codec)
    data, restored = roundtrip(c, owner)
    assert type(restored) is type(owner) and restored is not owner
    assert restored.context_embeds[0] is restored.context_prefix_embeds[0]
    assert restored.window_units[0].embeds[0] is restored.context_embeds[0]
    assert restored.context_embeds[0] is not owner.context_embeds[0]
    assert restored.prepared_append_identity == (2, 7)
    assert restored.pending_window_generated_tokens == [8, 9]
    assert restored.prepared_result == owner.prepared_result
    assert c.api.export_stage0_state(restored, binding=c.binding) == data
    # Continue the real native sliding-window reconstruction from each owner.
    runtime = c.stage.MiniCPMO45Stage0DuplexRuntime.__new__(c.stage.MiniCPMO45Stage0DuplexRuntime)
    plan = {"replace": True, "drop_units": 1, "mode": "basic", "replacement_prompt_len": 5}
    expected_embeds, expected_ids = runtime._window_replacement_parts(owner, plan)
    observed_embeds, observed_ids = runtime._window_replacement_parts(restored, plan)
    assert expected_ids == observed_ids
    assert all(torch.equal(a, b) for a, b in zip(expected_embeds, observed_embeds, strict=True))
    for cache in (owner.audio_past_key_values, restored.audio_past_key_values):
        cache.commit(3, torch.full((2, 2, 1, 8), 11))
        cache.length = 4
    assert torch.equal(
        owner.audio_past_key_values.history(4), restored.audio_past_key_values.history(4)
    )
    assert torch.isfinite(restored.audio_past_key_values._buffer).all()
    restored.context_embeds[0].fill_(22)
    restored.audio_buffer.fill(22)
    assert owner.context_embeds[0][0] == 0 and owner.audio_buffer[0] == 0


def test_explicit_host_copy_provider_preserves_image_and_validates_outputs(codec):
    owner = state(codec)
    copied = []

    def copy_tensor(value):
        copied.append(value)
        return value.detach().to(device="cpu", copy=True, non_blocking=False)

    expected = codec.api.export_stage0_state(owner, binding=codec.binding)
    observed = codec.api.export_stage0_state(owner, binding=codec.binding, copy_to_host=copy_tensor)
    assert observed == expected and len({id(t) for t in copied}) == len(copied)
    with pytest.raises(codec.api.StateCodecError, match="invalid_host_copy"):
        codec.api.export_stage0_state(
            owner, binding=codec.binding, copy_to_host=lambda value: torch.empty(1)
        )


@pytest.mark.parametrize(
    "mutation,reason",
    [
        (lambda s: setattr(s, "staged_prefill", ((1, 2), {})), "unsettled"),
        (lambda s: setattr(s, "current_turn_ended", False), "unsettled"),
        (lambda s: setattr(s, "audio_past_key_values", object()), "unsupported_audio_cache"),
        (lambda s: setattr(s, "attempted_append_identity", (2, 99)), "partial_append"),
        (lambda s: s.context_token_ids.append(9), "alignment"),
        (lambda s: setattr(s, "new_state", []), "state_owner_fields"),
        (lambda s: s.prepared_result.update({"future": object()}), "unsupported_state_value"),
    ],
)
def test_unknown_or_inconsistent_live_state_refuses(codec, mutation, reason):
    owner = state(codec)
    mutation(owner)
    with pytest.raises(codec.api.StateCodecError, match=reason):
        codec.api.export_stage0_state(owner, binding=codec.binding)


def test_distinct_tensor_views_refuse_instead_of_breaking_storage_aliases(codec):
    owner = state(codec)
    owner.context_suffix_embeds = [owner.context_embeds[1].view(2, 4)]
    with pytest.raises(codec.api.StateCodecError, match="storage_alias"):
        codec.api.export_stage0_state(owner, binding=codec.binding)


def tamper(c, data, change):
    start = len(c.api.MAGIC) + 4
    count = struct.unpack(">I", data[len(c.api.MAGIC) : start])[0]
    metadata = msgspec.json.decode(data[start : start + count])
    change(metadata)
    header = msgspec.json.encode(metadata)
    body = c.api.MAGIC + struct.pack(">I", len(header)) + header + data[start + count : -32]
    return body + hashlib.sha256(body).digest()


def test_corruption_wrong_identity_and_extent_refuse_before_target_or_tensor_allocation(
    codec, monkeypatch
):
    c = codec
    data = c.api.export_stage0_state(state(c), binding=c.binding)
    factory = Mock(side_effect=AssertionError("must not construct target"))
    allocation = Mock(side_effect=AssertionError("must not allocate tensor"))
    monkeypatch.setattr(torch, "frombuffer", allocation)
    for candidate, binding, reason in [
        (data[:-1] + bytes([data[-1] ^ 1]), c.binding, "component_digest"),
        (data, replace(c.binding, session_id="other"), "component_binding"),
        (data, replace(c.binding, profile_sha256="b" * 64), "component_binding"),
        (
            tamper(c, data, lambda m: m["tensors"][0].update({"shape": [65536] * 4})),
            c.binding,
            "tensor_extent",
        ),
        (
            tamper(c, data, lambda m: m["tensors"][0].update({"offset": -1})),
            c.binding,
            "tensor_extent",
        ),
        (
            tamper(c, data, lambda m: m["tensors"][0].update({"sha256": "0" * 64})),
            c.binding,
            "tensor_digest",
        ),
    ]:
        with pytest.raises(c.api.StateCodecError, match=reason):
            c.api.stage_stage0_restore(candidate, binding=binding, processor_factory=factory)
    factory.assert_not_called()
    allocation.assert_not_called()


def test_component_budgets_empty_state_and_kv_dimensions(codec):
    c = codec
    owner = c.stage._MiniCPMO45Stage0SessionState(c.binding.session_id)
    _, restored = roundtrip(c, owner)
    assert restored.audio_past_key_values is None and restored.streaming_processor is None
    owner = state(c)
    with pytest.raises(c.api.StateCodecError, match="budget"):
        c.api.export_stage0_state(owner, binding=c.binding, limits=c.api.CodecLimits(max_bytes=64))
    with pytest.raises(c.api.StateCodecError, match="dimensions"):
        c.api.export_stage0_state(
            owner, binding=replace(c.binding, audio_kv_dimensions=(3, 8, 2, 32, 8))
        )


def test_typed_schema_and_invalid_state_refuse_without_factory(codec):
    c = codec
    data = c.api.export_stage0_state(state(c), binding=c.binding)
    factory = Mock(side_effect=AssertionError("no target should be constructed"))
    unknown = tamper(c, data, lambda m: m.update({"unknown_component": True}))

    def corrupt_tokens(metadata):
        root = metadata["state"]
        node = root["items"][root["keys"].index("generated_tokens")]
        node["items"][0]["scalar"] = -1

    invalid = tamper(c, data, corrupt_tokens)
    for candidate, reason in ((unknown, "component_schema"), (invalid, "token_ids")):
        with pytest.raises(c.api.StateCodecError, match=reason):
            c.api.stage_stage0_restore(candidate, binding=c.binding, processor_factory=factory)
    factory.assert_not_called()


@pytest.fixture
def processor_factory(codec, monkeypatch):
    filename = os.environ.get("SEMA_PROCESSOR_SOURCE")
    if not filename:
        pytest.skip("set SEMA_PROCESSOR_SOURCE to the reviewed pinned processing_minicpmo.py")
    path = Path(filename)
    assert hashlib.sha256(path.read_bytes()).hexdigest() == codec.api.PROCESSOR_SHA256

    class WhisperCall:
        """Isolate inherited call plumbing; run the actual pinned torch STFT method below."""

        def __init__(self):
            self.n_fft, self.hop_length, self.dither = 400, 160, 0.0
            self.mel_filters = np.eye(201, 80, dtype=np.float32)

        def __call__(self, waveform, **kwargs):
            result = self._torch_extract_fbank_features(waveform[None, :])
            return SimpleNamespace(input_features=torch.from_numpy(result))

    module = ast_module(
        path.parent,
        path.name,
        {"MiniCPMAAudioProcessor", "StreamingMelProcessorExact", "MiniCPMOProcessor"},
        "pinned_processing_minicpmo_codec_test",
        monkeypatch,
        scope={
            "WhisperFeatureExtractor": WhisperCall,
            "ProcessorMixin": object,
            "Optional": Optional,
            "Tuple": tuple,
            "Dict": dict,
            "copy": copy,
            "TensorType": SimpleNamespace(PYTORCH="pt"),
        },
    )
    module.__file__ = str(path)

    def create():
        processor = module.MiniCPMOProcessor.__new__(module.MiniCPMOProcessor)
        processor.audio_processor = module.MiniCPMAAudioProcessor()
        processor._streaming_mel_processor = module.StreamingMelProcessorExact(
            processor.audio_processor,
            chunk_ms=1000,
            first_chunk_ms=1035,
            cnn_redundancy_ms=20,
            enable_sliding_window=True,
            slide_trigger_seconds=30.0,
            slide_stride_seconds=10.0,
        )
        processor._streaming_mode, processor.pool_step, processor.version = "exact", 5, 2.0
        return processor

    return create


def test_actual_processor_snapshot_continuation_across_window_slide(codec, processor_factory):
    c, owner = codec, state(codec)
    owner.streaming_processor = processor_factory()
    # Continue native counters and feature-floor state across an actual window slide.
    processor = owner.streaming_processor
    for index in range(29):
        samples = 16560 if index == 0 else 16000
        processor.process_audio_streaming(np.sin(np.arange(samples, dtype=np.float32) * 0.031))
    owner.audio_chunk_idx = owner.audio_encoder_chunk_idx = 29
    _, restored = roundtrip(c, owner, processor_factory=processor_factory)
    next_audio = np.cos(np.arange(16000, dtype=np.float32) * 0.017)
    expected, expected_info = processor.process_audio_streaming(next_audio)
    observed, observed_info = restored.streaming_processor.process_audio_streaming(next_audio)
    owner.audio_chunk_idx = owner.audio_encoder_chunk_idx = 30
    restored.audio_chunk_idx = restored.audio_encoder_chunk_idx = 30
    assert torch.equal(expected, observed)
    assert expected_info == observed_info
    assert processor._streaming_mel_processor.left_samples_dropped == 160000
    assert restored.streaming_processor.audio_processor is not processor.audio_processor
    assert c.api.export_stage0_state(restored, binding=c.binding) == c.api.export_stage0_state(
        owner, binding=c.binding
    )


def test_processor_configuration_mismatch_does_not_apply_snapshot(codec, processor_factory):
    owner = state(codec)
    owner.streaming_processor = processor_factory()
    owner.streaming_processor.process_audio_streaming(np.zeros(16560, dtype=np.float32))
    data = codec.api.export_stage0_state(owner, binding=codec.binding)
    target = processor_factory()
    target.audio_processor.mel_filters[0, 0] = 0.5
    with pytest.raises(codec.api.StateCodecError, match="processor_config_mismatch"):
        codec.api.stage_stage0_restore(
            data, binding=codec.binding, processor_factory=lambda: target
        )
    assert target._streaming_mel_processor.total_samples_processed == 0
    assert target._streaming_mel_processor.buffer.size == 0


def test_unknown_processor_fields_and_mel_frontier_refuse(codec, processor_factory):
    owner = state(codec)
    owner.streaming_processor = processor_factory()
    owner.streaming_processor.new_mutable_state = []
    with pytest.raises(codec.api.StateCodecError, match="processor_instance_fields"):
        codec.api.export_stage0_state(owner, binding=codec.binding)
    del owner.streaming_processor.new_mutable_state
    owner.streaming_processor._streaming_mel_processor.base_T = 1
    with pytest.raises(codec.api.StateCodecError, match="mel_frame_frontier"):
        codec.api.export_stage0_state(owner, binding=codec.binding)


def test_processor_source_drift_refuses(codec, processor_factory, monkeypatch, tmp_path):
    owner = state(codec)
    owner.streaming_processor = processor_factory()
    module = sys.modules[type(owner.streaming_processor).__module__]
    changed = tmp_path / "processing_minicpmo.py"
    changed.write_bytes(Path(module.__file__).read_bytes() + b"\n# changed source\n")
    monkeypatch.setattr(module, "__file__", str(changed))
    with pytest.raises(codec.api.StateCodecError, match="processor_source"):
        codec.api.export_stage0_state(owner, binding=codec.binding)


def _cache_only_owner(c, dims, *, dtype, length):
    owner = c.stage._MiniCPMO45Stage0SessionState(c.binding.session_id)
    owner.audio_past_key_values = c.cache(*dims)
    cache = owner.audio_past_key_values
    cache.reserve(length, dtype=dtype, device=torch.device("cpu"))
    layers, width = dims[0], dims[1]
    rows = torch.arange(layers * 2 * length * width, dtype=torch.float32)
    cache.commit(0, (rows.reshape(layers, 2, length, width) % 97 / 97).to(dtype))
    cache.length = length
    return owner


def test_full_profile_bf16_audio_cache_round_trips_within_old_cap(codec):
    """H100 refusal case: 24 layers x 1024 width x 500 positions of bf16 is 46.9 MiB, not 93.75."""
    c = codec
    dims = (24, 1024, 16, 500, 250)
    binding = replace(c.binding, audio_kv_dimensions=dims)
    owner = _cache_only_owner(c, dims, dtype=torch.bfloat16, length=500)
    old_cap = c.api.CodecLimits(max_bytes=64 * 1024 * 1024)
    data = c.api.export_stage0_state(owner, binding=binding, limits=old_cap)
    restored = c.api.stage_stage0_restore(data, binding=binding)
    assert restored.audio_past_key_values.length == 500
    assert torch.equal(
        restored.audio_past_key_values.history(500), owner.audio_past_key_values.history(500)
    )


def test_audio_cache_is_priced_by_actual_element_size(codec):
    c = codec
    dims = c.binding.audio_kv_dimensions
    limits = c.api.CodecLimits(max_bytes=3000)  # 32 positions: bf16 2,048 bytes, float32 4,096
    wide = _cache_only_owner(c, dims, dtype=torch.float32, length=32)
    with pytest.raises(c.api.StateCodecError, match="audio_cache_byte_budget"):
        c.api.export_stage0_state(wide, binding=c.binding, limits=limits)
    narrow = _cache_only_owner(c, dims, dtype=torch.bfloat16, length=32)
    try:
        c.api.export_stage0_state(narrow, binding=c.binding, limits=limits)
    except c.api.StateCodecError as exc:
        assert "audio_cache_byte_budget" not in str(exc)


def test_profile_worst_case_stage0_fits_the_shared_inline_ceiling(codec, source):
    """Structural maxima from the frozen profile bound Stage0 below the inline transport ceiling."""
    import json
    import re
    from pathlib import Path

    c = codec
    limits = c.api.CodecLimits()
    ceilings = {
        "stage0_capture": "vllm_omni/worker/stage0_capture.py",
        "ar_kv_codec": "vllm_omni/worker/ar_kv_codec.py",
    }
    values = {}
    for name, path in ceilings.items():
        text = (source / path).read_text()
        match = re.search(r"^(?:INLINE_COMPONENT_CEILING|MAX_BYTES) = ([0-9 *]+)$", text, re.M)
        values[name] = math.prod(int(part) for part in match.group(1).split("*"))
    assert values["stage0_capture"] == values["ar_kv_codec"] == limits.max_bytes == 1024**3
    profile = json.loads(
        (
            Path(__file__).resolve().parents[1] / "qualification/single-session-v1.resolved.json"
        ).read_text()
    )
    stage0 = profile["stages"][0]
    assert profile["dtype"] == "bfloat16" and limits.max_context_rows == stage0["max_model_len"]
    hidden, element = 4096, 2  # observed H100 context row shape [1, 4096] bf16
    worst = (
        stage0["max_model_len"] * hidden * element  # committed context rows
        + stage0["max_num_batched_tokens"] * hidden * element  # prepared append inputs
        + 500 * 24 * 2 * 1024 * element  # streaming audio-encoder KV at max positions
        + limits.max_audio_samples * 4  # float32 audio buffer
        + limits.max_metadata_bytes
    )
    assert worst < limits.max_bytes
