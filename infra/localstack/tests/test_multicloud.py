"""R6 multi-cloud checks without a target (run matrix MC-01..MC-06)."""

import json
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


def test_http_stream_row_is_registered():
    # CORE-03f: the streaming workload is part of the default suite, so every local run
    # exercises the transport end to end alongside the WebSocket rows.
    assert "http-stream" in workloads.SUITE
    assert workloads.WORKLOADS["http-stream"] is workloads.http_stream
    assert staging_suite.STAGING.count("http-stream") == 1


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


def test_working_capacity_is_every_placement_that_can_create_workers():
    # R6 (2026-11-22): the staging target took its worker cap from the AWS peak alone (2),
    # not the fleet's usable capacity, so MC-06's warm pool was clamped to 2 workers.
    assert mc.working_capacity(STAGING) == 4
    without_refusing = {k: v for k, v in STAGING.items() if k != "nebius-refusing"}
    assert mc.working_capacity(without_refusing) == 4
    assert mc.working_capacity({"aws-cpu": STAGING["aws-cpu"]}) == 2


R6_INPUTS = {
    "capacity": {"peak_worker_count": 2},
    "worker_hourly_cost_micros": 23000,
    "nebius": {
        "cap": 2,
        "price_micros": 30000,
        "refusing": {"project": "p", "region": "eu-north1"},
    },
}


def test_mc06_is_refused_before_spending_when_the_packet_cannot_fill_two_pools():
    # MC-06 asks for cheapest-cap + 1 warm workers across two working placements; the suite
    # refuses a packet that cannot serve it before anything is created.
    assert mc.mc06_fleet_requirement(R6_INPUTS) is None
    reason = mc.mc06_fleet_requirement({k: v for k, v in R6_INPUTS.items() if k != "nebius"})
    assert reason and "fleet packet" in reason
    tight = {**R6_INPUTS, "nebius": {**R6_INPUTS["nebius"], "cap": 0}}
    assert "usable workers" in mc.mc06_fleet_requirement(tight)
    assert staging_suite.unservable(R6_INPUTS, ["mc-06-pools"]) is None
    refused = staging_suite.unservable(tight, ["mc-01-cheapest", "mc-06-pools"])
    assert refused[0] == "mc-06-pools" and "usable workers" in refused[1]


class _SpecStack:
    """The target facts Run.spec needs: a worker cap and the fixture pack directory."""

    def __init__(self, max_workers, assets):
        self.max_workers, self.assets = max_workers, assets


def _spec_run(max_workers, work):
    """A bare Run that can write a spec without a live stack, in MC-06's ask shape."""
    work.mkdir(exist_ok=True)
    (work / "websocket-spec.json").write_text("{}")

    class Suite:
        def publish(self, kind):
            return Path("proof.json"), "image:fixture"

    run = workloads.Run.__new__(workloads.Run)
    run.stack = _SpecStack(max_workers, work)
    run.suite = Suite()
    run.outcome = {"steps": {}}
    run.app, run.kind, run.dir = "mc", "websocket", work
    return run


def test_the_r6_capacity_shape_agrees_between_the_written_spec_and_the_awaited_count(tmp_path):
    # The exact R6 packet shape (aws-cpu cap 2, nebius-cpu cap 2, one refusing profile): the
    # fleet can run 4 workers, so MC-06's warm ask of 3 is written and awaited unchanged.
    fleet = _spec_run(mc.working_capacity(STAGING), tmp_path / "fleet")
    written = json.loads(fleet.spec(warm=3, max_replicas=3).read_text())["scaling"]
    assert written == {"min_warm": 3, "max_replicas": 3}
    warm_floor, _ = fleet.effective_scaling(3, 3)
    assert warm_floor == written["min_warm"]  # deploy awaits what the spec runs
    assert "capped" not in fleet.outcome["steps"]

    # The pre-fix target semantics (the AWS peak alone): the spec is clamped and deploy must
    # await the clamped floor, not the original ask that timed out for ~16 minutes.
    clamped = _spec_run(2, tmp_path / "aws-only")
    written = json.loads(clamped.spec(warm=3, max_replicas=3).read_text())["scaling"]
    assert written == {"min_warm": 2, "max_replicas": 2}
    warm_floor, _ = clamped.effective_scaling(3, 3)
    assert warm_floor == written["min_warm"] == 2
    assert clamped.outcome["steps"]["capped"]["max_replicas"] == {"asked": 3, "ran": 2}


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


class _EvidenceStack:
    """The reads a failure snapshot takes, as the failed R6 run would have shown them."""

    name, run_id = "local", "r6-evidence"

    def __init__(self, work, *, fail_reads=False):
        self.dir, self.calls, self.fail_reads = work, [], fail_reads

    def api(self, *args):
        self.calls.append(args)
        if args[:2] == ("app", "status"):
            return {
                "placement_blocked": {
                    "reason": (
                        "provider profile cannot serve this revision: the revision does "
                        "not allow this provider"
                    )
                }
            }
        raise AssertionError(f"unexpected api call {args}")

    def allocations(self):
        if self.fail_reads:
            raise TimeoutError("ssm")
        return [
            {
                "app": "evidence",
                "placement": "nebius-cpu",
                "state": "failed",
                "allocation_id": "a1",
            },
            {"app": "other", "placement": "aws-cpu", "state": "running", "allocation_id": "a2"},
        ]

    def log_matches(self, component, text):
        if self.fail_reads:
            raise TimeoutError("ssm")
        return [
            "WARN revision cannot be placed app=evidence reason="
            '"provider profile cannot serve this revision: '
            'the revision does not allow this provider"'
        ]

    def sampler(self):
        return None

    def reset_database_statistics(self):
        pass


def test_a_failed_workload_keeps_its_evidence_before_teardown(tmp_path, monkeypatch):
    # R6 (2026-11-22): MC-03/05 failed before any measurement window, and teardown removed
    # the only evidence. A failed workload now records the live app status, its own ledger
    # rows and the controller's own lines while the environment is still up.
    stack = _EvidenceStack(tmp_path)
    suite = workloads.Suite(stack)
    suite.org = "org_evidence"  # the workload got as far as its organization

    def boom(run):
        raise RuntimeError("nothing served")

    monkeypatch.setitem(workloads.WORKLOADS, "evidence", boom)
    result = {"status": "running", "steps": {}}
    workloads.run_workload(suite, stack, "evidence", result, attempt=1)
    assert result["status"] == "failed" and "nothing served" in result["error"]
    evidence = result["failure_evidence"]
    assert "does not allow this provider" in evidence["status"]["placement_blocked"]["reason"]
    assert ("app", "status") in [c[:2] for c in stack.calls]
    assert [r["allocation_id"] for r in evidence["allocations"]] == ["a1"]  # this app's rows only
    assert "does not allow this provider" in evidence["controller_journal"]["cannot be placed"][0]


def test_failure_evidence_reads_never_create_a_session_or_hide_the_error(tmp_path):
    stack = _EvidenceStack(tmp_path)
    run = workloads.Run.__new__(workloads.Run)
    run.stack, run.suite, run.app, run._org = stack, workloads.Suite(stack), "evidence", None
    # Before the organization exists the snapshot records that, instead of signing in.
    assert run.failure_snapshot()["status"] == "the workload failed before its organization existed"
    assert not [c for c in stack.calls if c[:2] == ("app", "status")]
    # A read that fails records itself; the workload's own error stays the recorded error.
    run.stack = _EvidenceStack(tmp_path, fail_reads=True)
    run.suite.org = "org_evidence"
    snapshot = run.failure_snapshot()
    assert "TimeoutError" in snapshot["allocations_error"]
    assert snapshot["controller_journal"]["cannot be placed"] == ["unreadable: TimeoutError"]
