"""One clock measures deploy plus a distinct fixture-owned useful-output probe."""

import json
import sys
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
import deploy_measure


def commands(tmp_path, *, useful=True, deploy_ok=True):
    deploy = tmp_path / "deploy.py"
    deploy.write_text(
        "import json,sys,time\n"
        "from pathlib import Path\n"
        "time.sleep(0.02)\n"
        "report = {'outcome': 'ready', 'attempt_id': 'deploy_1'}\n"
        "Path(sys.argv[-1]).write_text(json.dumps(report))\n"
        f"raise SystemExit({0 if deploy_ok else 1})\n"
    )
    probe = tmp_path / "probe.py"
    probe.write_text(
        "import json,time\n"
        "time.sleep(0.02)\n"
        f"print(json.dumps({{'useful': {useful!r}, 'first_useful_seconds': 0.02}}))\n"
    )
    return {
        "deploy_argv": [sys.executable, str(deploy)],
        "probe_argv": [sys.executable, str(probe)],
        "deploy_timeout_s": 2,
        "probe_timeout_s": 2,
    }


def test_useful_output_is_measured_after_the_ready_deploy(tmp_path):
    result = deploy_measure.measure(commands(tmp_path), cli_report=tmp_path / "cli.json")
    assert result["outcome"] == "useful_output"
    assert result["first_useful_seconds"] > result["ready_seconds"] >= 0.02
    assert result["elapsed_seconds"] >= result["first_useful_seconds"]
    assert result["attempt_id"] == "deploy_1"


def test_ready_without_useful_output_keeps_the_probe_failure(tmp_path):
    result = deploy_measure.measure(
        commands(tmp_path, useful=False), cli_report=tmp_path / "cli.json"
    )
    assert result["outcome"] == "probe_failed"
    assert "ready_seconds" in result
    assert "first_useful_seconds" not in result


def test_failed_deploy_does_not_run_a_probe(tmp_path):
    config = commands(tmp_path, deploy_ok=False)
    config["probe_argv"] = ["a-probe-that-must-never-run"]
    result = deploy_measure.measure(config, cli_report=tmp_path / "cli.json")
    assert result["outcome"] == "deploy_failed"
    assert result["deploy_exit_code"] == 1
    assert "probe_exit_code" not in result
    assert "measurement_error" not in result


def test_timeout_is_retained_without_command_or_error_contents(tmp_path):
    config = commands(tmp_path)
    config["deploy_timeout_s"] = 0.001
    result = deploy_measure.measure(config, cli_report=tmp_path / "cli.json")
    assert result["outcome"] == "deploy_failed_timeout"
    assert str(tmp_path / "deploy.py") not in json.dumps(result)
