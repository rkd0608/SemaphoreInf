"""MiniCPM-o 4.5 model package under the ADR-055 state-provider contract.

The declarations follow the paused-boundary inventory measured on exact H100 hardware:
- Stage 0 holds the Thinker session state, its duplex-window KV and its native request.
- Stage 1 holds the Talker's model-owned state (audio state, committed condition, codec slot row),
  plus its own KV pages and native request (with its seeded sampling generator).
- Stage 2 holds no per-request vocoder work at the boundary, only a prompt identity and a native
  request without KV, waiting for its next chunk.

The stage-1/2 request components classify every intermediate-buffer key. The session's derived
configuration and the shared reference voice are not in their bytes: SHA-256 commitments stand in
for them, and a restore must supply matching values. Code2Wav's connector endpoint is process-local
and is rebound by the restore target, never copied.

Providers delegate to an engine port, one call per component key. ``ENGINE_UTILITIES`` names the
private engine utility behind each implemented capture or evidence call. No component is durable
yet: restore into a fresh target is not wired, so the honest tier is ``RESIDENT_ONLY``, with every
missing piece named in the tier reasons.
"""

from __future__ import annotations

from dataclasses import dataclass
from typing import Protocol

from .state_contract import (
    Boundary,
    Component,
    ComponentDescriptor,
    ComponentSchema,
    Disposition,
    LifecycleError,
    Readiness,
    RestoreRefused,
    SettleReceipt,
)

__all__ = [
    "COMPONENTS",
    "ENGINE_UTILITIES",
    "REQUEST_MAX_BYTES",
    "TALKER_MAX_BYTES",
    "ComponentSpec",
    "MiniCPMOPort",
    "minicpmo_providers",
]

GIB = 1 << 30
# Talker component bound from the profile: header, magic and length, the largest committed
# condition (rows x hidden size x bf16) and two penalty windows of int64 codec ids.
TALKER_HIDDEN, TALKER_MAX_CONDITION_ROWS, TALKER_WINDOW = 768, 4096, 16
TALKER_MAX_BYTES = (
    (1 << 20) + 16 + TALKER_MAX_CONDITION_ROWS * TALKER_HIDDEN * 2 + 2 * TALKER_WINDOW * 8
)
# Stage-1/2 request components: the engine request codec refuses anything above 64 MiB.
REQUEST_MAX_BYTES = 64 << 20


@dataclass(frozen=True, slots=True)
class ComponentSpec:
    """One declared component and which engine operations exist for it today."""

    key: str
    schema: ComponentSchema
    disposition: Disposition
    max_bytes: int
    requires_settlement: bool = False
    capture: bool = False  # an engine capture utility exists and is CPU-tested
    restore: bool = False  # stage/install/discard into a quarantined target exist and are tested

    def descriptor(self) -> ComponentDescriptor:
        """Durable only when both directions exist; the contract enforces the rest."""
        return ComponentDescriptor(
            self.key,
            self.schema,
            self.disposition,
            self.max_bytes,
            requires_settlement=self.requires_settlement,
            durable=self.capture and self.restore,
        )


def _schema(name: str) -> ComponentSchema:
    return ComponentSchema("minicpmo45." + name, 1)


SESSION, ABSENT, SHARED = (
    Disposition.SESSION_STATE,
    Disposition.ABSENT_AT_BOUNDARY,
    Disposition.SHARED_ASSET,
)
COMPONENTS = (
    ComponentSpec("stage0.thinker", _schema("stage0_state"), SESSION, GIB, True, capture=True),
    ComponentSpec("stage0.ar_kv", _schema("ar_kv"), SESSION, GIB, capture=True),
    ComponentSpec("stage0.ar_request", _schema("ar_request"), SESSION, GIB, capture=True),
    ComponentSpec(
        "stage1.talker_state",
        _schema("talker_model_state"),
        SESSION,
        TALKER_MAX_BYTES,
        capture=True,
    ),
    ComponentSpec("stage1.ar_kv", _schema("talker_ar_kv"), SESSION, GIB, capture=True),
    ComponentSpec(
        "stage1.ar_request",
        _schema("talker_ar_request"),
        SESSION,
        REQUEST_MAX_BYTES,
        capture=True,
    ),
    ComponentSpec("stage2.code2wav", _schema("code2wav_boundary"), ABSENT, 0),
    ComponentSpec(
        "stage2.ar_request",
        _schema("code2wav_ar_request"),
        SESSION,
        REQUEST_MAX_BYTES,
        capture=True,
    ),
    ComponentSpec("shared.reference_audio", _schema("reference_audio"), SHARED, 0),
    ComponentSpec("process.rng", _schema("process_rng"), SESSION, 1 << 16),
)
# Private engine utilities (StageEngineCoreProc) behind each implemented call.
ENGINE_UTILITIES = {
    "stage0.thinker": "omni_capture_stage0_component",
    "stage0.ar_kv": "omni_capture_ar_kv_component",
    "stage0.ar_request": "omni_capture_ar_request_component",
    "stage1.talker_state": "omni_capture_talker_component",
    "stage1.ar_kv": "omni_capture_talker_kv_component",
    "stage1.ar_request": "omni_capture_talker_request_component",
    "stage2.code2wav": "omni_code2wav_boundary",
    "stage2.ar_request": "omni_capture_code2wav_request_component",
}


class MiniCPMOPort(Protocol):
    """Engine-side operations by component key; a runner binds it to the private utilities."""

    def readiness(self, key: str, boundary: Boundary) -> Readiness:
        """Read-only boundary predicates for one component."""

    def settle(self, key: str, boundary: Boundary) -> None:
        """Run the component's settlement exactly once for this boundary."""

    def capture(self, key: str, boundary: Boundary) -> bytes:
        """Read-only component bytes."""

    def stage(self, key: str, component: Component, target: Boundary) -> object:
        """Validate into fresh storage."""

    def install(self, key: str, staged: object) -> None:
        """Install into a quarantined target."""

    def discard(self, key: str, staged: object) -> None:
        """Release staged or partially installed state."""

    def absent(self, key: str) -> bool:
        """True when the component holds no session state."""


class _PortProvider:
    """A StateProvider that refuses, by name, every operation the engine does not implement."""

    def __init__(self, spec: ComponentSpec, port: MiniCPMOPort) -> None:
        self.spec, self.port = spec, port
        self._descriptor = spec.descriptor()

    def describe(self) -> ComponentDescriptor:
        return self._descriptor

    def readiness(self, boundary: Boundary) -> Readiness:
        if self.spec.disposition is SHARED:
            return Readiness(True)
        return self.port.readiness(self.spec.key, boundary)

    def settle(self, boundary: Boundary) -> SettleReceipt:
        if not self.spec.requires_settlement:
            raise LifecycleError("no_settlement:" + self.spec.key)
        self.port.settle(self.spec.key, boundary)
        return SettleReceipt(self.spec.key, boundary)

    def capture(self, boundary: Boundary) -> bytes:
        key = self.spec.key
        if not self.spec.capture:
            raise LifecycleError("capture_unimplemented:" + key)
        payload = self.port.capture(key, boundary)
        if type(payload) is not bytes:
            raise LifecycleError("capture_payload_type:" + key)
        if len(payload) > self.spec.max_bytes:
            raise LifecycleError("component_exceeds_declared_bound:" + key)
        return payload

    def _restore(self) -> None:
        if not self.spec.restore:
            raise RestoreRefused("restore_unimplemented:" + self.spec.key)

    def stage(self, component: Component, target: Boundary) -> object:
        self._restore()
        return self.port.stage(self.spec.key, component, target)

    def install(self, staged: object) -> None:
        self._restore()
        self.port.install(self.spec.key, staged)

    def discard(self, staged: object) -> None:
        self._restore()
        self.port.discard(self.spec.key, staged)

    def absent(self) -> bool:
        if self.spec.disposition is SHARED:
            return True  # immutable, content-addressed; never session state
        return self.port.absent(self.spec.key)


def minicpmo_providers(port: MiniCPMOPort) -> tuple[_PortProvider, ...]:
    """The full MiniCPM-o component set bound to one engine port, in lifecycle order."""
    return tuple(_PortProvider(spec, port) for spec in COMPONENTS)
