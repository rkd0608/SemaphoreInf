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
    assert not passed(leaked)["the refusing placement creates nothing"]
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


def test_fleet_features_are_known_capabilities():
    # Local R6 rehearsal 2026-11-22: require() knew only faults, so every MC workload failed
    # with "unknown capabilities ['placements']" before doing anything.
    import pytest
    import target

    class Fleet:
        name = "local"
        faults = target.FAULTS | {target.PLACEMENTS, target.REFUSE_PLACEMENT}

    target.require(Fleet(), target.PLACEMENTS, target.REFUSE_PLACEMENT)
    with pytest.raises(target.Unsupported):
        target.require(Fleet(), target.PLACEMENT_COPIES)
    with pytest.raises(ValueError):
        target.require(Fleet(), "no-such-capability")


def test_the_local_copy_placement_keeps_its_own_minio_store(tmp_path):
    # MC-05 runs locally through the same placement-copy path as staging: the simulated Nebius
    # placement gets a second versioned MinIO bucket and its own registry repository.
    import json

    import stack
    import target

    s = stack.Stack("20261122-test", fleet=True)
    s.dir = tmp_path
    assert target.PLACEMENT_COPIES in s.faults
    assert s.copy_placement == stack.COPY_PLACEMENT
    profiles = json.loads(s.write_provider_catalog().read_text())["profiles"]
    copy = next(p for p in profiles if p["name"] == stack.COPY_PLACEMENT)
    artifacts = copy["artifacts"]
    assert artifacts["bucket"] == stack.PLACEMENT_BUCKET
    assert artifacts["credentials_env"] == stack.PLACEMENT_S3_ENV
    assert artifacts["registry"]["credentials_env"] == stack.PLACEMENT_REGISTRY_ENV
    assert artifacts["registry"]["repository"].endswith("/local-nebius/websocket")
    assert all("artifacts" not in p for p in profiles if p["name"] != stack.COPY_PLACEMENT)


def test_a_refused_attempt_is_a_failed_row_not_a_worker():
    # Local R6 rehearsal 20261122-1105-1cf9: the refusing placement recorded its refused create
    # as a `failed` allocation (nothing created, no slot held), as the allocator should; the
    # checks counted it as a worker and failed MC-02 and MC-04.
    refused = alloc("a0", "aws-cpu", 0, 0, state="failed")
    worker = alloc("b1", "nebius-cpu", 1)
    ok = mc.fallback_checks([refused, worker], "mc", refused="aws-cpu")
    assert all(passed(ok).values()), ok
    created = alloc("a0", "aws-cpu", 0, 5, state="terminated")
    leaked = mc.fallback_checks([created, worker], "mc", refused="aws-cpu")
    assert not passed(leaked)["the refusing placement creates nothing"]
    caps = {"aws-cpu": 2, "nebius-cpu": 2}
    rows = [
        alloc("a1", "aws-cpu", 0),
        alloc("a2", "aws-cpu", 1),
        alloc("a3", "aws-cpu", 2, 2, state="failed"),
    ]
    assert all(passed(mc.cap_checks(rows, "mc", caps)).values())
    assert mc.landed_checks([refused, worker], "mc", want="nebius-cpu")[
        "every worker starts on nebius-cpu"
    ][0]


STAGING = {
    "aws-cpu": {"provider": "aws", "price": 23000, "cap": 2},
    "nebius-cpu": {"provider": "nebius", "price": 30000, "cap": 2},
    "nebius-refusing": {"provider": "nebius", "price": 22999, "cap": 1, "refusing": True},
}


def test_the_cheapest_working_placement_skips_one_that_always_refuses():
    assert mc.cheapest(mc.working_prices(STAGING)) == "aws-cpu"
    assert mc.refusing_placement(STAGING) == "nebius-refusing"
    assert (
        mc.refusing_placement({k: v for k, v in STAGING.items() if k != "nebius-refusing"}) is None
    )


def test_confinement_is_by_provider_so_a_same_provider_refusal_is_no_escape():
    allowed = mc.placements_of_provider(STAGING, "nebius")
    assert allowed == {"nebius-cpu", "nebius-refusing"}
    rows = [
        alloc("r1", "nebius-refusing", 0, 0, state="failed"),
        alloc("n1", "nebius-cpu", 1),
    ]
    assert all(passed(mc.confined_checks(rows, "mc", allowed)).values())
    escaped = [*rows, alloc("a1", "aws-cpu", 5)]
    assert not passed(mc.confined_checks(escaped, "mc", allowed))[
        "the revision never runs outside its allowed placement"
    ]


def test_a_cooled_placement_is_tried_again_after_the_cool_down():
    # Staging has no switch to stop a real refusal, so the cool-down shows as a second refused
    # attempt on the same placement at least COOLDOWN_S after the first.
    first = alloc("r1", "nebius-refusing", 0, 0, state="failed")
    again = alloc("r2", "nebius-refusing", mc.COOLDOWN_S + 5, mc.COOLDOWN_S + 5, state="failed")
    too_soon = alloc("r3", "nebius-refusing", 30, 30, state="failed")
    retried = mc.retried_after_cooldown([first, again], "mc", "nebius-refusing")
    assert passed(retried)["the refusing placement is tried again only after its cool-down"]
    early = mc.retried_after_cooldown([first, too_soon, again], "mc", "nebius-refusing")
    assert not passed(early)["the refusing placement is tried again only after its cool-down"]
    once = mc.retried_after_cooldown([first], "mc", "nebius-refusing")
    assert not passed(once)["the refusing placement is tried again only after its cool-down"]


class _CopyLogStack:
    """A stack whose controller log holds the given lines (or raises on read)."""

    def __init__(self, lines=(), fail=False):
        self.lines, self.fail, self.asked = list(lines), fail, []

    def log_matches(self, component, text):
        self.asked.append((component, text))
        if self.fail:
            raise TimeoutError("ssm")
        return [line for line in self.lines if text in line]


def _copy_run(stack):
    run = workloads.Run.__new__(workloads.Run)
    run.stack = stack
    return run


def test_a_refused_copy_carries_the_controllers_own_cause():
    cause = (
        'level=WARN msg="placement artifact copy failed" placement=nebius-cpu '
        'error="copy bundle to nebius-cpu: PutObject: 501 NotImplemented"'
    )
    stack = _CopyLogStack(["unrelated line", cause])
    detail = _copy_run(stack).copy_failure_detail(
        "placement nebius-cpu artifact copy: placement store did not accept the copy"
    )
    assert "501 NotImplemented" in detail
    assert stack.asked == [(workloads.caps.CONTROLLER, workloads.COPY_FAILURE_LOG)]


def test_copy_detail_is_skipped_for_other_blocks_and_survives_log_errors():
    stack = _CopyLogStack(fail=True)
    assert _copy_run(stack).copy_failure_detail("no placement has capacity") == ""
    assert stack.asked == []
    refused = "placement x artifact copy: refused"
    assert "unreadable" in _copy_run(stack).copy_failure_detail(refused)
    assert "no controller" in _copy_run(_CopyLogStack()).copy_failure_detail(refused)
