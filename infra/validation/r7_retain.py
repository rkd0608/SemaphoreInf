"""Prepare and run one Nebius L40S R7 attempt with operator-controlled teardown."""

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
from contextlib import contextmanager
from datetime import UTC, datetime, timedelta
from pathlib import Path

from ec2_run import ROOT, Shell, plan_digest
from r7_authorization import LEDGER
from r8_launch import ASSETS as PREVIOUS_ASSETS
from r8_launch import (
    R6,
    R8_WORKLOADS,
    SUITE,
    harness,
    owner_and_idle,
    read,
    terraform_preflight,
)
from r8_launch import (
    R7 as PREVIOUS_R7,
)
from staging_boot import digest
from staging_freeze import freeze
from staging_pack import go_build, release_sources
from staging_w0 import temporary_aws_session, validate

PACKET = ROOT / "dist/r7-retained-20261125"
ASSETS = PACKET / "assets"
PLAN = PACKET / "plan.json"
WORK = PACKET / "run"
ENVELOPE = 20
RETENTION = {"mode": "operator-teardown", "workloads": list(R8_WORKLOADS["gpu"])}
RECEIPT = PREVIOUS_R7 / "bake/preflight.json"


def prepare_assets():
    """Refresh host tools while preserving every qualified worker and model byte."""
    base = PREVIOUS_ASSETS["gpu"]
    release = read(base / "release.json")
    qualified = read(RECEIPT)
    agent = release["files"]["agent"]
    if release["artifacts"][agent] != qualified["agent_sha256"]:
        raise ValueError("the base release does not match the qualified L40S worker")
    ASSETS.mkdir(mode=0o700, parents=True)
    try:
        binaries = {
            release["files"]["cli"]: "./cmd/sema-app",
            release["files"]["r7_probe"]: "./apps/fixtures/r7-client",
        }
        for name, expected in release["artifacts"].items():
            source = base / name
            if digest(source) != expected:
                raise ValueError(f"retained GPU artifact changed: {name}")
            if name not in binaries:
                target = ASSETS / name
                target.parent.mkdir(parents=True, exist_ok=True)
                os.link(source, target)
        sources = release_sources()
        fixture_source = "apps/fixtures/r7-client/main.go"
        sources[fixture_source] = digest(ROOT / fixture_source)
        for name, package in binaries.items():
            subprocess.run(
                go_build(ASSETS / name, package),
                cwd=ROOT,
                check=True,
                timeout=240,
                env={**os.environ, "GOOS": "", "GOARCH": "", "CGO_ENABLED": "0"},
            )
            release["artifacts"][name] = digest(ASSETS / name)
        release["source_provenance"] = sources
        release["qualified_agent"] = {
            "image_id": qualified["image_id"],
            "agent_sha256": qualified["agent_sha256"],
            "base_manifest_sha256": digest(base / "release.json"),
        }
        harness.atomic(ASSETS / "release.json", json.dumps(release, indent=2) + "\n")
    except BaseException:
        shutil.rmtree(ASSETS)
        raise


def check_plan(plan, *, harness_may_drift=False):
    """Validate one retained topology against the exact previously qualified image."""
    validate(plan, ASSETS, harness_may_drift=harness_may_drift)
    expected = read(RECEIPT)
    if (
        plan.get("r7_retention") != RETENTION
        or plan.get("max_wall_clock_s") != 4 * 3600
        or plan.get("budget", {}).get("envelope_usd") != ENVELOPE
        or plan.get("inputs", {}).get("r7_preflight") != expected
        or plan.get("qualified_agent", {}).get("agent_sha256") != expected["agent_sha256"]
    ):
        raise ValueError("the retained R7 scope or qualified image changed")


@contextmanager
def preflight_job(owner):
    """Register an in-progress read-only freeze or local preflight."""
    job = "r7-retained-preflight"
    with harness.locked(ROOT) as coordinator:
        state = read(ROOT / harness.STATE)
        if state["active_resources"] or coordinator["owner"] != owner:
            raise RuntimeError("R7 needs its registered writer and a settled checkout")
        state["active_resources"].append(
            {
                "id": job,
                "kind": "local",
                "owner": owner,
                "deadline": (datetime.now(UTC) + timedelta(minutes=15)).isoformat(),
                "cleanup": "Wait for the read-only freeze and local preflight commands to exit.",
            }
        )
        state["safe_to_handoff"] = False
        harness.atomic(ROOT / harness.STATE, json.dumps(state, indent=2) + "\n")
    try:
        yield
    finally:
        harness.settle_local(ROOT, owner, job)


def freeze_plan():
    """Freeze live account, subnet, image, source and single-attempt pins."""
    if PLAN.exists() or WORK.exists():
        raise ValueError("this R7 packet already exists")
    receipt = read(RECEIPT)
    bake = read(RECEIPT.with_name("result.json"))
    if (
        bake.get("status") != "pass"
        or bake.get("preflight") != receipt
        or bake.get("cleanup", {}).get("retained_image") != receipt["image_id"]
    ):
        raise ValueError("the qualified L40S image is missing its matching bake receipt")
    config = read(R6 / "freeze-config-r6e.json")
    nebius = {**read(PREVIOUS_R7 / "nebius-r7-template.json"), "image_id": receipt["image_id"]}
    with urllib.request.urlopen("https://api.ipify.org", timeout=15) as response:
        address = ipaddress.IPv4Address(response.read(64).decode().strip())
    plan = freeze(
        config,
        ASSETS,
        subject=os.environ["SEMA_LOCAL_AUTH0_SUBJECT"],
        operator_cidr=f"{address}/32",
        cloud=Shell(),
        suite=True,
        nebius=nebius,
        nebius_gpu=True,
        r7_preflight=receipt,
        worker_count=1,
        worker_hourly_cost_micros=nebius["price_micros"],
        standard_vcpus=32,
        gateway_count=2,
        service_type="m5.xlarge",
        relay_type="t2.small",
        builder_type="t2.small",
        worker_type="t2.small",
    )
    plan["r7_retention"] = RETENTION
    for source in (Path(__file__).resolve(), ROOT / "tools/run-r7-retained.sh"):
        plan["sources"][str(source.relative_to(ROOT))] = digest(source)
    plan["plan_sha256"] = plan_digest(plan)
    check_plan(plan)
    with PLAN.open("x") as stream:
        json.dump(plan, stream, indent=2)
    print(f"Frozen {plan['inputs']['run_id']} {plan['plan_sha256']}", flush=True)


def approve(plan, owner):
    """Record this exact operator-approved attempt in the existing reservation ledger."""
    with LEDGER.open("r+") as file:
        fcntl.flock(file, fcntl.LOCK_EX)
        ledger = json.load(file)
        approvals = ledger.setdefault("r7_authorizations", {})
        prior = round(sum(row["reserved_usd"] for row in ledger["entries"]), 6)
        if prior != plan["budget"]["prior_reserved_usd"] or plan["plan_sha256"] in approvals:
            raise RuntimeError("the R7 reservation basis has changed or the packet was approved")
        approvals[plan["plan_sha256"]] = {
            "source_chat": owner,
            "user_instruction": "Operator approved this retained R7 attempt with --approve-costs",
            "scope": "One R7 L40S test attempt. Staging retained for operator-directed teardown.",
            "maximum_attempts": 1,
            "envelope_usd": ENVELOPE,
        }
        ledger["approved_compute_allowance_usd"] = max(
            ledger["approved_compute_allowance_usd"], round(prior + ENVELOPE, 6)
        )
        file.seek(0)
        json.dump(ledger, file, indent=2)
        file.write("\n")
        file.truncate()
        file.flush()
        os.fsync(file.fileno())


def main():
    """Keep local preparation, read-only freeze, and paid launch distinct."""
    parser = argparse.ArgumentParser(description=__doc__)
    mode = parser.add_mutually_exclusive_group(required=True)
    mode.add_argument("--prepare-assets", action="store_true")
    mode.add_argument("--freeze", action="store_true")
    mode.add_argument("--check", action="store_true")
    mode.add_argument("--run", action="store_true")
    mode.add_argument("--teardown", action="store_true")
    parser.add_argument("--approve-costs", action="store_true")
    resume = parser.add_mutually_exclusive_group()
    resume.add_argument("--resume-provisioning", action="store_true")
    resume.add_argument("--resume-uploads", action="store_true")
    args = parser.parse_args()
    continuing = args.resume_provisioning or args.resume_uploads
    if continuing and (not args.run or args.approve_costs):
        parser.error("continuation uses --run and the existing claim")
    if args.prepare_assets:
        prepare_assets()
        return
    if args.freeze:
        owner = owner_and_idle()
        if not temporary_aws_session():
            parser.error("the read-only freeze requires the staging AWS credential bridge")
        with preflight_job(owner):
            freeze_plan()
        return
    plan = read(PLAN)
    if not args.teardown:
        check_plan(plan, harness_may_drift=continuing)
    if args.check:
        print(
            json.dumps(
                {"run_id": plan["inputs"]["run_id"], "scope": RETENTION, "budget": plan["budget"]}
            )
        )
        return
    if not sys.stdin.isatty() or not temporary_aws_session():
        parser.error("live R7 requires a terminal and temporary AWS access")
    command = [
        str(ROOT / "infra/validation/.venv/bin/python"),
        str(SUITE),
        "--plan",
        str(PLAN),
        "--artifacts",
        str(ASSETS),
        "--workload",
        "r7",
    ]
    if args.teardown or continuing:
        owner = json.loads(
            subprocess.check_output(
                [sys.executable, str(ROOT / "tools/agent_harness.py"), "status"]
            )
        )["owner"]
        action = "--teardown-only"
        if args.resume_provisioning:
            action = "--resume-provisioning"
        if args.resume_uploads:
            action = "--resume-uploads"
        raise SystemExit(
            subprocess.call(
                [
                    *command,
                    "--work",
                    str(WORK),
                    "--run",
                    "--owner",
                    owner,
                    "--attach",
                    action,
                ]
            )
        )
    if not args.approve_costs or WORK.exists():
        parser.error("launch requires explicit cost approval and an unused work directory")
    owner = owner_and_idle()
    with preflight_job(owner):
        terraform_preflight(PACKET)
        with tempfile.TemporaryDirectory(prefix="fixture-preflight-", dir=PACKET) as directory:
            subprocess.run(
                [*command, "--work", str(Path(directory) / "proofs"), "--image-preflight"],
                check=True,
                timeout=600,
            )
    approve(plan, owner)
    raise SystemExit(subprocess.call([*command, "--work", str(WORK), "--run", "--owner", owner]))


if __name__ == "__main__":
    main()
