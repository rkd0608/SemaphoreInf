"""Rehearse Plan 28 receipt handling and the staging entry point without provider mutations."""

import copy
import json
import sys
from pathlib import Path

import pytest

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
import plan28_campaign as campaign
import plan28_staging as binding
import staging_suite


def encode(value):
    return json.dumps(value).encode()


@pytest.fixture
def packet():
    report = campaign.compile_draft(campaign.DRAFT.read_bytes())
    pin = report["staging_slice_pin"]
    plan = {
        "kind": "aws-staging-suite",
        "plan28_staging_slice": copy.deepcopy(pin),
        "inputs": {
            "run_id": "s5-fixture",
            "capacity": {"gateway_count": 2, "peak_worker_count": 2},
        },
    }
    plan["plan_sha256"] = binding.plan_digest(plan)
    rows = {}
    for entries in binding.STAGING_CASES.values():
        for name, (_, checks) in entries.items():
            rows[name] = {
                "status": "complete",
                "release": {
                    "verified_at": "2026-11-30T14:00:00Z",
                    "last_status": {"verified": True},
                },
                "checks": {key: {"pass": True} for key in (*checks, *binding.SETTLEMENT_CHECKS)},
            }
    for name in ("cm-01-burst", "cm-04-ramp"):
        rows[name]["queue"] = {"ok": 4, "queue_samples": 4}
    rows["rollout"].update(
        steps={
            "deploy": {"revision": "r1"},
            "promote": {"revision": "r2"},
            "rollback": {"revision": "r1"},
        },
        sessions_by_revision={"r1": 20, "r2": 20},
    )
    rows["worker-kill"].update(
        steps={
            "fault": {
                "allocation": "victim",
                "replicas": [{"replica_id": "r", "generation": 1}],
                "victim_stopped_at": "2026-11-30T13:57:00Z",
            }
        },
        fault_in_flight={
            "in_flight_lost": 1,
            "in_flight": [{"index": 4, "session_id": "lost"}],
            "unexplained": [],
            "after": {"ok": 32},
        },
    )
    rows["gateway-restart"]["fault_sessions"] = {"after": {"ok": 32}}
    rows["postgres-restart"]["steps"] = {"fault": {"postgres_restart_s": 17.1}}
    result = {
        "status": "complete",
        "plan_sha256": plan["plan_sha256"],
        "run_id": plan["inputs"]["run_id"],
        "workloads_requested": pin["workloads"][:],
        "workloads": rows,
        "teardown": {"verified_empty": False, "kept": "kept live", "local_left": {"observer": []}},
    }
    return report, plan, result


def verdicts(report):
    return {
        work["name"]: work["status"]
        for case in report["cases"]
        for work in case.get("staging_slice", {}).get("workloads", [])
    }


def test_bound_staging_receipt_passes_only_its_scoped_assertions(packet):
    report, plan, result = packet
    binding.join_staging_result(report, encode(plan), encode(result))
    assert verdicts(report) == dict.fromkeys(result["workloads_requested"], "passed")
    assert report["staging_receipt"]["observers_clean"] is True
    assert all(case["hosted"]["status"] == "blocked" for case in report["cases"])
    assert all(
        case["staging_slice"]["open_assertions"]
        for case in report["cases"]
        if "staging_slice" in case
    )
    assert not report["launch_ready"]


@pytest.mark.parametrize(
    "change",
    ["draft", "plan", "topology", "run", "selection", "order", "retry", "attach", "destroy"],
)
def test_staging_receipt_refuses_a_different_identity_or_attempt_policy(packet, change):
    report, plan, result = packet
    if change == "draft":
        plan["plan28_staging_slice"]["campaign_sha256"] = "a" * 64
        plan["plan_sha256"] = result["plan_sha256"] = binding.plan_digest(plan)
    if change == "plan":
        plan["inputs"]["capacity"]["peak_worker_count"] += 1
    if change == "topology":
        plan["inputs"]["capacity"]["peak_worker_count"] = 1
        plan["plan_sha256"] = result["plan_sha256"] = binding.plan_digest(plan)
    if change == "run":
        result["run_id"] = "s5-other"
    if change == "selection":
        result["workloads_requested"].reverse()
    if change == "order":
        row = result["workloads"].pop("cm-01-burst")
        result["workloads"]["cm-01-burst"] = row
    if change == "retry":
        result["workloads"]["cm-01-burst"]["attempts"] = [{"status": "failed"}]
    if change == "attach":
        result["attached"] = {"runner_code": {"other.py": "b" * 64}}
    if change == "destroy":
        result["teardown"] = {"verified_empty": True}
    with pytest.raises(ValueError):
        binding.join_staging_result(report, encode(plan), encode(result))


@pytest.mark.parametrize("missing", ["after", "victim_loss"])
def test_gate_rejects_empty_fault_sample_and_unexercised_rollout(packet, missing):
    report, plan, result = packet
    del result["workloads"]["rollout"]["sessions_by_revision"]["r2"]
    losses = result["workloads"]["worker-kill"]["fault_in_flight"]
    if missing == "after":
        losses["after"] = {}
    else:
        losses.update(in_flight_lost=0, in_flight=[])
    binding.join_staging_result(report, encode(plan), encode(result))
    statuses = verdicts(report)
    assert statuses["rollout"] == statuses["worker-kill"] == "failed"
    assert statuses["gateway-restart"] == "passed"  # worker release was verified


@pytest.mark.parametrize("stop", ["missing", "unverified", "release_error", "skipped"])
def test_unresolved_execution_blocks_remaining_workloads(packet, stop):
    report, plan, result = packet
    rows = result["workloads"]
    row = rows["rollout"]
    if stop == "missing":
        result["workloads"] = {name: rows[name] for name in result["workloads_requested"][:2]}
    elif stop == "unverified":
        row["release"]["last_status"]["verified"] = False
    elif stop == "release_error":
        row["release_error"] = "ownership unverified"
        result["aborted_after"] = "rollout"
    else:
        row.update(status="skipped", release={})
    binding.join_staging_result(report, encode(plan), encode(result))
    statuses = verdicts(report)
    assert statuses["rollout"] == ("blocked" if stop in {"missing", "skipped"} else "failed")
    assert all(statuses[name] == "blocked" for name in binding.STAGING_CASES["P28-FAULT"])


def test_pre_apply_failure_keeps_every_workload_blocked(packet):
    report, plan, result = packet
    result.update(status="failed", workloads={})
    result["teardown"] = {"verified_empty": True, "listings": {}, "errors": []}
    binding.join_staging_result(report, encode(plan), encode(result))
    assert set(verdicts(report).values()) == {"blocked"}
    assert report["staging_receipt"]["retained"] is False
    assert report["staging_receipt"]["observers_clean"] is None


@pytest.mark.parametrize("event_is_current", [True, False])
def test_staging_cli_joins_primary_transition_only_with_current_rds_event(
    packet, tmp_path, monkeypatch, capsys, event_is_current
):
    _, plan, result = packet
    plan["inputs"].update(region="us-east-1", account_id="012345678901")
    plan["plan_sha256"] = result["plan_sha256"] = binding.plan_digest(plan)
    result["workloads"]["postgres-restart"]["steps"]["fault"].update(
        requested_at="2026-11-30T19:00:00Z", available_at="2026-11-30T19:01:00Z"
    )
    arn = "arn:aws:rds:us-east-1:012345678901:db:s5-fixture-db"
    snapshot = {
        "DBInstanceIdentifier": "s5-fixture-db",
        "DBInstanceArn": arn,
        "DbiResourceId": "db-test",
        "DBInstanceStatus": "available",
        "Engine": "postgres",
        "MultiAZ": True,
    }
    rds = {
        "before": {
            **snapshot,
            "observed_at": "2026-11-30T18:59:00Z",
            "AvailabilityZone": "us-east-1a",
            "SecondaryAvailabilityZone": "us-east-1b",
        },
        "after": {
            **snapshot,
            "observed_at": "2026-11-30T19:02:00Z",
            "AvailabilityZone": "us-east-1b",
        },
        "events": [
            {
                "Date": "2026-11-30T19:00:45Z" if event_is_current else "2026-11-30T18:59:00Z",
                "SourceIdentifier": "s5-fixture-db",
                "SourceArn": arn,
                "SourceType": "db-instance",
                "EventCategories": ["failover"],
                "Message": "Multi-AZ instance failover completed.",
            }
        ],
    }
    args = ["plan28_campaign"]
    for option, value in (
        ("staging-plan", plan),
        ("staging-result", result),
        ("rds-failover-receipt", rds),
    ):
        path = tmp_path / option
        path.write_bytes(encode(value))
        args.extend([f"--{option}", str(path)])
    monkeypatch.setattr(sys, "argv", args)
    assert campaign.main() == 0
    output = json.loads(capsys.readouterr().out)
    case = next(case for case in output["cases"] if case["id"] == "P28-FAULT")
    assert case["hosted"]["status"] == "blocked"
    assert case["staging_slice"]["workloads"][-1]["rds_primary_transition"]["status"] == (
        "verified" if event_is_current else "failed"
    )


@pytest.mark.parametrize("action", ["offline", "run", "image", "selection", "topology"])
def test_staging_command_dispatches_only_offline(packet, tmp_path, monkeypatch, capsys, action):
    report, plan, _ = packet
    path = tmp_path / "plan.json"
    extras = {
        "offline": [],
        "run": ["--run"],
        "image": ["--image-preflight"],
        "selection": ["--workload", "worker-kill"],
        "topology": [],
    }[action]
    if action == "topology":
        plan["inputs"]["capacity"]["gateway_count"] = 1
        plan["plan_sha256"] = binding.plan_digest(plan)
    path.write_bytes(encode(plan))
    monkeypatch.setattr(
        sys, "argv", ["staging_suite", "--plan", str(path), "--artifacts", str(tmp_path), *extras]
    )
    validated = []
    monkeypatch.setattr(staging_suite, "validate", lambda *args, **kwargs: validated.append(args))
    if action == "offline":
        staging_suite.main()
        output = json.loads(capsys.readouterr().out)
        assert output["workloads"] == report["staging_slice_pin"]["workloads"]
        assert output["valid"] and not output["launch_ready"] and len(validated) == 1
    else:
        with pytest.raises(SystemExit) as error:
            staging_suite.main()
        assert error.value.code == 2
        assert not validated
