"""CI gates for the declarative chaos catalog (plan 05 §3) — Wave-1 Sim DoD evidence.

Proves, without any engine, the claims the catalog makes: exactly CH-01..CH-30 present
and unique, every scenario asserts at least one invariant from the typed set, every
defined invariant is actually exercised, and the transcription of key rows is verbatim
against plan 05 §3.
"""

import pytest
from semaphore_bench.scenarios.catalog import (
    CATALOG,
    SCENARIO_IDS,
    SCENARIOS,
    InvariantId,
    validate_registry,
)


def test_registry_has_exactly_30_unique_ids() -> None:
    """Registry completeness: 30 rows, all distinct ids, set-differs nowhere."""
    assert len(SCENARIO_IDS) == 30
    assert len(set(SCENARIO_IDS)) == 30


def test_ids_are_contiguous_ch01_to_ch30() -> None:
    """Ids are CH-01..CH-30 in plan order; nothing missing, nothing invented."""
    assert [spec.scenario_id for spec in SCENARIOS] == [f"CH-{n:02d}" for n in range(1, 31)]


def test_catalog_mapping_mirrors_scenario_sequence() -> None:
    """The readable mapping and the ordered sequence expose the same specs."""
    assert tuple(CATALOG) == SCENARIO_IDS
    assert CATALOG["CH-30"].scenario_id == "CH-30"
    for spec in SCENARIOS:
        assert CATALOG[spec.scenario_id] is spec


def test_every_scenario_asserts_at_least_one_invariant() -> None:
    """No silent scenario: every row names concrete invariants, typed as InvariantId."""
    for spec in SCENARIOS:
        assert spec.invariants, f"{spec.scenario_id} asserts no invariant"
        assert all(isinstance(inv, InvariantId) for inv in spec.invariants), spec.scenario_id


def test_every_defined_invariant_is_exercised() -> None:
    """No dead invariant ids: I1-I6 and B1-B4 are each used by at least one row."""
    used = {inv for spec in SCENARIOS for inv in spec.invariants}
    assert used == set(InvariantId)


def test_names_and_assert_notes_are_non_empty() -> None:
    """Transcription sanity: name and verbatim assert note are present for every row."""
    for spec in SCENARIOS:
        assert spec.name, f"{spec.scenario_id} has an empty name"
        assert spec.assert_note, f"{spec.scenario_id} has an empty assert note"


def test_validate_registry_is_idempotent_and_green() -> None:
    """Import-time validation can be re-run (tests call it directly)."""
    validate_registry()
    validate_registry()


@pytest.mark.parametrize(
    ("scenario_id", "name", "invariants", "assert_note"),
    [
        pytest.param(
            "CH-01",
            "WS drop / ICE restart mid-session",
            (InvariantId.I3, InvariantId.I6),
            "resume path; no state loss where supported; honest `state_lost` otherwise",
            id="CH-01",
        ),
        pytest.param(
            "CH-07",
            "Runner GC pause > lease TTL",
            (InvariantId.I1, InvariantId.I4),
            "revive self-fence; zero post-revive emissions from old epoch",
            id="CH-07",
        ),
        pytest.param(
            "CH-18",
            "Duplicate metering ticks",
            (InvariantId.I3, InvariantId.B1, InvariantId.B2, InvariantId.B3),
            "exact-once fold; reconstructed == billing view",
            id="CH-18",
        ),
        pytest.param(
            "CH-19",
            "Price-list change mid-session",
            (InvariantId.B4,),
            "grandfathered; only new sessions reprice",
            id="CH-19",
        ),
        pytest.param(
            "CH-30",
            "Crash during checkpoint write",
            (InvariantId.I5,),
            "manifest-last atomicity: previous manifest valid",
            id="CH-30",
        ),
    ],
)
def test_key_rows_transcribed_verbatim(
    scenario_id: str, name: str, invariants: tuple[InvariantId, ...], assert_note: str
) -> None:
    """Spot rows match plan 05 §3 literally: id, name, asserted invariants, assert text."""
    spec = CATALOG[scenario_id]
    assert spec.scenario_id == scenario_id
    assert spec.name == name
    assert spec.invariants == invariants
    assert spec.assert_note == assert_note
