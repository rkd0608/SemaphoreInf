"""R6 multi-cloud checks without a target (run matrix MC-01..MC-06)."""

import sys
from datetime import UTC, datetime, timedelta
from pathlib import Path

HERE = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(HERE))

import multicloud as mc  # noqa: E402
import staging_suite  # noqa: E402
import workloads  # noqa: E402

T0 = datetime(2026, 11, 22, 3, 0, tzinfo=UTC)


def at(seconds):
    return (T0 + timedelta(seconds=seconds)).isoformat().replace("+00:00", "Z")


def alloc(aid, placement, start, end=None, app="mc", state=None):
    return {
        "allocation_id": aid,
        "app": app,
        "placement": placement,
        "created_at": at(start),
        "updated_at": at(end if end is not None else start),
        "state": state or ("terminated" if end is not None else "running"),
    }


def passed(checks):
    return {name: ok for name, (ok, _) in checks.items()}


PRICES = {"aws-cpu": 23000, "nebius-cpu": 30000}


def test_cheapest_placement_is_the_lowest_declared_price():
    assert mc.cheapest(PRICES) == "aws-cpu"
    assert mc.dearest(PRICES) == "nebius-cpu"


def test_mc01_worker_lands_on_the_cheapest_allowed_placement():
    ok = mc.landed_checks([alloc("a1", "aws-cpu", 0)], "mc", want="aws-cpu")
    assert all(passed(ok).values())
    wrong = mc.landed_checks([alloc("a1", "nebius-cpu", 0)], "mc", want="aws-cpu")
    assert not all(passed(wrong).values())
    none = mc.landed_checks([], "mc", want="aws-cpu")
    assert not all(passed(none).values())
    other_app = mc.landed_checks([alloc("a1", "nebius-cpu", 0, app="x")], "mc", want="aws-cpu")
    assert not all(passed(other_app).values())


def test_mc02_refusal_moves_the_worker_with_one_intent():
    good = mc.fallback_checks([alloc("a1", "nebius-cpu", 0)], "mc", refused="aws-cpu")
    assert all(passed(good).values())
    leaked = mc.fallback_checks(
        [alloc("a0", "aws-cpu", 0, 1), alloc("a1", "nebius-cpu", 0)], "mc", refused="aws-cpu"
    )
    assert not passed(leaked)["nothing is recorded on the refusing placement"]
    two = mc.fallback_checks(
        [alloc("a1", "nebius-cpu", 0), alloc("a2", "nebius-cpu", 1)], "mc", refused="aws-cpu"
    )
    assert not passed(two)["one intent for the one worker"]


def test_mc03_a_limited_revision_never_lands_elsewhere():
    assert all(
        passed(mc.confined_checks([alloc("a1", "nebius-cpu", 0)], "mc", "nebius-cpu")).values()
    )
    escaped = mc.confined_checks(
        [alloc("a1", "nebius-cpu", 0), alloc("a2", "aws-cpu", 5)], "mc", "nebius-cpu"
    )
    assert not passed(escaped)["the revision never runs outside its allowed placement"]


def test_mc04_caps_hold_per_placement_over_time():
    rows = [
        alloc("a1", "aws-cpu", 0, 100),
        alloc("a2", "aws-cpu", 10, 100),
        alloc("a3", "aws-cpu", 100, 200),  # starts as the others end: not above the cap
        alloc("b1", "nebius-cpu", 20),
    ]
    assert all(passed(mc.cap_checks(rows, "mc", {"aws-cpu": 2, "nebius-cpu": 2})).values())
    over = [*rows, alloc("a4", "aws-cpu", 50, 60)]
    assert not all(passed(mc.cap_checks(over, "mc", {"aws-cpu": 2, "nebius-cpu": 2})).values())


def test_r6_row_is_registered():
    assert mc.R6 == [
        "mc-01-cheapest",
        "mc-02-fallback",
        "mc-03-confined",
        "mc-04-caps-cooldown",
        "mc-05-artifact-identity",
        "mc-06-pools",
    ]
    assert set(mc.R6) <= set(workloads.WORKLOADS)
    assert staging_suite.ROWS["r6"] == mc.R6
