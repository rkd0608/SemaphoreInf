"""ADR-055: the model-neutral state-provider contract, its tiers and its conformance kit."""

import dataclasses
import re
from pathlib import Path

import pytest
from semaphore_adapters.name_branching_guard import scan
from semaphore_adapters.reference_state_model import ReferenceFactory
from semaphore_adapters.state_conformance import CHECKS, run_kit
from semaphore_adapters.state_contract import (
    ComponentDescriptor,
    ComponentSchema,
    Disposition,
    LifecycleDriver,
    LifecycleError,
)
from semaphore_adapters.state_tiers import ContinuityTier, negotiate_tier

PACKAGE = Path(__file__).resolve().parents[1] / "src" / "semaphore_adapters"


def test_reference_plant_passes_every_conformance_check():
    results = run_kit(ReferenceFactory())
    assert len(results) == len(CHECKS)
    assert all(result.passed for result in results), [r for r in results if not r.passed]


def test_kit_catches_settlement_that_diverges_from_the_natural_commit():
    """Settling must leave exactly the state the next natural step would."""
    results = {r.name: r for r in run_kit(ReferenceFactory(variant="double_commit"))}
    assert not results["settlement_equivalence"].passed
    assert results["settlement_equivalence"].detail == "settle_diverges_from_natural"


def test_kit_catches_capture_that_mutates_state():
    results = {r.name: r for r in run_kit(ReferenceFactory(variant="capture_mutates"))}
    assert not results["capture_read_only"].passed
    assert results["capture_read_only"].detail == "capture_changed_state"


def _descriptor(key, *, durable, disposition=Disposition.SESSION_STATE):
    return ComponentDescriptor(key, ComponentSchema(key, 1), disposition, 1024, durable=durable)


def test_tier_degrades_honestly_with_named_missing_components():
    durable = negotiate_tier((_descriptor("a", durable=True), _descriptor("b", durable=True)))
    assert durable.tier is ContinuityTier.DURABLE_TURN_BOUNDARY and not durable.reasons
    partial = negotiate_tier(
        (
            _descriptor("a", durable=True),
            _descriptor("b", durable=False),
            _descriptor("asset", durable=False, disposition=Disposition.SHARED_ASSET),
        )
    )
    assert partial.tier is ContinuityTier.RESIDENT_ONLY
    assert partial.reasons == ("not_durable:b",)
    assert negotiate_tier(()).tier is ContinuityTier.RESIDENT_ONLY
    duplicate = negotiate_tier((_descriptor("a", durable=True), _descriptor("a", durable=True)))
    assert duplicate.reasons == ("invalid_component_set",)


def test_only_session_state_can_be_declared_durable():
    with pytest.raises(ValueError, match="only_session_state_is_captured"):
        _descriptor("asset", durable=True, disposition=Disposition.SHARED_ASSET)
    with pytest.raises(ValueError, match="invalid_component_descriptor"):
        ComponentDescriptor("k", ComponentSchema("k", 0), Disposition.DERIVED, 0)


@pytest.mark.parametrize("module", ["state_tiers.py", "state_contract.py", "state_conformance.py"])
def test_contract_decisions_never_branch_on_identity(module):
    assert scan((PACKAGE / module).read_text(encoding="utf-8")) == ()


def test_failed_install_discards_everything_and_never_activates():
    factory = ReferenceFactory()
    source, providers = factory.new("session")
    for token in [3, 1, 4, 1, 5]:
        factory.step(source, token)
    factory.advance_to_ready(source, [(7 * i + 3) % 11 for i in range(64)])
    components = LifecycleDriver(providers).checkpoint(source, "a" * 32)
    target, target_providers = factory.new("session", quarantined=True)

    class ExplodingInstall:
        def __init__(self, inner):
            self.inner = inner

        def __getattr__(self, name):
            return getattr(self.inner, name)

        def install(self, staged):
            raise LifecycleError("install_failed")

    wrapped = (target_providers[0], ExplodingInstall(target_providers[1]))
    driver = LifecycleDriver(wrapped)
    boundary = dataclasses.replace(components[0].boundary, operation_id="b" * 32)
    with pytest.raises(LifecycleError, match="install_failed"):
        driver.restore(target, components, boundary)
    assert target.activations == 0 and target.quarantined
    assert driver.released() == ()


def test_not_ready_leaves_the_session_resumable_without_uncertainty():
    factory = ReferenceFactory()
    engine, providers = factory.new("session")
    driver = LifecycleDriver(providers)
    for token in range(40):
        factory.step(engine, token)
        if engine.turn_open:
            break
    with pytest.raises(
        LifecycleError, match=re.escape("boundary_not_ready:reference.head:turn_open")
    ):
        driver.checkpoint(engine, "c" * 32)
    assert not driver.uncertain
    driver.resume(engine)
    factory.step(engine, 1)
