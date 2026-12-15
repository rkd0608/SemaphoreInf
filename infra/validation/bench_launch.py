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
    BENCH_LANES,
    CAMPAIGN,
    CAMPAIGN_NAME,
    MAX_WALL_CLOCK_S,
    MINIMUM_SAMPLES,
    RAW_SCHEMES,
    validate_lane,
)

from tools import agent_harness as harness  # noqa: E402

R6 = ROOT / "dist/r6-session.XEf6El"
PACKET = ROOT / "dist" / CAMPAIGN
# L40S asset pack: the R8 GPU (L40S) release with AWS's global RDS CA bundle for eu-north-1.
ASSETS = ROOT / "dist/bench-l40s-assets-20261127"
SUITE = ROOT / "infra/localstack/staging_suite.py"
CACHE = ROOT / "dist/r7-session-20261124-h100-fast/terraform-plugin-cache"
STANDARD_VCPUS = {"gpu": 32, "cpu": 16}
# The benchmark GPU; both arms use it (fairness rule). User 2026-11-27: back to L40S (on-demand
# stock recovered to 4/8 in eu-north1); the H100 switch of 2026-11-26 is retired.
GPU_TYPE = "L40S"
# R8's L40S bake: the current agent (0ee1415c...), verified cleanup, image retained.
BAKE = ROOT / "dist/r8-observation-20261125/gpu-bake"
NEBIUS_TEMPLATE = ROOT / "dist/r7-session-20261124-l40s-quota-retry/nebius-r7-template.json"
# The AWS freeze config (region, hostnames, topology); a campaign may carry its own copy, for
# example with a non-burstable topology.database_class (plan 25 D6).
FREEZE_CONFIG = R6 / "freeze-config-r6e.json"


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
        # Other registered jobs no longer block (user 2026-11-27); only the writer launches.
        if not owner:
            raise RuntimeError("bench requires the current writer")
        return owner


def check_raw_endpoint(lane, raw_endpoint):
    """The raw container must serve the lane's transport: wss echo or https vLLM."""
    if lane not in BENCH_LANES or not raw_endpoint.startswith(RAW_SCHEMES[lane]):
        raise ValueError(
            f"the {lane} lane needs a {'/'.join(RAW_SCHEMES.get(lane, ()))} raw container endpoint"
        )


def lane_workloads(plan):
    """The frozen plan's ordered workloads, as the suite's comma list takes them."""
    return ",".join(plan["bench"]["workloads"])


def freeze_campaign(
    owner,
    packet,
    raw_endpoint,
    *,
    lane="phase1",
    bake=BAKE,
    template=NEBIUS_TEMPLATE,
    freeze_config=FREEZE_CONFIG,
):
    """Resolve one bench lane read-only and pin its ordered reservation basis.

    Phase 2 passes the pre-pull bake (vLLM/Speaches runtimes baked in) and a worker template
    whose disk holds that image (check_worker_disk).
    """
    if not temporary_aws_session():
        raise RuntimeError("load the staging credential bridge before freeze")
    if path_for(packet).exists():
        raise RuntimeError("a frozen bench packet already exists")
    check_raw_endpoint(lane, raw_endpoint)
    packet.mkdir(parents=True, exist_ok=True)
    job = "bench-read-only-freeze"
    with harness.locked(ROOT) as coordinator:
        state = read(ROOT / harness.STATE)
        if coordinator["owner"] != owner:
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
        config = read(freeze_config)
        topology = config.get("topology") or {}
        instance_types = topology.get("instance_types") or {}
        standard_vcpus = {**STANDARD_VCPUS, **(topology.get("standard_vcpus") or {})}
        gateway_count = topology.get("gateway_count") or 2
        # The GPU_TYPE bake receipt; it must carry the release's agent (staging_w0.validate).
        gpu_bake = bake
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
        nebius = read(template)
        check_worker_disk(nebius, result)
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
                "lane": lane,
                "workloads": list(BENCH_LANES[lane]),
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
            template,
            freeze_config,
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


def check_worker_disk(nebius, bake_result):
    """Refuse offline a worker template whose disk is smaller than the baked image needs.

    A bake that pre-pulls the model runtimes uses a 120 GiB disk (nebius_gpu_bake.py); a
    60 GiB template would only fail at the live preflight read.
    """
    minimum = bake_result.get("image_min_disk_size_bytes")
    if not isinstance(minimum, int) or minimum <= 0:
        raise RuntimeError("the bake receipt does not record its image minimum disk size")
    if nebius["disk_gib"] * 1024**3 < minimum:
        raise RuntimeError(
            f"the worker template disk ({nebius['disk_gib']} GiB) is below the baked image "
            f"minimum ({minimum} bytes)"
        )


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
            "lane": plan["bench"]["lane"],
            "source_chat": owner,
            "user_instruction": "Operator explicitly launched this bench lane with --approve-costs",
            "scope": (
                f"One bench {plan['bench']['lane']} lane ({', '.join(plan['bench']['workloads'])}) "
                "and its kept stack"
            ),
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


def newest(paths):
    """The most recently written of paths, or None."""
    paths = [p for p in paths if p.is_file()]
    return max(paths, key=lambda p: p.stat().st_mtime) if paths else None


def campaign_report(packet):
    """The latest receipt (first run or a kept-stack rerun) for the CURRENT frozen plan."""
    frozen = read(path_for(packet))
    plan_sha = frozen["plan_sha256"]
    runs = [d for d in packet.glob("run-bench-*") if run_index(d) >= 0]
    for directory in sorted(runs, key=run_index, reverse=True):
        result_path = newest([directory / "result.json", *directory.glob("result-resumed-*.json")])
        if result_path is None:
            continue
        result = read(result_path)
        if result.get("plan_sha256") != plan_sha:
            continue  # an older, consumed plan's result
        # Each collector writes into its workload's own directory (<name>, or a rerun's
        # <name>-resume-<id>); the newest per workload is the current one.
        benchmarks = {
            name: newest(
                [
                    *directory.glob(f"{name}/benchmark.json"),
                    *directory.glob(f"{name}-resume-*/benchmark.json"),
                ]
            )
            for name in frozen["bench"]["workloads"]
        }
        benchmark_path = benchmarks.get("bench-echo") or benchmarks.get("bench-llm")
        teardown = result.get("teardown") or {}
        return {
            "campaign": packet.name,
            "run_id": result["run_id"],
            "plan_sha256": result["plan_sha256"],
            "claim": (result.get("observation") or {}).get("audit", {}).get("claim"),
            "status": result["status"],
            "path": str(result_path.relative_to(ROOT)),
            "teardown_verified": teardown.get("verified_cleanup", teardown.get("verified_empty")),
            "kept_live": bool(teardown.get("kept") or teardown.get("retained")),
            "workloads": {name: row["status"] for name, row in result.get("workloads", {}).items()},
            "benchmark": str(benchmark_path.relative_to(ROOT)) if benchmark_path else None,
            "benchmarks": {
                name: str(path.relative_to(ROOT)) if path else None
                for name, path in benchmarks.items()
            },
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
        lane_workloads(plan),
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
    # Kept live at any outcome (user 2026-11-27): fix, then --rerun on the same stack;
    # tear down only with --teardown when the operator says so.
    return subprocess.call([*common, "--work", str(work), "--owner", owner, "--run", "--keep"])


def run_index(work):
    """The attempt number of a run-bench-N directory, or -1 for anything else."""
    suffix = work.name.rsplit("-", 1)[-1]
    return int(suffix) if suffix.isdigit() else -1


def kept_work(packet):
    """The newest run directory of the frozen plan's run, which must still be registered.

    Keyed on the plan's run_id, so a suite that died before writing result.json is still found.
    """
    plan = read(path_for(packet))
    run_id = plan["inputs"]["run_id"]
    state = read(ROOT / harness.STATE)
    if not any(row.get("run_id") == run_id for row in state.get("active_resources", [])):
        raise RuntimeError(f"no kept bench stack is registered for {run_id}; launch with --run")
    runs = [w for w in packet.glob("run-bench-*") if run_index(w) >= 0]
    for work in sorted(runs, key=run_index, reverse=True):
        result = work / "result.json"
        if not result.exists() or read(result).get("run_id") == run_id:
            return work, plan
    raise RuntimeError(f"no run directory holds the kept stack {run_id}")


def attach_lane(packet, *, teardown):
    """Rerun the bench workloads on the kept stack, or (only on the operator's word) tear down."""
    work, plan = kept_work(packet)
    owner = owner_and_idle_except(plan["inputs"]["run_id"])
    command = [
        str(ROOT / "infra/validation/.venv/bin/python"),
        str(SUITE),
        "--plan",
        str(path_for(packet)),
        "--artifacts",
        str(assets_for(packet)),
        "--workload",
        lane_workloads(plan),
        "--work",
        str(work),
        "--owner",
        owner,
        "--run",
        "--attach",
    ]
    command.append("--teardown-only" if teardown else "--keep")
    result = work / "result.json"
    if result.exists() and plan["plan_sha256"] != read(result)["plan_sha256"]:
        raise RuntimeError("the frozen plan is not the one the kept stack was launched from")
    return subprocess.call(command)


# Phase 2 client: adds http_stream stream_timing and the direct_stream_url paired pass.
LOAD_CLIENT = ROOT / "dist/bench-load-client-20261127-p2"


def client_up(packet, raw_work, load_client=None):
    """Add the in-region load client to the kept stack and point it at the live raw container.

    The raw container may have been replaced since the freeze (e.g. to serve wss), so the
    client records the LIVE endpoint and its certificate; the direct arm dials those.
    """
    import bench_client

    work, plan = kept_work(packet)
    owner_and_idle_except(plan["inputs"]["run_id"])
    raw = read(raw_work / "result.json")
    if raw.get("status") != "pass" or not raw.get("kept_alive"):
        raise RuntimeError(f"no live kept raw container in {raw_work}")
    # The lane fixes the raw container's transport: wss echo (phase 1) or https vLLM (phase 2).
    check_raw_endpoint(plan["bench"]["lane"], str(raw.get("endpoint", "")))
    if not raw.get("ca_file"):
        raise RuntimeError("the raw container must serve TLS with its certificate (re-provision)")
    os.environ.setdefault("TF_PLUGIN_CACHE_DIR", str(CACHE))
    # The measurement tool, not platform code: built from current sources (it carries the
    # remote wss direct comparison), checked against its provenance record before staging.
    load_client = load_client or LOAD_CLIENT
    record = read(load_client / "load-client.json")
    binary = load_client / record["binary"]
    if digest(binary) != record["sha256"]:
        raise RuntimeError(f"the load client binary does not match {load_client}/load-client.json")
    client = bench_client.up(
        work,
        binary,
        raw["resources"]["group"],
        raw_endpoint=raw["endpoint"],
        raw_ca=(raw_work / raw["ca_file"]).read_text(),
    )
    print(json.dumps({"bench_client": client["instance_id"], "work": str(work.relative_to(ROOT))}))
    return 0


def owner_and_idle_except(run_id):
    """The current writer; the only other registered jobs are this kept stack and raw container."""
    with harness.locked(ROOT) as coordinator:
        owner = coordinator["owner"]
        # Other registered jobs no longer block (user 2026-11-27); only the writer acts.
        if not owner:
            raise RuntimeError("bench requires the current writer")
        return owner


def main():
    """Prepare without provisioning or launch exactly one approved bench lane."""
    parser = argparse.ArgumentParser(description=__doc__)
    mode = parser.add_mutually_exclusive_group(required=True)
    mode.add_argument("--freeze", action="store_true")
    mode.add_argument("--check", action="store_true")
    mode.add_argument("--report", action="store_true")
    mode.add_argument("--terraform-preflight", action="store_true")
    mode.add_argument("--run", action="store_true")
    mode.add_argument(
        "--rerun", action="store_true", help="rerun the bench workloads on the kept stack"
    )
    mode.add_argument(
        "--client-up", action="store_true", help="add the in-region load client to the kept stack"
    )
    parser.add_argument(
        "--raw-work",
        type=Path,
        help="the live raw container's work directory (for --client-up)",
    )
    parser.add_argument(
        "--load-client",
        type=Path,
        help=f"the load client packet for --client-up (default {LOAD_CLIENT.relative_to(ROOT)})",
    )
    mode.add_argument(
        "--teardown", action="store_true", help="tear down the kept stack (operator's word only)"
    )
    parser.add_argument("--approve-costs", action="store_true")
    parser.add_argument("--campaign", default=CAMPAIGN)
    parser.add_argument(
        "--raw-endpoint",
        help="the raw same-GPU container's endpoint for the direct arm (wss echo / https vLLM)",
    )
    parser.add_argument("--lane", choices=sorted(BENCH_LANES), default="phase1")
    parser.add_argument("--bake", type=Path, default=BAKE, help="the GPU bake work directory")
    parser.add_argument(
        "--nebius-template", type=Path, default=NEBIUS_TEMPLATE, help="the worker template"
    )
    parser.add_argument(
        "--freeze-config", type=Path, default=FREEZE_CONFIG, help="the AWS freeze config"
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
                    "workloads": plan["bench"]["workloads"],
                    "budget": plan["budget"],
                }
            )
        )
    elif args.freeze:
        if not args.raw_endpoint:
            parser.error("--freeze requires --raw-endpoint (the raw container's URL)")
        freeze_campaign(
            owner_and_idle(),
            packet,
            args.raw_endpoint,
            lane=args.lane,
            bake=args.bake.resolve(),
            template=args.nebius_template.resolve(),
            freeze_config=args.freeze_config.resolve(),
        )
    elif args.client_up:
        if not args.approve_costs or not temporary_aws_session():
            parser.error("--client-up creates a billing host: pass --approve-costs with AWS access")
        if not args.raw_work:
            parser.error("--client-up needs --raw-work (the live raw container's work directory)")
        raise SystemExit(
            client_up(
                packet,
                args.raw_work.resolve(),
                args.load_client.resolve() if args.load_client else None,
            )
        )
    elif args.rerun or args.teardown:
        if not sys.stdin.isatty() or not temporary_aws_session():
            parser.error("attaching to the kept stack requires a terminal and temporary AWS access")
        if args.rerun and not args.approve_costs:
            parser.error("--rerun keeps a billing stack running: pass --approve-costs")
        exit_code = attach_lane(packet, teardown=args.teardown)
        harness.atomic(
            packet / "bench-result.json", json.dumps(campaign_report(packet), indent=2) + "\n"
        )
        raise SystemExit(exit_code)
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
