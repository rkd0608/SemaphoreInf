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
import os
import re
import signal
import subprocess
import sys
import time
from datetime import UTC, datetime, timedelta
from pathlib import Path

HERE = Path(__file__).resolve().parent
ROOT = HERE.parents[1]
sys.path.insert(0, str(HERE))
sys.path.insert(0, str(ROOT / "infra/validation"))

from concurrency import R4  # noqa: E402
from ec2_run import Shell, plan_digest, register  # noqa: E402
from gpu_workers import M0_GPU, R7, r7_requirement  # noqa: E402
from multicloud import FLEET_REQUIREMENTS, R6  # noqa: E402
from mvp_data import R3  # noqa: E402
from pilot_evidence import append_evidence, read_pilot  # noqa: E402
from plan28_campaign import DRAFT as PLAN28_DRAFT  # noqa: E402
from plan28_campaign import compile_draft  # noqa: E402
from plan28_dispatch import dispatch_report, setup_load_client, validate_dispatch  # noqa: E402
from plan28_staging import validate_staging_pin  # noqa: E402
from r7_authorization import claim as claim_r7  # noqa: E402
from r8_observation import R8_WORKLOADS, summarize_lane, validate_lane  # noqa: E402
from resilience import (  # noqa: E402
    OfflineTooLong,
    answer_within,
    backoff,
    connectivity_error,
    credentials_expired,
    wait_until_online,
)
from resilience_faults import R5  # noqa: E402
from retained_inventory import collect_inventory  # noqa: E402
from staging_boot import digest  # noqa: E402
from staging_database import read_attached  # noqa: E402
from staging_pack import HTTP_STREAM_SOURCE, write_http_stream_fixture  # noqa: E402
from staging_target import StagingTarget  # noqa: E402
from staging_w0 import (  # noqa: E402
    RUNNER_CODE,
    StagingRun,
    shielded_from_interrupts,
    temporary_aws_session,
    validate,
)
from workloads import (  # noqa: E402
    FAULTS,
    SUITE,
    WORKLOADS,
    aws_hint,
    collect_launch_inputs,
    run_suite,
)


def _load_harness():
    """Load tools/agent_harness.py by file path.

    A `tools` package elsewhere on the operator's path (seen 2026-11-27) must never stand in
    for this repository's harness.
    """
    import importlib.util

    spec = importlib.util.spec_from_file_location(
        "semaphore_agent_harness", ROOT / "tools/agent_harness.py"
    )
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


harness = _load_harness()
PILOT_WINDOW_S = 20 * 60
FULL_PILOT_WINDOW_S = 150 * 60


# tools/with-test-identity.sh fills this from the macOS Keychain, as for staging_w0.py.
AUTH0_SECRET = "SEMA_AUTH0_CLIENT_SECRET"


def auth0_secret(prompt=getpass.getpass) -> str:
    """Read the Auth0 client secret once from the environment, else ask with a masked prompt.

    The variable is removed after reading so no child process inherits it.
    """
    return os.environ.pop(AUTH0_SECRET, "") or prompt("Auth0 client secret: ")


# Every workload staging allows, steady first as the baseline. Faults staging cannot inject
# (storage, registry and edge outages; simulated workers) are skipped if named.
STAGING = ["steady-reuse", *SUITE, "console", "team", *FAULTS, "turn-outage"]
# Plan 31 M0 on one kept, non-burstable-RDS stack with one H100: the original pilot matrix
# plus every M0 measurement, nothing shortened. One suite invocation is bounded (an M0 packet:
# four hours, staging_w0.h100_wall_clock_s), so M0 is a sequence of rows run in this order: the
# first with --run --keep creates the stack, each later one with --attach --keep reuses it and
# gets a fresh window. Splitting changes only which invocation runs a workload, never what it
# runs or for how long. "m0" lists them all for offline validation.
PILOT_HALF = STAGING.index("console")
M0_ROWS = {
    # The original pilot matrix in two halves: the first invocation also creates the stack
    # (about 26 minutes on 2026-12-02), and the matrix itself took about 81.
    "m0-pilot-a": STAGING[:PILOT_HALF],
    "m0-pilot-b": STAGING[PILOT_HALF:],
    # R4 concurrency (CM-01..09) and Plan 25 L2 (P1, P4-P8 under ramp, burst, failover, kill).
    "m0-admission": [*R4, "p25-l2"],
    # R5 workloads the pilot matrix does not already hold, without the platform soak.
    "m0-resilience": [n for n in R5 if n not in STAGING and n != "pl-12-soak"],
    # The platform soak at its full two hours.
    "m0-platform-soak": ["pl-12-soak"],
    # The model soak: one hour at concurrency 1, then one hour at the declared concurrency.
    "m0-soak-1": ["bench-llm-soak"],
    "m0-soak-declared": ["m0-llm-soak-declared"],
    # Concurrency curves (1/2/4/8) and GPU cold starts by step.
    "m0-gpu": ["m0-curve-echo", "m0-curve-llm", "m0-gpu-cold-start"],
    # Voice: only once the Haru image is digest-pinned and smoke-tested (haru-voice README).
    "m0-voice": ["m0-curve-haru"],
}

# Named run-matrix rows (docs/plan/22-real-environment-run-matrix.md).
ROWS = {
    "pre-m0-copy-reuse": ["delivery-copy-reuse"],
    "pre-m0-remote-builds": ["remote-build"],
    "pre-m0-remote-build-gpu": ["remote-build-gpu"],
    "release-canary": ["release-canary-first", "release-canary-next"],
    "r2": ["tenants", "team", *FAULTS[:3], "console"],
    "r3": R3,
    "r4": R4,
    "r5": R5,
    "r6": R6,
    "r7": R7,
    **{f"r8-{lane}": workloads for lane, workloads in R8_WORKLOADS.items()},
    **M0_ROWS,
    "m0": [name for row in M0_ROWS.values() for name in row],
}


def validate_measurement_selection(plan, names, *, row, executing, keep):
    """Refuse an M0 run with missing timing/window controls before any hosted action."""
    if "plan31_m0" in plan and type(plan["plan31_m0"]) is not bool:
        raise ValueError("plan31_m0 must be boolean")
    selected_m0 = row == "m0" or row in M0_ROWS or any(n.startswith("m0-") for n in names)
    m0 = plan.get("plan31_m0") is True
    if selected_m0 and not m0:
        raise ValueError("M0 rows require a freshly frozen plan31_m0: true packet")
    if (selected_m0 or m0) and executing and not keep:
        raise ValueError("M0 runs require --keep at every outcome; teardown is explicit")
    if "p25-l2" in names and not (m0 or "benchmark" in plan.get("inputs", {})):
        raise ValueError("p25-l2 requires gateway Server-Timing: freeze M0 or inputs.benchmark")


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
        "--image-preflight",
        action="store_true",
        help="verify remote image proofs with the frozen CLI; no infrastructure or sign-in",
    )
    parser.add_argument(
        "--attach",
        action="store_true",
        help="resume the run already up in --work: no create, no boot; tear down at the end",
    )
    parser.add_argument(
        "--teardown-only",
        action="store_true",
        help="with --attach: run no workload, only the verified teardown",
    )
    parser.add_argument(
        "--resume-provisioning",
        action="store_true",
        help="complete the retained R7 apply interrupted by an IAM DNS failure",
    )
    parser.add_argument(
        "--resume-uploads",
        action="store_true",
        help="continue retained R7 cases that stopped before deploy on the upload watchdog",
    )
    parser.add_argument(
        "--resume-observers",
        action="store_true",
        help="continue a retained comparison interrupted before its load client started",
    )
    parser.add_argument(
        "--resume-rebound-domain",
        action="store_true",
        help="resume observers once after a verified, same-stack staging domain correction",
    )
    parser.add_argument(
        "--keep-on-failure",
        action="store_true",
        help="on a failed, interrupted or offline run keep the environment live for "
        "diagnosis: capture worker evidence, skip teardown, keep the run registered; "
        "finish it later with --attach --teardown-only",
    )
    parser.add_argument(
        "--keep",
        action="store_true",
        help="keep the environment live at ANY outcome (operator iterates on a live stack, "
        "user 2026-11-27); rerun with --attach --keep, finish with --attach --teardown-only",
    )
    parser.add_argument(
        "--workload",
        default="staging",
        help=f"'staging' ({','.join(STAGING)}), a matrix row ({', '.join(ROWS)}) or a list",
    )
    parser.add_argument(
        "--approve-costs",
        action="store_true",
        help="Explicit approval for a frozen combined campaign",
    )
    parser.add_argument(
        "--pilot-append",
        metavar="ATTEMPT",
        help="record a scoped retained CPU attempt in the original result.json",
    )
    parser.add_argument(
        "--haru-supplement",
        type=Path,
        metavar="DIR",
        help="Plan 31 M0 voice: a pinned Haru fixture for a plan frozen without one",
    )
    parser.add_argument(
        "--pilot-full",
        action="store_true",
        help="rerun the original pilot matrix and its live faults in a fresh 150-minute window",
    )
    args = parser.parse_args()
    if args.pilot_full and (not args.pilot_append or args.workload != "staging"):
        parser.error(
            "--pilot-full requires --pilot-append and the original staging workload matrix"
        )
    if args.teardown_only and not args.attach:
        parser.error("--teardown-only resumes a registered run: use it with --attach")
    if args.resume_provisioning and (not args.attach or args.teardown_only):
        parser.error("--resume-provisioning requires --attach and runs the frozen R7 workloads")
    if args.resume_uploads and (
        not args.attach or args.teardown_only or args.resume_provisioning or not args.work
    ):
        parser.error("--resume-uploads requires the attached R7 work directory")
    if args.resume_observers and (
        not args.attach
        or not args.keep
        or not args.work
        or args.teardown_only
        or args.resume_provisioning
        or args.resume_uploads
    ):
        parser.error("--resume-observers requires --attach --keep and the original work directory")
    if args.resume_rebound_domain and not args.resume_observers:
        parser.error("--resume-rebound-domain requires --resume-observers")
    plan = json.loads(args.plan.read_text())
    combined = "plan28_dispatch" in plan
    if args.resume_observers and (
        not combined or plan["plan28_dispatch"].get("window") != "comparison"
    ):
        parser.error("observer continuation requires the frozen comparison window")
    draft_slice = "plan28_staging_slice" in plan
    names = (
        STAGING
        if args.workload == "staging"
        else ROWS.get(args.workload) or args.workload.split(",")
    )
    combined_budgets = None
    if combined:
        try:
            combined_budgets = validate_dispatch(plan)
        except ValueError as error:
            parser.error(str(error))
        if args.attach and not (args.teardown_only or args.resume_observers):
            parser.error(
                "Combined campaigns are single-attempt; attach permits explicit teardown only"
            )
        if args.workload not in ("staging", "plan28-combined") and names != list(combined_budgets):
            parser.error("Select the exact frozen combined schedule")
        names = list(combined_budgets)
        if (args.run or args.image_preflight) and not args.keep:
            parser.error("Combined campaigns require --keep at every outcome")
        if args.run and not args.approve_costs:
            parser.error("Combined campaign launch requires fresh explicit --approve-costs")
        if (
            args.run
            and not args.attach
            and plan["plan28_dispatch"].get("window", "combined") == "combined"
        ):
            parser.error("Freeze a bounded campaign window with its matching CPU or GPU placement")
    if draft_slice:
        if args.run or args.attach or args.image_preflight:
            parser.error("The Plan 28 staging slice is an offline draft")
        try:
            pin = compile_draft(PLAN28_DRAFT.read_bytes())["staging_slice_pin"]
            validate_staging_pin(plan, pin)
        except (OSError, ValueError) as error:
            parser.error(str(error))
        if args.workload != "staging" and names != pin["workloads"]:
            parser.error("Select the exact workloads pinned by the Plan 28 draft")
        names = pin["workloads"]
    if args.attach and not combined and args.workload == "staging" and not args.pilot_full:
        names = unfinished(args.work)
    if args.teardown_only:
        names = []
    unknown = [n for n in names if n not in WORKLOADS]
    if unknown:
        parser.error(f"unknown workloads {unknown}")
    if "delivery-copy-reuse" in names:
        from delivery_copy import validate_controls

        try:
            validate_controls(plan)
        except ValueError as error:
            parser.error(str(error))
        if "infra/localstack/delivery_copy.py" not in plan.get("sources", {}):
            parser.error("copy reuse requires its companion source pinned in the frozen packet")
        if (args.run or args.attach) and not args.keep:
            parser.error("delivery-copy-reuse requires --keep; stack teardown is explicit")
    if {"remote-build", "remote-build-gpu"} & set(names):
        from remote_build import validate_gpu_controls, validate_image_controls

        if {"remote-build", "remote-build-gpu"} <= set(names):
            parser.error("remote CPU faults and GPU delivery require separate bounded invocations")
        try:
            validate_image_controls(plan, gpu="remote-build" not in names)
            if "remote-build-gpu" in names:
                validate_gpu_controls(plan, args.artifacts)
        except ValueError as error:
            parser.error(str(error))
        if (
            not {
                "infra/localstack/remote_build.py",
                "infra/build-ami/bootstrap.sh",
                "infra/build-ami/bootstrap.service",
                "infra/build-ami/provision.sh",
                "infra/build-ami/verify-base.sh",
                "infra/validation/remote_build_prepare.py",
                "infra/build-ami/buildkit.service",
                "infra/build-ami/run-attempt.sh",
                "infra/terraform/modules/remote-build-network/main.tf",
            }
            <= plan.get("sources", {}).keys()
        ):
            parser.error(
                "remote builds require the guest/network/workload sources pinned in the packet"
            )
        if "remote-build-gpu" in names and "infra/validation/llm_fixture.py" not in plan.get(
            "sources", {}
        ):
            parser.error("remote GPU delivery requires the exact model probe source pin")
        if (args.run or args.attach) and not args.keep:
            parser.error("remote builds require --keep and explicit build-pool cleanup")
    if not args.teardown_only:
        try:
            validate_measurement_selection(
                plan,
                names,
                row=args.workload,
                executing=args.run or args.attach or args.image_preflight,
                keep=args.keep,
            )
        except ValueError as error:
            parser.error(str(error))
    if "bench-capacity" in names and "plan28_capacity" not in plan:
        parser.error("bench-capacity requires its exact frozen capacity controls")
    if "bench-capacity" in names and (args.run or args.attach) and not args.keep:
        parser.error("Plan 28 capacity runs require --keep at every outcome")
    if plan.get("kind") != "aws-staging-suite":
        parser.error("a suite packet is required (staging_freeze.py --suite)")
    assets = args.artifacts.resolve()
    pilot_dir = None
    if args.pilot_append:
        allowed = (
            set(STAGING)
            if args.pilot_full
            else ((set(STAGING) - set(FAULTS) - {"turn-outage"}) | {"prepared-delivery"})
        )
        if (
            not args.attach
            or not args.keep
            or not args.work
            or (args.workload == "staging" and not args.pilot_full)
            or args.teardown_only
            or args.image_preflight
            or args.resume_provisioning
            or args.resume_uploads
            or combined
            or draft_slice
            or plan["inputs"].get("nebius")
            or len(names) != len(set(names))
            or not set(names) <= allowed
        ):
            parser.error("pilot append needs --attach --keep and explicit CPU non-fault workloads")
        if not re.fullmatch(r"[a-z0-9][a-z0-9-]{0,47}", args.pilot_append):
            parser.error("invalid pilot attempt ID")
        if args.run and not args.approve_costs:
            parser.error("a hosted pilot append can provision workers and needs --approve-costs")
        pilot_dir = args.work.resolve() / "pilot-attempts" / args.pilot_append
        prior = read_pilot(args.work / "result.json", plan["inputs"]["run_id"], plan_digest(plan))
        if pilot_dir.exists() or args.pilot_append in prior["pilot_evidence"]["entries"]:
            parser.error("the pilot attempt ID has already been used")
        if not prior["teardown"].get("kept"):
            parser.error("the original pilot did not keep its environment")
        if args.pilot_full and (
            names != prior["workloads_requested"] or FULL_PILOT_WINDOW_S > plan["max_wall_clock_s"]
        ):
            parser.error(
                "full pilot selection differs from the original matrix or exceeds its bound"
            )
    validate(
        plan,
        assets,
        harness_may_drift=args.attach,
        teardown_only=args.teardown_only,
        retained_pilot=bool(pilot_dir),
        retained_domain=args.resume_rebound_domain,
    )
    if "http-stream" in names and "http_stream" not in plan["fixtures"] and not pilot_dir:
        parser.error("HTTP streaming needs a pinned fixture or a scoped retained pilot append")
    r8_lane = (plan.get("r8_observation") or {}).get("lane")
    retain_r7 = plan.get("r7_retention") == {
        "mode": "operator-teardown",
        "workloads": R7,
    }
    continuing_r7 = args.resume_provisioning or args.resume_uploads
    if "r7_retention" in plan and (
        not retain_r7
        or args.keep_on_failure
        or (args.attach and not (args.teardown_only or continuing_r7))
        or (not args.teardown_only and list(names) != R7)
        or not plan["inputs"]["capacity"].get("nebius_gpu")
        or r8_lane
    ):
        parser.error("retained R7 requires the frozen GPU workloads and explicit later teardown")
    if continuing_r7 and not retain_r7:
        parser.error("continuation requires a retained R7 plan")
    if args.resume_uploads:
        names, upload_receipt = retained_upload_cases(args.work, plan)
    if "r8_observation" in plan or args.workload.startswith("r8-"):
        if args.keep_on_failure or (args.attach and not args.teardown_only):
            parser.error("R8 uses automatic teardown and single-attempt workload execution")
        try:
            validate_lane(
                plan, r8_lane, R8_WORKLOADS.get(r8_lane, ()) if args.teardown_only else names
            )
        except ValueError as error:
            parser.error(str(error))
    blocked = unservable(plan["inputs"], names)
    if blocked:
        parser.error(f"the frozen packet cannot serve {blocked[0]}: {blocked[1]}")
    if args.image_preflight:
        if args.run or args.attach or not args.work:
            parser.error("--image-preflight requires a new --work directory and no --run/--attach")
        work = args.work.resolve()
        work.mkdir(mode=0o700)
        runner = StagingRun(plan, assets, work, None, oidc_secret="", sign_in=lambda _: None)
        print(runner.preflight_images())
        return
    if not args.run:
        report = {"valid": True, "plan_sha256": plan_digest(plan), "workloads": names}
        if draft_slice:
            report["launch_ready"] = False
        print(json.dumps(report))
        return
    if not args.owner or not args.work or not temporary_aws_session():
        parser.error("a live run needs the writer, a new work directory and temporary AWS access")
    registered = json.loads(
        subprocess.check_output(
            [sys.executable, str(ROOT / "tools/agent_harness.py"), "status"], cwd=ROOT
        )
    )
    identity = f"ec2-run-{plan['inputs']['run_id']}"
    # The status output flattens resource rows (id/owner/deadline only), so the kept-alive
    # raw container is identified from the raw state: a same-owner one is the benchmark's
    # own live prerequisite (both arms dial it) and must not block the run that depends on it.
    raw_state = json.loads((ROOT / "docs/context/CONTINUATION_STATE.json").read_text())
    raw_container_ids = {
        row["id"]
        for row in raw_state.get("active_resources", [])
        if row.get("kind") == "benchmark-raw-container" and row.get("owner") == args.owner
    }
    others = [
        r
        for r in registered["active_resources"]
        if r["id"] != identity and r["id"] not in raw_container_ids
    ]
    if args.teardown_only:
        state = json.loads((ROOT / "docs/context/CONTINUATION_STATE.json").read_text())
        same_run_grants = {
            row["id"]
            for row in state["active_resources"]
            if row.get("kind") == "nebius-iam"
            and row.get("run_id") == plan["inputs"]["run_id"]
            and row.get("owner") == args.owner
        }
        others = [row for row in others if row["id"] not in same_run_grants]
    # Other registered jobs (a kept raw container, a stale handover row) no longer block a run
    # (user 2026-11-27); this run still registers itself, and only the writer may launch it.
    if registered["owner"] != args.owner:
        parser.error("the workspace writer must own the run")
    if others:
        print(
            f"staging: other registered jobs (not blocking): {[r['id'] for r in others]}",
            file=sys.stderr,
        )
    mine = [r for r in raw_state["active_resources"] if r["id"] == identity]
    if len(mine) > 1:
        parser.error("the run has conflicting active registrations")
    if bool(mine) != args.attach:
        parser.error("--attach resumes exactly the registered run; a new run needs none registered")
    cloud = Shell()
    caller = json.loads(cloud.run(["aws", "sts", "get-caller-identity", "--output", "json"]))
    if caller["Account"] != plan["inputs"]["account_id"]:
        parser.error("temporary AWS access points to the wrong account")
    if not sys.stdin.isatty():
        parser.error("use a local terminal for masked Auth0 input and browser sign-in")
    # Every answer is asked for now, before anything is created, so no stray keypress during
    # the run can answer a prompt.
    try:
        collect_launch_inputs(names)
    except ValueError as error:
        parser.error(str(error))
    registry = ROOT / "docs/context/CONTINUATION_STATE.json"
    work = args.work.resolve()
    budget_claim = None
    resume_marker = None
    if args.attach and not args.resume_provisioning:
        oidc = ""  # the roles are already booted with it
    else:
        oidc = auth0_secret()
        if not oidc:
            parser.error("the Auth0 client secret is required")
        if args.resume_provisioning:
            budget_claim, resume_marker = retained_apply_claim(work, plan)
        else:
            work.mkdir(mode=0o700)
            if combined or r8_lane or any(name in R7 for name in names):
                budget_claim = claim_r7(plan, work)
            register(registry, plan, args.owner)
    # Sign-in goes through the target (one Chrome profile per person), not the runner.
    runner = StagingRun(plan, assets, work, cloud, oidc_secret=oidc, sign_in=lambda _origin: None)
    staging = StagingTarget(runner)
    pilot_pins = None
    if pilot_dir:
        pilot_dir.mkdir(mode=0o700, parents=True)
        staging.dir = pilot_dir
        staging.pilot_append = True
        if args.pilot_full:
            staging.pilot_organization_name = f"{runner.run_id}-{pilot_dir.name}"
        staging.metrics.container += f"-{pilot_dir.name}"
        pilot_pins = pin_pilot_inputs(staging, names)
    supplement_pins = None
    if "m0-curve-haru" in names and "haru" not in plan["fixtures"]:
        if not args.haru_supplement:
            parser.error("m0-curve-haru on a plan frozen without Haru needs --haru-supplement")
        import haru_supplement

        fixture, supplement_pins = haru_supplement.load(args.haru_supplement)
        staging.supplemental_fixtures["haru"] = fixture
        staging.fixture_specs["haru"] = Path(fixture["spec"])
    if args.keep:
        runner.kept_key_lifetime_s = KEPT_KEY_LIFETIME_S
    if args.resume_observers:
        staging.metrics.check_backend()
        claim_observer_resume(work, plan, rebound_domain=args.resume_rebound_domain)
    attached = {}

    def interrupt(_number, _frame):
        raise KeyboardInterrupt("staging suite interrupted")

    signal.signal(signal.SIGTERM, interrupt)
    signal.signal(signal.SIGHUP, interrupt)  # closing the terminal tears down (kept with --keep)
    started = datetime.now(UTC).isoformat()
    outcome, teardown = {"status": "not run"}, None
    overall_deadline = runner.deadline
    try:
        if not args.attach:
            if combined:
                runner.deadline = min(
                    overall_deadline, time.monotonic() + plan["plan28_dispatch"]["setup_budget_s"]
                )
            staging.up()
            if combined and plan["plan28_dispatch"].get("load_client"):
                staging.verify_comparison_scrapes()
                setup_load_client(runner)
            runner.deadline = overall_deadline
        elif args.resume_observers:
            pin = plan["plan28_dispatch"]
            attached.update(
                attach(
                    runner,
                    staging,
                    mine[0],
                    plan,
                    fresh_window=True,
                    registry=registry,
                    preserve_proofs=True,
                    setup_budget_s=pin["setup_budget_s"],
                    rebound_domain=args.resume_rebound_domain,
                )
            )
            staging.verify_comparison_scrapes()
            setup_load_client(runner)
            runner.deadline = overall_deadline
        elif args.resume_provisioning:
            runner.apply_started = True
            deadline = datetime.fromisoformat(mine[0]["deadline"])
            runner.deadline = time.monotonic() + (deadline - datetime.now(UTC)).total_seconds()
            runner.check_clock()
            with (work / resume_marker).open("x") as stream:
                json.dump({"claim": budget_claim, "started": started}, stream)
            set_aside_proofs(work)
            attached["provisioning_claim"] = budget_claim
            staging.up(
                resume_provisioning=True,
                refresh_outputs=resume_marker == "resume-role-startup.json",
            )
        elif args.teardown_only:
            runner.apply_started = True
        else:
            # Inside the try: whatever happens while resuming, the teardown below still runs.
            attached.update(
                attach(
                    runner,
                    staging,
                    mine[0],
                    plan,
                    fresh_window=args.keep and (not pilot_dir or args.pilot_full),
                    registry=registry,
                    preserve_proofs=bool(pilot_dir),
                    deadline_limit=(
                        datetime.fromisoformat(started)
                        + timedelta(
                            seconds=FULL_PILOT_WINDOW_S if args.pilot_full else PILOT_WINDOW_S
                        )
                        if pilot_dir
                        else None
                    ),
                )
            )
            if pilot_dir:
                attached["runtime_release"] = pilot_role_releases(runner)
            elif names:
                attached["leftovers"] = staging.release_leftovers()
            if args.resume_uploads:
                if any(attached["leftovers"][key] for key in ("failed", "still_live")):
                    raise RuntimeError("retained workload release has not been verified")
                staging.retained_organization = staging.existing_organization()
                if not staging.retained_organization:
                    raise RuntimeError("the original R7 organization is unavailable")
                with (work / "resume-uploads.json").open("x") as stream:
                    json.dump({"source": upload_receipt.name, "workloads": names}, stream)
                staging.resume_uploads = frozenset(names)
                attached["continued_uploads"] = upload_receipt.name
        if args.attach and not args.teardown_only and plan["inputs"].get("database"):
            read_attached(runner)
        if combined:
            runner.deadline = overall_deadline - plan["plan28_dispatch"]["closeout_budget_s"]
        run_suite(
            staging,
            names,
            outcome,
            keep_on_failure=args.keep_on_failure,
            observation_only=bool(r8_lane or retain_r7),
            retry_connection=not combined and not pilot_dir and names != ROWS["release-canary"],
            workload_budgets=combined_budgets,
            checkpoint=(
                lambda current: (work / "campaign-progress.json").write_text(
                    json.dumps(current, indent=2)
                )
            )
            if combined
            else None,
        )
    except KeyboardInterrupt:
        outcome["status"] = "interrupted"
    except OfflineTooLong as error:
        outcome.update(status="offline", error=str(error)[-600:])
    except Exception as error:
        outcome.update(status="failed", error=f"{type(error).__name__}: {str(error)[-600:]}")
    finally:
        runner.deadline = overall_deadline
        keep = args.keep or (
            args.keep_on_failure and outcome.get("status") not in ("complete", "not run")
        )
        teardown = final_work(
            staging,
            runner,
            names,
            outcome,
            keep=keep,
            retain=retain_r7 and not args.teardown_only,
        )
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
    if args.attach:
        result["attached"] = attached
    if supplement_pins:
        result["supplemental_fixture"] = supplement_pins
    if plan["inputs"].get("database") and not args.teardown_only:
        result["database_readback"] = {
            name: {"observed": json.loads(path.read_bytes()), "receipt_sha256": digest(path)}
            for name in (
                "database-provider",
                "database-settings",
                "database-settings-controller",
                *(
                    f"database-settings-{n}"
                    for n in runner.outputs.get("services", {})
                    if n.startswith("gateway-")
                ),
            )
            if (path := work / f"{name}.json").is_file()
        }
    if combined:
        idle_default = work / "idle-tx-default.json"
        if not args.attach and idle_default.is_file():
            result["idle_tx_default"] = {
                "status": "verified",
                "observed": json.loads(idle_default.read_bytes()),
                "receipt_sha256": digest(idle_default),
            }
        result["combined_campaign"] = dispatch_report(plan, result)
    if retain_r7 and not args.teardown_only:
        result["r7_checks"] = {
            name: outcome.get("workloads", {}).get(name, {}).get("checks", {}) for name in R7
        }
    elif r8_lane and not args.attach:
        result["observation"] = summarize_lane(
            names, outcome.get("workloads", {}), teardown, budget_claim
        )
    if pilot_dir:
        name = "result.json"
        append_evidence(
            work / name,
            result["run_id"],
            result["plan_sha256"],
            args.pilot_append,
            {
                "scope": "hosted retained CPU pilot",
                "evidence_directory": str(pilot_dir.relative_to(work)),
                "inputs": pilot_pins,
                **result,
            },
        )
    else:
        stamp = started[11:19].replace(":", "")
        name = f"result-resumed-{stamp}.json" if args.attach else "result.json"
        (work / name).write_text(json.dumps(result, indent=2, default=str))
    # A --keep stack is kept by request, like a retained one: not a failed teardown.
    kept = teardown.get("retained") or (args.keep and teardown.get("kept"))
    if teardown.get("verified_cleanup", teardown["verified_empty"]):
        register(registry, plan, args.owner, resolved=True)
    elif kept:
        print("staging retained by request; use the packet's teardown command when ready")
    else:
        print(
            "staging: teardown is NOT verified; the run stays registered. Finish it with\n"
            f"  staging_suite.py --plan {args.plan} --artifacts {args.artifacts} --work {work}"
            f" --run --owner {args.owner} --attach --teardown-only",
            file=sys.stderr,
        )
    ending = (
        "staging retained"
        if kept
        else f"teardown verified {teardown.get('verified_cleanup', teardown['verified_empty'])}"
    )
    print(f"staging suite {outcome.get('status')}, {ending}")
    print(f"result: {work / name}")
    settled = teardown.get("verified_cleanup", teardown["verified_empty"]) or (
        kept
        and not teardown.get("observer_error")
        and not any(teardown.get("local_left", {}).values())
    )
    raise SystemExit(0 if outcome.get("status") == "complete" and settled else 1)


def retained_apply_claim(work, plan):
    """Only the already claimed, retained attempt with a verified pre-workload DNS failure."""
    result = json.loads((work / "result.json").read_text())
    claim = json.loads((work / "authorization-claim.json").read_text())
    if (
        result.get("run_id") != plan["inputs"]["run_id"]
        or result.get("plan_sha256") != plan["plan_sha256"]
        or claim.get("plan_sha256") != plan["plan_sha256"]
        or not claim.get("claim")
        or result.get("status") != "failed"
        or not result.get("teardown", {}).get("retained")
        or result.get("workloads")
        or any(row["stage"] == "role_startup" for row in result["stages"])
        or "lookup iam.amazonaws.com: no such host" not in result.get("error", "")
    ):
        raise ValueError("the retained run does not support this provisioning continuation")
    previous = [json.loads(path.read_text()) for path in sorted(work.glob("result-resumed-*.json"))]
    expected = (
        "RuntimeError: retained apply would remove or replace "
        "module.turn.aws_eip_association.relay, module.turn.aws_instance.relay"
    )
    if not previous and not (work / "resume-apply.json").exists():
        return claim["claim"], "resume-apply.json"
    if previous and previous[0].get("error") == expected:
        if len(previous) == 1 and not (work / "resume-apply-preserve-relay.json").exists():
            return claim["claim"], "resume-apply-preserve-relay.json"
        if (
            len(previous) == 2
            and previous[-1].get("error") == "KeyError: 'control_settings'"
            and any(
                row["stage"] == "infrastructure" and row["ok"] for row in previous[-1]["stages"]
            )
            and not previous[-1].get("workloads")
            and not (work / "nebius-run.json").exists()
            and not (work / "resume-role-startup.json").exists()
        ):
            return claim["claim"], "resume-role-startup.json"
    raise ValueError("the retained R7 recovery has already been used")


def claim_observer_resume(work, plan, *, rebound_domain=False):
    """Continue once after role startup and before any load-client or workload side effect."""
    from bench_client import STATE_FILE, client_dir

    source = work / "result.json"
    result = json.loads(source.read_text())
    approval = json.loads((work / "authorization-claim.json").read_text())
    started_cases = {
        row["name"] for phase in plan["plan28_dispatch"]["phases"] for row in phase["workloads"]
    }
    if (
        result.get("run_id") != plan["inputs"]["run_id"]
        or result.get("plan_sha256") != plan["plan_sha256"]
        or approval.get("plan_sha256") != plan["plan_sha256"]
        or not approval.get("claim")
        or result.get("status") not in ("failed", "interrupted")
        or not result.get("teardown", {}).get("kept")
        or not any(
            row.get("stage") == "role_startup" and row.get("ok") for row in result.get("stages", [])
        )
        or result.get("workloads")
        or (work / "campaign-progress.json").exists()
        or (work / STATE_FILE).exists()
        or client_dir(work).exists()
        or any((work / name).exists() for name in started_cases)
    ):
        raise ValueError(
            "observer continuation requires a retained result before load-client startup"
        )
    marker_name = "resume-observers.json"
    if rebound_domain:
        verify_rebound_domain(work, plan, source)
        marker_name = "resume-rebound-domain.json"
    elif any(work.glob("result-resumed-*.json")):
        raise ValueError(
            "observer continuation requires a retained result before load-client startup"
        )
    with (work / marker_name).open("x") as marker:
        json.dump(
            {
                "plan_sha256": plan["plan_sha256"],
                "source_sha256": digest(source),
                "started_at": datetime.now(UTC).isoformat(),
            },
            marker,
        )


def verify_rebound_domain(work, plan, source):
    """Tie the single DNS correction to a completed rebind and a pre-load interruption."""
    prior = sorted(work.glob("result-resumed-*.json"))
    if len(prior) != 1:
        raise ValueError("domain continuation requires one prior observer interruption")
    previous = json.loads(prior[0].read_bytes())
    observer = json.loads((work / "resume-observers.json").read_bytes())
    receipt = json.loads((work / "domain-rebind.json").read_bytes())
    variables = work / "terraform/staging/w0.tfvars.json"
    expected = {
        "status": "verified",
        "parent_plan_sha256": plan["plan_sha256"],
        "run_id": plan["inputs"]["run_id"],
        "interrupted_result_sha256": digest(prior[0]),
        "api_origin": "https://api.semafore.app",
        "console_origin": "https://console.semafore.app",
        "worker_origin": "https://api.semafore.app:8443",
        "turn_hostname": f"{plan['inputs']['run_id']}.turn.semafore.app",
        "working_tfvars_sha256": digest(variables),
    }
    active_variables = json.loads(variables.read_bytes())
    frozen_variables = plan["inputs"]["terraform"]
    migrated = {
        "api_hostname": "api.semafore.app",
        "console_hostname": "console.semafore.app",
        "turn_hostname": "turn.semafore.app",
        "public_zone_id": "Z06024132R0KMFOQNJFVG",
    }
    if (
        any(receipt.get(k) != v for k, v in expected.items())
        or active_variables != {**frozen_variables, **migrated}
        or previous.get("run_id") != expected["run_id"]
        or previous.get("plan_sha256") != expected["parent_plan_sha256"]
        or previous.get("status") != "interrupted"
        or not previous.get("teardown", {}).get("kept")
        or previous.get("stages")
        or previous.get("workloads")
        or observer.get("source_sha256") != digest(source)
        or observer.get("plan_sha256") != expected["parent_plan_sha256"]
    ):
        raise ValueError("domain continuation needs a verified rebind of the same pre-load run")


def retained_upload_cases(work, plan):
    """Select only timed-out uploads with no deployment or recorded serving attempt."""
    attempts = sorted(work.glob("result-resumed-*.json"))
    if not attempts or (work / "resume-uploads.json").exists():
        raise ValueError("there is no unfinished R7 upload continuation")
    receipt = attempts[-1]
    data = json.loads(receipt.read_text())
    if (
        data.get("run_id") != plan["inputs"]["run_id"]
        or data.get("plan_sha256") != plan["plan_sha256"]
        or not data.get("teardown", {}).get("retained")
        or data.get("safety_stop")
        or not any(row["stage"] == "role_startup" and row["ok"] for row in data["stages"])
    ):
        raise ValueError("the retained R7 deployment is not eligible for upload continuation")
    rows = data.get("workloads", {})
    selected = []
    for name in R7[1:]:
        case = rows.get(name, {})
        if (
            case.get("status") == "blocked"
            and case.get("error", "").startswith("CommandOverran: sema-app artifact upload ")
            and not case.get("steps", {}).get("deploy")
            and not case.get("load_reports")
            and not case.get("release_error")
        ):
            selected.append(name)
    if not selected:
        raise ValueError("no blocked R7 model uploads can be resumed")
    return selected, receipt


def capture_worker_evidence(runner, names, outcome):
    """After the workloads, before teardown: keep the Nebius worker's provider state.

    A failed or interrupted GPU run is the last chance to see why the worker never
    enrolled (R7 2026-11-23: teardown deleted the worker and the failure stayed a
    mystery). Returns True when evidence was captured. CPU-only suites and complete
    runs capture nothing.
    """
    if not (names and set(names) & set(R7)) or outcome.get("status") == "complete":
        return False
    runner.capture_worker_evidence()
    return True


def final_work(staging, runner, names, outcome, *, keep=False, retain=False):
    """Capture worker evidence, then the runner's verified teardown.

    With keep (operator's --keep-on-failure), a failed, interrupted or offline run stays
    live for diagnosis if apply began. A pre-apply failure follows the regular teardown path.

    Both paths are shielded: a Ctrl-C or SIGTERM during the capture must never skip the
    chosen ending and leave a billing worker behind. Evidence runs first — teardown deletes
    the worker it describes — but a capture failure never skips the ending or masks the
    outcome.
    """
    keep = (keep or retain) and runner.apply_started
    with shielded_from_interrupts():
        print(
            "staging: keeping the environment live for diagnosis"
            if keep
            else "staging: tearing down",
            file=sys.stderr,
            flush=True,
        )
        try:
            capture_worker_evidence(runner, names, outcome)
        except Exception as error:
            print(f"staging: worker evidence capture failed: {error}", file=sys.stderr, flush=True)
        if keep:
            if retain:
                retained = {"verified_empty": False, "retained": True}
                try:
                    retained["local_left"] = staging.stop_observing()
                except Exception as error:
                    retained["observer_error"] = type(error).__name__
                return retained
            kept = {
                "verified_empty": False,
                "kept": "kept live; rerun: --attach --keep; finish: --attach --teardown-only",
            }
            # The cloud stays; this machine's observers (Prometheus, SSM port forwards) stop,
            # or the next --attach cannot start its own (same container name, 2026-11-27).
            try:
                kept["local_left"] = staging.stop_observing()
            except Exception as error:
                kept["observer_error"] = type(error).__name__
            if getattr(runner, "plan", {}).get("plan28_dispatch"):
                try:
                    kept["provider_inventory"] = collect_inventory(
                        runner, runner.work / "retained-inventory"
                    )
                except Exception as error:
                    kept["provider_inventory_error"] = str(error)
            return kept
        return teardown_until_verified(staging)


def unfinished(work):
    """The workloads an earlier attempt in this work directory did not complete, in order."""
    done = set()
    for path in sorted(Path(work).glob("result*.json")):
        for name, w in json.loads(path.read_text()).get("workloads", {}).items():
            if w["status"] in ("complete", "skipped"):
                done.add(name)
    return [n for n in STAGING if n not in done]


def unservable(inputs, names):
    """The first selected workload the frozen packet cannot serve, with its reason, or None.

    Judged from the packet's declared topology before anything is created (R6, 2026-11-22:
    MC-06 asked for 3 warm workers, the packet's AWS peak clamped the spec to 2 and deploy
    timed out awaiting the third).
    """
    for name in names:
        if (name in R7 or name in M0_GPU or name == "remote-build-gpu") and (
            reason := r7_requirement(inputs)
        ):
            return name, reason
        requirement = FLEET_REQUIREMENTS.get(name)
        if requirement and (reason := requirement(inputs)):
            return name, reason
    return None


def set_aside_proofs(work):
    """Move an earlier attempt's image proofs aside: the CLI never overwrites a proof file."""
    proofs = sorted(Path(work).glob("*-proof.json"))
    if proofs:
        n = 1 + len(list(Path(work).glob("attempt-*")))
        aside = Path(work) / f"attempt-{n}"
        aside.mkdir(mode=0o700)
        for proof in proofs:
            proof.rename(aside / proof.name)


def attach(
    runner,
    staging,
    registration,
    plan,
    *,
    fresh_window=False,
    registry=None,
    preserve_proofs=False,
    deadline_limit=None,
    setup_budget_s=None,
    rebound_domain=False,
):
    """Pick up the run already up: its outputs, its deadline and the operator's address.

    The roles booted earlier, so nothing is created except moved operator rules. Terraform
    owns those rules, so the final destroy removes them with everything else. With
    fresh_window (a kept stack the operator iterates on) the attempt gets the plan's full
    wall clock from now, and the registration's deadline moves with it.
    """
    if fresh_window:
        registration = extend_registration(
            registry,
            registration,
            deadline_limit or datetime.now(UTC) + timedelta(seconds=plan["max_wall_clock_s"]),
        )
    # The run is up: from here on, teardown owns everything, even if resuming fails.
    runner.apply_started = True
    staging.started = True
    staging.reuse_session = True
    if not preserve_proofs:
        set_aside_proofs(runner.work)
    deadline = datetime.fromisoformat(registration["deadline"])
    if deadline_limit:
        deadline = min(deadline, deadline_limit)
    runner.deadline = time.monotonic() + (deadline - datetime.now(UTC)).total_seconds()
    if setup_budget_s is not None:
        runner.deadline = min(runner.deadline, time.monotonic() + setup_budget_s)
    runner.check_clock()
    runner.outputs = {k: v["value"] for k, v in json.loads(runner.tf("output", "-json")).items()}
    if rebound_domain:
        receipt = json.loads((runner.work / "domain-rebind.json").read_bytes())
        control = runner.outputs["control_settings"]
        if (
            receipt["api_origin"] != control["api_origin"]
            or receipt["console_origin"] != control["console_origin"]
            or receipt["worker_origin"] != control["nebius_worker_origin"]
            or receipt["turn_hostname"] != runner.outputs["relay_settings"]["hostname"]
        ):
            raise ValueError("retained stack outputs differ from the verified domain receipt")
        runner.origin = staging.origin = control["api_origin"]
        runner.console_origin = staging.console_origin = control["console_origin"]
    # Waiting for the network also moves the operator rules to a new public address.
    wait_until_online(
        staging.online, seconds_left=staging.seconds_left, log=suite_log, hint=aws_hint
    )
    moved, staging.address_moves = staging.address_moves or None, []
    staging.watcher.start()
    staging.metrics.start()
    changed = {
        name: digest(ROOT / name)
        for name, pinned in plan["sources"].items()
        if name.startswith(RUNNER_CODE) and digest(ROOT / name) != pinned
    }
    return {"deadline": deadline.isoformat(), "operator_cidr": moved, "runner_code": changed}


def pin_pilot_inputs(staging, names):
    """Record the local runner and any supplemental bytes separately from the parent freeze."""
    runner = staging.runner
    plan = runner.plan
    pins = {
        "base_release_manifest_sha256": digest(runner.artifacts / "release.json"),
        "frozen_service_sha256": plan["inputs"]["agent_sha256"],
        "frozen_cli_sha256": plan["inputs"]["cli_sha256"],
        "sources": {
            name: digest(ROOT / name)
            for name in sorted(
                {
                    *plan["sources"],
                    "infra/localstack/pilot_evidence.py",
                    "infra/validation/staging_pack.py",
                    str(HTTP_STREAM_SOURCE),
                }
            )
            if name.startswith(RUNNER_CODE) or name == str(HTTP_STREAM_SOURCE)
        },
        "local_build_source_changes": {
            name: {"frozen": frozen, "current": observed}
            for name, frozen in {
                **plan.get("source_provenance", {}),
                "infra/staging/service-bootstrap.sh": plan["sources"][
                    "infra/staging/service-bootstrap.sh"
                ],
            }.items()
            if (observed := digest(ROOT / name)) != frozen
        },
    }
    if "http-stream" in names and "http_stream" not in plan["fixtures"]:
        websocket = plan["fixtures"]["websocket"]
        echo = json.loads((runner.artifacts / websocket["spec"]).read_bytes())
        fixture = write_http_stream_fixture(staging.dir, echo, websocket)
        staging.supplemental_fixtures["http_stream"] = fixture
        spec = staging.dir / fixture["spec"]
        staging.fixture_specs["http_stream"] = spec
        pins["supplemental_fixture"] = {
            "protocol": "http_stream",
            "fixture": fixture,
            "files": {
                fixture[key]: digest(staging.dir / fixture[key]) for key in ("spec", "workload")
            },
            "base_image_archive_sha256": plan["artifacts"][fixture["image_archive"]],
        }
    return pins


def pilot_role_releases(runner):
    """Read the executing API, gateway and controller digests, including live hot swaps."""
    releases = {}
    for name, service in runner.outputs["services"].items():
        if service["role"] not in {"api", "gateway", "controller"}:
            continue
        instance = service["instance_id"]
        observed = runner.ssm(
            instance,
            "pid=$(systemctl show -p MainPID --value sema-stage.service) && "
            'sha256sum "/proc/$pid/exe"',
            timeout=40,
            wait_timeout=45,
        ).split()
        if not observed or not re.fullmatch(r"[0-9a-f]{64}", observed[0]):
            raise RuntimeError(f"could not attest the running release on {name}")
        releases[name] = {"instance_id": instance, "sha256": observed[0]}
    if not releases:
        raise RuntimeError("no serving roles returned by the retained stack")
    return releases


def extend_registration(registry, registration, deadline):
    """Move a kept run's registered deadline to at least deadline; return the updated row.

    Under the harness's own lock, with its atomic replace, so no harness write is lost.
    """
    with harness.locked(ROOT):
        state = json.loads(Path(registry).read_text())
        row = next(r for r in state["active_resources"] if r["id"] == registration["id"])
        if datetime.fromisoformat(row["deadline"]) < deadline:
            row["deadline"] = deadline.isoformat()
            harness.atomic(Path(registry), json.dumps(state, indent=2, ensure_ascii=False) + "\n")
        return dict(row)


# How long a kept stack's Nebius object-store key lives: until the operator tears down, but
# never forever (a forgotten stack's key still dies).
KEPT_KEY_LIFETIME_S = 7 * 24 * 3600


# A teardown that fails for a reason other than the connection or credentials is retried this
# many times before the run is left registered for a person to finish.
TEARDOWN_TRIES = 3


def suite_log(message):
    """One line of progress on stderr."""
    print(f"staging: {message}", file=sys.stderr, flush=True)


def teardown_until_verified(staging, *, pause=None, log=None, prompt=None):
    """Tear down until the listings are empty; the run stays registered until then.

    Before each attempt AWS must answer with working credentials: while it does not, this
    waits with backoff and says how to sign in again. A failure caused by the connection or
    credentials is retried as long as it takes; any other failure up to TEARDOWN_TRIES times.
    Typing `later` stops, leaving the run registered for --attach --teardown-only; `keys`
    enters fresh temporary credentials for this process when no profile can refresh them.
    """
    log = log or suite_log
    pause = pause or answer_within
    prompt = prompt or refresh_static_credentials
    attempts, other_failures, wait_round = [], 0, 0
    while True:
        while problem := staging.aws_problem():
            log(f"teardown waits: {problem}. {credential_hint(problem)}")
            answer = pause(backoff(wait_round, first=10, most=120))
            wait_round += 1
            if answer == "later":
                return deferred(attempts)
            if answer == "keys":
                prompt()
        result = staging.down()
        errors = result.get("errors") or []
        attempts.append(
            {
                "verified_empty": result["verified_empty"],
                "verified_cleanup": result.get("verified_cleanup", result["verified_empty"]),
                "errors": errors[:5],
            }
        )
        if result.get("verified_cleanup", result["verified_empty"]):
            return {**result, "attempts": attempts}
        cause = staging.aws_problem() or any(
            connectivity_error(e) or credentials_expired(e) for e in errors
        )
        if not cause:
            other_failures += 1
            if other_failures >= TEARDOWN_TRIES:
                log(f"teardown failed {other_failures} times for a reason other than the network")
                return {**result, "attempts": attempts}
        wait = backoff(len(attempts) - 1, first=15, most=300)
        log(f"teardown not verified ({len(errors)} errors); trying again in {wait:.0f} s")
        if pause(wait) == "later":
            return {**deferred(attempts), **result, "deferred": True}


def deferred(attempts):
    """A teardown the operator chose to finish later: unverified, so still registered."""
    return {"verified_empty": False, "deferred": True, "attempts": attempts}


def credential_hint(problem):
    """How the operator gets working credentials back, without naming any value."""
    if "credentials" not in problem:
        return "Waiting for the network; press Enter to check now, or type later to stop."
    profile = os.environ.get("AWS_PROFILE")
    if profile:
        return (
            f"Run `aws login --profile {profile}` (or `aws sso login --profile {profile}`) in "
            "another terminal; press Enter to check now, or type later to stop."
        )
    return (
        "These are static temporary credentials: type keys to enter fresh ones (masked), "
        "or later to stop and keep the run registered."
    )


def refresh_static_credentials():
    """Read fresh temporary credentials into this process's environment only (masked)."""
    values = {
        name: getpass.getpass(f"{name}: ").strip()
        for name in ("AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AWS_SESSION_TOKEN")
    }
    if all(values.values()):
        os.environ.update(values)


if __name__ == "__main__":
    main()
