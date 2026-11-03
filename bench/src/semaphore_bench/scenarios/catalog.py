"""Declarative chaos-catalog registry: CH-01..CH-30, transcribed from plan 05 §3.

This registry is spec-only — never a fake engine. Each row asserts which system
invariants (plan 05 §1: I1-I6) or billing property invariants (plan 05 §5: B1-B4) the
scenario's assert phase must check, and carries the plan's verbatim "Assert" column in
``assert_note`` so any invariant mapping here is auditable against the plan text.

Mapping method: an invariant is listed only when the row's inject *mechanism* touches it
(ownership fencing -> I1; epoch monotonicity/expiry -> I2; lost-acked/duplicate replay ->
I3; revive self-fence -> I4; checkpoint/manifest durability -> I5; committed-only resume ->
I6; metering-fold/billing properties -> B1-B4). Plan 06 §2 notes most rows collapse into
I1 and I5/I6; rows whose "Assert" column is operational (rate caps, blast radius, cost
selection) also list the invariant most directly exercised under that inject, so every row
asserts at least one — completeness is checked, not prose. Mappings may be refined at
Wave-4 integration (plan 08 §2); B1-B4 extend the Workforce-plan brief's {I1..I6} because
catalog rows CH-18/CH-19 assert the plan 05 §5 billing properties literally.
"""

from collections.abc import Mapping
from dataclasses import dataclass
from enum import StrEnum
from types import MappingProxyType


class InvariantId(StrEnum):
    """The system's constitution: correctness invariants (plan 05 §1) + fold properties (05 §5)."""

    I1 = "I1"  # no two accepted writers per lease_epoch, ever (defense in depth)
    I2 = "I2"  # lease_epoch strictly increases; expiry bumps and reassigns; late drops counted
    I3 = "I3"  # no lost acked message in a live epoch; no duplicate accepted after recovery
    I4 = "I4"  # revived runner self-fences: refresh lease or checkpoint-and-park
    I5 = "I5"  # manifests atomic-last; restore verifies CRC/schema/epoch; corrupt -> recompute
    I6 = "I6"  # resume context = committed (heard) content only; unplayed remainder cancelled
    B1 = "B1"  # fold idempotence: replaying ticks never changes totals (plan 05 §5)
    B2 = "B2"  # reconstructed session ledger == billing view, tolerance 0 (plan 05 §5)
    B3 = "B3"  # dead-epoch ticks dropped and counted, never merged into totals (plan 05 §5)
    B4 = "B4"  # price grandfathering: mid-session reprice never hits a running session (05 §5)


type InvariantSeq = tuple[InvariantId, ...]


@dataclass(frozen=True, slots=True)
class ScenarioSpec:
    """One declarative chaos row: what is injected and which invariants the run must assert.

    Attributes:
        scenario_id: Stable catalog key, "CH-01".."CH-30" (plan 05 §3).
        name: Scenario title, transcribed verbatim from plan 05 §3.
        invariants: At least one ``InvariantId`` the scenario's assert phase must hold up.
        assert_note: The plan 05 §3 "Assert" column, verbatim, so the invariant mapping is
            auditable against the plan text (refinements happen with Wave-4, plan 08 §2).
    """

    scenario_id: str
    name: str
    invariants: InvariantSeq
    assert_note: str


_SPECS: tuple[ScenarioSpec, ...] = (
    ScenarioSpec(
        scenario_id="CH-01",
        name="WS drop / ICE restart mid-session",
        invariants=(InvariantId.I3, InvariantId.I6),
        assert_note="resume path; no state loss where supported; honest `state_lost` otherwise",
    ),
    ScenarioSpec(
        scenario_id="CH-02",
        name="Gateway process crash + host loss",
        invariants=(InvariantId.I1, InvariantId.I3, InvariantId.I6),
        assert_note="zero session loss; ring rebalance; client replay from last ack",
    ),
    ScenarioSpec(
        scenario_id="CH-03",
        name="Reconnect storm post-outage",
        invariants=(InvariantId.I3,),
        assert_note="per-session + tenant rate caps; no thundering-herd collapse",
    ),
    ScenarioSpec(
        scenario_id="CH-04",
        name="CP process crash",
        invariants=(InvariantId.I1, InvariantId.I2),
        assert_note="stateless restart; ledger reconcile; no double ownership",
    ),
    ScenarioSpec(
        scenario_id="CH-05",
        name="Postgres primary failover mid-write",
        invariants=(InvariantId.I1, InvariantId.I2),
        assert_note="409-on-failover; CAS safe; witness quorum held",
    ),
    ScenarioSpec(
        scenario_id="CH-06",
        name="Runner crash mid-chunk",
        invariants=(InvariantId.I5, InvariantId.I6),
        assert_note="F8 flow: checkpoint-or-honest-lost; never silent restart",
    ),
    ScenarioSpec(
        scenario_id="CH-07",
        name="Runner GC pause > lease TTL",
        invariants=(InvariantId.I1, InvariantId.I4),
        assert_note="revive self-fence; zero post-revive emissions from old epoch",
    ),
    ScenarioSpec(
        scenario_id="CH-08",
        name="Engine OOM / VRAM thrash",
        invariants=(InvariantId.I5,),
        assert_note="shed newest gracefully, reject-with-capacity before active SLO miss",
    ),
    ScenarioSpec(
        scenario_id="CH-09",
        name="GPU ECC/Xid burst",
        invariants=(InvariantId.I1, InvariantId.I5),
        assert_note="cordon; migrate iff C_move < C_stay; sessions finish or drain",
    ),
    ScenarioSpec(
        scenario_id="CH-10",
        name="NVMe full",
        invariants=(InvariantId.I5,),
        assert_note="snapshot writes fail-closed; host stops taking new sessions",
    ),
    ScenarioSpec(
        scenario_id="CH-11",
        name="Object store unreachable during snapshot",
        invariants=(InvariantId.I5,),
        assert_note="prior manifest preserved; recompute path honored",
    ),
    ScenarioSpec(
        scenario_id="CH-12",
        name="Corrupted snapshot bit-rot",
        invariants=(InvariantId.I5,),
        assert_note="CRC/schema detect; previous manifest; alert",
    ),
    ScenarioSpec(
        scenario_id="CH-13",
        name="Restore slower than cold start",
        invariants=(InvariantId.I5,),
        assert_note="scheduler picks min cost; explicit degraded_from_replay",
    ),
    ScenarioSpec(
        scenario_id="CH-14",
        name="State growth beyond declared max",
        invariants=(InvariantId.I5, InvariantId.I6),
        assert_note="policy ladder; unsupported ⇒ shed before SLO miss",
    ),
    ScenarioSpec(
        scenario_id="CH-15",
        name="Slow client / paused player",
        invariants=(InvariantId.I6,),
        assert_note="pause (if pause_capable) or counted waste; no cascade",
    ),
    ScenarioSpec(
        scenario_id="CH-16",
        name="Postgres network partition",
        invariants=(InvariantId.I1,),
        assert_note="writes fail-closed (safe > available for ledger)",
    ),
    ScenarioSpec(
        scenario_id="CH-17",
        name="Two gateways claim same session post-partition",
        invariants=(InvariantId.I1, InvariantId.I2),
        assert_note="epoch fencing makes stale gateway traffic inert",
    ),
    ScenarioSpec(
        scenario_id="CH-18",
        name="Duplicate metering ticks",
        invariants=(InvariantId.I3, InvariantId.B1, InvariantId.B2, InvariantId.B3),
        assert_note="exact-once fold; reconstructed == billing view",
    ),
    ScenarioSpec(
        scenario_id="CH-19",
        name="Price-list change mid-session",
        invariants=(InvariantId.B4,),
        assert_note="grandfathered; only new sessions reprice",
    ),
    ScenarioSpec(
        scenario_id="CH-20",
        name="Tenant quota exhaustion",
        invariants=(InvariantId.I1,),
        assert_note="reject with quota code; shared-pool fairness intact",
    ),
    ScenarioSpec(
        scenario_id="CH-21",
        name="Greedy tenant floods buffers",
        invariants=(InvariantId.I3, InvariantId.I6),
        assert_note="per-session caps; drop-lower-priority; audit trail",
    ),
    ScenarioSpec(
        scenario_id="CH-22",
        name="Gray failure (wedged engine)",
        invariants=(InvariantId.I3,),
        assert_note="watchdog sanctions; zero session loss",
    ),
    ScenarioSpec(
        scenario_id="CH-23",
        name="Provider Slot A outage",
        invariants=(InvariantId.I3,),
        assert_note="prod (Slot B) unaffected; burst wiring validated",
    ),
    ScenarioSpec(
        scenario_id="CH-24",
        name="Config rollout error",
        invariants=(InvariantId.I2,),
        assert_note="staged + canary cohorts limit blast radius",
    ),
    ScenarioSpec(
        scenario_id="CH-25",
        name="Host wall-clock skew",
        invariants=(InvariantId.I1, InvariantId.I2),
        assert_note="session_clock monotonic unaffected",
    ),
    ScenarioSpec(
        scenario_id="CH-26",
        name="Shape-A engine crash (multi-session)",
        invariants=(InvariantId.I5, InvariantId.I6),
        assert_note="per-cap recovery for every session on engine",
    ),
    ScenarioSpec(
        scenario_id="CH-27",
        name="Snapshot upload starves active IO",
        invariants=(InvariantId.I3, InvariantId.I5),
        assert_note="per-session IO caps hold; backpressure, no starvation",
    ),
    ScenarioSpec(
        scenario_id="CH-28",
        name="Runner↔gateway mesh partition",
        invariants=(InvariantId.I1, InvariantId.I3, InvariantId.I6),
        assert_note="resume path; migrate iff beneficial",
    ),
    ScenarioSpec(
        scenario_id="CH-29",
        name="Second client steals resume token",
        invariants=(InvariantId.I1, InvariantId.I2, InvariantId.I6),
        assert_note="takeover semantics; `session.taken_over`",
    ),
    ScenarioSpec(
        scenario_id="CH-30",
        name="Crash during checkpoint write",
        invariants=(InvariantId.I5,),
        assert_note="manifest-last atomicity: previous manifest valid",
    ),
)


def validate_registry() -> None:
    """Fail fast when the registry drifts from plan 05 §3.

    Enforced at import time so CI owns catalog completeness instead of reviews: exactly
    30 ids, contiguous and unique, each row with a non-empty name/assert note and at
    least one asserted invariant.

    Raises:
        ValueError: On duplicate or drifted ids, or a scenario that asserts nothing.
    """
    ids = tuple(spec.scenario_id for spec in _SPECS)
    if len(set(ids)) != len(ids):
        raise ValueError(f"duplicate scenario ids in catalog: {ids}")
    expected = tuple(f"CH-{n:02d}" for n in range(1, 31))
    if ids != expected:
        raise ValueError(f"catalog ids drifted from plan 05 §3: expected {expected}, got {ids}")
    broken = [
        spec.scenario_id
        for spec in _SPECS
        if not spec.name or not spec.assert_note or not spec.invariants
    ]
    if broken:
        raise ValueError(f"scenarios missing name/assert_note/invariants: {broken}")


validate_registry()

SCENARIOS: tuple[ScenarioSpec, ...] = _SPECS
SCENARIO_IDS: tuple[str, ...] = tuple(spec.scenario_id for spec in SCENARIOS)
CATALOG: Mapping[str, ScenarioSpec] = MappingProxyType(
    {spec.scenario_id: spec for spec in SCENARIOS}
)


def run(scenario_id: str) -> None:
    """Execute one chaos scenario end-to-end: build the inject script and assert invariants.

    Wave-4 integration seam (plan 08 §2 roster row: "cross-boundary chaos wiring
    CH-01..30"): builds ``sim.inject.script_for(scenario_id)``, folds it through
    ``sim.fleet.apply_fault`` over a deterministic replaceable fleet, and asserts the
    row's invariants with reports at the plan 05 §7 thresholds.

    Args:
        scenario_id: Catalog id ("CH-01".."CH-30") from ``SCENARIO_IDS``/``CATALOG``.

    Raises:
        NotImplementedError: Engine seam — deliberately unimplemented in the Wave-1
            skeleton (declarative catalog only).
    """
    raise NotImplementedError(
        f"chaos executor for {scenario_id}: Wave-4 integration seam (plan 08 §2; "
        "catalog semantics in plan 05 §3, report thresholds in plan 05 §7)"
    )
