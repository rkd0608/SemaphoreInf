"""Native closeout preserves failures and rejects incomplete session accounting."""

import hashlib
import json
import sys
from pathlib import Path

import pytest

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
from plan28_campaign import DRAFT, compile_draft, main
from plan28_closeout import join_closeout, native_closeout
from plan28_staging import plan_digest


@pytest.fixture
def packet(tmp_path):
    plan = {"kind": "aws-staging-suite", "inputs": {"run_id": "run"}}
    plan["plan_sha256"] = plan_digest(plan)
    row = {
        "status": "complete",
        "observation": str(tmp_path / "burst" / "observation.json"),
        "load_budgets": {"load": {"budget_s": 3600}},
        "release": {"verified_at": "2026-12-01T00:00:00Z", "last_status": {"verified": True}},
    }
    result = {
        "plan_sha256": plan["plan_sha256"],
        "run_id": "run",
        "workloads_requested": ["burst"],
        "workloads": {"burst": row},
        "teardown": {"verified_empty": False, "kept": "kept live", "local_left": {}},
    }
    path = tmp_path / "burst"
    path.mkdir()
    raw = json.dumps({"sessions": 2}).encode()
    (path / "load-workload.json").write_bytes(raw)
    load = {
        "workload_sha256": hashlib.sha256(raw).hexdigest(),
        "sessions": [
            {
                "index": 0,
                "attempt": 1,
                "session_id": "s0",
                "outcome": "ok",
                "first_useful_ms": 20,
                "server_setup_ms": {"admission": 4},
            },
            {"index": 1, "attempt": 1, "session_id": "s1", "outcome": "disconnected"},
        ],
        "usage": {"matched": 2, "clean": True},
    }
    (path / "load.json").write_text(json.dumps(load))
    return plan, result, path, load


def close(packet):
    plan, result, path, _ = packet
    return native_closeout(json.dumps(plan).encode(), json.dumps(result).encode(), path.parent)


def test_closeout_joins_usage_without_passing_hosted_or_economics(packet):
    plan, result, path, _ = packet
    report = compile_draft(DRAFT.read_bytes())
    receipt = join_closeout(
        report, json.dumps(plan).encode(), json.dumps(result).encode(), path.parent
    )
    assert receipt["usage_reconciled"] and receipt["distinct_sessions"] == 2
    metrics = receipt["workloads"][0]["loads"][0]["measurements"]
    assert metrics["outcomes"] == {"ok": 1, "disconnected": 1}
    assert metrics["first_useful_ms"]["p99"] == 20
    assert metrics["server_setup_ms"]["admission"]["n"] == 1
    assert receipt["retention"]["mode"] == "kept"
    assert "required" in receipt["retention"]["provider_inventory"]
    assert "unavailable" in receipt["estimated_cost_reconciliation"]
    assert not report["launch_ready"]
    assert all(case["hosted"]["status"] == "blocked" for case in report["cases"])


def test_campaign_command_appends_native_metrics_to_existing_pilot(packet, monkeypatch, capsys):
    plan, result, work, _ = packet
    top = work.parent
    plan_path, receipt_path, pilot_path = (
        top / name for name in ("plan.json", "run.json", "pilot.json")
    )
    plan_path.write_text(json.dumps(plan))
    receipt_path.write_text(json.dumps(result))
    original = {
        "run_id": "pilot",
        "plan_sha256": "original",
        "workloads": {"burst": {"status": "failed"}},
    }
    pilot_path.write_text(json.dumps(original))
    monkeypatch.setattr(
        sys,
        "argv",
        [
            "plan28_campaign",
            "--closeout-plan",
            str(plan_path),
            "--closeout-result",
            str(receipt_path),
            "--closeout-work",
            str(top),
            "--pilot-result",
            str(pilot_path),
            "--pilot-attempt",
            "native-load-01",
        ],
    )
    assert main() == 0
    report = json.loads(capsys.readouterr().out)
    after = json.loads(pilot_path.read_bytes())
    extension = after.pop("pilot_evidence")
    assert after == original
    entry = extension["entries"]["native-load-01"]
    assert entry["campaign"] == report
    assert entry["runs"][0]["result"] == {
        "path": "run.json",
        "sha256": hashlib.sha256(receipt_path.read_bytes()).hexdigest(),
    }
    with pytest.raises(SystemExit) as error:
        main()
    assert error.value.code == 2
    assert json.loads(pilot_path.read_bytes())["pilot_evidence"] == extension


def test_campaign_cannot_index_a_mismatched_result(packet, monkeypatch):
    plan, result, work, _ = packet
    top = work.parent
    plan_path, receipt_path, pilot_path = (
        top / name for name in ("plan.json", "run.json", "pilot.json")
    )
    plan_path.write_text(json.dumps(plan))
    receipt_path.write_text(json.dumps({**result, "run_id": "wrong-run"}))
    pilot_path.write_text('{"run_id":"pilot","plan_sha256":"original"}')
    original = pilot_path.read_bytes()
    monkeypatch.setattr(
        sys,
        "argv",
        [
            "plan28_campaign",
            "--closeout-plan",
            str(plan_path),
            "--closeout-result",
            str(receipt_path),
            "--closeout-work",
            str(top),
            "--pilot-result",
            str(pilot_path),
            "--pilot-attempt",
            "wrong",
        ],
    )
    with pytest.raises(SystemExit) as error:
        main()
    assert error.value.code == 2
    assert pilot_path.read_bytes() == original


@pytest.mark.parametrize("fault", ["missing", "digest", "usage", "repeat", "attempts", "release"])
def test_incomplete_closeout_keeps_a_problem_row(packet, fault):
    _, result, path, load = packet
    if fault == "missing":
        (path / "load.json").unlink()
    elif fault == "release":
        result["workloads"]["burst"]["release"]["last_status"]["verified"] = False
    else:
        if fault == "digest":
            load["workload_sha256"] = "wrong"
        elif fault == "usage":
            load["usage"]["unattributed"] = ["unexpected"]
        elif fault == "repeat":
            load["sessions"][1]["session_id"] = "s0"
        else:
            load["sessions"][1]["index"] = 0
        (path / "load.json").write_text(json.dumps(load))
    receipt = close(packet)
    assert not receipt["usage_reconciled"]
    assert receipt["workloads"][0]["problems"]


def test_missing_workload_and_failed_checks_stay_visible(packet):
    _, result, _, _ = packet
    result["workloads_requested"].append("not-started")
    result["workloads"]["burst"]["status"] = "failed"
    rows = close(packet)["workloads"]
    assert [row["native_status"] for row in rows] == ["failed", "missing"]
    assert rows[0]["usage_reconciled"]
    assert not rows[1]["usage_reconciled"]


def test_same_session_in_two_loads_is_rejected(packet):
    _, result, path, _ = packet
    row = result["workloads"]["burst"]
    row["load_budgets"]["again"] = {}
    for suffix in (".json", "-workload.json"):
        (path / ("again" + suffix)).write_bytes((path / ("load" + suffix)).read_bytes())
    assert not close(packet)["usage_reconciled"]


def test_artifacts_cannot_follow_a_symlink_outside_root(packet, tmp_path):
    _, _, path, _ = packet
    (path / "load.json").unlink()
    (path / "load.json").symlink_to(tmp_path.parent / "outside.json")
    with pytest.raises(ValueError, match="escapes"):
        close(packet)
