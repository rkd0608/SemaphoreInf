"""Measure deploy invocation through fixture-confirmed useful output on one client host.

The input contains deploy_argv, probe_argv, deploy_timeout_s and probe_timeout_s.
The probe writes JSON with useful=true and first_useful_seconds measured from its start.
The report retains timing and identities without command arguments or process output.
"""

from __future__ import annotations

import argparse
import json
import math
import subprocess
import tempfile
import time
from datetime import UTC, datetime
from pathlib import Path

from report import write_observation

MAX_PROBE_BYTES = 1 << 20


def measure(config, *, cli_report):
    """Run the real CLI and a workload-owned probe under one monotonic observation clock."""
    for key in ("deploy_argv", "probe_argv"):
        argv = config[key]
        if (
            not isinstance(argv, list)
            or not argv
            or not all(isinstance(v, str) and v for v in argv)
        ):
            raise ValueError("commands must be nonempty argument arrays")
    for key in ("deploy_timeout_s", "probe_timeout_s"):
        value = config[key]
        if (
            isinstance(value, bool)
            or not isinstance(value, int | float)
            or not math.isfinite(value)
            or value <= 0
        ):
            raise ValueError("command timeouts must be finite and positive")
    began = time.monotonic()
    result = {
        "schema_version": 1,
        "started_at": datetime.now(UTC).isoformat(),
        "outcome": "deploy_failed",
        "cli_report": str(cli_report),
    }
    try:
        with tempfile.TemporaryFile() as deploy_output:
            deployed = subprocess.run(
                [*config["deploy_argv"], "--report", str(cli_report)],
                stdout=deploy_output,
                stderr=subprocess.STDOUT,
                timeout=config["deploy_timeout_s"],
                check=False,
            )
        result["deploy_exit_code"] = deployed.returncode
        result["deploy_command_seconds"] = time.monotonic() - began
        if deployed.returncode:
            return result
        cli = json.loads(cli_report.read_text())
        result.update(
            {
                k: cli[k]
                for k in ("attempt_id", "org_id", "app", "app_id", "revision_id")
                if k in cli
            }
        )
        if cli.get("outcome") != "ready":
            result["outcome"] = "deployment_not_ready"
            return result
        result["ready_seconds"] = result["deploy_command_seconds"]
        result["outcome"] = "probe_failed"
        probe_started = time.monotonic()
        with tempfile.TemporaryFile() as probe_output:
            probed = subprocess.run(
                config["probe_argv"],
                stdout=probe_output,
                stderr=subprocess.DEVNULL,
                timeout=config["probe_timeout_s"],
                check=False,
            )
            probe_elapsed = time.monotonic() - probe_started
            result["probe_exit_code"] = probed.returncode
            probe_output.seek(0)
            raw = probe_output.read(MAX_PROBE_BYTES + 1)
        if probed.returncode or len(raw) > MAX_PROBE_BYTES:
            return result
        probe = json.loads(raw)
        first = probe.get("first_useful_seconds")
        if (
            probe.get("useful") is not True
            or isinstance(first, bool)
            or not isinstance(first, int | float)
            or not math.isfinite(first)
            or not 0 <= first <= probe_elapsed
        ):
            return result
        result["first_useful_seconds"] = probe_started - began + first
        result["outcome"] = "useful_output"
    except subprocess.TimeoutExpired:
        result["outcome"] += "_timeout"
    except (OSError, ValueError):
        # Preserve the failed measurement without copying app output or source credentials.
        result["measurement_error"] = True
    finally:
        result["elapsed_seconds"] = time.monotonic() - began
    return result


def main():
    """Persist a deployment observation, including failure and timeout outcomes."""
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--input", type=Path, required=True)
    parser.add_argument("--output", type=Path, required=True)
    args = parser.parse_args()
    cli_report = args.output.with_suffix(".cli.json")
    report = measure(json.loads(args.input.read_text()), cli_report=cli_report)
    write_observation(args.output, report)
    return 0 if report["outcome"] == "useful_output" else 1


if __name__ == "__main__":
    raise SystemExit(main())
