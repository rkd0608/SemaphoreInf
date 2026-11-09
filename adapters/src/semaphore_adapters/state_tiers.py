"""Honest continuity tiers negotiated from declared state providers only (ADR-055).

A new architecture can onboard at the resident tier with readiness and release evidence alone; the
durable tier is granted only when every session-state component is durable. Decisions use the
declarations, never identity, and every unavailable tier carries machine reasons.
"""

from __future__ import annotations

from dataclasses import dataclass
from enum import StrEnum

from .state_contract import ComponentDescriptor, Disposition

__all__ = ["ContinuityTier", "TierDecision", "negotiate_tier"]


class ContinuityTier(StrEnum):
    """What the platform may promise for a session of this model package."""

    RESIDENT_ONLY = "resident_only"  # pause/resume in-process; crash or worker loss = explicit loss
    DURABLE_TURN_BOUNDARY = "durable_turn_boundary"  # capture/restore at a settled turn boundary


@dataclass(frozen=True, slots=True)
class TierDecision:
    """The negotiated tier plus the reasons a stronger tier is unavailable."""

    tier: ContinuityTier
    reasons: tuple[str, ...] = ()


def negotiate_tier(descriptors: tuple[ComponentDescriptor, ...]) -> TierDecision:
    """Grant the durable tier only when every session-state component declares durable support."""
    keys = [descriptor.key for descriptor in descriptors]
    if not descriptors or len(set(keys)) != len(keys):
        return TierDecision(ContinuityTier.RESIDENT_ONLY, ("invalid_component_set",))
    missing = tuple(
        "not_durable:" + descriptor.key
        for descriptor in descriptors
        if descriptor.disposition is Disposition.SESSION_STATE and not descriptor.durable
    )
    if missing:
        return TierDecision(ContinuityTier.RESIDENT_ONLY, missing)
    return TierDecision(ContinuityTier.DURABLE_TURN_BOUNDARY)
