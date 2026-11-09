"""Model-neutral session state-provider contract and its generic lifecycle driver (ADR-055).

The platform owns the lifecycle; a model package owns only per-component state semantics. Rules here
are the ones the 2026-11-06 H100 campaign established on a real duplex model, generalized:

- "Not ready" at a paused boundary is a reversible answer, never a poisoned session.
- Settlement (a host mutation needed before capture) marks the session uncertain *before* it runs;
  a failed or ambiguous settlement stays uncertain until process retirement.
- Capture is read-only and refuses any component above its declared, profile-derived bound.
- Restore is all-or-nothing into a quarantined, nonemitting target: validate every component
  before staging, recheck authority before and after install, activate exactly once, discard on any
  failure.
- Nothing here branches on model or engine identity; decisions use declared capabilities only.
"""

from __future__ import annotations

import hashlib
from dataclasses import dataclass
from enum import StrEnum
from typing import Protocol

__all__ = [
    "Boundary",
    "Component",
    "ComponentDescriptor",
    "ComponentSchema",
    "Disposition",
    "EngineDriver",
    "LifecycleDriver",
    "LifecycleError",
    "NotReady",
    "Readiness",
    "RestoreRefused",
    "SettleReceipt",
    "StateProvider",
]


class Disposition(StrEnum):
    """How a component relates to the session; anything undeclared is refused, never dropped."""

    SESSION_STATE = "session_state"  # must be captured (durable tier) or reported lost
    SHARED_ASSET = "shared_asset"  # immutable weights/references, identified by content digest
    DERIVED = "derived"  # rebuilt deterministically from captured state on restore
    ABSENT_AT_BOUNDARY = "absent_at_boundary"  # provider must prove it is empty at the boundary


@dataclass(frozen=True, slots=True)
class ComponentSchema:
    """Wire identity of one component format; a different revision is never silently accepted."""

    name: str
    revision: int


@dataclass(frozen=True, slots=True)
class ComponentDescriptor:
    """What a provider declares before any session runs; drives tier negotiation and bounds."""

    key: str
    schema: ComponentSchema
    disposition: Disposition
    max_bytes: int  # profile-derived worst case, priced by real element sizes
    requires_settlement: bool = False
    durable: bool = False  # capture/stage/install implemented and conformance-tested

    def __post_init__(self) -> None:
        """Reject descriptors that could not be enforced."""
        if not self.key or self.max_bytes < 0 or self.schema.revision < 1:
            raise ValueError("invalid_component_descriptor")
        if self.durable and self.disposition is not Disposition.SESSION_STATE:
            raise ValueError("only_session_state_is_captured")


@dataclass(frozen=True, slots=True)
class Boundary:
    """A paused, coherent cut: authority plus input, accepted-output and heard frontiers."""

    session_id: str
    lease_epoch: int
    operation_id: str
    input_seq: int
    output_seq: int
    heard_seq: int


@dataclass(frozen=True, slots=True)
class Readiness:
    """Read-only answer; reasons are bounded identifiers, never values or content."""

    ready: bool
    reasons: tuple[str, ...] = ()


@dataclass(frozen=True, slots=True)
class SettleReceipt:
    """Proof that one provider's settlement ran once for exactly this boundary."""

    key: str
    boundary: Boundary


@dataclass(frozen=True, slots=True)
class Component:
    """One captured component, bound to its schema, boundary and content digest."""

    key: str
    schema: ComponentSchema
    boundary: Boundary
    payload: bytes
    sha256: str

    @classmethod
    def of(cls, descriptor: ComponentDescriptor, boundary: Boundary, payload: bytes) -> Component:
        """Commit a payload to its digest at capture time."""
        return cls(
            descriptor.key,
            descriptor.schema,
            boundary,
            payload,
            hashlib.sha256(payload).hexdigest(),
        )


class StateProvider(Protocol):
    """Per-component semantics supplied by a model package (the only model-specific code)."""

    def describe(self) -> ComponentDescriptor:
        """Static declaration; must not depend on live session state."""

    def readiness(self, boundary: Boundary) -> Readiness:
        """Read-only predicate check at a paused boundary; must not mutate anything."""

    def settle(self, boundary: Boundary) -> SettleReceipt:
        """Apply deferred host work exactly as the next natural step would; idempotent."""

    def capture(self, boundary: Boundary) -> bytes:
        """Read-only export of a settled, ready component."""

    def stage(self, component: Component, target: Boundary) -> object:
        """Validate and stage into fresh storage; must not touch a live session."""

    def install(self, staged: object) -> None:
        """Install staged state into the quarantined, nonemitting target."""

    def discard(self, staged: object) -> None:
        """Release a staged or partially installed component completely."""

    def absent(self) -> bool:
        """True only when this component holds no session state (release evidence)."""


class EngineDriver(Protocol):
    """Engine-specific control used by the generic driver; never inspects model identity."""

    def pause(self, operation_id: str) -> Boundary:
        """Acknowledged pause of every stage; returns the coherent frontier."""

    def resume(self) -> None:
        """Reopen scheduling after a reversible pause or a confirmed settlement."""

    def authority_current(self, boundary: Boundary) -> bool:
        """The platform lease/epoch named by the boundary still owns the session."""

    def activate(self) -> None:
        """Make a fully installed quarantined target emit; called at most once."""


class LifecycleError(RuntimeError):
    """A lifecycle refusal with a bounded machine reason."""


class NotReady(LifecycleError):
    """The paused boundary is not yet a capture point; nothing ran, resume is allowed."""

    def __init__(self, reasons: tuple[str, ...]) -> None:
        """Keep the provider reasons for the caller (for example to keep feeding input)."""
        super().__init__("boundary_not_ready:" + ",".join(reasons))
        self.reasons = reasons


class RestoreRefused(LifecycleError):
    """A restore candidate was refused; the target was never activated."""


def _require(condition: bool, reason: str, error: type[LifecycleError] = LifecycleError) -> None:
    if not condition:
        raise error(reason)


class LifecycleDriver:
    """Generic quiesce/settle/capture/restore/activate sequencing over declared providers."""

    def __init__(self, providers: tuple[StateProvider, ...]) -> None:
        """Bind a fixed provider set; keys are unique and declarations are frozen here."""
        self.providers = providers
        self.descriptors = {provider.describe().key: provider.describe() for provider in providers}
        _require(len(self.descriptors) == len(providers), "duplicate_component_key")
        self.uncertain = False
        self._activated = False

    def _durable_keys(self) -> set[str]:
        return {key for key, d in self.descriptors.items() if d.durable}

    def readiness(self, boundary: Boundary) -> Readiness:
        """Combine provider readiness without mutation; reasons are prefixed by component key."""
        reasons: list[str] = []
        for provider in self.providers:
            answer = provider.readiness(boundary)
            if not answer.ready:
                key = provider.describe().key
                reasons.extend(f"{key}:{reason}" for reason in answer.reasons or ("not_ready",))
        return Readiness(not reasons, tuple(reasons))

    def settle(self, engine: EngineDriver, operation_id: str) -> Boundary:
        """Pause, require readiness, apply settlement; the session stays paused and resumable."""
        _require(not self.uncertain, "settlement_uncertain_requires_process_retirement")
        boundary = engine.pause(operation_id)
        answer = self.readiness(boundary)
        if not answer.ready:
            raise NotReady(answer.reasons)  # paused and reversible: the caller decides to resume
        for provider in self.providers:
            descriptor = provider.describe()
            if not descriptor.requires_settlement:
                continue
            self.uncertain = True  # set before any mutation; only a verified receipt clears it
            receipt = provider.settle(boundary)
            _require(receipt == SettleReceipt(descriptor.key, boundary), "settle_receipt_mismatch")
            self.uncertain = False
        _require(self.readiness(boundary).ready, "settled_boundary_not_ready")
        return boundary

    def checkpoint(self, engine: EngineDriver, operation_id: str) -> tuple[Component, ...]:
        """Settle, then capture read-only under authority; never claims recovery by itself."""
        boundary = self.settle(engine, operation_id)
        _require(engine.authority_current(boundary), "capture_authority_lost")
        components = []
        for provider in self.providers:
            descriptor = provider.describe()
            if not descriptor.durable:
                continue
            payload = provider.capture(boundary)
            _require(type(payload) is bytes, "capture_payload_type")
            _require(len(payload) <= descriptor.max_bytes, "component_exceeds_declared_bound")
            components.append(Component.of(descriptor, boundary, payload))
        _require(engine.authority_current(boundary), "capture_authority_lost")
        return tuple(components)

    def resume(self, engine: EngineDriver) -> None:
        """Resume only when no settlement outcome is uncertain."""
        _require(not self.uncertain, "settlement_uncertain_requires_process_retirement")
        engine.resume()

    def restore(
        self, target: EngineDriver, components: tuple[Component, ...], target_boundary: Boundary
    ) -> None:
        """Validate everything, stage everything, install under authority, then activate once."""
        _require(not self._activated, "target_already_activated", RestoreRefused)
        by_key = {component.key: component for component in components}
        _require(len(by_key) == len(components), "duplicate_component", RestoreRefused)
        _require(set(by_key) == self._durable_keys(), "component_set_mismatch", RestoreRefused)
        boundaries = {component.boundary for component in components}
        _require(len(boundaries) <= 1, "components_from_different_boundaries", RestoreRefused)
        for key, component in by_key.items():
            descriptor = self.descriptors[key]
            _require(
                component.schema == descriptor.schema, "schema_mismatch:" + key, RestoreRefused
            )
            _require(len(component.payload) <= descriptor.max_bytes, "bound:" + key, RestoreRefused)
            digest = hashlib.sha256(component.payload).hexdigest()
            _require(digest == component.sha256, "digest:" + key, RestoreRefused)
            _require(
                component.boundary.session_id == target_boundary.session_id,
                "session_mismatch:" + key,
                RestoreRefused,
            )
        staged: list[tuple[StateProvider, object]] = []
        try:
            _require(target.authority_current(target_boundary), "target_authority", RestoreRefused)
            for provider in self.providers:
                key = provider.describe().key
                if key in by_key:
                    staged.append((provider, provider.stage(by_key[key], target_boundary)))
            for provider, handle in staged:
                provider.install(handle)
            _require(target.authority_current(target_boundary), "target_authority", RestoreRefused)
        except BaseException:
            for provider, handle in reversed(staged):
                provider.discard(handle)
            raise
        target.activate()
        self._activated = True

    def released(self) -> tuple[str, ...]:
        """Keys still holding session state; empty means release evidence for every provider."""
        return tuple(p.describe().key for p in self.providers if not p.absent())
