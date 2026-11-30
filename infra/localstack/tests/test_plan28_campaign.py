"""Check that the draft cannot promote scoped rehearsal evidence to hosted results."""

import json
import subprocess
import sys
from collections import defaultdict
from pathlib import Path

import pytest

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
import plan28_campaign as campaign
from plan28_lifecycle import RECYCLE_STEPS


def test_draft_preserves_all_cases():
    report = campaign.compile_draft(campaign.DRAFT.read_bytes())
    assert [case["id"] for case in report["cases"]] == list(campaign.CASE_PHASES)
    assert {
        case["id"] for case in report["cases"] if case["local_rehearsal"]["status"] == "pending"
    } == {*campaign.PREPARED_SCOPE, "P28-LOAD", *campaign.PRODUCT_SCOPES}
    assert all(case["hosted"]["status"] == "blocked" for case in report["cases"])
    assert report["launch_ready"] is False


@pytest.mark.parametrize(
    "mutation", ["drop", "reorder", "duplicate", "launch", "hosted_result", "delivery_assertion"]
)
def test_draft_refuses_coverage_or_launch_changes(mutation):
    draft = json.loads(campaign.DRAFT.read_bytes())
    if mutation == "drop":
        draft["cases"].pop()
    if mutation == "reorder":
        draft["cases"][5], draft["cases"][8] = draft["cases"][8], draft["cases"][5]
    if mutation == "duplicate":
        draft["cases"][-1] = draft["cases"][-2]
    if mutation == "launch":
        draft["launch_ready"] = True
    if mutation == "hosted_result":
        draft["cases"][0]["hosted_result"] = "pass"
    if mutation == "delivery_assertion":
        delivery = next(case for case in draft["cases"] if case["id"] == "P28-DELIVERY")
        delivery["assertions"][-1] = "invocation-to-ready timing"
    with pytest.raises(ValueError):
        campaign.compile_draft(json.dumps(draft).encode())


@pytest.mark.parametrize(
    "outcome",
    [
        "pass",
        "remote",
        "failure",
        "no_evidence",
        "unverified_cleanup",
        "skip_placement",
        "duplicate",
        "lifecycle_generation",
        "lifecycle_usage",
        "lifecycle_release",
    ],
)
def test_prepared_dispatch(tmp_path, monkeypatch, outcome):
    out = tmp_path / "new-results"
    monkeypatch.setenv("AWS_PROFILE", "do-not-inherit")
    monkeypatch.setenv("SEMA_TEST_EXACT_IMAGE_PROOF", "do-not-inherit")
    host = "ssh://remote" if outcome == "remote" else "unix:///tmp/test.sock"
    monkeypatch.setattr(campaign.subprocess, "check_output", lambda *args, **kwargs: host)
    calls = []

    def run(command, *, cwd, env, check):
        calls.append(command)
        assert cwd == campaign.ROOT and check
        assert env["SEMA_VERIFY_PREPARED_CPU"] == "1"
        assert env["SEMA_VERIFY_SCRATCH_ROOT"] == str(out)
        assert "AWS_PROFILE" not in env and "SEMA_TEST_EXACT_IMAGE_PROOF" not in env
        if outcome == "failure":
            raise subprocess.CalledProcessError(90, command)
        if outcome == "no_evidence":
            return
        receipt = out / "sema-public-import-verification.fixture"
        receipt.mkdir()
        (receipt / "exit-code").write_text("0\n")
        for name, value in {
            "collector-rehearsal.json": {
                "collector_executed": True,
                "joined_recycle_samples": 1,
                "warm_hit_rate": None,
            },
            "worker-cleanup.json": {
                "clean": outcome != "unverified_cleanup",
                "allocations_checked": 1,
                "worker_pids_checked": 1,
            },
            "runtime-pins.json": {"cpu_only": True},
            "source-before.json": {"path": "a" * 64},
        }.items():
            (receipt / name).write_text(json.dumps(value))
        fixtures = defaultdict(set)
        for _, required in campaign.DELIVERY_CHECKS.values():
            for log, tests in required.items():
                fixtures[log].update(tests)
        for log, tests in fixtures.items():
            events = []
            for test in sorted(tests):
                action = (
                    "skip"
                    if outcome == "skip_placement" and test.startswith("TestMinIOPlacement")
                    else "pass"
                )
                events.append(json.dumps({"Action": action, "Test": test}))
            if outcome == "duplicate":
                events.append(events[-1])
            (receipt / log).write_text("\n".join(events))
        lifecycle = receipt / "prepared-capacity-sample"
        lifecycle.mkdir()
        session = {
            "session_id": "echo-session",
            "replica_id": "echo-replica",
            "allocation_id": "echo-worker",
            "agent_epoch": 4,
            "generation": 1,
            "classification": "ready_before_request",
        }
        cold, recycle = (
            {
                "kind": kind,
                "generation": generation,
                "outcome": "admittable",
                "steps": [{"name": name, "seconds": 1} for name in names],
                "ready_seconds": len(names) - 1,
                "admittable_seconds": len(names),
            }
            for kind, generation, names in (
                ("cold_start", 1, ["application_startup", "gateway_path_probe"]),
                ("recycle", 3 if outcome == "lifecycle_generation" else 2, RECYCLE_STEPS),
            )
        )
        recycle["release_evidence"] = {
            "release_baseline_wait": {"accepted": outcome != "lifecycle_release", "passes": 1}
        }
        for name, value in {
            "lifecycle.json": {
                **session,
                "starts": [cold, recycle],
                "request_to_admission_ms": 5,
                "request_to_first_useful_ms": 10,
                "request_to_close_ms": 20,
                "usage_rows": 0 if outcome == "lifecycle_usage" else 1,
                "billed_session_minutes": 0.001,
            },
            "joined.json": {"sessions": [session], "warm_hit_rate": None},
            "before.json": {},
            "after.json": {},
            "join-input.json": {},
        }.items():
            (lifecycle / name).write_text(json.dumps(value))

    monkeypatch.setattr(campaign.subprocess, "run", run)
    report = campaign.compile_draft(campaign.DRAFT.read_bytes())
    assert campaign.run_prepared(report, out) == (outcome == "pass")
    assert calls == (
        [] if outcome == "remote" else [["bash", "tools/verify_public_import_jobs.sh"]]
    )
    saved = json.loads((out / "campaign-report.json").read_bytes())
    assert ("prepared_cpu_receipt" in saved) == (outcome == "pass")
    assert saved["launch_ready"] is False
    for case in saved["cases"]:
        assert case["hosted"]["status"] == "blocked"
        want = "blocked"
        if case["id"] in campaign.PREPARED_SCOPE:
            want = "blocked" if outcome == "pass" else "failed"
        if case["id"] == "P28-DELIVERY" and outcome == "pass":
            checks = case["local_rehearsal"]["checks"]
            assert [row["status"] for row in checks] == ["passed"] * 4 + ["blocked"]
            assert "delivery-artifact.jsonl" in saved["prepared_cpu_receipt"]["sha256"]
        if case["id"] == "P28-LOAD" or case["id"] in campaign.PRODUCT_SCOPES:
            want = "pending"
        assert case["local_rehearsal"]["status"] == want
    if outcome == "pass":
        assert saved["prepared_cpu_receipt"]["lifecycle"]["settled_usage_rows"] == 1
    with pytest.raises(FileExistsError):
        campaign.run_prepared(report, out)
