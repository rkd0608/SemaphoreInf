"""Q-008 (user decision 2026-11-29): RS-01 judges worker-kill losses by when the lost worker
stopped serving, and allows only in-flight losses on that worker."""

import sys
from datetime import datetime
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
import workloads

VICTIM = {"rep-victim"}
KILL_ACK = datetime.fromisoformat("2026-11-21T14:52:35.500000+00:00").timestamp()


def _session(index, requested, ended, outcome="ok", reason=None):
    row = {
        "index": index,
        "session_id": f"s{index}",
        "requested_at": f"2026-11-21T14:52:{requested}+00:00",
        "ended_at": f"2026-11-21T14:52:{ended}+00:00",
        "outcome": outcome,
    }
    if reason:
        row["reason"] = reason
    return row


def _failure(session, replica="rep-victim", billed_end=None):
    return {
        **session,
        "usage_replica_id": replica,
        "usage_ended_at": billed_end if billed_end is not None else session["ended_at"],
    }


def _r2_shaped():
    """The R2 run: two sessions admitted after the kill request, cut together on the victim."""
    sessions = [
        _session(1, "26.000000", "31.000000"),
        _session(8, "37.649783", "38.206599", "disconnected", "connection_lost"),
        _session(9, "37.649880", "38.204109", "disconnected", "connection_lost"),
        _session(10, "40.000000", "46.000000"),
    ]
    failures = [_failure(sessions[1]), _failure(sessions[2])]
    return sessions, failures


def test_r2_losses_are_in_flight_and_after_starts_when_the_victim_stopped():
    sessions, failures = _r2_shaped()
    stopped = workloads.victim_stopped_at(failures, VICTIM, KILL_ACK)
    assert stopped == datetime.fromisoformat("2026-11-21T14:52:38.204109+00:00").timestamp()
    verdict = workloads.judge_worker_kill(sessions, failures, VICTIM, stopped)
    assert verdict["in_flight_lost"] == 2
    assert verdict["unexplained"] == []
    # Measured from the kill request, both losses were "after"; from the stop, none is.
    assert set(workloads.classify(sessions, KILL_ACK)["after"]) != {"ok"}
    assert verdict["after"] == {"ok": 1}


def test_a_loss_on_a_surviving_replica_is_unexplained():
    sessions, failures = _r2_shaped()
    failures[1]["usage_replica_id"] = "rep-survivor"
    stopped = workloads.victim_stopped_at(failures, VICTIM, KILL_ACK)
    verdict = workloads.judge_worker_kill(sessions, failures, VICTIM, stopped)
    assert verdict["in_flight_lost"] == 1
    assert verdict["unexplained"] == [
        {"index": 9, "session_id": "s9", "reasons": ["not on the lost worker"]}
    ]


def test_unsettled_or_overbilled_losses_are_unexplained():
    sessions, failures = _r2_shaped()
    failures[0]["usage_ended_at"] = None
    failures[1]["usage_ended_at"] = "2026-11-21T14:52:50.000000+00:00"
    verdict = workloads.judge_worker_kill(sessions, failures, VICTIM, KILL_ACK)
    reasons = {u["index"]: u["reasons"] for u in verdict["unexplained"]}
    assert reasons == {8: ["never settled"], 9: ["billed past its end"]}


def test_a_failure_requested_after_the_stop_fails_the_after_check():
    sessions, failures = _r2_shaped()
    late = _session(11, "41.000000", "41.500000", "disconnected", "connection_lost")
    sessions.append(late)
    failures.append(_failure(late))
    stopped = workloads.victim_stopped_at(failures, VICTIM, KILL_ACK)
    verdict = workloads.judge_worker_kill(sessions, failures, VICTIM, stopped)
    assert set(verdict["after"]) != {"ok"}


def test_no_losses_fall_back_to_the_kill_acknowledgement():
    sessions = [_session(1, "40.000000", "46.000000")]
    assert workloads.victim_stopped_at([], VICTIM, KILL_ACK) == KILL_ACK
    verdict = workloads.judge_worker_kill(sessions, [], VICTIM, KILL_ACK)
    assert verdict == {"in_flight_lost": 0, "in_flight": [], "unexplained": [], "after": {"ok": 1}}
