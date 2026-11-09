"""Model-neutral conformance kit for state providers (ADR-055).

Every model package's providers must pass these checks against its own plant factory before the
platform offers the durable tier. The checks encode what real hardware taught us, notably
``settlement_equivalence``: settling and then continuing must equal continuing without settling.

A factory supplies ``new(session_id, lease_epoch=, quarantined=) -> (engine, providers)``,
``step(engine, token)``, ``digest(engine)``, ``advance_to_ready(engine, tokens)`` and
``close(engine)``.
"""

from __future__ import annotations

import dataclasses
from collections.abc import Callable
from dataclasses import dataclass

from .state_contract import (
    Boundary,
    LifecycleDriver,
    LifecycleError,
    NotReady,
    RestoreRefused,
)
from .state_tiers import ContinuityTier, negotiate_tier

__all__ = ["CheckResult", "run_kit"]

PREFIX = [3, 1, 4, 1, 5, 9, 2, 6]
SILENCE = [0] * 64  # a live client keeps streaming; silence lets the model close its turn
CONTINUE = [2, 7, 1, 8, 2, 8]


@dataclass(frozen=True, slots=True)
class CheckResult:
    """One named check; ``detail`` carries a bounded reason, never state content."""

    name: str
    passed: bool
    detail: str = ""


def _prepared(factory, session_id: str = "conformance"):
    engine, providers = factory.new(session_id)
    for token in PREFIX:
        factory.step(engine, token)
    factory.advance_to_ready(engine, SILENCE)
    return engine, providers


def _continue(factory, engine) -> list[int]:
    return [factory.step(engine, token) for token in CONTINUE]


def check_capture_read_only(factory) -> CheckResult:
    engine, providers = _prepared(factory)
    driver = LifecycleDriver(providers)
    components = driver.checkpoint(engine, "a" * 32)
    before = factory.digest(engine)
    again = [p.capture(c.boundary) for p, c in zip(_durable(providers), components, strict=True)]
    same = factory.digest(engine) == before and again == [c.payload for c in components]
    return CheckResult("capture_read_only", same, "" if same else "capture_changed_state")


def check_not_ready_is_reversible(factory) -> CheckResult:
    engine, providers = factory.new("conformance")
    driver = LifecycleDriver(providers)
    for token in PREFIX + PREFIX:
        factory.step(engine, token)
        boundary = Boundary("conformance", 1, "probe", 0, 0, 0)
        if not driver.readiness(boundary).ready:
            break
    else:
        return CheckResult("not_ready_is_reversible", True, "plant_never_not_ready")
    before = factory.digest(engine)
    try:
        driver.checkpoint(engine, "b" * 32)
    except NotReady:
        pass
    else:
        return CheckResult("not_ready_is_reversible", False, "not_ready_boundary_captured")
    unchanged = factory.digest(engine) == before and not driver.uncertain
    driver.resume(engine)
    factory.step(engine, CONTINUE[0])
    return CheckResult(
        "not_ready_is_reversible", unchanged, "" if unchanged else "not_ready_mutated"
    )


def check_settlement_equivalence(factory) -> CheckResult:
    settled, providers = _prepared(factory, "settled")
    natural, _ = _prepared(factory, "natural")
    driver = LifecycleDriver(providers)
    driver.settle(settled, "c" * 32)  # settlement alone: capture guards must not mask divergence
    driver.resume(settled)
    natural.pause("d" * 32)
    natural.resume()
    outputs = (_continue(factory, settled), _continue(factory, natural))
    digests = (factory.digest(settled), factory.digest(natural))
    same = outputs[0] == outputs[1] and digests[0] == digests[1]
    return CheckResult(
        "settlement_equivalence", same, "" if same else "settle_diverges_from_natural"
    )


def check_round_trip_continuation(factory) -> CheckResult:
    source, providers = _prepared(factory, "session")
    components = LifecycleDriver(providers).checkpoint(source, "e" * 32)
    target, target_providers = factory.new("session", lease_epoch=2, quarantined=True)
    boundary = dataclasses.replace(components[0].boundary, lease_epoch=2, operation_id="f" * 32)
    LifecycleDriver(target_providers).restore(target, components, boundary)
    LifecycleDriver(providers).resume(source)
    same = _continue(factory, source) == _continue(factory, target)
    same = same and factory.digest(source) == factory.digest(target)
    return CheckResult("round_trip_continuation", same, "" if same else "restored_diverges")


def check_bad_candidates_never_activate(factory) -> CheckResult:
    source, providers = _prepared(factory, "session")
    components = LifecycleDriver(providers).checkpoint(source, "g" * 32)
    first = components[0]
    candidates: dict[str, Callable] = {
        "corrupt_payload": lambda c: (
            dataclasses.replace(c[0], payload=c[0].payload + b" "),
            *c[1:],
        ),
        "wrong_schema": lambda c: (
            dataclasses.replace(
                c[0], schema=dataclasses.replace(c[0].schema, revision=c[0].schema.revision + 1)
            ),
            *c[1:],
        ),
        "missing_component": lambda c: c[1:],
        "duplicate_component": lambda c: (*c, c[0]),
    }
    failures = []
    for name, mutate in candidates.items():
        failures += _refused(factory, mutate(components), first.boundary, name)
    failures += _refused(
        factory, components, dataclasses.replace(first.boundary, session_id="x"), "foreign"
    )
    failures += _refused(factory, components, first.boundary, "stale_target_authority", lease=9)
    passed = not failures
    return CheckResult("bad_candidates_never_activate", passed, ",".join(failures))


def _refused(factory, components, boundary, name, *, lease: int | None = None) -> list[str]:
    target, providers = factory.new(
        "session", lease_epoch=lease or boundary.lease_epoch, quarantined=True
    )
    driver = LifecycleDriver(providers)
    try:
        driver.restore(target, tuple(components), boundary)
    except RestoreRefused:
        clean = target.activations == 0 and not driver.released()
        return [] if clean else [name + ":partial_state_left"]
    except LifecycleError:
        return [name + ":wrong_refusal_type"]
    return [name + ":activated"]


def check_uncertain_settlement_is_sticky(factory) -> CheckResult:
    engine, providers = _prepared(factory)
    settling = [p for p in providers if p.describe().requires_settlement]
    if not settling:
        return CheckResult("uncertain_settlement_is_sticky", True, "no_settling_providers")
    failing = tuple(_FailingSettle(p) if p is settling[0] else p for p in providers)
    driver = LifecycleDriver(failing)
    try:
        driver.checkpoint(engine, "h" * 32)
    except RuntimeError:
        pass
    refusals = 0
    for action in (lambda: driver.resume(engine), lambda: driver.checkpoint(engine, "i" * 32)):
        try:
            action()
        except LifecycleError:
            refusals += 1
    passed = driver.uncertain and refusals == 2
    return CheckResult(
        "uncertain_settlement_is_sticky", passed, "" if passed else "uncertainty_cleared"
    )


def check_release_evidence(factory) -> CheckResult:
    engine, providers = _prepared(factory)
    factory.close(engine)
    left = LifecycleDriver(providers).released()
    return CheckResult("release_evidence", not left, ",".join(left))


def check_durable_tier_declared(factory) -> CheckResult:
    _, providers = factory.new("tier")
    decision = negotiate_tier(tuple(p.describe() for p in providers))
    passed = decision.tier is ContinuityTier.DURABLE_TURN_BOUNDARY
    return CheckResult("durable_tier_declared", passed, ",".join(decision.reasons))


class _FailingSettle:
    """Wraps a provider so its settlement fails after starting, like an ambiguous device fence."""

    def __init__(self, inner) -> None:
        self.inner = inner

    def __getattr__(self, name):
        return getattr(self.inner, name)

    def settle(self, boundary):
        raise RuntimeError("injected_settlement_failure")


def _durable(providers):
    return [p for p in providers if p.describe().durable]


CHECKS = (
    check_capture_read_only,
    check_not_ready_is_reversible,
    check_settlement_equivalence,
    check_round_trip_continuation,
    check_bad_candidates_never_activate,
    check_uncertain_settlement_is_sticky,
    check_release_evidence,
    check_durable_tier_declared,
)


def run_kit(factory) -> tuple[CheckResult, ...]:
    """Run every check on fresh plants; an exception is a failed check with its type recorded."""
    results = []
    for check in CHECKS:
        name = check.__name__.removeprefix("check_")
        try:
            results.append(check(factory))
        except Exception as exc:  # a crash is a failure, never a skip
            results.append(CheckResult(name, False, "raised:" + type(exc).__name__))
    return tuple(results)
