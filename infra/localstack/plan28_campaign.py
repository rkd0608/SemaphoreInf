"""Validate the Plan 28 campaign draft and dispatch its available local rehearsal."""

import argparse
import hashlib
import json
import os
import subprocess
from pathlib import Path

from plan28_load import load_receipt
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
    "P28-DELIVERY": "Versioned MinIO upload and prepared content on a local CPU worker",
    "P28-SESSION": "One granted WebSocket Echo session through the gateway",
    "P28-RECYCLE": "Pinned session lineage across a verified new replica generation",
    "P28-CAPACITY": "One unambiguous readiness join; full warm eligibility is unknown",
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
        elif case_id == "P28-LOAD":
            local = {"status": "pending", "adapter": "admission-rollout", "scope": LOAD_SCOPE}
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


def _completed_run(out):
    runs = list(out.glob("sema-public-import-verification.*"))
    if len(runs) != 1 or not runs[0].is_dir():
        raise ValueError("Local runner did not produce exactly one results directory")
    run = runs[0]
    if (run / "exit-code").read_text().strip() != "0":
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
            "runtime-pins.json",
            "source-before.json",
        )
    }
    collector = json.loads(files["collector-rehearsal.json"])
    cleanup = json.loads(files["worker-cleanup.json"])
    runtime = json.loads(files["runtime-pins.json"])
    if (
        collector.get("collector_executed") is not True
        or collector.get("joined_recycle_samples") != 1
        or "warm_hit_rate" not in collector
        or collector["warm_hit_rate"] is not None
        or cleanup.get("clean") is not True
        or cleanup.get("allocations_checked") != 1
        or cleanup.get("worker_pids_checked") != 1
        or runtime.get("cpu_only") is not True
        or not json.loads(files["source-before.json"])
    ):
        raise ValueError(
            "Prepared CPU receipt lacks the expected runtime, lineage or cleanup evidence"
        )
    return {
        "directory": run.name,
        "sha256": {name: hashlib.sha256(content).hexdigest() for name, content in files.items()},
    }


def run_prepared(report, out):
    """Run the existing owned-resource wrapper in a distinct evidence directory."""
    return _run_rehearsal(report, out, prepared=True)


def _run_rehearsal(report, out, *, prepared):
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
        )
        if key in os.environ
    }
    env.update(
        SEMA_VERIFY_PREPARED_CPU="1" if prepared else "0",
        SEMA_VERIFY_LOAD="0" if prepared else "1",
        SEMA_VERIFY_SCRATCH_ROOT=str(out),
    )
    adapter = "prepared-cpu" if prepared else "admission-rollout"
    evidence = "prepared_cpu" if prepared else "load_rehearsal"
    status = "passed"
    try:
        if prepared:
            endpoint = subprocess.check_output(
                ["docker", "context", "inspect", "--format", "{{.Endpoints.docker.Host}}"],
                cwd=ROOT,
                env=env,
                text=True,
            ).strip()
            if not endpoint.startswith("unix:///"):
                raise ValueError("Prepared CPU rehearsal requires a local Unix Docker endpoint")
        subprocess.run(
            ["bash", "tools/verify_public_import_jobs.sh"], cwd=ROOT, env=env, check=True
        )
        report[evidence + "_receipt"] = (
            prepared_receipt(out) if prepared else load_receipt(_completed_run(out))
        )
    except (OSError, subprocess.CalledProcessError, ValueError) as error:
        status = "failed"
        report[evidence + "_error"] = str(error)
    for case in report["cases"]:
        if case["local_rehearsal"].get("adapter") == adapter:
            case["local_rehearsal"]["status"] = status
    with (out / "campaign-report.json").open("x", encoding="utf-8") as handle:
        json.dump(report, handle, indent=2)
        handle.write("\n")
    return status == "passed"


def main():
    """Print draft verdicts, join a staging receipt or run a local rehearsal."""
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--draft", type=Path, default=DRAFT)
    mode = parser.add_mutually_exclusive_group()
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
        "--staging-result", type=Path, help="Join an existing staging receipt offline"
    )
    parser.add_argument("--staging-plan", type=Path, help="Exact frozen plan for --staging-result")
    parser.add_argument(
        "--rds-failover-receipt", type=Path, help="Independent RDS evidence for the database fault"
    )
    args = parser.parse_args()
    if (args.staging_plan is None) != (args.staging_result is None):
        parser.error("--staging-plan and --staging-result must be supplied together")
    if args.rds_failover_receipt is not None and args.staging_result is None:
        parser.error("--rds-failover-receipt requires a staging result")
    try:
        report = compile_draft(args.draft.read_bytes())
        if args.staging_result is not None:
            join_staging_result(
                report,
                args.staging_plan.read_bytes(),
                args.staging_result.read_bytes(),
                failover_raw=args.rds_failover_receipt.read_bytes()
                if args.rds_failover_receipt is not None
                else None,
            )
        result_dir = args.run_prepared_cpu or args.run_load
        if result_dir is None:
            print(json.dumps(report, indent=2))
            return 0
        directory = result_dir.resolve()
        passed = (
            run_prepared(report, directory)
            if args.run_prepared_cpu is not None
            else _run_rehearsal(report, directory, prepared=False)
        )
    except (OSError, ValueError) as error:
        parser.exit(2, f"{error}\n")
    print(directory / "campaign-report.json")
    return 0 if passed else 1


if __name__ == "__main__":
    raise SystemExit(main())
