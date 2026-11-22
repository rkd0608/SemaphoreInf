"""R6 multi-cloud workloads, run matrix MC-01..MC-06 (Plan 22, ADR-106).

One controller places workers across several catalog placements (a fleet). Locally two
placements of local workers stand in for two clouds ("local-aws", "local-nebius"), one of which
can be told to refuse; on staging they are AWS EC2 and Nebius. Every placement reports its
workers under its own cluster, so the target's allocation ledger carries each worker's placement.

The decisions are small pure functions so they are tested without a target.
"""

from __future__ import annotations

import itertools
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
    """MC-03: a revision limited to one provider never lands on another provider's placement.

    allowed is the set of that provider's placements; any row elsewhere, even a refused
    attempt, is an escape.
    """
    mine = of_app(rows, app)
    allowed = {allowed} if isinstance(allowed, str) else set(allowed)
    outside = [r["allocation_id"] for r in mine if r["placement"] not in allowed]
    return {
        "the revision starts on its allowed placement": (
            any(r["placement"] in allowed for r in workers_of(rows, app)),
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


def working_prices(placements):
    """Declared prices of the placements that can create workers (not one that always refuses)."""
    return {name: p["price"] for name, p in placements.items() if not p.get("refusing")}


def working_capacity(placements):
    """A fleet's total usable worker capacity: every placement that can create workers.

    R6 (2026-11-22): the staging target took its worker cap from the AWS peak alone (2), not
    the fleet's usable capacity (4), so MC-06's warm pool was clamped to 2 workers.
    """
    return sum(p["cap"] for p in placements.values() if not p.get("refusing"))


def refusing_placement(placements):
    """The placement that always refuses (a zero-quota region on staging), or None."""
    return next((name for name, p in placements.items() if p.get("refusing")), None)


def placements_of_provider(placements, provider):
    """Every placement of one provider: a revision limited to it may use any of them."""
    return {name for name, p in placements.items() if p["provider"] == provider}


def retried_after_cooldown(rows, app, placement):
    """MC-04 on staging: refused attempts on the placement are COOLDOWN_S or more apart.

    A real quota cannot be switched off, so the cool-down shows as the same placement being
    tried again (and refusing again) only after it ended.
    """
    attempts = sorted(
        when(r["created_at"]) for r in of_app(rows, app) if r["placement"] == placement
    )
    gaps = [(b - a).total_seconds() for a, b in itertools.pairwise(attempts)]
    return {
        "the refusing placement is tried again only after its cool-down": (
            len(attempts) >= 2 and all(gap >= COOLDOWN_S for gap in gaps),
            {"attempts": len(attempts), "gaps_s": [round(g) for g in gaps]},
        )
    }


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
    """Declared price per placement that can create workers."""
    return working_prices(run.stack.placements)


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
    """MC-02: the cheapest placement refuses; the worker starts on the next, no action needed.

    Locally a switch makes the cheapest placement refuse; on staging a zero-quota Nebius region
    refuses every create for real.
    """
    from workloads import Journey, Unsupported, require

    require(run.stack, caps.PLACEMENTS)
    j = Journey(run)
    refused = refusing_placement(run.stack.placements)
    toggled = refused is None
    if toggled:
        if caps.REFUSE_PLACEMENT not in run.stack.faults:
            raise Unsupported("the target has neither a refusing placement nor a refusal switch")
        refused = cheapest(prices(run))
        run.stack.refuse_placement(refused, True)
    try:
        run.deploy(warm=1, max_replicas=1)
        rows = wait_for_workers(run, 1, 120)
    finally:
        if toggled:
            run.stack.refuse_placement(refused, False)
    record(run, j, fallback_checks(rows, run.app, refused=refused))
    if not toggled:
        tried = [r for r in of_app(rows, run.app) if r["placement"] == refused]
        j.expect(
            "the refusing placement was tried first and refused",
            bool(tried) and all(r["state"] in NOT_CREATED for r in tried),
            [r["state"] for r in tried],
        )
    run.begin()
    run.load("load", sessions=4, concurrency=1, session_seconds=3, dial_timeout_s=240)
    run.end()
    settle(run, j, 4)


def mc03_confined(run):
    """MC-03: a revision limited to one provider never lands on another provider's placement."""
    from workloads import Journey, require

    require(run.stack, caps.PLACEMENTS)
    j = Journey(run)
    placements = run.stack.placements
    provider = placements[dearest(prices(run))]["provider"]
    allowed = placements_of_provider(placements, provider)
    run.deploy(warm=1, max_replicas=2, placement=[provider])
    wait_for_workers(run, 1, 120)
    run.begin()
    # Two concurrent sessions ask for a second worker; it must also start on the allowed one.
    run.load("load", sessions=6, concurrency=2, session_seconds=8, dial_timeout_s=240)
    run.end()
    if caps.REFUSE_PLACEMENT in run.stack.faults:
        # With its own placements refusing, the revision waits rather than moving.
        for name in allowed:
            run.stack.refuse_placement(name, True)
        try:
            run.load("refused", sessions=2, concurrency=2, session_seconds=3, dial_timeout_s=30)
        except RuntimeError as error:
            run.outcome.setdefault("load_errors", []).append(str(error)[-300:])
        finally:
            for name in allowed:
                run.stack.refuse_placement(name, False)
    record(run, j, confined_checks(run.stack.allocations(), run.app, allowed))
    settle(run, j, 6)


def mc04_caps_cooldown(run):
    """MC-04: per-placement caps hold; a refused placement is used again after its cool-down."""
    from workloads import Journey, Unsupported, require

    require(run.stack, caps.PLACEMENTS)
    j = Journey(run)
    placements = run.stack.placements
    refusing = refusing_placement(placements)
    toggled = refusing is None
    if toggled and caps.REFUSE_PLACEMENT not in run.stack.faults:
        raise Unsupported("the target has neither a refusing placement nor a refusal switch")
    cheap = cheapest(prices(run)) if toggled else refusing
    if toggled:
        run.stack.refuse_placement(cheap, True)
    refused_at = time.monotonic()
    try:
        run.deploy(warm=1, max_replicas=3)
        first = workers_of(wait_for_workers(run, 1, 120), run.app)
    finally:
        if toggled:
            run.stack.refuse_placement(cheap, False)
    j.expect(
        "the first worker starts elsewhere while the cheapest refuses",
        bool(first) and all(r["placement"] != cheap for r in first),
        [r["placement"] for r in first],
    )
    time.sleep(max(0, COOLDOWN_S + 15 - (time.monotonic() - refused_at)))
    before = {r["allocation_id"] for r in workers_of(run.stack.allocations(), run.app)}
    run.begin()
    # Three concurrent sessions need two more workers, asked for after the cool-down.
    run.load("load", sessions=9, concurrency=3, session_seconds=20, dial_timeout_s=600)
    run.end()
    rows = run.stack.allocations()
    if toggled:
        later = [r for r in workers_of(rows, run.app) if r["allocation_id"] not in before]
        j.expect(
            "after the cool-down a new worker starts on the cheapest placement again",
            any(r["placement"] == cheap for r in later),
            [r["placement"] for r in later],
        )
    else:
        record(run, j, retried_after_cooldown(rows, run.app, refusing))
    record(run, j, cap_checks(rows, run.app, {n: p["cap"] for n, p in placements.items()}))
    settle(run, j, 9)


def mc05_artifact_identity(run):
    """MC-05: a worker on a placement with its own copy runs the revision from that copy.

    Needs a target whose placements keep their own artifact copies (staging with Nebius). That
    such a worker is never given a platform-store grant is proven in the Go tests
    (TestWorkerArtifactStoreRoutesGrantsToThePlacementCopy); here the run shows the copy and
    the verified image.
    """
    from workloads import Journey, require

    require(run.stack, caps.PLACEMENTS, caps.PLACEMENT_COPIES)
    j = Journey(run)
    placement = run.stack.copy_placement
    run.deploy(warm=1, max_replicas=1, placement=[run.stack.placements[placement]["provider"]])
    revision = run.outcome["steps"]["deploy"]["revision"]
    rows = wait_for_workers(run, 1, 600)
    workers = [r for r in workers_of(rows, run.app) if r["placement"] == placement]
    j.expect("a worker starts on the placement with its own copy", bool(workers), placement)
    for row in workers:
        info = run.stack.placement_copy_of(row["allocation_id"])
        copied = info.get("copy") or {}
        j.expect(
            f"worker {row['allocation_id']} runs from {placement}'s copy of the revision",
            info.get("placement") == placement and copied.get("revision_id") == revision,
            info,
        )
        j.expect(
            f"worker {row['allocation_id']} runs the image the platform verified",
            bool(row.get("running_image"))
            and copied.get("image_ref", "").endswith("@" + copied.get("image_digest", "-")),
            {"running": row.get("running_image"), "image_ref": copied.get("image_ref")},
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
    "mc-02-fallback": _needs(mc02_fallback, caps.PLACEMENTS),
    "mc-03-confined": _needs(mc03_confined, caps.PLACEMENTS),
    "mc-04-caps-cooldown": _needs(mc04_caps_cooldown, caps.PLACEMENTS),
    "mc-05-artifact-identity": _needs(
        mc05_artifact_identity, caps.PLACEMENTS, caps.PLACEMENT_COPIES
    ),
    "mc-06-pools": _needs(mc06_pools, caps.PLACEMENTS),
}
R6 = list(MULTICLOUD_WORKLOADS)


def mc06_fleet_requirement(inputs):
    """Judge MC-06's required fleet shape from the frozen packet, or say why it cannot serve.

    The scenario asks for cheapest-cap + 1 warm workers across at least two placements that
    can create workers; the suite refuses an unservable packet before anything is spent (R6:
    the packet's AWS peak alone clamped the ask to 2 while deploy still awaited 3).
    """
    if not inputs.get("nebius"):
        return "needs a fleet packet: two placements that can create workers"
    import staging_nebius

    working = {
        name: p
        for name, p in staging_nebius.placement_table(inputs).items()
        if not p.get("refusing")
    }
    if len(working) < 2:
        return "needs two placements that can create workers"
    cheapest = min(working.values(), key=lambda p: p["price"])
    if cheapest["cap"] + 1 > working_capacity(working):
        return (
            f"needs cheapest-cap + 1 usable workers; the packet's fleet can run "
            f"{working_capacity(working)}"
        )
    return None


# Workload scenarios a frozen packet must already be able to serve, judged before apply.
FLEET_REQUIREMENTS = {"mc-06-pools": mc06_fleet_requirement}
