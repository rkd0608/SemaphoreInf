"""Media-lead hysteresis (D8, CH-15/F17): the 3-state lead policy as a pure state machine.

D8: ``LEAD_HIGH -> pause generation if pause_capable; NOMINAL; UNDERRUN -> bounded burst-ahead``.
Dual thresholds stop flapping: LEAD_HIGH is entered at ``lead >= high_ns`` and left only when
``lead <= low_ns`` (``low_ns < high_ns``); UNDERRUN is entered at ``lead <= underrun_ns``. The
DECISION to actually pause stays adapter-side (``DuplexSessionAdapter.on_media_lead``) because
whether pausing is LEGAL is a capability question (``policy.pause_capable``), not a lead question.

Counted-waste rule (F17/CH-15): a lead-only state transition on an unpausable model never fakes
a pause — the adapter raises and increments its waste counter; CH-15's "no cascade" holds
because this machine is pure and total over any input.
"""

from dataclasses import dataclass
from enum import StrEnum

__all__ = ["LeadHysteresis", "LeadState", "LeadTransition"]


class LeadState(StrEnum):
    """The three D8 states."""

    NOMINAL = "nominal"
    LEAD_HIGH = "lead_high"
    UNDERRUN = "underrun"


@dataclass(frozen=True, slots=True)
class LeadTransition:
    """One observe() outcome: the new D8 state plus whether the value produced a transition."""

    state: LeadState
    changed: bool


class LeadHysteresis:
    """Dual-threshold, monotone-state machine over successive lead samples (construct with ns)."""

    def __init__(self, *, lead_high_ns: int, lead_low_ns: int, underrun_ns: int) -> None:
        """Configure thresholds; requires ``underrun_ns <= lead_low_ns < lead_high_ns``.

        Args:
            lead_high_ns: Lead at-or-above which generation pauses (LEAD_HIGH enter bound).
            lead_low_ns: Lead at-or-below which a paused session resumes (exit bound < high).
            underrun_ns: Lead at-or-below which consumption runs ahead of production.
        """
        if not (underrun_ns < lead_low_ns < lead_high_ns):
            raise ValueError(
                "hysteresis thresholds must satisfy underrun_ns < lead_low_ns < lead_high_ns"
            )
        self.lead_high_ns = lead_high_ns
        self.lead_low_ns = lead_low_ns
        self.underrun_ns = underrun_ns
        self._state = LeadState.NOMINAL

    @property
    def state(self) -> LeadState:
        """Current D8 state."""
        return self._state

    def observe(self, lead_ns: int) -> LeadTransition:
        """Feed the next lead sample; returns the post-sample D8 state.

        Transition edges (hysteresis):
        - NOMINAL->LEAD_HIGH at ``lead >= high``; LEAD_HIGH->NOMINAL only at ``lead <= low``.
        - NOMINAL/LEAD_HIGH->UNDERRUN at ``lead <= underrun``; UNDERRUN->NOMINAL at
          ``lead > lead_low`` (consumer caught up); UNDERRUN never jumps straight to LEAD_HIGH —
          it passes through NOMINAL first, so a pause cannot be preceded by an underrun pause
          without an observable resume step between them.
        """
        if lead_ns <= self.underrun_ns and self._state is not LeadState.UNDERRUN:
            prior = self._state
            self._state = LeadState.UNDERRUN
            return LeadTransition(LeadState.UNDERRUN, changed=prior is not LeadState.UNDERRUN)
        if self._state is LeadState.UNDERRUN:
            if lead_ns > self.lead_low_ns:
                self._state = LeadState.NOMINAL
                return LeadTransition(LeadState.NOMINAL, changed=True)
            return LeadTransition(LeadState.UNDERRUN, changed=False)
        if self._state is LeadState.LEAD_HIGH:
            if lead_ns <= self.lead_low_ns:
                self._state = LeadState.NOMINAL
                return LeadTransition(LeadState.NOMINAL, changed=True)
            return LeadTransition(LeadState.LEAD_HIGH, changed=False)
        if lead_ns >= self.lead_high_ns:
            self._state = LeadState.LEAD_HIGH
            return LeadTransition(LeadState.LEAD_HIGH, changed=True)
        return LeadTransition(LeadState.NOMINAL, changed=False)
