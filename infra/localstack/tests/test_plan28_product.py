"""Keep scoped product and security verdicts bound to their actual fixture output."""

import json
import subprocess
import sys
from collections import defaultdict
from pathlib import Path

import pytest

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
import plan28_campaign as campaign
from plan28_product import PRODUCT_CHECKS


@pytest.mark.parametrize("issue", [None, "skipped", "failed", "console", "unsettled"])
def test_product_dispatch_preserves_independent_case_verdicts(tmp_path, monkeypatch, issue):
    out = tmp_path / "run"
    monkeypatch.setattr(
        campaign.subprocess,
        "check_output",
        lambda *args, **kwargs: "unix:///private/tmp/docker.sock",
    )

    def run(command, *, cwd, env, check):
        assert command == ["bash", "tools/verify_public_import_jobs.sh"] and cwd == campaign.ROOT
        assert not check and env["SEMA_VERIFY_PRODUCT"] == "1"
        assert env["SEMA_VERIFY_LOAD"] == env["SEMA_VERIFY_PREPARED_CPU"] == "0"
        work = out / "sema-public-import-verification.fake"
        work.mkdir()
        code = 90 if issue == "unsettled" else 1 if issue in {"failed", "console"} else 0
        (work / "exit-code").write_text(str(code))
        (work / "product-source-verified").touch()
        (work / "product-cleanup.json").write_text('{"clean":true}')
        (work / "source-before.json").write_text('{"fixture":"pinned"}')
        logs = defaultdict(list)
        for group in PRODUCT_CHECKS.values():
            for name, (log, tests, _) in group.items():
                for test in tests:
                    action = "pass"
                    if name == "cli-quickstart" and issue in {"skipped", "failed"}:
                        action = "skip" if issue == "skipped" else "fail"
                    logs[log].append(json.dumps({"Action": action, "Test": test}))
        for log, events in logs.items():
            (work / log).write_text("\n".join(events))
        assertions = [
            {"status": "passed", "ancestorTitles": [group]}
            for group in ("runHttpStream", "runWebSocket", "parseWebRTCAdmission")
        ]
        (work / "product-console.json").write_text(
            json.dumps(
                {
                    "success": issue != "console",
                    "testResults": [
                        {"name": "/console/src/lib/tryApp.test.ts", "assertionResults": assertions}
                    ],
                }
            )
        )
        return subprocess.CompletedProcess(command, code)

    monkeypatch.setattr(campaign.subprocess, "run", run)
    monkeypatch.setattr(sys, "argv", ["plan28_campaign", "--run-product", str(out)])
    assert campaign.main() == (0 if issue is None else 1)
    saved = json.loads((out / "campaign-report.json").read_bytes())
    cases = {row["id"]: row for row in saved["cases"]}
    product = cases["P28-PRODUCT"]["local_rehearsal"]
    security = cases["P28-SEC"]["local_rehearsal"]
    assert product["status"] == ({"skipped": "blocked", None: "passed"}.get(issue, "failed"))
    assert security["status"] == ("failed" if issue == "unsettled" else "passed")
    for case in (cases["P28-PRODUCT"], cases["P28-SEC"]):
        assert case["hosted"]["status"] == "blocked"
    assert not saved["launch_ready"]
    if issue != "unsettled":
        checks = {check["id"]: check for check in product["checks"]}
        assert checks["cli-quickstart"]["status"] == {
            "skipped": "blocked",
            "failed": "failed",
        }.get(issue, "passed")
        assert checks["console-test-runner"]["status"] == (
            "failed" if issue == "console" else "passed"
        )
