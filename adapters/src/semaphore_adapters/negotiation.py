"""Capability negotiation engine (ADR-006 + ADR-013 wall 7, plan 02 sec 4/13).

Hard rule: negotiation branches on ENGINE CAPABILITY FLAGS ONLY — never on model names or
engine version strings (plan 08 sec 4 engine-bindings row). This module structurally cannot
branch on identity: its only input is :class:`~semaphore_adapters.model_profile.ModelProfile`,
whose fields carry no identity. ``name_branching_guard.py`` statically enforces the complement
(no identity identifiers, model-name literals, version-ordering comparisons, or name probing
may appear in this module) and is itself a runnable G1 check, so drift fails CI instead of
relying on review.

Outputs are fail-fast-with-reason decisions (plan 06 sec 1.5): every unavailable capability
carries a machine reason code, so nothing silently degrades and runners/packers/waste counters
can act on reasons (D8 non-pausable is not packable; F8 checkpoint-or-honest-lost).
"""

from __future__ import annotations

from dataclasses import dataclass
from enum import StrEnum

from .model_profile import BindingMode, CheckpointBoundary, ModelProfile

__all__ = [
    "AckLedgerMode",
    "CapabilityStatus",
    "DeploymentShape",
    "Negotiation",
    "PauseMode",
    "can_checkpoint_at",
    "negotiate",
]


class DeploymentShape(StrEnum):
    """Plan 02 section 4: A engine-native multi-session, B process-per-session."""

    SHAPE_A = "shape_a"
    SHAPE_B = "shape_b"


class PauseMode(StrEnum):
    """D8 backpressure posture: pausable models are packable; the rest ride counted waste."""

    PAUSABLE = "pausable"
    NOT_PACKABLE = "not_packable"


class AckLedgerMode(StrEnum):
    """ADR-011 posture for the playback ledger (see plan 02 section 5)."""

    ENGINE_AWARE = "engine_aware"  # engine rebuilds context to the committed (heard) range
    ADAPTER_LOCAL = "adapter_local"  # ledger stays adapter-local; remainders cancelled on resume


@dataclass(frozen=True, slots=True)
class CapabilityStatus:
    """One negotiated capability: boolean outcome plus a machine reason when unavailable."""

    enabled: bool
    reason: str = ""

    @classmethod
    def of(cls, enabled: bool, reason: str = "") -> CapabilityStatus:
        """Build a status; an unavailable capability must carry a non-empty reason."""
        if not enabled and not reason:
            raise ValueError("unavailable capabilities must carry a reason (fail-fast doctrine)")
        return cls(enabled=enabled, reason=reason if not enabled else "")


@dataclass(frozen=True, slots=True)
class Negotiation:
    """The full flags-only decision a runner needs to host one model profile."""

    deployment_shape: DeploymentShape
    binding: BindingMode
    pause_mode: PauseMode
    pause: CapabilityStatus
    checkpointing: CapabilityStatus
    engine_rebind: CapabilityStatus
    platform_restore: CapabilityStatus
    resume_legal: CapabilityStatus
    ack_ledger: AckLedgerMode
    barge_in: CapabilityStatus


def negotiate(profile: ModelProfile) -> Negotiation:
    """Negotiate hosting decisions from capability flags only (pure, side-effect free).

    Decision rules (derived verbatim from plan 02 / 03 / 05):
    - Shape A iff ``engine_capabilities.supports_multi_session`` (plan 02 sec 4); Shape B
      (process-per-session) otherwise — the default, and the cleanest failure isolation.
    - Checkpointing enabled iff ``persistence.checkpointable`` (persistence is OUR addition on
      top of the engine: plan 02 sec 10); else an honest "no" with reason (crash then means
      checkpoint-or-honest-lost per F8/CH-06, never silence).
    - Engine rebind (resume an intact engine session after transport loss, plan 02 sec 8.2)
      enabled iff ``supports_session_resume``; platform restore (checkpoint-based) enabled iff
      ``persistence.checkpointable``. Resume legality needs at least one of the two; neither
      available means continuity is impossible and is REASON-CODED, not assumed.
    - Pause: ``PAUSABLE`` iff ``policy.pause_capable``; false is NOT packable (D8) with the D8
      reason text so Wave-3 packers consume the same code as the adapter.
    - Playback-ack ledger: engine-aware iff ``supports_playback_ack`` (ADR-011: engine context
      rebuilds to the committed heard range); else the ledger stays adapter-local and unplayed
      remainders are explicitly cancelled on resume (I6).
    - Barge-in: supported iff ``supports_barge_in`` (turn_epoch flush semantics); else mid-turn
      cancel is unavailable and stale input waits, reason-coded.

    Args:
        profile: A validated plan 02 section 10 ModelProfile (identity stays external metadata).

    Returns:
        A frozen :class:`Negotiation` record.
    """
    flags = profile.engine_capabilities
    persistence = profile.persistence
    policy = profile.policy
    checkpointable = persistence.checkpointable
    pause_reason = "policy.pause_capable_false_not_packable"
    barge_reason = "flags.supports_barge_in_false"

    return Negotiation(
        deployment_shape=(
            DeploymentShape.SHAPE_A if flags.supports_multi_session else DeploymentShape.SHAPE_B
        ),
        binding=profile.binding,
        pause_mode=PauseMode.PAUSABLE if policy.pause_capable else PauseMode.NOT_PACKABLE,
        pause=CapabilityStatus.of(policy.pause_capable, reason=pause_reason),
        checkpointing=CapabilityStatus.of(
            checkpointable, reason="persistence.declared_checkpointable_false"
        ),
        engine_rebind=CapabilityStatus.of(
            flags.supports_session_resume, reason="flags.supports_session_resume_false"
        ),
        platform_restore=CapabilityStatus.of(
            checkpointable, reason="persistence.declared_checkpointable_false"
        ),
        resume_legal=(
            CapabilityStatus.of(True)
            if (flags.supports_session_resume or checkpointable)
            else CapabilityStatus.of(False, reason="resume.neither_rebind_nor_restore_available")
        ),
        ack_ledger=(
            AckLedgerMode.ENGINE_AWARE
            if flags.supports_playback_ack
            else AckLedgerMode.ADAPTER_LOCAL
        ),
        barge_in=CapabilityStatus.of(flags.supports_barge_in, reason=barge_reason),
    )


def can_checkpoint_at(profile: ModelProfile, boundary: CheckpointBoundary) -> bool:
    """Is ``boundary`` inside the profile's safe checkpoint ladder AND persistence available?

    Args:
        profile: Validated profile whose ``persistence`` section we consult.
        boundary: The checkpointing context (streaming, turn boundary, or pause-only).

    Returns:
        True when checkpointing is legal at that boundary for this profile.
    """
    return (
        profile.persistence.checkpointable
        and CheckpointBoundary(boundary.value) in profile.persistence.safe_checkpoint_bounds
    )
