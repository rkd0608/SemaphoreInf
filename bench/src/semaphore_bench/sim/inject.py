"""Scriptable fault-inject format for deterministic chaos scenarios.

This is the 05 §3 "Inject" half of a scenario row: dataclasses a script can encode
declaratively. The fault *semantics* are transcribed from the plan 06 §2 failure-mode
table (F1-F30); the fold into a fleet snapshot lives in ``sim.fleet.apply_fault``, and the
declarative assert side (which invariants each row checks) lives in
``semaphore_bench.scenarios.catalog``.

The five scriptable families cover the injected-script subset named in the Wave-1 brief:
kill-runner (CH-06/CH-26), kill-transport (CH-01/CH-28, incl. the runner-gateway mesh
partition), lease-expiry race (CH-07/CH-17), gateway restart (CH-02), slow client
(CH-15).
"""

from collections.abc import Iterator
from dataclasses import dataclass
from enum import StrEnum
from typing import ClassVar

from semaphore_bench.sim.fleet import SimTimeUs


class TransportKind(StrEnum):
    """Which transport layer a kill-transport fault cuts (plan 06 F1/F2/F30)."""

    WS = "ws"  # websocket drop mid-session (F1) — resume path under CH-01
    ICE = "ice"  # WebRTC ICE restart; model state untouched (F2) — CH-01
    MESH = "mesh"  # runner-gateway partition; sessions face resume-or-migrate (F30) — CH-28


@dataclass(frozen=True, slots=True, kw_only=True)
class Fault:
    """Abstract base of every inject: a deadline plus an optional script note.

    Do not instantiate ``Fault`` directly; the concrete classes below are the scriptable
    vocabulary and each documents its own source rows in plan 06 §2 / 05 §3.

    Attributes:
        at_us: Sim time (SimClock domain) when the inject fires.
        note: Optional free-text script annotation, carried into reports verbatim.
        label: Abstract inject tag; each concrete class overrides it with its own
            ``ClassVar`` value so reports and traces stay stable across refactors.

    Raises:
        ValueError: If ``at_us`` is negative.
    """

    at_us: SimTimeUs
    note: str | None = None

    label: ClassVar[str]  # declared abstract: concrete inject classes set their own value.

    def __post_init__(self) -> None:
        """Validate the injected deadline; sim clocks are monotonic, never retroactive."""
        if self.at_us < 0:
            raise ValueError(f"{self.label}: at_us must be non-negative")


@dataclass(frozen=True, slots=True, kw_only=True)
class KillRunner(Fault):
    """Terminate a runner mid-session (plan 06 F8/F9) — CH-06, CH-26 origins.

    Attributes:
        session_id: The session whose runner dies (blast radius: one session, Shape B).
    """

    label: ClassVar[str] = "kill-runner"
    session_id: str


@dataclass(frozen=True, slots=True, kw_only=True)
class KillTransport(Fault):
    """Cut a transport layer for sessions (plan 06 F1/F2/F30) — CH-01, CH-28 origins.

    Attributes:
        session_id: The session whose transport is cut.
        transport: Which layer is cut (websocket, ICE restart, or runner-gateway mesh).
        downtime_us: How long transport stays cut; None means "until a later script event
            restores it" (the script, not the inject, owns the restore deadline).
    """

    label: ClassVar[str] = "kill-transport"
    session_id: str
    transport: TransportKind
    downtime_us: SimTimeUs | None = None


@dataclass(frozen=True, slots=True, kw_only=True)
class LeaseExpiryRace(Fault):
    """Race a zombie revive against the lease-expiry sweep (plan 06 F9) — CH-07, CH-17 origins.

    Models the GC-pause class: a writer resumes after a sweep has (or has not) bumped its
    epoch. The fold must then show I1 (no two accepted writers) and I4 (self-fencing) both
    hold, with stale writers dropped and counted (invariant I2).

    Attributes:
        session_id: The racy session.
        expired_epoch: The lease epoch whose TTL expired (indexing starts at 1).
        revival_delay_us: Sim delay between expiry and the zombie's revival; 0 means the
            revive lands inside the same tick as the sweep (worst case for the race).

    Raises:
        ValueError: If ``expired_epoch`` is not a positive epoch number.
    """

    label: ClassVar[str] = "lease-expiry-race"
    session_id: str
    expired_epoch: int
    revival_delay_us: SimTimeUs = 0

    def __post_init__(self) -> None:
        """Validate the base deadline and that epochs are 1-indexed."""
        super().__post_init__()
        if self.expired_epoch < 1:
            raise ValueError(f"{self.label}: expired_epoch must be >= 1, got {self.expired_epoch}")


@dataclass(frozen=True, slots=True, kw_only=True)
class GatewayRestart(Fault):
    """Crash and restart a gateway process (plan 06 F3/F4) — CH-02 origin.

    Attributes:
        gateway_id: The gateway process that dies (stateless by construction; zero
            sessions are lost, the ring rebalances).
        affected_sessions: Session ids that were pinned to the dying gateway and must
            rebind or replay from their last ack (invariant I3).
    """

    label: ClassVar[str] = "gateway-restart"
    gateway_id: str
    affected_sessions: tuple[str, ...] = ()


@dataclass(frozen=True, slots=True, kw_only=True)
class SlowClient(Fault):
    """Throttle or pause a client's playback (plan 06 F17) — CH-15 origin.

    Attributes:
        session_id: The session whose downstream slows down.
        playback_rate: Multiplicative media/playback rate in the closed interval
            [0.0, 1.0]; 0.0 models a paused player, 1.0 restores normal cadence.

    Raises:
        ValueError: If ``playback_rate`` is outside [0.0, 1.0].
    """

    label: ClassVar[str] = "slow-client"
    session_id: str
    playback_rate: float = 1.0

    def __post_init__(self) -> None:
        """Validate the base deadline and keep the rate inside its closed interval."""
        super().__post_init__()
        if not 0.0 <= self.playback_rate <= 1.0:
            raise ValueError(f"{self.label}: playback_rate must be in [0.0, 1.0]")


type FaultCall = KillRunner | KillTransport | LeaseExpiryRace | GatewayRestart | SlowClient


@dataclass(frozen=True, slots=True)
class FaultScript:
    """An immutable timeline of injects — the scriptable half of a scenario row.

    Ordering is *not* normalized at construction; call ``ordered()`` for the executor
    timeline. The sort is stable, so faults that share ``at_us`` stay in construction
    order — which keeps replays deterministic (plan 05 §2).

    Attributes:
        faults: Injects in script order; each carries its own ``at_us`` deadline.
    """

    faults: tuple[FaultCall, ...] = ()

    def ordered(self) -> tuple[FaultCall, ...]:
        """Return the fault timeline sorted by ``at_us`` (stable sort, deterministic)."""
        return tuple(sorted(self.faults, key=lambda fault: fault.at_us))

    def __len__(self) -> int:
        """Return the number of injects in the script."""
        return len(self.faults)

    def __bool__(self) -> bool:
        """Return True when the script injects anything (empty arm is the control arm)."""
        return bool(self.faults)

    def __iter__(self) -> Iterator[FaultCall]:
        """Iterate the injects in script order."""
        return iter(self.faults)


def script_for(scenario_id: str) -> FaultScript:
    """Derive the default inject script for one declarative catalog row.

    Args:
        scenario_id: Catalog id ("CH-01".."CH-30") from
            ``semaphore_bench.scenarios.catalog`` (plan 05 §3).

    Raises:
        NotImplementedError: Mapping seam — fault-table-to-script encoding is filled by
            Wave-4 cross-boundary chaos wiring (plan 08 §2 roster; 05 §3); Wave 1 owns
            only the format above.
    """
    raise NotImplementedError(
        f"script decoder for {scenario_id}: filled by Wave-4 chaos wiring "
        "(plan 08 §2; catalog semantics in plan 05 §3)"
    )
