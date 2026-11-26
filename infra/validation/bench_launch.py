"""Freeze and launch the single-attempt plan-23 Phase 1 benchmark lane.

Phase 1 (plan 23 step 1) measures the direct-vs-proxied echo overhead against the
qualified L40S worker, plus cold start and recycle, all against a raw same-GPU
container. The collector (infra/localstack/benchmark.py) is landed; this launcher
turns it into a frozen, single-attempt campaign wired to the config-driven topology.
"""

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
from bench_observation import (  # noqa: E402
    BENCH_WORKLOADS,
    CAMPAIGN,
    CAMPAIGN_NAME,
    MAX_WALL_CLOCK_S,
    MINIMUM_SAMPLES,
    validate_lane,
)

from tools import agent_harness as harness  # noqa: E402

R6 = ROOT / "dist/r6-session.XEf6El"
PACKET = ROOT / "dist" / CAMPAIGN
ASSETS = (
    ROOT / "dist/bench-h100-assets-20261126"
)  # H100 asset pack (R8 GPU pack + the H100 profile)
SUITE = ROOT / "infra/localstack/staging_suite.py"
CACHE = ROOT / "dist/r7-session-20261124-h100-fast/terraform-plugin-cache"
STANDARD_VCPUS = {"gpu": 32, "cpu": 16}
# Plan-23 switch (user 2026-11-26): L40S on-demand stock in eu-north1 is exhausted
# (0/8 across all variants; two schedule timeouts), so Phase 1 runs on H100 - same
# GPU for both arms preserves the fairness rule.
GPU_TYPE = "H100"
BAKE = ROOT / "dist/bench-h100-bake-20261126/work-b"
NEBIUS_TEMPLATE = ROOT / "dist/r7-session-20261124-h100-fast/nebius-r7-template.json"


def read(path):
    """Read a run packet or receipt."""
    return json.loads(path.read_text())


def path_for(packet):
    """Find the frozen bench plan."""
    return packet / "plan-bench.json"


def assets_for(packet):
    """Keep the original receipt linked to its original artifact directory."""
    return ASSETS if packet == PACKET else packet / "assets"


def check_plan(plan, packet):
    """Validate the bench campaign identity, n>=100, and the source/asset pins."""
    validate_lane(plan)
    if plan["bench"]["campaign"] != packet.name:
        raise ValueError("bench plan belongs to another campaign")
    validate(plan, assets_for(packet))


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


def bench_blockers(state, owner):
    """Unresolved jobs, EXCLUDING this workflow's own kept-alive raw container.

    The raw container is the benchmark's live prerequisite (its endpoint is an input to
    the freeze and both arms dial it during the run), owned by the same writer, with a
    registered cleanup; it must not block the workflow that depends on it.
    """
    return [
        row
        for row in blocking_resources(state)
        if not (row.get("kind") == "benchmark-raw-container" and row.get("owner") == owner)
    ]


def owner_and_idle():
    """Require the current writer and no unresolved job besides the raw container."""
    with harness.locked(ROOT) as coordinator:
        owner = coordinator["owner"]
        if not owner or bench_blockers(read(ROOT / harness.STATE), owner):
            raise RuntimeError("bench requires the current writer and a settled checkout")
        return owner


def freeze_campaign(owner, packet, raw_endpoint):
    """Resolve the single bench lane read-only and pin its ordered reservation basis."""
    if not temporary_aws_session():
        raise RuntimeError("load the staging credential bridge before freeze")
    if path_for(packet).exists():
        raise RuntimeError("a frozen bench packet already exists")
    if not raw_endpoint.startswith(("wss://", "ws://")):
        raise ValueError("bench freeze needs the raw container's wss:// endpoint")
    packet.mkdir(parents=True, exist_ok=True)
    job = "bench-read-only-freeze"
    with harness.locked(ROOT) as coordinator:
        state = read(ROOT / harness.STATE)
        if coordinator["owner"] != owner or bench_blockers(state, owner):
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
        # The H100 bake receipt (this campaign's own bake; single-attempt discipline).
        gpu_bake = BAKE
        receipt = read(gpu_bake / "preflight.json")
        result = read(gpu_bake / "result.json")
        if (
            result.get("status") != "pass"
            or result.get("preflight") != receipt
            or result.get("cleanup", {}).get("verified_empty") is not True
            or result.get("cleanup", {}).get("retained_image") != receipt["image_id"]
            or receipt.get("gpu_type", GPU_TYPE) != GPU_TYPE
        ):
            raise RuntimeError(f"the {GPU_TYPE} bake receipt does not match the retained image")
        nebius = read(NEBIUS_TEMPLATE)
        nebius["image_id"] = receipt["image_id"]
        plan = freeze(
            config,
            assets_for(packet),
            subject=os.environ["SEMA_LOCAL_AUTH0_SUBJECT"],
            operator_cidr=cidr,
            cloud=Shell(),
            suite=True,
            nebius=nebius,
            r7_preflight=receipt,
            worker_hourly_cost_micros=nebius["price_micros"],
            standard_vcpus=standard_vcpus["gpu"],
            gateway_count=gateway_count,
            service_type=instance_types.get("service_gpu", "m5.xlarge"),
            relay_type=instance_types.get("relay", "t3.small"),
            builder_type=instance_types.get("builder", "t3.small"),
            worker_type=instance_types.get("worker", "t3.small"),
            worker_count=1,
            nebius_gpu=True,
        )
        plan["inputs"]["terraform"]["nebius_worker_ingress"] = True
        plan.update(
            bench={
                "campaign": packet.name,
                "lane": "bench-echo",
                "workloads": list(BENCH_WORKLOADS),
                "minimum_samples": MINIMUM_SAMPLES,
            },
            maximum_attempts=1,
            no_retries=True,
            budget=budget(0),
        )
        plan["inputs"]["benchmark"] = {"raw_endpoint": raw_endpoint}
        plan["max_wall_clock_s"] = MAX_WALL_CLOCK_S
        for source in (
            Path(__file__).resolve(),
            gpu_bake / "preflight.json",
            gpu_bake / "result.json",
        ):
            plan["sources"][str(source.relative_to(ROOT))] = digest(source)
        plan["plan_sha256"] = plan_digest(plan)
        check_plan(plan, packet)
        with path_for(packet).open("x") as output:
            json.dump(plan, output, indent=2)
        print(f"Frozen bench: {plan['plan_sha256']}", flush=True)
    finally:
        with harness.locked(ROOT):
            state = read(ROOT / harness.STATE)
            state["active_resources"] = [r for r in state["active_resources"] if r["id"] != job]
            state["safe_to_handoff"] = not state["active_resources"]
            harness.atomic(ROOT / harness.STATE, json.dumps(state, indent=2) + "\n")


def approve(plan, owner):
    """Record one explicit operator approval for this frozen bench lane."""
    with LEDGER.open("r+") as file:
        fcntl.flock(file, fcntl.LOCK_EX)
        ledger = json.load(file)
        approvals = ledger.setdefault("r7_authorizations", {})
        campaign = plan["bench"]["campaign"]
        if any(a.get("campaign") == campaign and a.get("claimed_by") for a in approvals.values()):
            raise RuntimeError("this bench campaign has already consumed its attempt")
        prior = round(sum(row["reserved_usd"] for row in ledger["entries"]), 6)
        if prior != plan["budget"]["prior_reserved_usd"]:
            raise RuntimeError("bench reservation basis changed; review the frozen lane")
        approvals[plan["plan_sha256"]] = {
            "campaign": campaign,
            "lane": "bench-echo",
            "source_chat": owner,
            "user_instruction": "Operator explicitly launched this bench lane with --approve-costs",
            "scope": "One four-hour bench Phase 1 lane including teardown",
            "maximum_attempts": 1,
            "no_retries": True,
            "envelope_usd": 0,
        }
        file.seek(0)
        json.dump(ledger, file, indent=2)
        file.write("\n")
        file.truncate()
        file.flush()
        os.fsync(file.fileno())


def campaign_report(packet):
    """The latest attempt's receipt for the CURRENT frozen plan, or not-run."""
    plan_sha = read(path_for(packet))["plan_sha256"]
    for directory in sorted(packet.glob("run-bench*"), reverse=True):
        result_path = directory / "result.json"
        if not result_path.is_file():
            continue
        result = read(result_path)
        if result.get("plan_sha256") != plan_sha:
            continue  # an older, consumed plan's result
        benchmark_path = directory / "benchmark.json"
        return {
            "campaign": packet.name,
            "run_id": result["run_id"],
            "plan_sha256": result["plan_sha256"],
            "claim": (result.get("observation") or {}).get("audit", {}).get("claim"),
            "status": result["status"],
            "path": str(result_path.relative_to(ROOT)),
            "teardown_verified": result["teardown"]["verified_empty"],
            "workloads": {name: row["status"] for name, row in result.get("workloads", {}).items()},
            "benchmark": str(benchmark_path.relative_to(ROOT))
            if benchmark_path.is_file()
            else None,
        }
    return {"campaign": packet.name, "status": "not run"}


def run_lane(packet):
    """Claim and run the bench lane in its own staging work directory."""
    plan = read(path_for(packet))
    check_plan(plan, packet)
    owner = owner_and_idle()
    terraform_preflight(packet)
    python = str(ROOT / "infra/validation/.venv/bin/python")
    # Each attempt gets a fresh work directory: the suite refuses an existing one.
    index = 1
    while (packet / f"run-bench-{index}").exists():
        index += 1
    work = packet / f"run-bench-{index}"
    common = [
        python,
        str(SUITE),
        "--plan",
        str(path_for(packet)),
        "--artifacts",
        str(assets_for(packet)),
        "--workload",
        "bench-echo",
    ]
    # Pre-ledger image preflight: a stale retained image or an unregistered workload
    # fails here (check=True) before approve() consumes the lane's only attempt.
    with tempfile.TemporaryDirectory(prefix="fixture-preflight-", dir=packet) as directory:
        subprocess.run(
            [*common, "--work", str(Path(directory) / "proofs"), "--image-preflight"],
            check=True,
            timeout=600,
        )
    approve(plan, owner)
    return subprocess.call([*common, "--work", str(work), "--owner", owner, "--run"])


def main():
    """Prepare without provisioning or launch exactly one approved bench lane."""
    parser = argparse.ArgumentParser(description=__doc__)
    mode = parser.add_mutually_exclusive_group(required=True)
    mode.add_argument("--freeze", action="store_true")
    mode.add_argument("--check", action="store_true")
    mode.add_argument("--report", action="store_true")
    mode.add_argument("--terraform-preflight", action="store_true")
    mode.add_argument("--run", action="store_true")
    parser.add_argument("--approve-costs", action="store_true")
    parser.add_argument("--campaign", default=CAMPAIGN)
    parser.add_argument(
        "--raw-endpoint",
        help="the raw same-GPU container's wss:// endpoint for the direct arm",
    )
    args = parser.parse_args()
    if not CAMPAIGN_NAME.fullmatch(args.campaign):
        parser.error("invalid bench campaign name")
    packet = ROOT / "dist" / args.campaign
    if args.terraform_preflight:
        terraform_preflight(packet)
    elif args.report:
        print(json.dumps(campaign_report(packet), indent=2))
    elif args.check:
        plan = read(path_for(packet))
        check_plan(plan, packet)
        print(
            json.dumps(
                {
                    "campaign": packet.name,
                    "plan_sha256": plan["plan_sha256"],
                    "workloads": list(BENCH_WORKLOADS),
                    "budget": plan["budget"],
                }
            )
        )
    elif args.freeze:
        if not args.raw_endpoint:
            parser.error("--freeze requires --raw-endpoint (the raw container's wss:// URL)")
        freeze_campaign(owner_and_idle(), packet, args.raw_endpoint)
    else:
        if not args.approve_costs or not sys.stdin.isatty() or not temporary_aws_session():
            parser.error(
                "live bench requires --approve-costs, a terminal, and temporary AWS access"
            )
        if not os.environ.get("SEMA_AUTH0_CLIENT_SECRET"):
            parser.error("live bench requires the existing Auth0 test identity")
        exit_code = run_lane(packet)
        harness.atomic(
            packet / "bench-result.json", json.dumps(campaign_report(packet), indent=2) + "\n"
        )
        raise SystemExit(exit_code)


if __name__ == "__main__":
    main()
