"""R6 multi-cloud workloads, run matrix MC-01..MC-06 (Plan 22, ADR-106).

One controller places workers across several catalog placements (a fleet). Locally two
placements of local workers stand in for two clouds ("local-aws", "local-nebius"), one of which
can be told to refuse; on staging they are AWS EC2 and Nebius. Every placement reports its
workers under its own cluster, so the target's allocation ledger carries each worker's placement.

The decisions are small pure functions so they are tested without a target.
"""

from __future__ import annotations

import time
from datetime import UTC, datetime

import target as caps
from concurrency import peak_overlap, record, settle

# The fleet cools a placement that definitely refused a revision for this long (ADR-106).
COOLDOWN_S = 120
# The end of a worker that is still live.
FOREVER = datetime.max.replace(tzinfo=UTC)


def when(text):
    """An ISO 8601 timestamp as an aware datetime."""
    return datetime.fromisoformat(text.replace("Z", "+00:00"))


# -- pure checks ------------------------------------------------------------------------------


def cheapest(prices):
    """The placement with the lowest declared price per worker-hour."""
    return min(prices, key=lambda name: (prices[name], name))


def dearest(prices):
    """The placement with the highest declared price per worker-hour."""
    return max(prices, key=lambda name: (prices[name], name))


def of_app(rows, app):
    """The app's allocations."""
    return [r for r in rows if r.get("app") == app]


# A create that produced nothing: a definite refusal (`failed`) or a reconcile that found no
# resource (`absent`). The ledger keeps the attempt; it is not a worker.
NOT_CREATED = ("failed", "absent")
# States in which a worker no longer runs.
ENDED = ("terminated", *NOT_CREATED)


def workers_of(rows, app):
    """The app's allocations that created a worker."""
    return [r for r in of_app(rows, app) if r.get("state") not in NOT_CREATED]


def landed_checks(rows, app, *, want):
    """MC-01: the app's workers start on the wanted (cheapest allowed) placement."""
    mine = workers_of(rows, app)
    where = sorted({r["placement"] for r in mine})
    return {
        "a worker starts": (bool(mine), len(mine)),
        f"every worker starts on {want}": (bool(mine) and where == [want], where),
    }


def fallback_checks(rows, app, *, refused):
    """MC-02: a refusal moves the worker to another placement, with one intent for it.

    The refusing placement keeps its refused attempts as `failed` rows (nothing created, no
    slot held); it must create nothing.
    """
    created = workers_of(rows, app)
    on_refused = [r["allocation_id"] for r in created if r["placement"] == refused]
    elsewhere = [r for r in created if r["placement"] != refused]
    return {
        "the worker starts on another placement": (bool(elsewhere), len(elsewhere)),
        "the refusing placement creates nothing": (not on_refused, on_refused),
        "one intent for the one worker": (
            len(created) == 1,
            [r["allocation_id"] for r in created],
        ),
    }


def confined_checks(rows, app, allowed):
    """MC-03: a revision limited to one placement's provider never lands elsewhere."""
    mine = of_app(rows, app)
    outside = [r["allocation_id"] for r in mine if r["placement"] != allowed]
    return {
        "the revision starts on its allowed placement": (
            any(r["placement"] == allowed for r in mine),
            len(mine),
        ),
        "the revision never runs outside its allowed placement": (not outside, outside),
    }


def cap_checks(rows, app, caps_by_placement):
    """MC-04: no placement ever runs more of the app's workers at once than its cap.

    A worker lives from its creation to its last update once it ended, or on to the end of the
    run while it is still live; refused attempts are not workers.
    """
    over = {}
    for placement, cap in caps_by_placement.items():
        intervals = [
            (
                when(r["created_at"]),
                when(r["updated_at"]) if r["state"] in ENDED else FOREVER,
            )
            for r in workers_of(rows, app)
            if r["placement"] == placement
        ]
        peak = peak_overlap(intervals)
        if peak > cap:
            over[placement] = {"peak": peak, "cap": cap}
    return {"no placement runs more workers than its cap": (not over, over or caps_by_placement)}


# -- target reads ------------------------------------------------------------------------------


def wait_for_workers(run, n, seconds):
    """Wait until the app has at least n created workers; return the whole ledger."""
    deadline = time.monotonic() + seconds + run.stack.boot_allowance_s
    while True:
        rows = run.stack.allocations()
        if len(workers_of(rows, run.app)) >= n or time.monotonic() > deadline:
            return rows
        time.sleep(2)


def providers_of(run, *placements):
    """The platform provider names of placements, for a revision's placement list."""
    return [run.stack.placements[p]["provider"] for p in placements]


def prices(run):
    """Declared price per placement."""
    return {name: p["price"] for name, p in run.stack.placements.items()}


# -- workloads ---------------------------------------------------------------------------------


def mc01_cheapest(run):
    """MC-01: a revision allowed everywhere starts its worker on the cheapest placement."""
    from workloads import Journey, require

    require(run.stack, caps.PLACEMENTS)
    j = Journey(run)
    want = cheapest(prices(run))
    run.deploy(warm=1, max_replicas=1)
    record(run, j, landed_checks(wait_for_workers(run, 1, 120), run.app, want=want))
    run.begin()
    run.load("load", sessions=4, concurrency=1, session_seconds=3, dial_timeout_s=240)
    run.end()
    settle(run, j, 4)


def mc02_fallback(run):
    """MC-02: the cheapest placement refuses; the worker starts on the next, no action needed."""
    from workloads import Journey, require

    require(run.stack, caps.PLACEMENTS, caps.REFUSE_PLACEMENT)
    j = Journey(run)
    refused = cheapest(prices(run))
    run.stack.refuse_placement(refused, True)
    try:
        run.deploy(warm=1, max_replicas=1)
        rows = wait_for_workers(run, 1, 120)
    finally:
        run.stack.refuse_placement(refused, False)
    record(run, j, fallback_checks(rows, run.app, refused=refused))
    run.begin()
    run.load("load", sessions=4, concurrency=1, session_seconds=3, dial_timeout_s=240)
    run.end()
    settle(run, j, 4)


def mc03_confined(run):
    """MC-03: a revision limited to the dearer placement never lands on the cheaper one."""
    from workloads import Journey, require

    require(run.stack, caps.PLACEMENTS)
    j = Journey(run)
    allowed = dearest(prices(run))
    run.deploy(warm=1, max_replicas=2, placement=providers_of(run, allowed))
    wait_for_workers(run, 1, 120)
    run.begin()
    # Two concurrent sessions ask for a second worker; it must also start on the allowed one.
    run.load("load", sessions=6, concurrency=2, session_seconds=8, dial_timeout_s=240)
    run.end()
    if caps.REFUSE_PLACEMENT in run.stack.faults:
        # With its own placement refusing, the revision waits rather than moving.
        run.stack.refuse_placement(allowed, True)
        try:
            run.load("refused", sessions=2, concurrency=2, session_seconds=3, dial_timeout_s=30)
        except RuntimeError as error:
            run.outcome.setdefault("load_errors", []).append(str(error)[-300:])
        finally:
            run.stack.refuse_placement(allowed, False)
    record(run, j, confined_checks(run.stack.allocations(), run.app, allowed))
    settle(run, j, 6)


def mc04_caps_cooldown(run):
    """MC-04: per-placement caps hold; a refused placement is used again after its cool-down."""
    from workloads import Journey, require

    require(run.stack, caps.PLACEMENTS, caps.REFUSE_PLACEMENT)
    j = Journey(run)
    cheap = cheapest(prices(run))
    run.stack.refuse_placement(cheap, True)
    refused_at = time.monotonic()
    try:
        run.deploy(warm=1, max_replicas=3)
        first = workers_of(wait_for_workers(run, 1, 120), run.app)
    finally:
        run.stack.refuse_placement(cheap, False)
    j.expect(
        "the first worker starts elsewhere while the cheapest refuses",
        bool(first) and all(r["placement"] != cheap for r in first),
        [r["placement"] for r in first],
    )
    time.sleep(max(0, COOLDOWN_S + 15 - (time.monotonic() - refused_at)))
    before = {r["allocation_id"] for r in workers_of(run.stack.allocations(), run.app)}
    run.begin()
    # Three concurrent sessions need two more workers; after the cool-down the cheapest is used.
    run.load("load", sessions=9, concurrency=3, session_seconds=20, dial_timeout_s=600)
    run.end()
    rows = run.stack.allocations()
    later = [r for r in workers_of(rows, run.app) if r["allocation_id"] not in before]
    j.expect(
        "after the cool-down a new worker starts on the cheapest placement again",
        any(r["placement"] == cheap for r in later),
        [r["placement"] for r in later],
    )
    record(
        run, j, cap_checks(rows, run.app, {n: p["cap"] for n, p in run.stack.placements.items()})
    )
    settle(run, j, 9)


def mc05_artifact_identity(run):
    """MC-05: a worker on a placement with its own copy runs the revision's exact image from it.

    Needs a target whose placements keep their own artifact copies (staging with Nebius).
    """
    from workloads import Journey, require

    require(run.stack, caps.PLACEMENTS, caps.PLACEMENT_COPIES)
    j = Journey(run)
    placement = run.stack.copy_placement
    run.deploy(warm=1, max_replicas=1, placement=providers_of(run, placement))
    revision = run.outcome["steps"]["deploy"]["revision"]
    workers = workers_of(wait_for_workers(run, 1, 600), run.app)
    copy = run.stack.placement_copy(revision, placement)
    j.expect("the placement holds a copy of the revision", bool(copy), copy)
    for row in workers:
        image = run.stack.running_image(row["allocation_id"])
        j.expect(
            f"worker {row['allocation_id']} runs the revision's exact image",
            bool(copy) and image in {copy.get("image_digest"), copy.get("config_digest")},
            {"running": image, "copy": copy},
        )
    j.expect(
        "the placement's workers hold no platform store credential",
        run.stack.placement_isolated(placement),
        placement,
    )
    run.begin()
    run.load("load", sessions=4, concurrency=1, session_seconds=3, dial_timeout_s=240)
    run.end()
    settle(run, j, 4)


def mc06_pools(run):
    """MC-06: warm pools on every placement are observable; prices are recorded (OBS)."""
    from workloads import Journey, require

    require(run.stack, caps.PLACEMENTS)
    j = Journey(run)
    cap_cheap = run.stack.placements[cheapest(prices(run))]["cap"]
    run.deploy(warm=cap_cheap + 1, max_replicas=cap_cheap + 1)
    rows = wait_for_workers(run, cap_cheap + 1, 240)
    pools = {}
    for r in workers_of(rows, run.app):
        pools[r["placement"]] = pools.get(r["placement"], 0) + 1
    run.outcome["pools"] = {"workers": pools, "prices": prices(run)}
    j.expect(
        "warm workers fill the cheapest placement to its cap, then the next",
        len(pools) >= 2 and pools.get(cheapest(prices(run))) == cap_cheap,
        pools,
    )
    run.begin()
    run.load("load", sessions=4, concurrency=2, session_seconds=3, dial_timeout_s=240)
    run.end()
    settle(run, j, 4)


def _needs(fn, *capabilities):
    fn.needs = frozenset(capabilities)
    return fn


MULTICLOUD_WORKLOADS = {
    "mc-01-cheapest": _needs(mc01_cheapest, caps.PLACEMENTS),
    "mc-02-fallback": _needs(mc02_fallback, caps.PLACEMENTS, caps.REFUSE_PLACEMENT),
    "mc-03-confined": _needs(mc03_confined, caps.PLACEMENTS),
    "mc-04-caps-cooldown": _needs(mc04_caps_cooldown, caps.PLACEMENTS, caps.REFUSE_PLACEMENT),
    "mc-05-artifact-identity": _needs(
        mc05_artifact_identity, caps.PLACEMENTS, caps.PLACEMENT_COPIES
    ),
    "mc-06-pools": _needs(mc06_pools, caps.PLACEMENTS),
}
R6 = list(MULTICLOUD_WORKLOADS)
