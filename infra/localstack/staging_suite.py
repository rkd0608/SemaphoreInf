"""Run the workload suite on AWS staging, from creation to verified teardown (Plan 20 phase 5).

    # Offline: validate a frozen suite packet (no AWS calls).
    python3 infra/localstack/staging_suite.py --plan P --artifacts A
    # Live: create staging, run the workloads, always tear down. A paid run.
    python3 infra/localstack/staging_suite.py --plan P --artifacts A --work W --run --owner O

The packet comes from `staging_freeze.py --suite`. A live run needs the workspace writer, no
unresolved jobs, temporary AWS credentials for the packet's account, and a terminal for the
masked Auth0 secret and browser sign-in. The run is registered before anything is created and
resolved only when teardown verifies that nothing is left.
"""

from __future__ import annotations

import argparse
import getpass
import json
import signal
import subprocess
import sys
from datetime import UTC, datetime
from pathlib import Path

HERE = Path(__file__).resolve().parent
ROOT = HERE.parents[1]
sys.path.insert(0, str(HERE))
sys.path.insert(0, str(ROOT / "infra/validation"))

from ec2_run import Shell, plan_digest, register  # noqa: E402
from staging_target import StagingTarget  # noqa: E402
from staging_w0 import (  # noqa: E402
    StagingRun,
    shielded_from_interrupts,
    temporary_aws_session,
    validate,
)
from workloads import FAULTS, SUITE, WORKLOADS, run_suite  # noqa: E402

# Every workload staging allows, steady first as the baseline. Faults staging cannot inject
# (storage, registry and edge outages; simulated workers) are skipped if named.
STAGING = ["steady-reuse", *SUITE, "console", "team", *FAULTS, "turn-outage"]


def main():
    """Validate offline by default; create, run and tear down only with --run."""
    parser = argparse.ArgumentParser(
        description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter
    )
    parser.add_argument("--plan", type=Path, required=True)
    parser.add_argument("--artifacts", type=Path, required=True)
    parser.add_argument("--work", type=Path)
    parser.add_argument("--run", action="store_true")
    parser.add_argument("--owner")
    parser.add_argument(
        "--workload",
        default="staging",
        help=f"'staging' ({','.join(STAGING)}) or a comma-separated list",
    )
    args = parser.parse_args()
    names = STAGING if args.workload == "staging" else args.workload.split(",")
    unknown = [n for n in names if n not in WORKLOADS]
    if unknown:
        parser.error(f"unknown workloads {unknown}")
    plan = json.loads(args.plan.read_text())
    if plan.get("kind") != "aws-staging-suite":
        parser.error("a suite packet is required (staging_freeze.py --suite)")
    assets = args.artifacts.resolve()
    validate(plan, assets)
    if not args.run:
        print(json.dumps({"valid": True, "plan_sha256": plan_digest(plan), "workloads": names}))
        return
    if not args.owner or not args.work or not temporary_aws_session():
        parser.error("a live run needs the writer, a new work directory and temporary AWS access")
    registered = json.loads(
        subprocess.check_output(
            [sys.executable, str(ROOT / "tools/agent_harness.py"), "status"], cwd=ROOT
        )
    )
    if registered["owner"] != args.owner or registered["active_resources"]:
        parser.error("the workspace writer must own the run and have no unresolved jobs")
    cloud = Shell()
    caller = json.loads(cloud.run(["aws", "sts", "get-caller-identity", "--output", "json"]))
    if caller["Account"] != plan["inputs"]["account_id"]:
        parser.error("temporary AWS access points to the wrong account")
    if not sys.stdin.isatty():
        parser.error("use a local terminal for masked Auth0 input and browser sign-in")
    oidc = getpass.getpass("Auth0 client secret: ")
    if not oidc:
        parser.error("the Auth0 client secret is required")
    work = args.work.resolve()
    work.mkdir(mode=0o700)
    registry = ROOT / "docs/context/CONTINUATION_STATE.json"
    register(registry, plan, args.owner)
    # Sign-in goes through the target (one Chrome profile per person), not the runner.
    runner = StagingRun(plan, assets, work, cloud, oidc_secret=oidc, sign_in=lambda _origin: None)
    staging = StagingTarget(runner)

    def interrupt(_number, _frame):
        raise KeyboardInterrupt("staging suite interrupted")

    signal.signal(signal.SIGTERM, interrupt)
    signal.signal(signal.SIGHUP, interrupt)  # closing the terminal still tears down
    started = datetime.now(UTC).isoformat()
    outcome, teardown = {"status": "not run"}, None
    try:
        staging.up()
        run_suite(staging, names, outcome)
    except KeyboardInterrupt:
        outcome["status"] = "interrupted"
    except Exception as error:
        outcome.update(status="failed", error=f"{type(error).__name__}: {str(error)[-600:]}")
    finally:
        print("staging: tearing down", file=sys.stderr, flush=True)
        with shielded_from_interrupts():
            teardown = staging.down()
    result = {
        "plan_sha256": plan_digest(plan),
        "run_id": plan["inputs"]["run_id"],
        "started_at": started,
        "environment": staging.describe(),
        "stages": runner.stages,
        "workloads_requested": names,
        **outcome,
        "teardown": teardown,
    }
    (work / "result.json").write_text(json.dumps(result, indent=2, default=str))
    if teardown["verified_empty"]:
        register(registry, plan, args.owner, resolved=True)
    print(f"staging suite {outcome.get('status')}; teardown verified {teardown['verified_empty']}")
    print(f"result: {work / 'result.json'}")
    raise SystemExit(0 if outcome.get("status") == "complete" and teardown["verified_empty"] else 1)


if __name__ == "__main__":
    main()
