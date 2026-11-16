"""W0 report joins use exact identities and preserve failure observations."""

from datetime import UTC, datetime, timedelta
from itertools import pairwise

import pytest
from staging_evidence import join_w0_observations


@pytest.fixture
def evidence():
    reports = {}
    sessions = []
    workers, terminal = [], {}
    for index, transport in enumerate(("websocket", "webrtc")):
        base = datetime(2026, 11, 16, tzinfo=UTC) + timedelta(minutes=index)

        def at(seconds, base=base):
            return (base + timedelta(seconds=seconds)).isoformat()

        reports[transport] = {
            "usage": {"clean": True},
            "generator": {"generator_bound": False},
            "workload_sha256": "frozen",
            "sessions": [
                {
                    "session_id": transport,
                    "outcome": "ok",
                    "first_useful_ms": 21,
                    "max_gap_ms": 34,
                    "decoded_color_changes": int(transport == "webrtc"),
                    "ice_local_candidate_type": "relay" if transport == "webrtc" else "",
                    "ice_relay_protocol": "udp" if transport == "webrtc" else "",
                    "timing": {"ice_pair_rtt_ms": 2}
                    if transport == "webrtc"
                    else {"matched_echo_ms": 19},
                }
            ],
        }
        sessions.append(
            {
                "session_id": transport,
                "org_id": "org-fixture",
                "app": transport,
                "replica_id": f"replica-{transport}",
                "revision_id": "revision-fixture",
                "session_minutes": 0.25,
                "started_at": at(20),
                "ended_at": at(35),
                "end_reason": "client_closed",
            }
        )
        workers.append(
            {
                "allocation_id": f"allocation-{transport}",
                "app": transport,
                "organization": "org-fixture",
                "revision": "revision-fixture",
                "replicas": [
                    {
                        "replica_id": f"replica-{transport}",
                        "generation": 2,
                        "starts": [
                            {
                                "kind": "cold_start",
                                "outcome": "admittable",
                                "started_at": at(9),
                                "admittable_seconds": 9,
                                "idle_seconds": 1,
                            },
                            {
                                "kind": "recycle",
                                "generation": 2,
                                "outcome": "admittable",
                                "started_at": at(36),
                                "admittable_seconds": 4,
                            },
                        ],
                    }
                ],
                "launch": {
                    "started_at": at(0),
                    "admittable_seconds": 18,
                    "milestones": [
                        {"name": "running", "step_seconds": 9},
                        {"name": "admittable", "step_seconds": 9},
                    ],
                },
            }
        )
        worker = workers[-1]
        terminal[worker["allocation_id"]] = {
            key: worker[key] for key in ("allocation_id", "organization", "app", "revision")
        } | {"allocation_state": "terminated", "terminating_at": at(45), "terminal_at": at(50)}
    return reports, {"sessions": sessions}, workers, terminal


def join(evidence):
    return join_w0_observations(
        *evidence[:3],
        organization="org-fixture",
        run_hourly_cost_micros=20000,
        terminal_workers=evidence[3],
    )


def test_w0_joins_distinct_sessions_and_prices_worker_phases(evidence):
    result = join(evidence)
    assert {row["allocation_id"] for row in result["sessions"]} == {
        "allocation-websocket",
        "allocation-webrtc",
    }
    assert result["sessions"][0]["first_useful_ms"] == 21
    assert result["sessions"][0]["client_timing"] == {"matched_echo_ms": 19}
    assert result["sessions"][1]["client_timing"] == {"ice_pair_rtt_ms": 2}
    assert (
        result["allocation_startup_phases"]["allocation-webrtc"][0]["estimated_cost_micros"] == 50
    )
    cost = result["worker_phase_cost"]
    assert cost["seconds_by_phase"] == {
        "startup": 36,
        "warm_idle": 2,
        "serving": 30,
        "recycle": 8,
        "teardown": 10,
        "unresolved": 14,
    }
    assert cost["estimated_worker_cost_micros"] == pytest.approx(100 * 20000 / 3600)
    assert cost["estimated_worker_cost_micros_per_successful_minute"] == pytest.approx(
        200 * 20000 / 3600
    )
    assert cost["observed_warm_idle_fraction_lower_bound"] == 0.02
    for allocation in cost["allocation_intervals"].values():
        assert all(left["ended_at"] == right["started_at"] for left, right in pairwise(allocation))


def test_w0_does_not_infer_idle_or_teardown_when_transition_is_missing(evidence):
    del evidence[3]["allocation-websocket"]["terminating_at"]
    phases = join(evidence)["worker_phase_cost"]["seconds_by_phase"]
    assert phases["unresolved"] == 19
    assert phases["teardown"] == 5


def test_w0_refuses_to_price_a_worker_without_terminal_evidence(evidence):
    del evidence[3]["allocation-websocket"]["terminal_at"]
    with pytest.raises(ValueError, match="confirmed terminal"):
        join(evidence)


def test_w0_refuses_an_unrelated_revision(evidence):
    evidence[1]["sessions"][0]["revision_id"] = "wrong"
    with pytest.raises(ValueError, match="worker and revision"):
        join(evidence)


def test_w0_refuses_missing_decoded_change(evidence):
    evidence[0]["webrtc"]["sessions"][0]["decoded_color_changes"] = 0
    with pytest.raises(ValueError, match="changed frame"):
        join(evidence)


def test_w0_refuses_duplicate_billing(evidence):
    evidence[1]["sessions"].append(evidence[1]["sessions"][0])
    with pytest.raises(ValueError, match="duplicate"):
        join(evidence)
