"""Validate the observations from the local Plan 28 admission and rollout run."""

import hashlib
import json
from datetime import datetime

REQUIRED_GO_TESTS = {
    "admission.jsonl": (
        "TestPgHarnessWaiterStorm",
        "TestPgAdmissionLockStallIsAFastTypedRefusal",
        "TestPgAdmissionBreakerRecoversAfterStatementStall",
        "TestAdmissionBreakerOpensHalfOpensAndCloses",
    ),
    "rollout.jsonl": ("TestPgLocalRolloutAndTrafficControls",),
    "continuity.jsonl": ("TestPgPreparedFleetKeepsOneWebSocketThroughPromotionAndRollback",),
    "refusals.jsonl": ("TestCapacityRefusalSaysWhyAndWhen", "TestAdmissionOverloadIsATypedRefusal"),
}


def go_terminal_actions(raw, names):
    """Read terminal events for selected Go tests, keeping skips and duplicates visible."""
    terminal = {name: [] for name in names}
    for line in raw.splitlines():
        event = json.loads(line)
        name, action = event.get("Test"), event.get("Action")
        if name in terminal and action in ("pass", "skip", "fail"):
            terminal[name].append(action)
    return terminal


def _renewal_storm(report):
    levels = report["levels"]
    ttl, budget = report["lease_ttl_s"], report["renewal_budget_ms"]
    if (
        ttl != 10
        or budget != 3333
        or report["pool_max_conns"] != 10
        or [row["waiters"] for row in levels] != [0, 500, 2000, 5000]
        or any(
            row["lease_renewal_latency"]["n"] <= 0
            or not 0 < row["lease_renewal_latency"]["p99_ms"] < budget
            or row["lease_renewal_failures"] != 0
            or row["gateway_fenced_samples"] != 0
            or row["over_admitted"] is not False
            or row["p4_liveness_ok"] is not True
            or row["measured_seconds"] <= 0
            for row in levels
        )
        or not 0 < levels[-1]["db_tx_per_s"] <= 2 * levels[1]["db_tx_per_s"]
    ):
        raise ValueError("Waiter storm lacks the required renewal, fencing or transaction evidence")
    top = levels[-1]
    outcomes = top["outcomes"]
    if (
        sum(outcomes.values()) != top["waiters"]
        or outcomes.get("admitted", 0) != 0
        or outcomes.get("refused_overloaded", 0) <= 0
        or outcomes.get("refused_capacity", 0) <= 0
        or outcomes.get("fenced", 0) != 0
    ):
        raise ValueError("Waiter storm did not exercise both overload shedding and timed waits")
    return {
        "waiters": top["waiters"],
        "measured_seconds": top["measured_seconds"],
        "renewal_samples": top["lease_renewal_latency"]["n"],
        "renewal_p99_ms": top["lease_renewal_latency"]["p99_ms"],
        "renewal_budget_ms": budget,
        "outcomes": outcomes,
    }


def _rollout_pins(report, *, same_original=False):
    promote, rollback = (
        datetime.fromisoformat(report[key]) for key in ("promoted_at", "rolled_back_at")
    )
    rows = [report[key] for key in ("original", "candidate", "restored")]
    windows = [
        (datetime.fromisoformat(row["started_at"]), datetime.fromisoformat(row["ended_at"]))
        for row in rows
    ]
    if (
        any(
            not row["session_id"] or not row["replica_id"] or not row["revision_id"] for row in rows
        )
        or len({row["session_id"] for row in rows}) != 3
        or len({row["revision_id"] for row in rows}) != 3
        or len({row["app_id"] for row in rows}) != 1
        or not rows[0]["app_id"]
        or any(start >= end for start, end in windows)
        or not windows[0][0] < promote < windows[0][1]
        or (same_original and not rollback < windows[0][1])
        or not promote <= windows[1][0] < rollback < windows[1][1]
        or not rollback <= windows[2][0]
    ):
        raise ValueError("Rollout report lacks distinct sessions spanning the expected transitions")


def load_receipt(run):
    """Require Go pass events, measured renewal, breaker recovery and a usage join."""
    files = {
        name: (run / name).read_bytes()
        for name in (
            *REQUIRED_GO_TESTS,
            "f5-waiter-storm.json",
            "admission-breaker-recovery.json",
            "rollout-pins.json",
            "continuous-rollout-pins.json",
            "source-before.json",
        )
    }
    try:
        for log, tests in REQUIRED_GO_TESTS.items():
            if any(
                actions != ["pass"] for actions in go_terminal_actions(files[log], tests).values()
            ):
                raise ValueError(f"{log} is missing a required unskipped test pass")
        renewal = _renewal_storm(json.loads(files["f5-waiter-storm.json"]))
        breaker = json.loads(files["admission-breaker-recovery.json"])
        if breaker != {
            "statement_timeouts": 5,
            "breaker_refusals": 1,
            "recovered_admissions": 2,
            "final_held": 0,
        }:
            raise ValueError("Incomplete statement-timeout and breaker recovery evidence")
        _rollout_pins(json.loads(files["rollout-pins.json"]))
        _rollout_pins(json.loads(files["continuous-rollout-pins.json"]), same_original=True)
        if not json.loads(files["source-before.json"]):
            raise ValueError("Missing load rehearsal source pins")
    except (TypeError, KeyError, AttributeError) as error:
        raise ValueError("Malformed local load evidence") from error
    return {
        "directory": run.name,
        "renewal": renewal,
        "breaker": breaker,
        "sha256": {name: hashlib.sha256(raw).hexdigest() for name, raw in files.items()},
    }
