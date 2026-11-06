"""State-size policy ladder (F16/CH-14): encoder of the profile's declared ladder.

When a session's resident state grows past the profile's declared ``max_state_bytes``, the
adapter walks ``policy.memory_policies`` in DECLARED order (each step reduces resident bytes;
declared order is preference order — "policy ladder; unsupported => shed before SLO miss",
plan 06 F16). Ladder behavior is adapter behavior applied over the engine duplex wire
(re-prime + control envelopes); the pure decoder here drives the adapter's wire actions so unit
tests and the G6 fixture run share one code path.

Step semantics (platform-owned persistence layer — the upstream engine knows none of this):
- ``truncate``: drop the oldest context windows (bounded, most recent preserved).
- ``summarize``: replace multi-window spans with summary stubs (bytes collapse, semantics kept
  for the fake engine; real mapping is the GPU-CI conformance row).
- ``compress``: lossless byte-level squeeze of retained state.
- ``offload``: spill cold state out of the resident budget (returns a spill marker).
- ``recompute``: drop the whole engine context and cold-replay; honest
  ``degraded_from_replay`` semantics with the declared ``recompute_cost_ms`` (F15/CH-13).
Exhausted ladder -> :class:`StateBudgetExceeded` with reason code, so the packer/scheduler sheds
before an SLO miss instead of degrade-then-notice (reject-before-degrade doctrine).
"""

from collections.abc import Callable
from dataclasses import dataclass

from .model_profile import MemoryPolicy, ModelProfile

__all__ = ("LadderOutcome", "MemoryLadderSeam", "MemoryShed", "run_ladder")


class MemoryShed(Exception):
    """Ladder exhausted: session must be shed (reason-coded) before an SLO miss, per F16."""

    def __init__(self, reason: str, detail: str) -> None:
        """Bind the machine reason code plus a human detail."""
        super().__init__(f"{reason}: {detail}")
        self.reason = reason
        self.detail = detail


@dataclass(frozen=True, slots=True)
class LadderStep:
    """One applied ladder step: policy + bytes before/after the step's reduction."""

    policy: MemoryPolicy
    bytes_before: int
    bytes_after: int
    degraded_from_replay: bool = False  # True only for the recompute step (F15 marker)


@dataclass(frozen=True, slots=True)
class LadderOutcome:
    """Result of applying the ladder: bytes now inside budget plus the applied step trace."""

    resident_bytes: int
    steps: tuple[LadderStep, ...]
    offloaded_bytes: int = 0


class MemoryLadderSeam:
    """Adapter-side wire seam the ladder drives; realized by FakeEngine wire semantics.

    Real mapping (documented honestly): on the documented vLLM-Omni duplex surface these
    translate to control events (``session.update`` context budgeting + re-append after
    ack-driven truncates); the F16 numbers are proven on GPU CI (plan 05 sec 4 G6).
    """

    def __init__(
        self,
        *,
        on_truncate: Callable[[int], int],
        on_summarize: Callable[[int], int],
        on_compress: Callable[[int], int],
        on_offload: Callable[[int], int],
        on_recompute: Callable[[int], int],
    ) -> None:
        """Bind a callback per ladder policy returning the new resident byte count."""
        self._handlers: dict[MemoryPolicy, Callable[[int], int]] = {
            MemoryPolicy.TRUNCATE: on_truncate,
            MemoryPolicy.SUMMARIZE: on_summarize,
            MemoryPolicy.COMPRESS: on_compress,
            MemoryPolicy.OFFLOAD: on_offload,
            MemoryPolicy.RECOMPUTE: on_recompute,
        }
        self.total_offloaded = 0

    def apply(self, policy: MemoryPolicy, resident_bytes: int) -> tuple[int, bool]:
        """Run one step; returns (bytes_after, degraded_from_replay)."""
        after = self._handlers[policy](resident_bytes)
        degraded = policy is MemoryPolicy.RECOMPUTE
        if policy is MemoryPolicy.OFFLOAD:
            self.total_offloaded += max(0, resident_bytes - after)
        return max(0, after), degraded


def run_ladder(
    profile: ModelProfile,
    seam: MemoryLadderSeam,
    *,
    resident_bytes: int,
    target_bytes: int | None = None,
) -> LadderOutcome:
    """Walk the declared ladder until resident bytes fit the budget; shed honestly if it can't.

    Args:
        profile: Validated profile (budget from ``persistence.max_state_bytes``).
        seam: Wire seam implementing each policy's effect.
        resident_bytes: Current resident state size.
        target_bytes: Optional tighter override of the declared budget.

    Returns:
        The :class:`LadderOutcome` including every applied step (or the shed reason).
    """
    budget = profile.persistence.max_state_bytes if target_bytes is None else target_bytes
    steps: list[LadderStep] = []
    current = resident_bytes

    for policy in profile.policy.memory_policies:
        if current <= budget:
            break
        before = current
        current, degraded = seam.apply(policy, current)
        steps.append(
            LadderStep(
                policy=policy,
                bytes_before=before,
                bytes_after=current,
                degraded_from_replay=degraded,
            )
        )
        if current <= budget:
            break
    if current > budget:
        raise MemoryShed(
            "memory.ladder_exhausted",
            f"resident {current} > max_state_bytes {budget} after ladder "
            f"{[step.policy.value for step in steps]}: shed before SLO miss (F16/CH-14)",
        )
    return LadderOutcome(
        resident_bytes=current,
        steps=tuple(steps),
        offloaded_bytes=seam.total_offloaded,
    )
