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
import time
import urllib.request
from datetime import UTC, datetime
from pathlib import Path

HERE = Path(__file__).resolve().parent
ROOT = HERE.parents[1]
sys.path.insert(0, str(HERE))
sys.path.insert(0, str(ROOT / "infra/validation"))

from ec2_run import Shell, plan_digest, register  # noqa: E402
from staging_target import StagingTarget  # noqa: E402
from staging_boot import digest  # noqa: E402
from staging_w0 import (  # noqa: E402
    RUNNER_CODE,
    StagingRun,
    shielded_from_interrupts,
    temporary_aws_session,
    validate,
)
from workloads import FAULTS, SUITE, WORKLOADS, run_suite  # noqa: E402

# The public HTTPS and TURN client rules that admit only the operator's address.
OPERATOR_RULES = [
    "aws_vpc_security_group_ingress_rule.public_https",
    'module.turn.aws_vpc_security_group_ingress_rule.clients["tcp"]',
    'module.turn.aws_vpc_security_group_ingress_rule.clients["udp"]',
]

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
        "--attach",
        action="store_true",
        help="resume the run already up in --work: no create, no boot; tear down at the end",
    )
    parser.add_argument(
        "--workload",
        default="staging",
        help=f"'staging' ({','.join(STAGING)}) or a comma-separated list",
    )
    args = parser.parse_args()
    names = STAGING if args.workload == "staging" else args.workload.split(",")
    if args.attach and args.workload == "staging":
        names = unfinished(args.work)
    unknown = [n for n in names if n not in WORKLOADS]
    if unknown:
        parser.error(f"unknown workloads {unknown}")
    plan = json.loads(args.plan.read_text())
    if plan.get("kind") != "aws-staging-suite":
        parser.error("a suite packet is required (staging_freeze.py --suite)")
    assets = args.artifacts.resolve()
    validate(plan, assets, harness_may_drift=args.attach)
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
    identity = f"ec2-run-{plan['inputs']['run_id']}"
    others = [r for r in registered["active_resources"] if r["id"] != identity]
    if registered["owner"] != args.owner or others:
        parser.error("the workspace writer must own the run and have no other unresolved jobs")
    mine = [r for r in registered["active_resources"] if r["id"] == identity]
    if bool(mine) != args.attach:
        parser.error("--attach resumes exactly the registered run; a new run needs none registered")
    cloud = Shell()
    caller = json.loads(cloud.run(["aws", "sts", "get-caller-identity", "--output", "json"]))
    if caller["Account"] != plan["inputs"]["account_id"]:
        parser.error("temporary AWS access points to the wrong account")
    if not sys.stdin.isatty():
        parser.error("use a local terminal for masked Auth0 input and browser sign-in")
    registry = ROOT / "docs/context/CONTINUATION_STATE.json"
    work = args.work.resolve()
    if args.attach:
        oidc = ""  # the roles are already booted with it
    else:
        oidc = getpass.getpass("Auth0 client secret: ")
        if not oidc:
            parser.error("the Auth0 client secret is required")
        work.mkdir(mode=0o700)
        register(registry, plan, args.owner)
    # Sign-in goes through the target (one Chrome profile per person), not the runner.
    runner = StagingRun(plan, assets, work, cloud, oidc_secret=oidc, sign_in=lambda _origin: None)
    staging = StagingTarget(runner)
    attached = attach(runner, staging, mine[0], plan) if args.attach else None

    def interrupt(_number, _frame):
        raise KeyboardInterrupt("staging suite interrupted")

    signal.signal(signal.SIGTERM, interrupt)
    signal.signal(signal.SIGHUP, interrupt)  # closing the terminal still tears down
    started = datetime.now(UTC).isoformat()
    outcome, teardown = {"status": "not run"}, None
    try:
        if not args.attach:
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
    if attached:
        result["attached"] = attached
    name = f"result-resumed-{started[11:19].replace(':', '')}.json" if args.attach else "result.json"
    (work / name).write_text(json.dumps(result, indent=2, default=str))
    if teardown["verified_empty"]:
        register(registry, plan, args.owner, resolved=True)
    print(f"staging suite {outcome.get('status')}; teardown verified {teardown['verified_empty']}")
    print(f"result: {work / name}")
    raise SystemExit(0 if outcome.get("status") == "complete" and teardown["verified_empty"] else 1)


def unfinished(work):
    """The workloads an earlier attempt in this work directory did not complete, in order."""
    done = set()
    for path in sorted(Path(work).glob("result*.json")):
        for name, w in json.loads(path.read_text()).get("workloads", {}).items():
            if w["status"] in ("complete", "skipped"):
                done.add(name)
    return [n for n in STAGING if n not in done]


def set_aside_proofs(work):
    """Move an earlier attempt's image proofs aside: the CLI never overwrites a proof file."""
    proofs = sorted(Path(work).glob("*-proof.json"))
    if proofs:
        n = 1 + len(list(Path(work).glob("attempt-*")))
        aside = Path(work) / f"attempt-{n}"
        aside.mkdir(mode=0o700)
        for proof in proofs:
            proof.rename(aside / proof.name)


def public_address():
    """This machine's public IPv4 address, as the edge rules see it."""
    with urllib.request.urlopen("https://checkip.amazonaws.com", timeout=10) as reply:
        return reply.read().decode().strip()


def attach(runner, staging, registration, plan):
    """Pick up the run already up: its outputs, its deadline and the operator's address.

    The roles booted earlier, so nothing is created except moved operator rules. Terraform
    owns those rules, so the final destroy removes them with everything else.
    """
    runner.apply_started = True
    set_aside_proofs(runner.work)
    runner.outputs = {k: v["value"] for k, v in json.loads(runner.tf("output", "-json")).items()}
    deadline = datetime.fromisoformat(registration["deadline"])
    runner.deadline = time.monotonic() + (deadline - datetime.now(UTC)).total_seconds()
    runner.check_clock()
    frozen, current = plan["inputs"]["terraform"]["operator_cidr"], f"{public_address()}/32"
    moved = None
    if current != frozen:
        print(f"staging: moving the operator rules to {current}", file=sys.stderr, flush=True)
        targets = [f"-target={rule}" for rule in OPERATOR_RULES]
        runner.tf(
            "apply", "-input=false", "-auto-approve", "-var-file=w0.tfvars.json",
            f"-var=operator_cidr={current}", *targets,
        )
        moved = {"from": frozen, "to": current, "rules": OPERATOR_RULES}
    staging.started = True
    staging.watcher.start()
    staging.metrics.start()
    changed = {
        name: digest(ROOT / name)
        for name, pinned in plan["sources"].items()
        if name.startswith(RUNNER_CODE) and digest(ROOT / name) != pinned
    }
    return {"deadline": registration["deadline"], "operator_cidr": moved, "runner_code": changed}


if __name__ == "__main__":
    main()
