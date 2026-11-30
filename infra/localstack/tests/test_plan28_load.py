"""Require positive local load evidence without promoting hosted verdicts."""

import json
import sys
from pathlib import Path

import pytest

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
import plan28_campaign as campaign
from plan28_load import REQUIRED_GO_TESTS


@pytest.mark.parametrize(
    "fault",
    [None, "skipped", "no_renewals", "no_overload", "wrong_revision", "original_ended_early"],
)
def test_run_load_requires_every_observation(tmp_path, monkeypatch, fault):
    out = tmp_path / "run"

    def run(command, *, cwd, env, check):
        assert command == ["bash", "tools/verify_public_import_jobs.sh"]
        assert cwd == campaign.ROOT and check
        assert env["SEMA_VERIFY_PREPARED_CPU"] == "0" and env["SEMA_VERIFY_LOAD"] == "1"
        receipt = out / "sema-public-import-verification.fixture"
        receipt.mkdir()
        (receipt / "exit-code").write_text("0\n")
        for log, names in REQUIRED_GO_TESTS.items():
            (receipt / log).write_text(
                "".join(
                    json.dumps(
                        {
                            "Test": name,
                            "Action": "skip" if fault == "skipped" and name == names[0] else "pass",
                        }
                    )
                    + "\n"
                    for name in names
                )
            )
        levels = [
            {
                "waiters": n,
                "measured_seconds": 16,
                "db_tx_per_s": 2500,
                "lease_renewal_latency": {"n": 0 if fault == "no_renewals" else 60, "p99_ms": 40},
                "lease_renewal_failures": 0,
                "gateway_fenced_samples": 0,
                "over_admitted": False,
                "p4_liveness_ok": True,
            }
            for n in (0, 500, 2000, 5000)
        ]
        shed = 0 if fault == "no_overload" else 4736
        levels[-1]["outcomes"] = {"refused_overloaded": shed, "refused_capacity": 5000 - shed}
        rollout = {"promoted_at": "2026-11-30T14:00:02Z", "rolled_back_at": "2026-11-30T14:00:04Z"}
        for name, revision, start, end in (
            ("original", "r1", 1, 3),
            ("candidate", "r2", 3, 5),
            ("restored", "r3", 5, 6),
        ):
            rollout[name] = {
                "app_id": "app-id",
                "replica_id": f"{name}-replica",
                "session_id": name,
                "revision_id": "r1" if fault == "wrong_revision" else revision,
                "started_at": f"2026-11-30T14:00:0{start}Z",
                "ended_at": f"2026-11-30T14:00:0{end}Z",
            }
        for name, value in {
            "source-before.json": {"fixture": "a" * 64},
            "f5-waiter-storm.json": {
                "lease_ttl_s": 10,
                "renewal_budget_ms": 3333,
                "pool_max_conns": 10,
                "levels": levels,
            },
            "admission-breaker-recovery.json": {
                "statement_timeouts": 5,
                "breaker_refusals": 1,
                "recovered_admissions": 2,
                "final_held": 0,
            },
            "rollout-pins.json": rollout,
            "continuous-rollout-pins.json": {
                **rollout,
                "original": {
                    **rollout["original"],
                    "ended_at": "2026-11-30T14:00:03Z"
                    if fault == "original_ended_early"
                    else "2026-11-30T14:00:05Z",
                },
            },
        }.items():
            (receipt / name).write_text(json.dumps(value))

    monkeypatch.setattr(campaign.subprocess, "run", run)
    monkeypatch.setattr(sys, "argv", ["plan28_campaign", "--run-load", str(out)])
    assert campaign.main() == (0 if fault is None else 1)
    saved = json.loads((out / "campaign-report.json").read_bytes())
    case = next(case for case in saved["cases"] if case["id"] == "P28-LOAD")
    assert case["local_rehearsal"]["status"] == ("passed" if fault is None else "failed")
    assert case["hosted"]["status"] == "blocked"
    assert not saved["launch_ready"]
    assert ("load_rehearsal_receipt" in saved) == (fault is None)
