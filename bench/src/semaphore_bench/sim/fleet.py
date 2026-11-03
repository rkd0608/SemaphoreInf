"""Deterministic simulated-fleet value types for the SemaphoreInf bench harness.

Implements the pure *dimensions* of the plan 05 §2 test-pyramid row "deterministic
simulation" (scheduler/placement over a simulated fleet with injected failure scripts):
``GpuHost`` / ``FleetSnapshot`` / ``SessionReq`` are immutable value types over integer
sim time and integer MiB memory, and ``SimClock`` is the controllable — never wall-clock —
time source (plan 05 §2: same script, same trace, every run).

The fold that applies an injected fault to a snapshot is deliberately left as the
``apply_fault`` seam; its docstring names the plan sections that fill it.
"""

from __future__ import annotations

from dataclasses import dataclass
from enum import StrEnum
from typing import TYPE_CHECKING

if TYPE_CHECKING:
    from semaphore_bench.sim.inject import FaultCall

# Sim time is integer microseconds and memory is integer MiB; integer arithmetic
# everywhere keeps replays bit-exact (plan 05 §2).
type SimTimeUs = int
type MemMib = int


class HostShape(StrEnum):
    """Engine-residency shape of a host (plan 02 §5; ADR-003 adapter-superset contract)."""

    SHAPE_A = "shape-a"  # engine-container recall; per-cap checkpoint blast radius (06 F28)
    SHAPE_B = "shape-b"  # process-per-session; D7 packer budget (alpha=0.80 of M_GPU)


@dataclass(frozen=True, slots=True)
class GpuHost:
    """One simulated host in the fleet inventory.

    Memory symbols follow the admission/placement contract (D7, plan 03): ``vram_mib`` is
    M_GPU and ``model_mem_mib`` is M_model, so per-session packing compares
    sum(M_reserved,i) + M_model < alpha * M_GPU with alpha = 0.80.

    Attributes:
        host_id: Stable inventory id (e.g. ``host-0007``); the snapshot ordering key.
        shape: Engine residency shape (Shape A engine-container vs Shape B process).
        vram_mib: Total GPU memory budget of the host (M_GPU).
        nvme_free_mib: Free local NVMe for snapshot staging (F12 fail-closed watchdog input).
        model_mem_mib: Model-weight resident budget (M_model) of the pinned engine image.
        sessions: Resident session ids in admission order (Shape B: at most one per runner).
        cordoned: True when the host takes no new sessions (ECC burst, gray failure; F11/F24).
        alive: False only when the host is lost outright (F4); placement must ignore it.

    Raises:
        ValueError: If any capacity field is negative.
    """

    host_id: str
    shape: HostShape
    vram_mib: MemMib
    nvme_free_mib: MemMib = 0
    model_mem_mib: MemMib = 0
    sessions: tuple[str, ...] = ()
    cordoned: bool = False
    alive: bool = True

    def __post_init__(self) -> None:
        """Reject negative capacity fields so deterministic inputs stay sane by construction."""
        for field_name in ("vram_mib", "nvme_free_mib", "model_mem_mib"):
            if getattr(self, field_name) < 0:
                raise ValueError(f"{self.host_id}: {field_name} must be non-negative")
        if len(set(self.sessions)) != len(self.sessions):
            raise ValueError(f"{self.host_id}: duplicate resident session ids")


@dataclass(frozen=True, slots=True)
class FleetSnapshot:
    """Immutable point-in-time fleet inventory — the input half of the pkg/placement contract.

    ``pkg/placement`` (Go) is a pure function over ``(FleetSnapshot, SessionRequests)``
    (see its package contract); snapshots must therefore be value objects that the bench
    can replay deterministically. Hosts are re-sorted by ``host_id`` on construction so a
    snapshot never depends on caller-side tuple ordering.

    Attributes:
        t_us: Sim-clock time of the snapshot in integer microseconds.
        hosts: Host inventory, canonically ordered by ``host_id``.

    Raises:
        ValueError: If ``t_us`` is negative or two hosts share a ``host_id``.
    """

    t_us: SimTimeUs
    hosts: tuple[GpuHost, ...]

    def __post_init__(self) -> None:
        """Canonically order hosts and reject invalid timestamps or duplicate host ids."""
        if self.t_us < 0:
            raise ValueError(f"t_us must be non-negative, got {self.t_us}")
        host_ids = [host.host_id for host in self.hosts]
        if len(set(host_ids)) != len(host_ids):
            raise ValueError(f"duplicate host ids in snapshot at t={self.t_us}")
        object.__setattr__(self, "hosts", tuple(sorted(self.hosts, key=lambda h: h.host_id)))

    @property
    def alive_hosts(self) -> tuple[GpuHost, ...]:
        """Hosts that still exist (``alive=True``), cordoned or not, in snapshot order."""
        return tuple(host for host in self.hosts if host.alive)

    @property
    def schedulable_hosts(self) -> tuple[GpuHost, ...]:
        """Hosts allowed to take NEW sessions: alive and not cordoned (F11/F12/F24 inputs)."""
        return tuple(host for host in self.hosts if host.alive and not host.cordoned)


@dataclass(frozen=True, slots=True)
class SessionReq:
    """A pending admission request — the second half of the pkg/placement contract.

    Attributes:
        session_id: Stable session identity used by the epoch ledger and metering.
        tenant_id: Owning tenant; multi-tenant caps and fair-share tests key on this.
        model: Pinned engine image / model profile name (never model-name branching).
        shape: Required residency shape (engine-container vs process-per-session).
        reserved_mib: Measured p95 reservation M_reserved,i (D7: pack only on measured).
        duration_s: Target session length in seconds; the 60-min session is the plan 05
            §7 workload anchor.
        priority: Higher survives longer under enforceable shed orders (F10/F16/F23).
        pause_capable: Negotiated pause capability; False forces counted waste under CH-15.

    Raises:
        ValueError: If the measured reservation is negative.
    """

    session_id: str
    tenant_id: str
    model: str
    shape: HostShape
    reserved_mib: MemMib
    duration_s: int
    priority: int = 0
    pause_capable: bool = False

    def __post_init__(self) -> None:
        """Reject negative reservations; memory math is the packer's core contract."""
        if self.reserved_mib < 0:
            raise ValueError(f"{self.session_id}: reserved_mib must be non-negative")


class SimClock:
    """Monotonic, controllable simulation clock in integer microseconds.

    Viewer-controllable by design (the harness advances virtual time explicitly); there
    are no wall-clock reads anywhere in the sim layer, so an injected script replay
    produces identical timestamps on every run (plan 05 §2, deterministic simulation).
    """

    def __init__(self, initial_us: SimTimeUs = 0) -> None:
        """Start the clock at ``initial_us``.

        Raises:
            ValueError: If ``initial_us`` is negative.
        """
        if initial_us < 0:
            raise ValueError(f"initial_us must be non-negative, got {initial_us}")
        self._now_us: SimTimeUs = initial_us

    @property
    def now_us(self) -> SimTimeUs:
        """Current sim time in integer microseconds."""
        return self._now_us

    def now_s(self) -> float:
        """Return the current sim time in fractional seconds (histogram bucketing)."""
        return self._now_us / 1_000_000.0

    def advance(self, delta_us: SimTimeUs) -> SimTimeUs:
        """Advance the clock by ``delta_us`` and return the new sim time.

        Monotonic by law: negative deltas are rejected instead of rewinding time, which
        keeps epoch/expiry races orderable (invariants I1/I2 depend on event order).

        Raises:
            ValueError: If ``delta_us`` is negative.
        """
        if delta_us < 0:
            raise ValueError(f"sim clock is monotonic, got negative delta {delta_us}")
        self._now_us += delta_us
        return self._now_us


def apply_fault(fleet: FleetSnapshot, fault: FaultCall) -> FleetSnapshot:
    """Fold one injected fault into ``fleet`` and return the NEXT snapshot (pure).

    Semantics per fault class come from the plan 06 §2 failure-mode table (F1-F30) as
    mapped to the plan 05 §3 catalog rows; every fold must leave the snapshot in a state
    whose asserted invariants (plan 05 §1) remain provable by the property/assert layer.

    Args:
        fleet: Current fleet snapshot (the fold's only state input).
        fault: A fault event from ``semaphore_bench.sim.inject`` carrying its ``at_us``
            deadline, less than or equal to the snapshot time when dispatched by the
            script replayer.

    Raises:
        NotImplementedError: Engine seam — the deterministic fault executor is the
            Sim-wave continuation (plan 05 §2); its semantics are transcribed from plan
            06 §2 and it is wired to catalog rows by Wave-4 integration (plan 08 §2).
            Kept unimplemented here so the skeleton cannot ship half-writes.
    """
    raise NotImplementedError(
        "fault executor seam: fill per plan 05 §2/§3 (semantics: plan 06 §2 F-table); "
        "wired to catalog rows by Wave-4 integration (plan 08 §2)"
    )
