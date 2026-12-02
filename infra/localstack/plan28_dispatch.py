"""Freeze the supported native campaign schedule without creating infrastructure."""

import copy
import hashlib
import json
import re
from pathlib import Path

from plan28_staging import plan_digest

# These are scoped adapters, not proof of every assertion in each campaign row.
ADAPTERS = {
    "P28-PRODUCT": ("team", "console", "tenants"),
    "P28-DELIVERY": ("cold-start",),
    "P28-SESSION": ("bench-echo", "bench-llm"),
    "P28-RECYCLE": ("bench-recycle", "bench-llm-recycle"),
    "P28-CAPACITY": ("bench-capacity",),
    "P28-LOAD": ("cm-01-burst", "cm-04-ramp", "rollout"),
    "P28-SOAK": ("bench-llm-soak",),
    "P28-FAULT": ("worker-kill", "gateway-restart", "controller-restart", "postgres-restart"),
}
GPU_WINDOWS = {
    "comparison": {case: ADAPTERS[case] for case in ("P28-SESSION",)},
    "recycle": {case: ADAPTERS[case] for case in ("P28-RECYCLE",)},
    "capacity": {case: ADAPTERS[case] for case in ("P28-CAPACITY",)},
    "soak": {case: ADAPTERS[case] for case in ("P28-SOAK",)},
}
CPU_WINDOWS = {
    "cpu-product-load": {
        "P28-PRODUCT": ADAPTERS["P28-PRODUCT"],
        "P28-DELIVERY": (
            *ADAPTERS["P28-DELIVERY"],
            "prepared-delivery",
            "public-prepared-delivery",
        ),
        "P28-SESSION": ("webrtc-steady",),
        "P28-LOAD": ADAPTERS["P28-LOAD"],
    },
    "cpu-fault": {"P28-FAULT": ADAPTERS["P28-FAULT"]},
}
CAMPAIGN_WINDOWS = {
    "cpu-product-load": CPU_WINDOWS["cpu-product-load"],
    **GPU_WINDOWS,
    "cpu-fault": CPU_WINDOWS["cpu-fault"],
}
BOOTSTRAP_CASES = {"P25-IDLE-TX"}
BLOCKED_CASES = ["P28-PF", "P28-SEC", "P28-CLOSE", "P25-D4"]
CLIENT_SOURCES = {
    "infra/validation/bench_client.py",
    "infra/terraform/bench-client/main.tf",
    "infra/terraform/bench-client/variables.tf",
    "infra/terraform/bench-client/.terraform.lock.hcl",
}
ADMISSION_RUNS = {
    "d4-e": (
        "L1 paired throughput",
        ("l1-control/l1-admission-load.json", "l1-notify/l1-admission-load.json"),
    ),
    "d4-g": ("F5 full waiter storm", ("f5-waiter-storm.json",)),
    "d4-h": (
        "C2, queue invariants and idle-role protection",
        (
            "d4-release-latency.json",
            "c2-concurrency-invariants.json",
            "role-default.log",
            "role-migration.log",
            "functionality.log",
        ),
    ),
}


def admission_evidence(plan, index_path):
    """Compare the completed local runs with a candidate's build and migration pins."""
    index_bytes = index_path.read_bytes()
    index = json.loads(index_bytes)
    release_sources = {
        **plan.get("source_provenance", {}),
        **{name: sha for name, sha in plan["sources"].items() if name.endswith(".sql")},
    }
    selected = index.get("campaign_runs", {})
    if not isinstance(selected, dict) or not selected.keys() <= ADMISSION_RUNS.keys():
        raise ValueError("Invalid admission runs selected for the campaign")
    runs = {}
    for proof, (scope, observations) in ADMISSION_RUNS.items():
        run = selected.get(proof, proof)
        entry = index[run]
        sources_path = next(
            (Path(name) for name in entry["raw_sha256"] if Path(name).name == "source-before.json"),
            None,
        )
        if sources_path is None:
            raise ValueError(f"Missing source snapshot for local admission run {run}")
        required = {str(sources_path.parent / name) for name in (*observations, "result.json")}
        if not required <= entry["raw_sha256"].keys():
            raise ValueError(f"Incomplete observations for local admission run {run}")
        for name, expected in entry["raw_sha256"].items():
            path = Path(name)
            if hashlib.sha256(path.read_bytes()).hexdigest() != expected:
                raise ValueError(f"Local admission evidence drift: {path}")
        sources = json.loads(sources_path.read_bytes())
        result = json.loads(sources_path.with_name("result.json").read_bytes())
        if (
            result != entry["result"]
            or result["exit_code"] != 0
            or result["clean"] is not True
            or result["changed"] != []
            or not sources
            or len(sources) != result["sources"]
        ):
            raise ValueError(f"Invalid completed local admission run: {run}")
        # Release packers omit test sources. The indexed run still attests to their identities.
        compared = {name: sha for name, sha in sources.items() if not name.endswith("_test.go")}
        missing = sorted(compared.keys() - release_sources.keys())
        changed = sorted(
            name
            for name in compared.keys() & release_sources.keys()
            if compared[name] != release_sources[name]
        )
        runs[proof] = {
            "run": run,
            "scope": scope,
            "source_snapshot_sha256": entry["raw_sha256"][str(sources_path)],
            "status": "local_source_match" if compared and not (missing or changed) else "drift",
            "missing_release_pins": missing,
            "changed_release_sources": changed,
        }
    return {"index_sha256": hashlib.sha256(index_bytes).hexdigest(), "runs": runs}


def validate_dispatch(plan):
    """Require exact single-attempt ordering, bounded windows and retained resources."""
    from gpu_workers import LLM_SOAK_INTERVAL_MS, LLM_SOAK_SESSION_S, LLM_SOAK_SESSIONS
    from workloads import LOAD_STOP_GRACE_S, WORKLOADS, planned_load_seconds

    pin = plan.get("plan28_dispatch")
    if not isinstance(pin, dict) or plan.get("kind") != "aws-staging-suite":
        raise ValueError("Combined dispatch needs a native suite and frozen schedule")
    if any(
        key in plan for key in ("plan28_staging_slice", "bench", "r8_observation", "r7_retention")
    ):
        raise ValueError("Combined dispatch cannot mix other campaign protocols")
    if plan.get("plan_sha256") != plan_digest(plan):
        raise ValueError("Combined plan digest mismatch")
    if (
        type(plan.get("maximum_attempts")) is not int
        or plan["maximum_attempts"] != 1
        or plan.get("no_retries") is not True
    ):
        raise ValueError("Combined dispatch requires one attempt and no retries")
    if pin.get("keep") is not True or pin.get("schema_version") != 1:
        raise ValueError("Combined dispatch requires retained infrastructure")
    if not isinstance(pin.get("campaign_sha256"), str) or not re.fullmatch(
        r"[0-9a-f]{64}", pin["campaign_sha256"]
    ):
        raise ValueError("Combined dispatch needs the exact draft digest")
    if pin.get("blocked_cases") != BLOCKED_CASES:
        raise ValueError("Combined dispatch must preserve every unsupported case")
    window = pin.get("window", "combined")
    if not isinstance(window, str) or (window != "combined" and window not in CAMPAIGN_WINDOWS):
        raise ValueError("Unknown campaign window")
    selected = ADAPTERS if window == "combined" else CAMPAIGN_WINDOWS[window]
    cpu_only = window in CPU_WINDOWS
    phases = pin.get("phases")
    if (
        not isinstance(phases, list)
        or any(not isinstance(p, dict) for p in phases)
        or [p.get("case") for p in phases] != list(selected)
    ):
        raise ValueError("Combined phases must follow the frozen measurement-before-fault order")
    budgets = {}
    for phase in phases:
        rows = phase.get("workloads")
        if (
            not isinstance(rows, list)
            or any(not isinstance(r, dict) for r in rows)
            or [r.get("name") for r in rows] != list(selected[phase["case"]])
        ):
            raise ValueError("Combined phase must select its exact supported workloads")
        for row in rows:
            name, seconds = row["name"], row.get("budget_s")
            if name not in WORKLOADS or type(seconds) is not int or seconds <= 0:
                raise ValueError("Each registered workload needs an explicit positive window")
            budgets[name] = seconds
    soak_load = planned_load_seconds(
        sessions=LLM_SOAK_SESSIONS,
        concurrency=1,
        session_seconds=LLM_SOAK_SESSION_S,
        arrival_interval_ms=LLM_SOAK_INTERVAL_MS,
    )
    if "bench-llm-soak" in budgets and budgets["bench-llm-soak"] <= soak_load + LOAD_STOP_GRACE_S:
        raise ValueError(
            f"Model soak window must exceed its {soak_load:g}s load schedule "
            "to allow deployment, reuse and release"
        )
    setup, close = pin.get("setup_budget_s"), pin.get("closeout_budget_s")
    if any(type(n) is not int or n <= 0 for n in (setup, close)):
        raise ValueError("Setup and closeout need explicit positive windows")
    if setup + close + sum(budgets.values()) > plan["max_wall_clock_s"]:
        raise ValueError(
            "Combined schedule exceeds the native suite window; do not extend it silently"
        )
    capacity = plan["inputs"].get("capacity", {})
    if (
        capacity.get("gateway_count", 0) < 2
        or capacity.get("peak_worker_count") != 2
        or bool(capacity.get("nebius_gpu")) == cpu_only
    ):
        raise ValueError("Each window needs its selected placement, two gateways and two workers")
    if cpu_only and (plan["inputs"].get("nebius") or plan.get("gpu_count") != 0):
        raise ValueError("CPU/TURN windows require EC2 workers and a zero-GPU cost claim")
    if "bench-capacity" in budgets and "plan28_capacity" not in plan:
        raise ValueError("Combined dispatch needs frozen capacity controls")
    if window != "combined" and "bench-capacity" not in budgets and "plan28_capacity" in plan:
        raise ValueError("Only the capacity window may bind capacity controls")
    direct = "bench-echo" in budgets
    if pin.get("max_simultaneous_gpus") != (0 if cpu_only else 4 if direct else 2):
        raise ValueError("Freeze must count two platform GPUs and both raw GPUs when comparing")
    controls = pin.get("raw_controls", {})
    required_controls = {"bench-echo": "wss://", "bench-llm": "https://"} if direct else {}
    if not isinstance(controls, dict) or controls.keys() != required_controls.keys():
        raise ValueError("Freeze must declare exactly the selected window's raw controls")
    if cpu_only:
        if pin.get("load_client"):
            raise ValueError("CPU/TURN windows use the operator's compiled client and browser")
        return budgets
    endpoints = plan["inputs"].get("benchmark", {}).get("raw_endpoints", {})
    client = pin.get("load_client", {})
    if (
        not client.get("binary")
        or not isinstance(client.get("sha256"), str)
        or not re.fullmatch(r"[a-f0-9]{64}", client["sha256"])
        or plan.get("artifacts", {}).get(client["binary"]) != client.get("sha256")
    ):
        raise ValueError("Combined dispatch needs an artifact-pinned in-region client binary")
    if not CLIENT_SOURCES <= plan.get("sources", {}).keys():
        raise ValueError("Combined dispatch must pin the in-region client Terraform and runner")
    if (
        plan["inputs"].get("applied_standard_vcpu_quota", 0)
        < capacity.get("required_standard_vcpus", 0) + 2
    ):
        raise ValueError("Frozen vCPU quota must also cover the m6i.large load client")
    placement = plan["inputs"].get("nebius", {})
    resources = set()
    for name, scheme in required_controls.items():
        if not isinstance(endpoints.get(name), str) or not endpoints[name].startswith(scheme):
            raise ValueError("Combined comparison needs separate pinned echo and LLM endpoints")
        control = controls.get(name, {})
        if (
            control.get("endpoint") != endpoints[name]
            or control.get("gpu_count") != 1
            or control.get("provider") != "nebius"
            or not placement.get("project")
            or control.get("project") != placement["project"]
            or control.get("gpu_type") != placement.get("gpu", {}).get("type")
            or not isinstance(control.get("security_group"), str)
            or not control["security_group"]
            or not isinstance(control.get("ca_pem"), str)
            or "-----BEGIN CERTIFICATE-----" not in control["ca_pem"]
            or not isinstance(control.get("resource_id"), str)
            or not control["resource_id"]
            or control["resource_id"] in resources
        ):
            raise ValueError(
                "Each direct control needs its own same-project, same-GPU pinned resource"
            )
        resources.add(control["resource_id"])
    return budgets


def setup_load_client(runner):
    """Provision the pinned in-region client inside the already registered setup window."""
    import time

    import bench_client
    from staging_nebius import nebius_cli

    pin = runner.plan["plan28_dispatch"]
    binary = runner.artifacts / pin["load_client"]["binary"]
    if hashlib.sha256(binary.read_bytes()).hexdigest() != pin["load_client"]["sha256"]:
        raise ValueError("Frozen in-region client binary changed")

    def remaining():
        runner.check_clock()
        return max(1, runner.deadline - time.monotonic())

    class WindowShell:
        def run(self, argv, *, timeout=1800):
            return runner.cloud.run(argv, timeout=min(timeout, remaining()))

    controls = list(pin.get("raw_controls", {}).values())
    client = bench_client.up(
        runner.work,
        binary,
        None,
        raw_ca="\n".join(c["ca_pem"] for c in controls) or None,
        shell=WindowShell(),
    )
    client["raw_groups"] = list(dict.fromkeys(c["security_group"] for c in controls))
    (runner.work / bench_client.STATE_FILE).write_text(json.dumps(client, indent=2))
    for group in client["raw_groups"]:
        bench_client.admit_on_raw_container(
            lambda *args: nebius_cli(*args, timeout=min(30, remaining())), group, client["nat_cidr"]
        )
    return client


def bind_dispatch(plan, draft_raw, schedule, *, admission_index=None):
    """Bind explicit operator schedule to an already frozen native release, offline."""
    from plan28_campaign import compile_draft

    report = compile_draft(draft_raw)
    if plan.get("plan_sha256") != plan_digest(plan):
        raise ValueError("Base packet digest mismatch")
    bound = copy.deepcopy(plan)
    if "plan28_dispatch" in bound:
        raise ValueError("A combined plan is immutable; bind a fresh base packet")
    pin = {**copy.deepcopy(schedule), "campaign_sha256": hashlib.sha256(draft_raw).hexdigest()}
    if "local_admission_evidence" in pin:
        raise ValueError("Local admission evidence must come from a verified index")
    if admission_index is not None:
        pin["local_admission_evidence"] = admission_evidence(bound, admission_index)
    pin["blocked_cases"] = [
        c["id"]
        for c in report["cases"]
        if c["id"] not in ADAPTERS and c["id"] not in BOOTSTRAP_CASES
    ]
    bound.update(plan28_dispatch=pin, maximum_attempts=1, no_retries=True)
    if pin.get("window") in CPU_WINDOWS:
        from r7_authorization import budget

        # Prices are waived. Preserve the existing exact-plan, single-use approval path.
        bound.update(gpu_count=0, budget=budget(0))
    bound["plan_sha256"] = plan_digest(bound)
    validate_dispatch(bound)
    return bound


def dispatch_report(plan, result):
    """Preserve native failures and missing phases without promoting hosted assertions."""
    budgets = validate_dispatch(plan)
    if (
        result.get("plan_sha256") != plan["plan_sha256"]
        or result.get("run_id") != plan["inputs"]["run_id"]
    ):
        raise ValueError("Combined result differs from its frozen plan")
    rows = result.get("workloads", {})
    if list(rows) != list(budgets)[: len(rows)] or any("attempts" in row for row in rows.values()):
        raise ValueError("Combined receipt reordered or repeated workloads")
    window = plan["plan28_dispatch"].get("window", "combined")
    report_adapters = (
        ADAPTERS
        if window == "combined"
        else {
            **ADAPTERS,
            "P28-DELIVERY": CPU_WINDOWS["cpu-product-load"]["P28-DELIVERY"],
            "P28-SESSION": (*ADAPTERS["P28-SESSION"], "webrtc-steady"),
        }
    )
    return {
        "window": window,
        "plan_sha256": plan["plan_sha256"],
        "campaign_sha256": plan["plan28_dispatch"]["campaign_sha256"],
        "phases": [
            {
                "case": case,
                "scope": "native adapters only",
                "workloads": [
                    {
                        "name": name,
                        "native_status": (
                            rows.get(name, {}).get("status", "missing")
                            if name in budgets
                            else "outside_window"
                        ),
                        "release": rows.get(name, {}).get("release"),
                        "release_error": rows.get(name, {}).get("release_error"),
                    }
                    for name in names
                ],
            }
            for case, names in report_adapters.items()
        ],
        "blocked_cases": plan["plan28_dispatch"].get("blocked_cases", []),
        "bootstrap_checks": {
            "P25-IDLE-TX": result.get("idle_tx_default") or {"status": "missing"},
        },
        "rds_primary_transition": rows.get("postgres-restart", {})
        .get("steps", {})
        .get("fault", {})
        .get("rds_primary_transition", {"status": "missing"}),
        "local_admission_evidence": plan["plan28_dispatch"].get("local_admission_evidence"),
        "hosted_qualification": "blocked: scoped receipts require their case-specific validators",
    }


def main():
    """Write a new combined packet locally; never provision or authorize a launch."""
    import argparse

    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--plan", type=Path, required=True)
    parser.add_argument("--draft", type=Path, required=True)
    parser.add_argument("--schedule", type=Path, required=True)
    parser.add_argument("--admission-index", type=Path)
    parser.add_argument("--out", type=Path, required=True)
    args = parser.parse_args()
    plan = bind_dispatch(
        json.loads(args.plan.read_bytes()),
        args.draft.read_bytes(),
        json.loads(args.schedule.read_bytes()),
        admission_index=args.admission_index,
    )
    with args.out.open("x") as handle:
        json.dump(plan, handle, indent=2)
        handle.write("\n")


if __name__ == "__main__":
    main()
