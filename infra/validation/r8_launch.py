"""Freeze and launch the two single-attempt R8 observation lanes."""

import argparse
import fcntl
import ipaddress
import json
import os
import shutil
import subprocess
import sys
import tempfile
import urllib.request
from datetime import UTC, datetime, timedelta
from pathlib import Path

from ec2_run import ROOT, Shell, blocking_resources, plan_digest
from r7_authorization import LEDGER, budget
from staging_boot import digest
from staging_freeze import freeze
from staging_w0 import copy_staging_terraform, temporary_aws_session, validate

sys.path[:0] = [str(ROOT), str(ROOT / "infra/localstack")]
from r8_observation import CAMPAIGN, R8_EVIDENCE, R8_WORKLOADS, validate_lane  # noqa: E402

from tools import agent_harness as harness  # noqa: E402

R6 = ROOT / "dist/r6-session.XEf6El"
R7 = ROOT / "dist/r7-session-20261124-l40s-quota-retry"
PACKET = ROOT / "dist" / CAMPAIGN
ASSETS = {
    "gpu": ROOT / "dist/r7-assets-20261124-l40s-fix",
    "cpu": ROOT / "dist/w0-assets-20261122-r6e",
}
SUITE = ROOT / "infra/localstack/staging_suite.py"
CACHE = ROOT / "dist/r7-session-20261124-h100-fast/terraform-plugin-cache"
STANDARD_VCPUS = {"gpu": 32, "cpu": 8}


def read(path):
    """Read a run packet or receipt."""
    return json.loads(path.read_text())


def path_for(lane):
    """Find a lane's frozen plan."""
    return PACKET / f"plan-{lane}.json"


def check_plan(plan, lane):
    """Validate source pins, placement, and the exact R8 workload policy."""
    validate_lane(plan, lane, R8_WORKLOADS[lane])
    validate(plan, ASSETS[lane])


def terraform_preflight():
    """Initialize the locked provider before any paid reservation."""
    for path in (PACKET, Path(tempfile.gettempdir())):
        if shutil.disk_usage(path).free < 2 * 1024**3:
            raise RuntimeError(f"Terraform needs at least 2 GiB free at {path}")
    cache = Path(os.environ.setdefault("TF_PLUGIN_CACHE_DIR", str(CACHE)))
    if not cache.is_dir():
        raise RuntimeError(f"Terraform provider cache is missing at {cache}")
    with tempfile.TemporaryDirectory(prefix="terraform-preflight-", dir=PACKET) as directory:
        work = Path(directory)
        copy_staging_terraform(work)
        subprocess.run(
            [
                "terraform",
                f"-chdir={work / 'staging'}",
                "init",
                "-input=false",
                "-backend=false",
                "-lockfile=readonly",
                "-no-color",
            ],
            env={**os.environ, "TF_DATA_DIR": str(work / "data")},
            check=True,
            timeout=120,
        )


def owner_and_idle():
    """Require a settled checkout and the current writer."""
    with harness.locked(ROOT) as coordinator:
        owner = coordinator["owner"]
        if not owner or blocking_resources(read(ROOT / harness.STATE)):
            raise RuntimeError("R8 requires the current writer and a settled checkout")
        return owner


def freeze_campaign(owner):
    """Resolve both lanes read-only and pin their ordered reservation bases."""
    if not temporary_aws_session():
        raise RuntimeError("load the staging credential bridge before freeze")
    if any(path_for(lane).exists() for lane in R8_WORKLOADS):
        raise RuntimeError("a frozen R8 packet already exists")
    job = "r8-read-only-freeze"
    with harness.locked(ROOT) as coordinator:
        state = read(ROOT / harness.STATE)
        if coordinator["owner"] != owner or blocking_resources(state):
            raise RuntimeError("checkout ownership changed")
        state["active_resources"].append(
            {
                "id": job,
                "kind": "local",
                "owner": owner,
                "deadline": (datetime.now(UTC) + timedelta(minutes=8)).isoformat(),
                "cleanup": "Wait for the read-only AWS/Nebius freeze process to exit.",
            }
        )
        state["safe_to_handoff"] = False
        harness.atomic(ROOT / harness.STATE, json.dumps(state, indent=2) + "\n")
    try:
        with urllib.request.urlopen("https://api.ipify.org", timeout=15) as response:
            cidr = f"{ipaddress.IPv4Address(response.read(64).decode().strip())}/32"
        config = read(R6 / "freeze-config-r6e.json")
        receipt = read(R7 / "bake/preflight.json")
        result = read(R7 / "bake/result.json")
        if (
            result.get("status") != "pass"
            or result.get("preflight") != receipt
            or result.get("cleanup", {}).get("retained_image") != receipt["image_id"]
        ):
            raise RuntimeError("the L40S bake receipt does not match the retained image")
        initial = budget(20)["prior_reserved_usd"]
        plans = {}
        for index, lane in enumerate(R8_WORKLOADS):
            gpu = lane == "gpu"
            nebius = read(R7 / "nebius-r7-template.json" if gpu else R6 / "nebius-r6e.json")
            if gpu:
                nebius["image_id"] = receipt["image_id"]
            plan = freeze(
                config,
                ASSETS[lane],
                subject=os.environ["SEMA_LOCAL_AUTH0_SUBJECT"],
                operator_cidr=cidr,
                cloud=Shell(),
                suite=True,
                nebius=nebius,
                r7_preflight=receipt if gpu else None,
                worker_hourly_cost_micros=nebius["price_micros"] if gpu else 23000,
                standard_vcpus=STANDARD_VCPUS[lane],
                gateway_count=2,
                service_type="m5.xlarge" if gpu else "t2.small",
                relay_type="t2.small",
                builder_type="t2.small",
                worker_type="t2.small",
                worker_count=1 if gpu else 2,
                nebius_gpu=gpu,
            )
            plan["inputs"]["terraform"]["nebius_worker_ingress"] = True
            plan.update(
                r8_observation={
                    "campaign": CAMPAIGN,
                    "lane": lane,
                    "workloads": list(R8_WORKLOADS[lane]),
                },
                maximum_attempts=1,
                no_retries=True,
                budget={"envelope_usd": 20, "prior_reserved_usd": round(initial + 20 * index, 6)},
            )
            for source in (Path(__file__).resolve(), PACKET / "launch-r8.sh"):
                plan["sources"][str(source.relative_to(ROOT))] = digest(source)
            plan["plan_sha256"] = plan_digest(plan)
            check_plan(plan, lane)
            plans[lane] = plan
        for lane, plan in plans.items():
            with path_for(lane).open("x") as output:
                json.dump(plan, output, indent=2)
            print(f"Frozen R8 {lane}: {plan['plan_sha256']}", flush=True)
    finally:
        with harness.locked(ROOT):
            state = read(ROOT / harness.STATE)
            state["active_resources"] = [r for r in state["active_resources"] if r["id"] != job]
            state["safe_to_handoff"] = not state["active_resources"]
            harness.atomic(ROOT / harness.STATE, json.dumps(state, indent=2) + "\n")


def approve(plan, lane, owner):
    """Record one explicit operator approval for this frozen campaign lane."""
    with LEDGER.open("r+") as file:
        fcntl.flock(file, fcntl.LOCK_EX)
        ledger = json.load(file)
        approvals = ledger.setdefault("r8_authorizations", {})
        if any(
            a.get("campaign") == CAMPAIGN and a.get("lane") == lane and a.get("claimed_by")
            for a in approvals.values()
        ):
            raise RuntimeError("this R8 campaign lane has already consumed its attempt")
        prior = round(sum(row["reserved_usd"] for row in ledger["entries"]), 6)
        if prior != plan["budget"]["prior_reserved_usd"]:
            raise RuntimeError("R8 reservation basis changed; review the frozen lane order")
        approvals[plan["plan_sha256"]] = {
            "campaign": CAMPAIGN,
            "lane": lane,
            "source_chat": owner,
            "user_instruction": "Operator explicitly launched this R8 lane with --approve-costs",
            "scope": f"One four-hour R8 {lane} observation lane including teardown",
            "maximum_attempts": 1,
            "no_retries": True,
            "envelope_usd": 20,
        }
        ledger["approved_compute_allowance_usd"] = max(
            ledger["approved_compute_allowance_usd"], round(prior + 20, 6)
        )
        file.seek(0)
        json.dump(ledger, file, indent=2)
        file.write("\n")
        file.truncate()
        file.flush()
        os.fsync(file.fileno())


def campaign_report():
    """Join both independent lane receipts and their observation status."""
    lanes = {}
    for lane in R8_WORKLOADS:
        result_path = PACKET / f"run-{lane}" / "result.json"
        if not result_path.is_file():
            continue
        result = read(result_path)
        assert result["plan_sha256"] == read(path_for(lane))["plan_sha256"]
        lanes[lane] = {
            "run_id": result["run_id"],
            "plan_sha256": result["plan_sha256"],
            "claim": (result.get("observation") or {}).get("audit", {}).get("claim"),
            "status": result["status"],
            "path": str(result_path.relative_to(ROOT)),
            "teardown_verified": result["teardown"]["verified_empty"],
            "workloads": {name: row["status"] for name, row in result.get("workloads", {}).items()},
        }
    return {
        "campaign": CAMPAIGN,
        "lanes": lanes,
        "observations": {
            row: {
                name: next(
                    (
                        receipt["workloads"][name]
                        for receipt in lanes.values()
                        if name in receipt["workloads"]
                    ),
                    "not run",
                )
                for name in workloads
            }
            for row, workloads in R8_EVIDENCE.items()
            if workloads
        },
        "invoice_reconciliation": "pending provider billing evidence",
        "audit_complete": len(lanes) == len(R8_WORKLOADS)
        and all(receipt["claim"] and receipt["teardown_verified"] for receipt in lanes.values()),
    }


def run_lane(lane):
    """Claim and run a lane in its own staging work directory."""
    plan = read(path_for(lane))
    check_plan(plan, lane)
    owner = owner_and_idle()
    terraform_preflight()
    python = str(ROOT / "infra/validation/.venv/bin/python")
    common = [
        python,
        str(SUITE),
        "--plan",
        str(path_for(lane)),
        "--artifacts",
        str(ASSETS[lane]),
        "--workload",
        f"r8-{lane}",
    ]
    if lane == "gpu":
        with tempfile.TemporaryDirectory(prefix="fixture-preflight-", dir=PACKET) as directory:
            subprocess.run(
                [*common, "--work", str(Path(directory) / "proofs"), "--image-preflight"],
                check=True,
                timeout=600,
            )
    approve(plan, lane, owner)
    return subprocess.call(
        [
            *common,
            "--work",
            str(PACKET / f"run-{lane}"),
            "--owner",
            owner,
            "--run",
        ]
    )


def main():
    """Prepare without provisioning or launch exactly one approved lane."""
    parser = argparse.ArgumentParser(description=__doc__)
    mode = parser.add_mutually_exclusive_group(required=True)
    mode.add_argument("--freeze", action="store_true")
    mode.add_argument("--check", action="store_true")
    mode.add_argument("--report", action="store_true")
    mode.add_argument("--terraform-preflight", action="store_true")
    mode.add_argument("--run", choices=(*R8_WORKLOADS, "both"))
    parser.add_argument("--approve-costs", action="store_true")
    args = parser.parse_args()
    if args.terraform_preflight:
        terraform_preflight()
    elif args.report:
        print(json.dumps(campaign_report(), indent=2))
    elif args.check:
        for lane in R8_WORKLOADS:
            plan = read(path_for(lane))
            check_plan(plan, lane)
            print(
                json.dumps(
                    {
                        "lane": lane,
                        "plan_sha256": plan["plan_sha256"],
                        "workloads": R8_WORKLOADS[lane],
                        "budget": plan["budget"],
                    }
                )
            )
    elif args.freeze:
        freeze_campaign(owner_and_idle())
    else:
        if not args.approve_costs or not sys.stdin.isatty() or not temporary_aws_session():
            parser.error("live R8 requires --approve-costs, a terminal, and temporary AWS access")
        if not os.environ.get("SEMA_AUTH0_CLIENT_SECRET"):
            parser.error("live R8 requires the existing Auth0 test identity")
        lanes = R8_WORKLOADS if args.run == "both" else (args.run,)
        status = 0
        for lane in lanes:
            exit_code = run_lane(lane)
            status = status or exit_code
            result_path = PACKET / f"run-{lane}" / "result.json"
            if not result_path.is_file():
                break
            result = read(result_path)
            harness.atomic(
                PACKET / "observation-result.json", json.dumps(campaign_report(), indent=2) + "\n"
            )
            if not result["teardown"]["verified_empty"] or result.get("safety_stop"):
                break
        print(json.dumps(campaign_report(), indent=2))
        raise SystemExit(status)


if __name__ == "__main__":
    main()
