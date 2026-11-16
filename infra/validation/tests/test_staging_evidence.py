"""W0 report joins use exact identities and preserve failure observations."""

import pytest
from staging_evidence import join_w0_observations


@pytest.fixture
def evidence():
    reports = {}
    sessions = []
    workers = []
    for transport in ("websocket", "webrtc"):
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
                "end_reason": "client_closed",
            }
        )
        workers.append(
            {
                "allocation_id": f"allocation-{transport}",
                "app": transport,
                "organization": "org-fixture",
                "revision": "revision-fixture",
                "replicas": [{"replica_id": f"replica-{transport}"}],
                "launch": {
                    "admittable_seconds": 18,
                    "milestones": [
                        {"name": "running", "step_seconds": 9},
                        {"name": "admittable", "step_seconds": 9},
                    ],
                },
            }
        )
    return reports, {"sessions": sessions}, workers


def join(evidence):
    return join_w0_observations(*evidence, organization="org-fixture", run_hourly_cost_micros=20000)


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
