"""Talker (stage 1) model-owned session component and Code2Wav boundary evidence (ADR-055).

Real CodecState class and the real Talker codec module run on CPU tensors. Talker KV pages, native
request metadata, process RNG, device copies and activation are separate; none is claimed here.
"""

import hashlib
import importlib.util
import sys
from types import SimpleNamespace

import pytest

from infra.engine.tests.test_state_inventory import ast_module

torch = pytest.importorskip("torch")
MODEL = "vllm_omni/model_executor/models/minicpmo_4_5/"
# vLLM-Omni carries the session's one pipeline request id (role stage0) through every stage.
RID = "duplex-s.bmF0aXZlLXRlc3Qtc2Vzc2lvbg.e.1.r.stage0"
HIDDEN, VOCAB, WINDOW = 8, 32, 16


@pytest.fixture
def talker_codec(source, monkeypatch):
    name = "vllm_omni.model_executor.models.minicpmo_4_5.talker_state_codec"
    spec = importlib.util.spec_from_file_location(name, source / MODEL / "talker_state_codec.py")
    module = importlib.util.module_from_spec(spec)
    monkeypatch.setitem(sys.modules, name, module)
    spec.loader.exec_module(module)
    return module


@pytest.fixture
def codec_state_cls(source, monkeypatch):
    def index_to_device(values, device, dtype=torch.long):
        return torch.tensor(values, dtype=dtype, device=device)

    module = ast_module(
        source,
        MODEL + "codec_state.py",
        {"CodecState"},
        "talker_codec_state_under_test",
        monkeypatch,
        scope={"index_to_device": index_to_device, "to_device_nonblocking": lambda t, d: t.to(d)},
    )
    return module.CodecState


def _binding(talker_codec, **overrides):
    values = {
        "session_id": "native-test-session",
        "profile_sha256": "9" * 64,
        "model_revision": "eb4141de24550a3a1a4082f718be58f46b761728",
        "hidden_size": HIDDEN,
        "num_audio_tokens": VOCAB,
        "codec_window": WINDOW,
        "penalty_window": 16,
        "max_condition_rows": 64,
    }
    values.update(overrides)
    return talker_codec.TalkerBinding(**values)


def _model(codec_state_cls, *, capacity=4):
    return SimpleNamespace(
        _hidden_size=HIDDEN,
        _num_audio_tokens=VOCAB,
        _request_audio_states={},
        _request_condition_states={},
        _decode_codec_ids={},
        _request_generators={},
        _request_codec_device_states={},
        _request_codec_device_inputs={},
        _request_codec_history={},
        _deferred_cleanup_ids=set(),
        _device_codec_state=codec_state_cls("cpu", VOCAB, capacity=capacity, window=WINDOW),
        _force_eos_rows=None,
        _mask_eos_rows=None,
        _pending_force_eos_rows=None,
        _penalty_histories=None,
        batch_stop_logits=None,
        _k_last_stop_rows=None,
    )


@pytest.fixture
def live(codec_state_cls):
    """The H100 boundary shape: one session request, its condition and its talker_codec slot row."""
    model = _model(codec_state_cls)
    state = {
        "finished": True,
        "step": 0,
        "max_tokens": 120,
        "min_tokens": 5,
        "turn_end_drain": 2,
        "recent_codes": torch.arange(16, dtype=torch.long) % VOCAB,
    }
    model._device_codec_state.prepare([(RID, state)])
    # Device-side decode advanced the row beyond the host dict (CUDA never reads it back).
    slot = state["_gpu_slot"]
    model._device_codec_state.state[slot] = torch.tensor([17, 1, 119, 5, 2])
    model._device_codec_state.history[slot] = (torch.arange(WINDOW) * 3) % VOCAB
    model._request_audio_states[RID] = state
    model._request_condition_states[RID] = {
        "condition_seq": 4,
        "condition": torch.randn(3, HIDDEN).to(torch.bfloat16),
        "base_recent_codes": torch.arange(16, dtype=torch.long) % 7,
    }
    for name in ("_decode_codec_ids", "_request_generators", "_request_codec_device_states"):
        getattr(model, name)[RID] = None
    return model


def _digest(model):
    parts = []
    for name in ("_request_audio_states", "_request_condition_states"):
        for key, value in sorted(getattr(model, name).items()):
            for field, item in sorted(value.items()):
                data = item.float().numpy().tobytes() if isinstance(item, torch.Tensor) else item
                parts.append(repr((name, key, field, data)))
    codec_state = model._device_codec_state
    parts.append(repr(sorted(codec_state.slots.items())))
    parts.append(codec_state.state.numpy().tobytes() + codec_state.history.numpy().tobytes())
    return hashlib.sha256(repr(parts).encode()).hexdigest()


def test_capture_is_read_only_and_restores_exactly_into_an_empty_target(
    talker_codec, live, codec_state_cls
):
    fences = []
    before = _digest(live)
    data = talker_codec.capture_talker_state(
        live, RID, _binding(talker_codec), fence=lambda: fences.append(1)
    )
    assert _digest(live) == before and fences == [1]
    staged = talker_codec.stage_talker_restore(data, _binding(talker_codec))
    target = _model(codec_state_cls)
    target._device_codec_state.free_slots.pop()  # a different slot index must not matter
    assert talker_codec.talker_state_absent(target, RID)
    receipt = talker_codec.install_talker_state(target, staged, RID, device="cpu")
    slot = target._device_codec_state.slots[RID]
    assert receipt["slot"] == slot and target._request_audio_states[RID]["_gpu_slot"] == slot
    assert slot != live._device_codec_state.slots[RID]
    assert torch.equal(target._device_codec_state.state[slot], torch.tensor([17, 1, 119, 5, 2]))
    condition = target._request_condition_states[RID]["condition"]
    assert condition.dtype is torch.bfloat16
    assert torch.equal(condition, live._request_condition_states[RID]["condition"])
    # Recapture of the restored target is byte-identical: slot indices are not identity.
    again = talker_codec.capture_talker_state(
        target, RID, _binding(talker_codec), fence=lambda: None
    )
    assert again == data


def test_restored_tensors_are_private_copies(talker_codec, live, codec_state_cls):
    staged = talker_codec.stage_talker_restore(
        talker_codec.capture_talker_state(live, RID, _binding(talker_codec), fence=lambda: None),
        _binding(talker_codec),
    )
    target = _model(codec_state_cls)
    talker_codec.install_talker_state(target, staged, RID, device="cpu")
    target._request_audio_states[RID]["recent_codes"][0] = 31
    assert live._request_audio_states[RID]["recent_codes"][0] == 0


@pytest.mark.parametrize(
    ("mutate", "reason"),
    [
        (
            lambda m: m._decode_codec_ids.__setitem__(RID, object()),
            "transient_owner:decode_codec_ids",
        ),
        (
            lambda m: m._request_generators.__setitem__(RID, torch.Generator()),
            "transient_owner:request_generators",
        ),
        (lambda m: setattr(m, "_force_eos_rows", [True]), "step_owner:force_eos_rows"),
        (lambda m: m._deferred_cleanup_ids.add(RID), "cleanup_pending"),
        (lambda m: m._request_audio_states[RID].__setitem__("codes", {}), "field:codes"),
        (
            lambda m: m._request_condition_states[RID].__setitem__("recompute", {}),
            "condition_field:recompute",
        ),
        (lambda m: m._request_audio_states[RID].__setitem__("_gpu_slot", 3), "slot_mismatch"),
        (lambda m: m._request_audio_states[RID].__setitem__("step", True), "value:step"),
        (
            lambda m: m._request_audio_states[RID].__setitem__(
                "recent_codes", torch.tensor([VOCAB])
            ),
            "value:recent_codes",
        ),
        (
            lambda m: m._request_condition_states[RID].__setitem__(
                "condition", torch.zeros(3, HIDDEN + 1, dtype=torch.bfloat16)
            ),
            "value:condition",
        ),
        (lambda m: m._request_audio_states.pop(RID), "audio_state_missing"),
    ],
)
def test_capture_refuses_unreviewed_or_inconsistent_boundary_state(
    talker_codec, live, mutate, reason
):
    mutate(live)
    before = _digest(live) if RID in live._request_audio_states else None
    with pytest.raises(talker_codec.TalkerStateError, match="talker_state_" + reason):
        talker_codec.capture_talker_state(live, RID, _binding(talker_codec), fence=lambda: None)
    if before is not None:
        assert _digest(live) == before


def test_capture_refuses_a_model_that_does_not_match_the_binding(talker_codec, live):
    with pytest.raises(talker_codec.TalkerStateError, match="talker_state_model_config"):
        talker_codec.capture_talker_state(
            live, RID, _binding(talker_codec, hidden_size=16), fence=lambda: None
        )


def _bytes(talker_codec, live):
    return talker_codec.capture_talker_state(live, RID, _binding(talker_codec), fence=lambda: None)


@pytest.mark.parametrize(
    ("corrupt", "binding", "reason"),
    [
        (lambda d: b"X" + d[1:], {}, "magic"),
        (lambda d: d + b"\x00", {}, "trailing_bytes"),
        (lambda d: d[:-1], {}, "tensor_bounds"),
        (lambda d: d, {"session_id": "other"}, "binding"),
        (lambda d: d, {"profile_sha256": "8" * 64}, "binding"),
        (lambda d: d, {"max_condition_rows": 2}, "value:condition"),
    ],
)
def test_staging_refuses_corrupt_or_foreign_components(
    talker_codec, live, corrupt, binding, reason
):
    data = corrupt(_bytes(talker_codec, live))
    with pytest.raises(talker_codec.TalkerStateError, match="talker_state_" + reason):
        talker_codec.stage_talker_restore(data, _binding(talker_codec, **binding))


def test_staging_refuses_a_header_that_is_not_canonical(talker_codec, live):
    data = _bytes(talker_codec, live)
    size = int.from_bytes(data[8:16], "big")
    header = data[16 : 16 + size].replace(b'"schema"', b'"schema" ', 1)
    forged = data[:8] + len(header).to_bytes(8, "big") + header + data[16 + size :]
    with pytest.raises(talker_codec.TalkerStateError, match="talker_state_header"):
        talker_codec.stage_talker_restore(forged, _binding(talker_codec))


def test_install_is_all_or_nothing(talker_codec, live, codec_state_cls):
    staged = talker_codec.stage_talker_restore(_bytes(talker_codec, live), _binding(talker_codec))
    occupied = _model(codec_state_cls)
    occupied._request_condition_states[RID] = {"condition_seq": 0}
    with pytest.raises(talker_codec.TalkerStateError, match="talker_state_target_not_empty"):
        talker_codec.install_talker_state(occupied, staged, RID, device="cpu")
    assert RID not in occupied._request_audio_states and not occupied._device_codec_state.slots
    full = _model(codec_state_cls, capacity=1)
    full._device_codec_state.free_slots.clear()
    with pytest.raises(talker_codec.TalkerStateError, match="talker_state_target_slot_capacity"):
        talker_codec.install_talker_state(full, staged, RID, device="cpu")
    assert talker_codec.talker_state_absent(full, RID)
    failing = _model(codec_state_cls)
    with pytest.raises(talker_codec.TalkerStateError, match="talker_state_target_device"):
        talker_codec.install_talker_state(failing, staged, RID, device="meta-not-a-device")
    assert talker_codec.talker_state_absent(failing, RID)
    assert sorted(failing._device_codec_state.free_slots) == [0, 1, 2, 3]


def test_discard_releases_and_zeroes_the_installed_slot(talker_codec, live, codec_state_cls):
    staged = talker_codec.stage_talker_restore(_bytes(talker_codec, live), _binding(talker_codec))
    target = _model(codec_state_cls)
    slot = talker_codec.install_talker_state(target, staged, RID, device="cpu")["slot"]
    talker_codec.discard_talker_state(target, RID)
    assert talker_codec.talker_state_absent(target, RID)
    assert slot in target._device_codec_state.free_slots
    assert not target._device_codec_state.state[slot].any()
    assert not target._device_codec_state.history[slot].any()
    talker_codec.discard_talker_state(target, RID)  # idempotent


def test_absence_covers_every_request_owner(talker_codec, codec_state_cls):
    model = _model(codec_state_cls)
    assert talker_codec.talker_state_absent(model, RID)
    for name in ("_request_codec_history", "_request_audio_states"):
        model = _model(codec_state_cls)
        getattr(model, name)[RID] = {}
        assert not talker_codec.talker_state_absent(model, RID)
    model = _model(codec_state_cls)
    model._device_codec_state.slots[RID] = 0
    assert not talker_codec.talker_state_absent(model, RID)
    model = _model(codec_state_cls)
    model._deferred_cleanup_ids.add(RID)
    assert not talker_codec.talker_state_absent(model, RID)


def _vocoder(**overrides):
    values = {"_states": {}, "_request_prompt_keys": {RID: "a" * 64}, "_prefetch_queue": {}}
    values.update(overrides)
    return SimpleNamespace(**values)


def test_code2wav_boundary_is_absent_request_state_plus_prompt_identity(talker_codec):
    evidence = talker_codec.code2wav_boundary_evidence(_vocoder(), RID)
    assert evidence == {
        "schema": ["minicpmo45.code2wav_boundary", 1],
        "request_state_absent": True,
        "prefetch_absent": True,
        "prompt_key": "a" * 64,
    }
    talker_codec.require_code2wav_boundary(evidence)


@pytest.mark.parametrize(
    ("overrides", "reason"),
    [
        ({"_states": {RID: object()}}, "request_state_present"),
        ({"_prefetch_queue": {RID: object()}}, "prefetch_present"),
    ],
)
def test_code2wav_boundary_refuses_live_vocoder_work(talker_codec, overrides, reason):
    evidence = talker_codec.code2wav_boundary_evidence(_vocoder(**overrides), RID)
    with pytest.raises(talker_codec.TalkerStateError, match="code2wav_" + reason):
        talker_codec.require_code2wav_boundary(evidence)


def test_code2wav_prompt_key_must_be_a_content_digest(talker_codec):
    with pytest.raises(talker_codec.TalkerStateError, match="code2wav_prompt_key"):
        talker_codec.code2wav_boundary_evidence(
            _vocoder(_request_prompt_keys={RID: "ref.wav"}), RID
        )
