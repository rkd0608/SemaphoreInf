"""MiniCPM-o 4.5 model package under the ADR-055 contract: honest tier, routing and refusals."""

import re

import pytest
from semaphore_adapters.minicpmo_state import (
    COMPONENTS,
    ENGINE_UTILITIES,
    REQUEST_MAX_BYTES,
    TALKER_MAX_BYTES,
    minicpmo_providers,
)
from semaphore_adapters.state_contract import (
    Boundary,
    Component,
    Disposition,
    LifecycleDriver,
    LifecycleError,
    NotReady,
    Readiness,
    RestoreRefused,
)
from semaphore_adapters.state_tiers import ContinuityTier, negotiate_tier

BOUNDARY = Boundary("session", 1, "a" * 32, 10, 20, 20)


class FakePort:
    """Records calls; answers like the engine utilities named in ENGINE_UTILITIES."""

    def __init__(self, *, not_ready=None, payload=b"component"):
        self.calls, self.not_ready, self.payload = [], not_ready or {}, payload

    def readiness(self, key, boundary):
        self.calls.append(("readiness", key))
        reasons = self.not_ready.get(key)
        return Readiness(False, reasons) if reasons else Readiness(True)

    def settle(self, key, boundary):
        self.calls.append(("settle", key))

    def capture(self, key, boundary):
        self.calls.append(("capture", key))
        return self.payload

    def stage(self, key, component, target):
        raise AssertionError("restore is not wired for any MiniCPM-o component yet")

    install = discard = stage

    def absent(self, key):
        self.calls.append(("absent", key))
        return True


class Engine:
    def __init__(self):
        self.paused = self.resumed = 0

    def pause(self, operation_id):
        self.paused += 1
        return BOUNDARY

    def resume(self):
        self.resumed += 1

    def authority_current(self, boundary):
        return True

    def activate(self):
        raise AssertionError("never activated")


def _by_key(port=None):
    return {p.describe().key: p for p in minicpmo_providers(port or FakePort())}


def test_tier_is_resident_only_and_names_every_missing_durable_component():
    decision = negotiate_tier(tuple(p.describe() for p in minicpmo_providers(FakePort())))
    assert decision.tier is ContinuityTier.RESIDENT_ONLY
    assert decision.reasons == (
        "not_durable:stage0.thinker",
        "not_durable:stage0.ar_kv",
        "not_durable:stage0.ar_request",
        "not_durable:stage1.talker_state",
        "not_durable:stage1.ar_kv",
        "not_durable:stage1.ar_request",
        "not_durable:stage2.ar_request",
        "not_durable:process.rng",
    )


def test_declarations_match_the_hardware_boundary_inventory():
    specs = {spec.key: spec for spec in COMPONENTS}
    assert specs["stage2.code2wav"].disposition is Disposition.ABSENT_AT_BOUNDARY
    assert specs["shared.reference_audio"].disposition is Disposition.SHARED_ASSET
    assert [k for k, s in specs.items() if s.requires_settlement] == ["stage0.thinker"]
    captured = {k for k, s in specs.items() if s.capture}
    assert captured == {
        "stage0.thinker",
        "stage0.ar_kv",
        "stage0.ar_request",
        "stage1.talker_state",
        "stage1.ar_kv",
        "stage1.ar_request",
        "stage2.ar_request",
    }
    assert set(ENGINE_UTILITIES) == captured | {"stage2.code2wav"}
    assert ENGINE_UTILITIES["stage1.ar_request"] == "omni_capture_talker_request_component"
    assert ENGINE_UTILITIES["stage2.ar_request"] == "omni_capture_code2wav_request_component"
    assert specs["stage1.ar_request"].max_bytes == specs["stage2.ar_request"].max_bytes == 64 << 20
    assert specs["stage1.talker_state"].schema.name == "minicpmo45.talker_model_state"
    assert TALKER_MAX_BYTES == (1 << 20) + 16 + 4096 * 768 * 2 + 2 * 16 * 8
    assert not any(spec.restore for spec in COMPONENTS)


def test_implemented_captures_route_to_the_engine_port_and_stay_bounded():
    port = FakePort()
    providers = _by_key(port)
    assert providers["stage1.talker_state"].capture(BOUNDARY) == b"component"
    assert ("capture", "stage1.talker_state") in port.calls
    big = _by_key(FakePort(payload=b"x" * (TALKER_MAX_BYTES + 1)))
    with pytest.raises(
        LifecycleError, match=re.escape("component_exceeds_declared_bound:stage1.talker_state")
    ):
        big["stage1.talker_state"].capture(BOUNDARY)
    with pytest.raises(LifecycleError, match=re.escape("capture_payload_type:stage0.ar_kv")):
        _by_key(FakePort(payload="text"))["stage0.ar_kv"].capture(BOUNDARY)


@pytest.mark.parametrize("key", ["stage1.ar_request", "stage2.ar_request"])
def test_stage_request_captures_route_to_the_port_and_stay_bounded(key):
    port = FakePort()
    assert _by_key(port)[key].capture(BOUNDARY) == b"component"
    assert ("capture", key) in port.calls
    big = _by_key(FakePort(payload=b"x" * (REQUEST_MAX_BYTES + 1)))
    with pytest.raises(LifecycleError, match=re.escape("component_exceeds_declared_bound:" + key)):
        big[key].capture(BOUNDARY)
    # Capture alone is not durability: restore stays refused until it is wired and tested.
    component = Component.of(_by_key()[key].describe(), BOUNDARY, b"x")
    with pytest.raises(RestoreRefused, match=re.escape("restore_unimplemented:" + key)):
        _by_key()[key].stage(component, BOUNDARY)


@pytest.mark.parametrize("key", ["process.rng"])
def test_missing_engine_captures_refuse_by_name(key):
    with pytest.raises(LifecycleError, match=re.escape("capture_unimplemented:" + key)):
        _by_key()[key].capture(BOUNDARY)


def test_restore_refuses_every_component_until_it_is_wired():
    providers = _by_key()
    component = Component.of(providers["stage0.thinker"].describe(), BOUNDARY, b"x")
    for key, provider in providers.items():
        with pytest.raises(RestoreRefused, match=re.escape("restore_unimplemented:" + key)):
            provider.stage(component, BOUNDARY)


def test_only_the_thinker_settles_and_vocoder_work_blocks_the_boundary():
    port = FakePort()
    engine = Engine()
    driver = LifecycleDriver(minicpmo_providers(port))
    assert driver.settle(engine, "b" * 32) == BOUNDARY
    assert [call for call in port.calls if call[0] == "settle"] == [("settle", "stage0.thinker")]
    with pytest.raises(LifecycleError, match=re.escape("no_settlement:stage1.talker_state")):
        _by_key()["stage1.talker_state"].settle(BOUNDARY)
    busy = LifecycleDriver(
        minicpmo_providers(FakePort(not_ready={"stage2.code2wav": ("prefetch_present",)}))
    )
    with pytest.raises(NotReady) as refused:
        busy.settle(engine, "c" * 32)
    assert refused.value.reasons == ("stage2.code2wav:prefetch_present",)
    assert not busy.uncertain


def test_shared_reference_audio_is_never_session_state():
    provider = _by_key()["shared.reference_audio"]
    assert provider.readiness(BOUNDARY).ready and provider.absent()
    with pytest.raises(
        LifecycleError, match=re.escape("capture_unimplemented:shared.reference_audio")
    ):
        provider.capture(BOUNDARY)


def test_release_evidence_asks_the_port_for_every_session_component():
    port = FakePort()
    assert LifecycleDriver(minicpmo_providers(port)).released() == ()
    asked = {key for kind, key in port.calls if kind == "absent"}
    assert asked == {
        spec.key for spec in COMPONENTS if spec.disposition is not Disposition.SHARED_ASSET
    }
