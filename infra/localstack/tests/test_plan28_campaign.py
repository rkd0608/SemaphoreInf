"""Check that the draft cannot promote scoped rehearsal evidence to hosted results."""

import json
import subprocess
import sys
from pathlib import Path

import pytest

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
import plan28_campaign as campaign


def test_draft_preserves_all_cases():
    report = campaign.compile_draft(campaign.DRAFT.read_bytes())
    assert [case["id"] for case in report["cases"]] == list(campaign.CASE_PHASES)
    assert {
        case["id"] for case in report["cases"] if case["local_rehearsal"]["status"] == "pending"
    } == {*campaign.PREPARED_SCOPE, "P28-LOAD", *campaign.PRODUCT_SCOPES}
    assert all(case["hosted"]["status"] == "blocked" for case in report["cases"])
    assert report["launch_ready"] is False


@pytest.mark.parametrize("mutation", ["drop", "reorder", "duplicate", "launch", "hosted_result"])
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
    with pytest.raises(ValueError):
        campaign.compile_draft(json.dumps(draft).encode())


@pytest.mark.parametrize(
    "outcome", ["pass", "remote", "failure", "no_evidence", "unverified_cleanup"]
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
            want = "passed" if outcome == "pass" else "failed"
        if case["id"] == "P28-LOAD" or case["id"] in campaign.PRODUCT_SCOPES:
            want = "pending"
        assert case["local_rehearsal"]["status"] == want
    with pytest.raises(FileExistsError):
        campaign.run_prepared(report, out)
