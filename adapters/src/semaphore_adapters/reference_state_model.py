"""Deterministic reference plant for the state-provider contract; a model-package template.

It reproduces the shape that mattered on real hardware: each step's sample is committed to host
state on the *next* step (deferred host sampling), and the turn latch is derived from committed
samples. Silence after a closed turn makes the model listen, which keeps the turn closed.
Settlement must therefore commit exactly as the next natural step would. Two deliberately broken
variants exist so the conformance kit can prove it catches those mistakes.
"""

from __future__ import annotations

import hashlib
import json
from dataclasses import dataclass, field

from .state_contract import (
    Boundary,
    Component,
    ComponentDescriptor,
    ComponentSchema,
    Disposition,
    LifecycleError,
    Readiness,
    SettleReceipt,
)

__all__ = ["ReferenceEngine", "ReferenceFactory", "reference_providers"]

MAX_TOKENS = 4096
SILENCE = 0
LISTEN = 0  # a terminator class (multiple of 5): committing it keeps the turn closed
_RNG_SEED = 7


@dataclass
class ReferenceEngine:
    """One session; implements the EngineDriver protocol plus stepping for the kit."""

    session_id: str
    lease_epoch: int = 1
    quarantined: bool = False
    kv: list[int] = field(default_factory=list)
    turn_open: bool = False
    pending: int | None = None
    rng: int = _RNG_SEED
    input_seq: int = 0
    output_seq: int = 0
    paused: bool = False
    closed: bool = False
    activations: int = 0

    def digest(self) -> str:
        """Content digest of all session state (the kit compares, never reads, it)."""
        state = [self.kv, self.turn_open, self.pending, self.rng, self.input_seq, self.output_seq]
        return hashlib.sha256(json.dumps(state).encode()).hexdigest()

    def step(self, token: int) -> int:
        """Accept one input, commit the previous deferred sample, sample the next output."""
        if self.quarantined or self.paused or self.closed:
            raise LifecycleError("engine_not_running")
        self.commit_pending()
        self.kv.append(token)
        self.input_seq += 1
        self.rng = (self.rng * 1103515245 + 12345) % 2**31
        if not self.turn_open and token == SILENCE:
            sample = LISTEN  # a closed turn plus silence: the model keeps listening
        else:
            sample = (sum(self.kv) * 31 + self.rng) % 97
        self.pending = sample  # deferred: host bookkeeping happens on the next step
        self.output_seq += 1
        return sample

    def commit_pending(self) -> None:
        """The native commit: append the sample and derive the turn latch from it."""
        if self.pending is None:
            return
        sample, self.pending = self.pending, None
        self.kv.append(sample)
        self.turn_open = sample % 5 != 0

    def pause(self, operation_id: str) -> Boundary:
        """Pause and report the frontier; heard output is tracked by the platform ledger."""
        if self.closed or self.quarantined:
            raise LifecycleError("engine_not_running")
        self.paused = True
        return Boundary(
            self.session_id, self.lease_epoch, operation_id, self.input_seq, self.output_seq, 0
        )

    def resume(self) -> None:
        """Reopen after a pause."""
        if not self.paused:
            raise LifecycleError("engine_not_paused")
        self.paused = False

    def authority_current(self, boundary: Boundary) -> bool:
        """Session identity and lease epoch must both match."""
        return boundary.session_id == self.session_id and boundary.lease_epoch == self.lease_epoch

    def activate(self) -> None:
        """Turn a quarantined target into a running session exactly once."""
        if not self.quarantined or self.activations:
            raise LifecycleError("activation_not_allowed")
        self.quarantined = False
        self.activations += 1

    def close(self) -> None:
        """Release every session-owned field."""
        self.kv, self.pending, self.turn_open, self.closed = [], None, False, True


class _KVProvider:
    """Committed context rows; read-only capture of settled state."""

    def __init__(self, engine: ReferenceEngine, *, capture_mutates: bool = False) -> None:
        self.engine, self.capture_mutates = engine, capture_mutates

    def describe(self) -> ComponentDescriptor:
        return ComponentDescriptor(
            "reference.kv",
            ComponentSchema("reference.kv", 1),
            Disposition.SESSION_STATE,
            max_bytes=16 * MAX_TOKENS + 64,
            durable=True,
        )

    def readiness(self, boundary: Boundary) -> Readiness:
        return Readiness(True)

    def settle(self, boundary: Boundary) -> SettleReceipt:
        raise LifecycleError("kv_has_no_settlement")

    def capture(self, boundary: Boundary) -> bytes:
        if self.engine.pending is not None:
            raise LifecycleError("kv_unsettled")
        payload = json.dumps({"kv": self.engine.kv}).encode()
        if self.capture_mutates:  # deliberately broken variant for the kit's negative test
            self.engine.kv.append(0)
        return payload

    def stage(self, component: Component, target: Boundary) -> object:
        rows = json.loads(component.payload)["kv"]
        if (
            type(rows) is not list
            or len(rows) > MAX_TOKENS
            or any(type(r) is not int for r in rows)
        ):
            raise LifecycleError("kv_component_invalid")
        return {"rows": list(rows), "installed": False}

    def install(self, staged: object) -> None:
        if not self.engine.quarantined:
            raise LifecycleError("install_requires_quarantined_target")
        self.engine.kv = list(staged["rows"])
        staged["installed"] = True

    def discard(self, staged: object) -> None:
        if staged["installed"]:
            self.engine.kv = []
        staged["installed"] = False

    def absent(self) -> bool:
        return not self.engine.kv


class _HeadProvider:
    """Turn latch, deferred sample and private RNG; requires settlement before capture."""

    def __init__(self, engine: ReferenceEngine, *, double_commit: bool = False) -> None:
        self.engine, self.double_commit = engine, double_commit

    def describe(self) -> ComponentDescriptor:
        return ComponentDescriptor(
            "reference.head",
            ComponentSchema("reference.head", 1),
            Disposition.SESSION_STATE,
            max_bytes=256,
            requires_settlement=True,
            durable=True,
        )

    def readiness(self, boundary: Boundary) -> Readiness:
        return Readiness(False, ("turn_open",)) if self.engine.turn_open else Readiness(True)

    def settle(self, boundary: Boundary) -> SettleReceipt:
        if self.double_commit and self.engine.pending is not None:
            # Deliberately broken: appends the sample but leaves it pending, so the next natural
            # step commits it again -- state diverges from an unsettled session.
            self.engine.kv.append(self.engine.pending)
        else:
            self.engine.commit_pending()
        return SettleReceipt(self.describe().key, boundary)

    def capture(self, boundary: Boundary) -> bytes:
        engine = self.engine
        if engine.pending is not None and not self.double_commit:
            raise LifecycleError("head_unsettled")
        return json.dumps({"turn_open": engine.turn_open, "rng": engine.rng}).encode()

    def stage(self, component: Component, target: Boundary) -> object:
        values = json.loads(component.payload)
        if set(values) != {"turn_open", "rng"} or type(values["turn_open"]) is not bool:
            raise LifecycleError("head_component_invalid")
        if type(values["rng"]) is not int or not 0 <= values["rng"] < 2**31:
            raise LifecycleError("head_component_invalid")
        return {"values": values, "frontier": component.boundary, "installed": False}

    def install(self, staged: object) -> None:
        if not self.engine.quarantined:
            raise LifecycleError("install_requires_quarantined_target")
        values, frontier = staged["values"], staged["frontier"]
        self.engine.turn_open, self.engine.rng = values["turn_open"], values["rng"]
        self.engine.input_seq, self.engine.output_seq = frontier.input_seq, frontier.output_seq
        staged["installed"] = True

    def discard(self, staged: object) -> None:
        if staged["installed"]:
            self.engine.turn_open, self.engine.rng = False, _RNG_SEED
            self.engine.input_seq = self.engine.output_seq = 0
        staged["installed"] = False

    def absent(self) -> bool:
        return self.engine.closed or (
            not self.engine.turn_open
            and self.engine.pending is None
            and self.engine.rng == _RNG_SEED
        )


def reference_providers(engine: ReferenceEngine, *, variant: str = "") -> tuple:
    """Providers bound to one engine; ``variant`` selects a deliberately broken implementation."""
    return (
        _KVProvider(engine, capture_mutates=variant == "capture_mutates"),
        _HeadProvider(engine, double_commit=variant == "double_commit"),
    )


@dataclass(frozen=True)
class ReferenceFactory:
    """Plant factory consumed by the conformance kit."""

    variant: str = ""

    def new(self, session_id: str, *, lease_epoch: int = 1, quarantined: bool = False) -> tuple:
        """A fresh engine and its bound providers; a restore target starts quarantined."""
        engine = ReferenceEngine(session_id, lease_epoch=lease_epoch, quarantined=quarantined)
        return engine, reference_providers(engine, variant=self.variant)

    def step(self, engine: ReferenceEngine, token: int) -> int:
        """Feed one input token."""
        return engine.step(token)

    def digest(self, engine: ReferenceEngine) -> str:
        """Session-state digest."""
        return engine.digest()

    def advance_to_ready(self, engine: ReferenceEngine, tokens: list[int]) -> None:
        """Like a live client: keep feeding (silence) until settling cannot reopen the turn."""
        for token in tokens:
            if not engine.turn_open and (engine.pending is None or engine.pending % 5 == 0):
                return
            engine.step(token)
        raise LifecycleError("reference_boundary_not_reached")

    def close(self, engine: ReferenceEngine) -> None:
        """Close the session."""
        engine.close()
