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
from r8_observation import CAMPAIGN, CAMPAIGN_NAME, R8_EVIDENCE, R8_WORKLOADS, validate_lane  # noqa: E402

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
STANDARD_VCPUS = {"gpu": 32, "cpu": 16}


def read(path):
    """Read a run packet or receipt."""
    return json.loads(path.read_text())


def path_for(lane, packet):
    """Find a lane's frozen plan."""
    return packet / f"plan-{lane}.json"


def assets_for(lane, packet):
    """Keep the original receipts linked to their original artifact directories."""
    return ASSETS[lane] if packet == PACKET else packet / "assets" / lane


def check_plan(plan, lane, packet):
    """Validate source pins, placement, and the exact R8 workload policy."""
    validate_lane(plan, lane, R8_WORKLOADS[lane])
    if plan["r8_observation"]["campaign"] != packet.name:
        raise ValueError("R8 plan belongs to another campaign")
    validate(plan, assets_for(lane, packet))


def terraform_preflight(packet=PACKET):
    """Initialize the locked provider before any paid reservation."""
    for path in (packet, Path(tempfile.gettempdir())):
        if shutil.disk_usage(path).free < 2 * 1024**3:
            raise RuntimeError(f"Terraform needs at least 2 GiB free at {path}")
    cache = Path(os.environ.setdefault("TF_PLUGIN_CACHE_DIR", str(CACHE)))
    if not cache.is_dir():
        raise RuntimeError(f"Terraform provider cache is missing at {cache}")
    with tempfile.TemporaryDirectory(prefix="terraform-preflight-", dir=packet) as directory:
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


def freeze_campaign(owner, packet):
    """Resolve both lanes read-only and pin their ordered reservation bases."""
    if not temporary_aws_session():
        raise RuntimeError("load the staging credential bridge before freeze")
    if any(path_for(lane, packet).exists() for lane in R8_WORKLOADS):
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
        topology = config.get("topology") or {}
        instance_types = topology.get("instance_types") or {}
        standard_vcpus = {**STANDARD_VCPUS, **(topology.get("standard_vcpus") or {})}
        gateway_count = topology.get("gateway_count") or 2
        gpu_bake = R7 / "bake" if packet == PACKET else packet / "gpu-bake"
        receipt = read(gpu_bake / "preflight.json")
        result = read(gpu_bake / "result.json")
        if (
            result.get("status") != "pass"
            or result.get("preflight") != receipt
            or result.get("cleanup", {}).get("verified_empty") is not True
            or result.get("cleanup", {}).get("retained_image") != receipt["image_id"]
        ):
            raise RuntimeError("the L40S bake receipt does not match the retained image")
        cpu_image = None
        if packet != PACKET:
            cpu_plan = read(packet / "cpu-image-plan.json")
            cpu_bake = read(packet / "cpu-bake/result.json")
            cpu_assets = assets_for("cpu", packet)
            if (
                cpu_plan.get("plan_sha256") != plan_digest(cpu_plan)
                or cpu_bake.get("plan_sha256") != cpu_plan["plan_sha256"]
                or cpu_bake.get("status") != "pass"
                or cpu_bake.get("cleanup_verified") is not True
                or cpu_plan["agent_sha256"] != digest(cpu_assets / "sema-linux")
            ):
                raise RuntimeError("the CPU image receipt does not match the current release")
            cpu_image = cpu_bake["resources"]["image"]
            if not cpu_image:
                raise RuntimeError("the CPU bake did not retain an image")
        initial = budget(20)["prior_reserved_usd"]
        plans = {}
        for index, lane in enumerate(R8_WORKLOADS):
            gpu = lane == "gpu"
            nebius = read(R7 / "nebius-r7-template.json" if gpu else R6 / "nebius-r6e.json")
            if gpu:
                nebius["image_id"] = receipt["image_id"]
            elif cpu_image:
                nebius["image_id"] = cpu_image
            plan = freeze(
                config,
                assets_for(lane, packet),
                subject=os.environ["SEMA_LOCAL_AUTH0_SUBJECT"],
                operator_cidr=cidr,
                cloud=Shell(),
                suite=True,
                nebius=nebius,
                r7_preflight=receipt if gpu else None,
                worker_hourly_cost_micros=nebius["price_micros"] if gpu else 23000,
                standard_vcpus=standard_vcpus[lane],
                gateway_count=gateway_count,
                service_type=instance_types.get(
                    "service_gpu" if gpu else "service_cpu", "m5.xlarge" if gpu else "t3.small"
                ),
                relay_type=instance_types.get("relay", "t3.small"),
                builder_type=instance_types.get("builder", "t3.small"),
                worker_type=instance_types.get("worker", "t3.small"),
                worker_count=1 if gpu else 2,
                nebius_gpu=gpu,
            )
            plan["inputs"]["terraform"]["nebius_worker_ingress"] = True
            plan.update(
                r8_observation={
                    "campaign": packet.name,
                    "lane": lane,
                    "workloads": list(R8_WORKLOADS[lane]),
                },
                maximum_attempts=1,
                no_retries=True,
                budget={"envelope_usd": 20, "prior_reserved_usd": round(initial + 20 * index, 6)},
            )
            sources = [Path(__file__).resolve(), packet / "launch-r8.sh"]
            if gpu:
                sources.extend((gpu_bake / "preflight.json", gpu_bake / "result.json"))
            elif cpu_image:
                sources.extend((packet / "cpu-image-plan.json", packet / "cpu-bake/result.json"))
            for source in sources:
                plan["sources"][str(source.relative_to(ROOT))] = digest(source)
            plan["plan_sha256"] = plan_digest(plan)
            check_plan(plan, lane, packet)
            plans[lane] = plan
        for lane, plan in plans.items():
            with path_for(lane, packet).open("x") as output:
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
        campaign = plan["r8_observation"]["campaign"]
        if any(
            a.get("campaign") == campaign and a.get("lane") == lane and a.get("claimed_by")
            for a in approvals.values()
        ):
            raise RuntimeError("this R8 campaign lane has already consumed its attempt")
        prior = round(sum(row["reserved_usd"] for row in ledger["entries"]), 6)
        if prior != plan["budget"]["prior_reserved_usd"]:
            raise RuntimeError("R8 reservation basis changed; review the frozen lane order")
        approvals[plan["plan_sha256"]] = {
            "campaign": campaign,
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


def campaign_report(packet):
    """Join both independent lane receipts and their observation status."""
    lanes = {}
    for lane in R8_WORKLOADS:
        result_path = packet / f"run-{lane}" / "result.json"
        if not result_path.is_file():
            continue
        result = read(result_path)
        assert result["plan_sha256"] == read(path_for(lane, packet))["plan_sha256"]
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
        "campaign": packet.name,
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


def run_lane(lane, packet):
    """Claim and run a lane in its own staging work directory."""
    plan = read(path_for(lane, packet))
    check_plan(plan, lane, packet)
    owner = owner_and_idle()
    terraform_preflight(packet)
    python = str(ROOT / "infra/validation/.venv/bin/python")
    common = [
        python,
        str(SUITE),
        "--plan",
        str(path_for(lane, packet)),
        "--artifacts",
        str(assets_for(lane, packet)),
        "--workload",
        f"r8-{lane}",
    ]
    if lane == "gpu":
        with tempfile.TemporaryDirectory(prefix="fixture-preflight-", dir=packet) as directory:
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
            str(packet / f"run-{lane}"),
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
    parser.add_argument("--campaign", default=CAMPAIGN)
    args = parser.parse_args()
    if not CAMPAIGN_NAME.fullmatch(args.campaign):
        parser.error("invalid R8 campaign name")
    packet = ROOT / "dist" / args.campaign
    if args.terraform_preflight:
        terraform_preflight(packet)
    elif args.report:
        print(json.dumps(campaign_report(packet), indent=2))
    elif args.check:
        for lane in R8_WORKLOADS:
            plan = read(path_for(lane, packet))
            check_plan(plan, lane, packet)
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
        freeze_campaign(owner_and_idle(), packet)
    else:
        if not args.approve_costs or not sys.stdin.isatty() or not temporary_aws_session():
            parser.error("live R8 requires --approve-costs, a terminal, and temporary AWS access")
        if not os.environ.get("SEMA_AUTH0_CLIENT_SECRET"):
            parser.error("live R8 requires the existing Auth0 test identity")
        lanes = R8_WORKLOADS if args.run == "both" else (args.run,)
        status = 0
        for lane in lanes:
            exit_code = run_lane(lane, packet)
            status = status or exit_code
            result_path = packet / f"run-{lane}" / "result.json"
            if not result_path.is_file():
                break
            result = read(result_path)
            harness.atomic(
                packet / "observation-result.json", json.dumps(campaign_report(packet), indent=2) + "\n"
            )
            if not result["teardown"]["verified_empty"] or result.get("safety_stop"):
                break
        print(json.dumps(campaign_report(packet), indent=2))
        raise SystemExit(status)


if __name__ == "__main__":
    main()
