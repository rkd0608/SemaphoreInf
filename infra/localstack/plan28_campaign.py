"""Validate the Plan 28 campaign draft and dispatch its available local rehearsal."""

import argparse
import copy
import hashlib
import json
import os
import subprocess
from pathlib import Path

from pilot_evidence import append_campaign
from plan28_closeout import join_closeout, join_windows
from plan28_database import database_receipt
from plan28_delivery import DELIVERY_CHECKS, delivery_receipt, deploy_timing_receipt
from plan28_faults import fault_receipt
from plan28_lifecycle import LIFECYCLE_CHECKS, lifecycle_receipt
from plan28_load import load_receipt
from plan28_models import join_model_run
from plan28_product import PRODUCT_CHECKS, PRODUCT_SCOPES, product_receipt
from plan28_rs01 import rs01_receipt
from plan28_sessions import session_receipt
from plan28_staging import OPEN_ASSERTIONS, STAGING_CASES, join_staging_result, staging_pin

ROOT = Path(__file__).resolve().parents[2]
DRAFT = ROOT / "docs/plan/28-campaign-draft-20261130.json"
CASE_PHASES = {
    "P28-PF": "preflight",
    "P28-PRODUCT": "product_identity",
    "P28-SEC": "security",
    "P28-DELIVERY": "delivery",
    "P28-SESSION": "session_path",
    "P28-RECYCLE": "recycle",
    "P28-CAPACITY": "capacity_economics",
    "P28-LOAD": "load",
    "P28-FAULT": "faults",
    "P28-SOAK": "sustained_serving",
    "P28-CLOSE": "closeout",
    "P25-D4": "release_prerequisite",
    "P25-IDLE-TX": "release_prerequisite",
}
PREPARED_SCOPE = {
    "P28-DELIVERY": "Scoped import, upload, retry and placement checks for local prepared content",
    "P28-SESSION": "One granted WebSocket Echo session through the gateway",
    "P28-RECYCLE": "Pinned session lineage across a verified new replica generation",
    "P28-CAPACITY": "One unambiguous readiness join; full warm eligibility is unknown",
    "P28-CLOSE": "One local session reconciled to usage with raw observations and cleanup checks",
}
LOAD_SCOPE = (
    "Local typed admission refusals, breaker recovery, lease renewal and WebSocket rollout pins"
)


def compile_draft(raw):
    """Keep every required case and its hosted verdict visible in the campaign report."""
    draft = json.loads(raw)
    if (
        not isinstance(draft, dict)
        or type(draft.get("schema_version")) is not int
        or draft["schema_version"] != 1
        or draft.get("kind") != "combined-campaign-draft"
        or draft.get("launch_ready") is not False
    ):
        raise ValueError("Expected an unlaunchable Plan 28 campaign draft at schema version 1")
    cases = draft.get("cases")
    if not isinstance(cases, list) or any(not isinstance(case, dict) for case in cases):
        raise ValueError("Campaign cases must be a list of objects")
    if [(case.get("id"), case.get("phase")) for case in cases] != list(CASE_PHASES.items()):
        raise ValueError("Campaign must include every required case once, in phase order")
    campaign_sha256 = hashlib.sha256(raw).hexdigest()
    report = {
        "schema_version": 1,
        "campaign_sha256": campaign_sha256,
        "launch_ready": False,
        "staging_slice_pin": staging_pin(campaign_sha256),
        "cases": [],
    }
    for case in cases:
        assertions = case.get("assertions")
        if (
            not isinstance(assertions, list)
            or not assertions
            or any(not isinstance(text, str) or not text.strip() for text in assertions)
        ):
            raise ValueError(f"{case['id']} needs explicit campaign assertions")
        if case.get("hosted_result") is not None:
            raise ValueError(f"{case['id']} cannot supply hosted results in a draft")
        case_id = case["id"]
        if case_id in PREPARED_SCOPE:
            local = {
                "status": "pending",
                "adapter": "prepared-cpu",
                "scope": PREPARED_SCOPE[case_id],
            }
            if case_id == "P28-DELIVERY":
                if assertions != list(DELIVERY_CHECKS):
                    raise ValueError(
                        "P28-DELIVERY assertions must match their local receipt checks"
                    )
                local["checks"] = [
                    {
                        "assertion": assertion,
                        "scope": scope,
                        "status": "pending" if tests else "blocked",
                    }
                    for assertion, (scope, tests) in DELIVERY_CHECKS.items()
                ]
            elif case_id in LIFECYCLE_CHECKS:
                scopes = LIFECYCLE_CHECKS[case_id]
                if not scopes.keys() <= set(assertions):
                    raise ValueError(
                        f"{case_id} assertions must match their local lifecycle checks"
                    )
                local["checks"] = [
                    {
                        "assertion": assertion,
                        "scope": scopes.get(assertion, "Additional campaign evidence required"),
                        "status": "pending" if assertion in scopes else "blocked",
                    }
                    for assertion in assertions
                ]
        elif case_id == "P28-LOAD":
            local = {"status": "pending", "adapter": "admission-rollout", "scope": LOAD_SCOPE}
        elif case_id in PRODUCT_SCOPES:
            local = {
                "status": "pending",
                "adapter": "product-security",
                "scope": PRODUCT_SCOPES[case_id],
                "checks": [
                    {"id": name, "scope": scope, "status": "pending"}
                    for name, (_, _, scope) in PRODUCT_CHECKS[case_id].items()
                ],
            }
        else:
            local = {"status": "blocked", "reason": "No local adapter is wired for this case"}
        entry = {
            "id": case_id,
            "phase": case["phase"],
            "assertions": assertions,
            "local_rehearsal": local,
            "hosted": {"status": "blocked", "reason": "Campaign is still a draft"},
        }
        if case_id in STAGING_CASES:
            entry["staging_slice"] = {
                "workloads": [
                    {"name": name, "scope": scope, "status": "pending"}
                    for name, (scope, _) in STAGING_CASES[case_id].items()
                ],
                "open_assertions": OPEN_ASSERTIONS[case_id],
            }
        report["cases"].append(entry)
    return report


def _completed_run(out, *, exit_code="0"):
    runs = list(out.glob("sema-public-import-verification.*"))
    if len(runs) != 1 or not runs[0].is_dir():
        raise ValueError("Local runner did not produce exactly one results directory")
    run = runs[0]
    if (run / "exit-code").read_text().strip() != exit_code:
        raise ValueError("Local runner did not complete successfully")
    return run


def prepared_receipt(out):
    """Require a new worker run with a captured lineage join and verified cleanup."""
    run = _completed_run(out)
    files = {
        name: (run / name).read_bytes()
        for name in (
            "collector-rehearsal.json",
            "worker-cleanup.json",
            "registry-cleanup.json",
            "runtime-pins.json",
            "source-before.json",
            "worker-resources.jsonl",
        )
    }
    collector = json.loads(files["collector-rehearsal.json"])
    cleanup = json.loads(files["worker-cleanup.json"])
    registry = json.loads(files["registry-cleanup.json"])
    runtime = json.loads(files["runtime-pins.json"])
    if (
        collector.get("collector_executed") is not True
        or collector.get("joined_recycle_samples") != 1
        or "warm_hit_rate" not in collector
        or collector["warm_hit_rate"] is not None
        or cleanup.get("clean") is not True
        or cleanup.get("allocations_checked") != 19
        or cleanup.get("worker_pids_checked") != 19
        or cleanup.get("gateway_pids_checked") != 2
        or cleanup.get("controller_pids_checked") != 2
        or cleanup.get("load_pids_checked") != 2
        or cleanup.get("database_dirs_checked") != 4
        or cleanup.get("database_pids_checked") != 4
        or registry.get("clean") is not True
        or runtime.get("cpu_only") is not True
        or not json.loads(files["source-before.json"])
    ):
        raise ValueError(
            "Prepared CPU receipt lacks the expected runtime, lineage or cleanup evidence"
        )
    hashes = {name: hashlib.sha256(content).hexdigest() for name, content in files.items()}
    checks = delivery_receipt(run, hashes)
    lifecycle = lifecycle_receipt(run, hashes)
    timing = deploy_timing_receipt(run, hashes)
    sessions = {
        protocol: session_receipt(run, hashes, protocol)
        for protocol in ("websocket", "http_stream")
    }
    faults = fault_receipt(run, hashes)
    rs01 = rs01_receipt(run, hashes)
    database = database_receipt(run, hashes)
    if timing["base_image"] != runtime.get("image") or timing["registry"] != registry.get(
        "registry"
    ):
        raise ValueError("Prepared deploy does not match its runtime or disposable registry pins")
    try:
        workers = {
            json.loads(line)["allocation_id"]
            for line in files["worker-resources.jsonl"].splitlines()
        }
    except (KeyError, TypeError) as error:
        raise ValueError("Malformed prepared worker resource records") from error
    expected_workers = {
        lifecycle["allocation_id"],
        timing["allocation_id"],
        timing["redeployments"]["changed"]["allocation_id"],
    }
    for comparison in sessions.values():
        expected_workers.update(comparison["allocations"])
    expected_workers.update(faults["allocations"])
    expected_workers.update(rs01["allocations"])
    expected_workers.update(database["allocations"])
    if len(workers) != 19 or workers != expected_workers:
        raise ValueError("Prepared CPU cleanup does not cover the exact timed workers")
    return {
        "directory": run.name,
        "sha256": hashes,
        "delivery_checks": checks,
        "lifecycle": lifecycle,
        "deploy_timing": timing,
        "session_comparison": sessions,
        "worker_path_faults": faults,
        "worker_kill_load": rs01,
        "database_failover": database,
    }


def run_prepared(report, out):
    """Run the existing owned-resource wrapper in a distinct evidence directory."""
    return _run_rehearsal(report, out, adapter="prepared-cpu")


def run_local_campaign(report, out):
    """Run the implemented local slices in order and retain every scoped verdict."""
    out.mkdir(mode=0o700)
    passed = True
    for adapter in ("product-security", "prepared-cpu", "admission-rollout"):
        section = copy.deepcopy(report)
        successful = _run_rehearsal(section, out / adapter, adapter=adapter)
        for case, observed in zip(report["cases"], section["cases"], strict=True):
            if observed["local_rehearsal"].get("adapter") == adapter:
                case["local_rehearsal"] = observed["local_rehearsal"]
        for key, value in section.items():
            if key.endswith(("_receipt", "_error")):
                report[key] = value
        passed = passed and successful
        state = json.loads((ROOT / "docs/context/CONTINUATION_STATE.json").read_bytes())
        if state.get("active_resources") or state.get("safe_to_handoff") is not True:
            report["local_campaign_stop"] = {
                "after": adapter,
                "reason": "Local resource cleanup remains unresolved",
            }
            passed = False
        with (out / "campaign-report.json").open("w", encoding="utf-8") as handle:
            json.dump(report, handle, indent=2)
            handle.write("\n")
        if "local_campaign_stop" in report:
            break
    return passed


def _run_rehearsal(report, out, *, adapter):
    out.mkdir(mode=0o700)
    env = {
        key: os.environ[key]
        for key in (
            "HOME",
            "PATH",
            "LANG",
            "LC_ALL",
            "CODEX_THREAD_ID",
            "DOCKER_CONTEXT",
            "DOCKER_CONFIG",
            "GOPATH",
            "GOTOOLCHAIN",
            "SEMA_LOCAL_PG_BIN",
            "SEMA_LOCAL_MINIO_BIN",
            "SEMA_VERIFY_GO_CACHE",
            "SEMA_VERIFY_PRIVATE_MINIO",
        )
        if key in os.environ
    }
    prepared, product = adapter == "prepared-cpu", adapter == "product-security"
    env.update(
        SEMA_VERIFY_PREPARED_CPU="1" if prepared else "0",
        SEMA_VERIFY_LOAD="1" if adapter == "admission-rollout" else "0",
        SEMA_VERIFY_PRODUCT="1" if product else "0",
        SEMA_VERIFY_SCRATCH_ROOT=str(out),
    )
    evidence = {
        "prepared-cpu": "prepared_cpu",
        "admission-rollout": "load_rehearsal",
        "product-security": "product_rehearsal",
    }[adapter]
    status = "passed"
    checks = {}
    try:
        if prepared or product:
            endpoint = subprocess.check_output(
                ["docker", "context", "inspect", "--format", "{{.Endpoints.docker.Host}}"],
                cwd=ROOT,
                env=env,
                text=True,
            ).strip()
            if not endpoint.startswith("unix:///"):
                raise ValueError("The rehearsal requires a local Unix Docker endpoint")
        process = subprocess.run(
            ["bash", "tools/verify_public_import_jobs.sh"], cwd=ROOT, env=env, check=not product
        )
        if product:
            if process.returncode not in (0, 1):
                raise ValueError(f"Product rehearsal exited {process.returncode}")
            run = _completed_run(out, exit_code=str(process.returncode))
            if not (run / "product-source-verified").is_file():
                raise ValueError("Product rehearsal source verification did not complete")
            receipt = product_receipt(run)
            checks = receipt["cases"]
            if process.returncode == 1:
                status = "failed"
        elif prepared:
            receipt = prepared_receipt(out)
            checks = {"P28-DELIVERY": receipt["delivery_checks"]}
        else:
            receipt = load_receipt(_completed_run(out))
        report[evidence + "_receipt"] = receipt
    except (OSError, subprocess.CalledProcessError, ValueError) as error:
        status = "failed"
        report[evidence + "_error"] = str(error)
    passed = status == "passed"
    for case in report["cases"]:
        local = case["local_rehearsal"]
        if local.get("adapter") != adapter:
            continue
        local["status"] = status
        if prepared and case["id"] == "P28-DELIVERY":
            if status == "passed":
                local["checks"] = checks[case["id"]]
            else:
                for row in local["checks"]:
                    row["status"] = "blocked"
        if prepared and case["id"] in LIFECYCLE_CHECKS:
            for row in local["checks"]:
                if row["status"] == "pending":
                    row["status"] = "passed" if status == "passed" else "blocked"
            if status == "passed" and any(row["status"] == "blocked" for row in local["checks"]):
                local["status"] = "blocked"
        if product:
            local["checks"] = checks.get(case["id"], local["checks"])
            outcomes = {row["status"] for row in local["checks"]}
            if outcomes == {"passed"}:
                local["status"] = "passed"
            else:
                local["status"] = "failed" if not checks or "failed" in outcomes else "blocked"
                for row in local["checks"]:
                    if row["status"] == "pending":
                        row["status"] = "blocked"
            passed = passed and local["status"] == "passed"
    with (out / "campaign-report.json").open("x", encoding="utf-8") as handle:
        json.dump(report, handle, indent=2)
        handle.write("\n")
    return passed


def main():
    """Print draft verdicts, join a staging receipt or run a local rehearsal."""
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--draft", type=Path, default=DRAFT)
    mode = parser.add_mutually_exclusive_group()
    mode.add_argument(
        "--run-local",
        type=Path,
        metavar="NEW_RESULTS_DIRECTORY",
        help="Run the implemented product, prepared-worker and load slices sequentially",
    )
    mode.add_argument(
        "--run-prepared-cpu",
        type=Path,
        metavar="NEW_RESULTS_DIRECTORY",
        help="Run the local prepared-worker rehearsal and save its campaign report",
    )
    mode.add_argument(
        "--run-load",
        type=Path,
        metavar="NEW_RESULTS_DIRECTORY",
        help="Run the local admission and rollout rehearsal and save its campaign report",
    )
    mode.add_argument(
        "--run-product",
        type=Path,
        metavar="NEW_RESULTS_DIRECTORY",
        help="Run local product, identity and security fixtures and save their verdicts",
    )
    mode.add_argument(
        "--staging-result", type=Path, help="Join an existing staging receipt offline"
    )
    mode.add_argument(
        "--model-result", type=Path, help="Join original native LLM benchmark results offline"
    )
    mode.add_argument(
        "--closeout-result", type=Path, help="Reconcile original native suite raw loads offline"
    )
    mode.add_argument(
        "--window-result",
        nargs=3,
        metavar=("PLAN", "RESULT", "WORK"),
        type=Path,
        action="append",
        help="Reconcile one bounded campaign window; repeat for each completed window",
    )
    parser.add_argument("--closeout-plan", type=Path, help="Exact suite plan for closeout")
    parser.add_argument("--closeout-work", type=Path, help="Native suite artifact directory")
    parser.add_argument("--model-plan", type=Path, help="Exact frozen suite plan for model results")
    parser.add_argument("--model-work", type=Path, help="Directory holding native model artifacts")
    parser.add_argument("--staging-plan", type=Path, help="Exact frozen plan for --staging-result")
    parser.add_argument(
        "--rds-failover-receipt", type=Path, help="Independent RDS evidence for the database fault"
    )
    parser.add_argument("--pilot-result", type=Path, help="Existing original pilot result.json")
    parser.add_argument("--pilot-attempt", help="Append these verified receipts under this ID")
    args = parser.parse_args()
    native_paths = args.window_result or []
    if args.closeout_result is not None:
        native_paths = [(args.closeout_plan, args.closeout_result, args.closeout_work)]
    if args.model_result is not None:
        native_paths = [(args.model_plan, args.model_result, args.model_work)]
    if (args.pilot_result is None) != (args.pilot_attempt is None):
        parser.error("--pilot-result and --pilot-attempt must be supplied together")
    if args.pilot_result is not None and not native_paths:
        parser.error("Pilot appends require --window-result, --closeout-result, or --model-result")
    if any((args.closeout_result, args.closeout_plan, args.closeout_work)) and not all(
        (args.closeout_result, args.closeout_plan, args.closeout_work)
    ):
        parser.error(
            "--closeout-result, --closeout-plan and --closeout-work must be supplied together"
        )
    if (args.staging_plan is None) != (args.staging_result is None):
        parser.error("--staging-plan and --staging-result must be supplied together")
    if args.rds_failover_receipt is not None and args.staging_result is None:
        parser.error("--rds-failover-receipt requires a staging result")
    if any((args.model_result, args.model_plan, args.model_work)) and not all(
        (args.model_result, args.model_plan, args.model_work)
    ):
        parser.error("--model-result, --model-plan and --model-work must be supplied together")
    try:
        report = compile_draft(args.draft.read_bytes())
        receipts = [
            (plan, result, work, plan.read_bytes(), result.read_bytes())
            for plan, result, work in native_paths
        ]
        if args.closeout_result is not None:
            _, _, work, plan_raw, result_raw = receipts[0]
            join_closeout(report, plan_raw, result_raw, work)
        if args.window_result is not None:
            join_windows(
                report,
                [(plan_raw, result_raw, work) for _, _, work, plan_raw, result_raw in receipts],
            )
        if args.model_result is not None:
            _, _, work, plan_raw, result_raw = receipts[0]
            join_model_run(report, plan_raw, result_raw, work)
        if args.staging_result is not None:
            join_staging_result(
                report,
                args.staging_plan.read_bytes(),
                args.staging_result.read_bytes(),
                failover_raw=args.rds_failover_receipt.read_bytes()
                if args.rds_failover_receipt is not None
                else None,
            )
        result_dir = args.run_local or args.run_prepared_cpu or args.run_load or args.run_product
        if result_dir is None:
            if args.pilot_result is not None:
                append_campaign(args.pilot_result, args.pilot_attempt, report, receipts)
            print(json.dumps(report, indent=2))
            return 0
        directory = result_dir.resolve()
        if args.run_local:
            passed = run_local_campaign(report, directory)
            print(directory / "campaign-report.json")
            return 0 if passed else 1
        passed = (
            run_prepared(report, directory)
            if args.run_prepared_cpu is not None
            else _run_rehearsal(
                report,
                directory,
                adapter="admission-rollout" if args.run_load else "product-security",
            )
        )
    except (OSError, ValueError) as error:
        parser.exit(2, f"{error}\n")
    print(directory / "campaign-report.json")
    return 0 if passed else 1


if __name__ == "__main__":
    raise SystemExit(main())
