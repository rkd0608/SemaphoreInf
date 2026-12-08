"""Reconcile original native suite load artifacts without hiding failed workloads."""

import hashlib
import json
import re
from pathlib import Path

from benchmark import server_setup_ms
from plan28_delivery import upload_cohort_evidence
from plan28_staging import _object, plan_digest
from report import summarize_client
from retained_inventory import inventory_receipt


def native_closeout(plan_raw, result_raw, directory):
    """Keep per-workload release, raw records and exact session accounting visible."""
    plan, result = json.loads(plan_raw), json.loads(result_raw)
    digest = plan_digest(plan)
    selected = result.get("workloads_requested")
    rows = _object(result.get("workloads"))
    if (
        plan.get("kind") != "aws-staging-suite"
        or plan.get("plan_sha256") != digest
        or result.get("plan_sha256") != digest
        or not result.get("run_id")
        or result["run_id"] != _object(plan.get("inputs")).get("run_id")
        or "attached" in result
        or not isinstance(selected, list)
        or not selected
        or any(not isinstance(name, str) for name in selected)
        or len(selected) != len(set(selected))
        or not set(rows) <= set(selected)
    ):
        raise ValueError("Closeout needs an original exact-plan suite and workload selection")
    root = Path(directory).resolve()
    findings, all_ids = [], set()
    for name in selected:
        row = _object(rows.get(name))
        problems, loads = [], []
        release = _object(row.get("release"))
        if (
            not release.get("verified_at")
            or _object(release.get("last_status")).get("verified") is not True
            or row.get("release_error")
        ):
            problems.append("workload release is unverified")
        labels = _object(row.get("load_budgets"))
        if not labels:
            problems.append("no executed load inventory")
        observation = row.get("observation")
        folder = Path(observation).parent.name if isinstance(observation, str) else ""
        if not re.fullmatch(r"[a-z0-9][a-z0-9-]*", name) or not (
            folder == name or folder.startswith(name + "-resume-")
        ):
            problems.append("missing original workload directory")
            labels = {}
        for label in labels:
            if not re.fullmatch(r"[a-zA-Z0-9][a-zA-Z0-9_-]*", label):
                raise ValueError("Unsafe native load label")
            hashes, raw = {}, {}
            for suffix in (".json", "-workload.json"):
                relative = Path(folder) / (label + suffix)
                path = (root / relative).resolve()
                if not path.is_relative_to(root):
                    raise ValueError("Native closeout artifact escapes its work directory")
                if not path.is_file():
                    problems.append(f"missing raw artifact {relative}")
                    continue
                content = path.read_bytes()
                hashes[str(relative)] = hashlib.sha256(content).hexdigest()
                raw[suffix] = json.loads(content)
            load, workload = raw.get(".json"), raw.get("-workload.json")
            errors, ids, measurements = [], [], None
            if isinstance(load, dict) and isinstance(workload, dict):
                if (
                    load.get("workload_sha256")
                    != hashes[str(Path(folder) / (label + "-workload.json"))]
                ):
                    errors.append("executed workload digest mismatch")
                sessions = load.get("sessions")
                if (
                    not isinstance(sessions, list)
                    or not sessions
                    or any(not isinstance(s, dict) for s in sessions)
                ):
                    errors.append("missing client session records")
                    sessions = []
                elif not errors:
                    measurements = {
                        **summarize_client(load),
                        "server_setup_ms": server_setup_ms(sessions),
                    }
                attempts = [(s.get("index"), s.get("attempt")) for s in sessions]
                count = workload.get("sessions")
                if (
                    type(count) is not int
                    or count < 1
                    or any(type(i) is not int or type(a) is not int or a < 1 for i, a in attempts)
                    or len(set(attempts)) != len(attempts)
                    or {i for i, _ in attempts} != set(range(count))
                ):
                    errors.append("client attempt inventory differs from offered sessions")
                ids = [s["session_id"] for s in sessions if s.get("session_id")]
                if len(ids) != len(set(ids)) or all_ids.intersection(ids):
                    errors.append("repeated session identity across client reports")
                all_ids.update(ids)
                usage = _object(load.get("usage"))
                if (
                    usage.get("clean") is not True
                    or usage.get("matched") != len(ids)
                    or any(
                        usage.get(key)
                        for key in (
                            "missing",
                            "duplicate",
                            "duplicate_attempt_ids",
                            "unattributed",
                            "unexpected_connected",
                            "unexpected_unconnected",
                            "read_failed",
                        )
                    )
                ):
                    errors.append("client and usage reconciliation is incomplete")
            else:
                errors.append("load and executed workload are unavailable")
            problems.extend(f"{label}: {error}" for error in errors)
            loads.append(
                {
                    "label": label,
                    "sha256": hashes,
                    "sessions": len(ids),
                    "usage_reconciled": not errors,
                    "measurements": measurements,
                }
            )
        transfer = None
        if name == "prepared-delivery":
            steps = _object(row.get("steps"))
            manifests = _object(steps.get("delivery_manifests"))
            identity = _object(steps.get("delivery_identity"))
            try:
                transfer = upload_cohort_evidence(
                    root / folder,
                    steps.get("artifact_upload_attempts", []),
                    org=identity["organization"],
                    app=identity["app"],
                    original=manifests["original"],
                    replacement=manifests["replacement"],
                )
                if transfer != steps.get("delivery_transfer"):
                    raise ValueError("delivery summary differs from raw upload receipts")
            except (KeyError, OSError, TypeError, ValueError) as error:
                transfer = None
                problems.append(f"delivery transfer evidence unavailable: {type(error).__name__}")
        findings.append(
            {
                "workload": name,
                "native_status": row.get("status", "missing"),
                "loads": loads,
                **({"delivery_transfer": transfer} if name == "prepared-delivery" else {}),
                "problems": problems,
                "usage_reconciled": bool(loads) and not problems,
                "runner_measurements": {
                    key: row[key]
                    for key in (
                        "benchmark",
                        "model_soak",
                        "capacity_comparison",
                        "steps",
                        "fault_sessions",
                        "sessions_by_revision",
                    )
                    if key in row
                },
            }
        )
    retention = _object(result.get("teardown"))
    clean = retention.get("verified_empty") is True
    retained = bool(retention.get("kept")) and retention.get("verified_empty") is False
    observers_stopped = (
        isinstance(retention.get("local_left"), dict)
        and not any(retention["local_left"].values())
        and not retention.get("observer_error")
    )
    return {
        "plan_sha256": digest,
        "result_sha256": hashlib.sha256(result_raw).hexdigest(),
        "run_id": result["run_id"],
        "workloads": findings,
        "distinct_sessions": len(all_ids),
        "usage_reconciled": all(row["usage_reconciled"] for row in findings),
        "retention": {
            "mode": "verified-empty" if clean else "kept" if retained else "unverified",
            "observers_stopped": clean or observers_stopped,
            "provider_inventory": inventory_receipt(plan, result, root),
            "retained_cost_projection": "unavailable: pre-run pricing waived",
        },
        "estimated_cost_reconciliation": "unavailable: cost records not joined",
        "provider_invoice_reconciliation": "pending later provider invoice",
    }


def join_closeout(report, plan_raw, result_raw, directory):
    """Add scoped accounting while retaining every broader campaign verdict."""
    receipt = native_closeout(plan_raw, result_raw, directory)
    case = next(case for case in report["cases"] if case["id"] == "P28-CLOSE")
    case["native_closeout"] = receipt
    return receipt


def verify_window_receipts(plan, result, directory):
    """Rehash runtime prerequisite and provider transition files before crediting their claims."""
    from rds_failover_evidence import verify_primary_transition
    from staging_boot import IDLE_TX_EXPECTED

    root = Path(directory).resolve()

    def receipt(name):
        path = (root / name).resolve()
        if not path.is_relative_to(root):
            raise ValueError("Campaign receipt escapes its native work directory")
        return path.read_bytes()

    idle = result.get("idle_tx_default")
    if idle:
        raw = receipt("idle-tx-default.json")
        if (
            idle.get("status") != "verified"
            or hashlib.sha256(raw).hexdigest() != idle.get("receipt_sha256")
            or json.loads(raw) != IDLE_TX_EXPECTED
            or idle.get("observed") != IDLE_TX_EXPECTED
        ):
            raise ValueError("Idle transaction receipt differs from the verified readback")
    fault = (
        _object(result.get("workloads"))
        .get("postgres-restart", {})
        .get("steps", {})
        .get("fault", {})
    )
    if transition := fault.get("rds_primary_transition"):
        raw = receipt("postgres-restart/rds-failover.json")
        if verify_primary_transition(raw, inputs=plan["inputs"], fault=fault) != transition:
            raise ValueError("RDS transition differs from the verified provider receipt")


def join_windows(report, windows):
    """Join one draft and one runtime release's bounded results, retaining missing windows."""
    from plan28_dispatch import CAMPAIGN_WINDOWS, CPU_WINDOWS, dispatch_report, validate_dispatch

    receipts, run_ids, placement_assets = {}, set(), {}
    release = None
    for plan_raw, result_raw, directory in windows:
        plan, result = json.loads(plan_raw), json.loads(result_raw)
        pin = plan.get("plan28_dispatch") or {}
        window = pin.get("window")
        if window not in CAMPAIGN_WINDOWS or window in receipts:
            raise ValueError("Campaign closeout needs distinct bounded windows")
        if pin.get("campaign_sha256") != report["campaign_sha256"]:
            raise ValueError("Window belongs to a different campaign draft")
        files, artifacts = plan.get("files", {}), plan.get("artifacts", {})
        # GPU fixtures differ from the CPU pack. Join on the common runtime and build inputs.
        common = {
            name: artifacts.get(files.get(name))
            for name in ("agent", "cli", "rds_ca", "clickhouse")
        }
        if not all(common.values()):
            raise ValueError("Campaign window lacks the common runtime artifacts")
        placement = "cpu" if window in CPU_WINDOWS else "gpu"
        if placement in placement_assets and artifacts != placement_assets[placement]:
            raise ValueError("Windows on the same placement must share fixture artifact pins")
        placement_assets[placement] = artifacts
        placement_sources = (
            "apps/fixtures/r7-client/",
            "apps/fixtures/r7-models.json",
            "apps/fixtures/gpu-echo/server.py",
            "infra/worker-ami/gpu/",
        )
        current = (
            {
                name: sha
                for name, sha in plan.get("source_provenance", {}).items()
                if not name.startswith(placement_sources)
            },
            {
                name: sha
                for name, sha in plan.get("sources", {}).items()
                if not name.startswith(placement_sources)
            },
            common,
        )
        if not all(current) or (release is not None and current != release):
            raise ValueError("Campaign windows must use the same release and source pins")
        release = current
        budgets = validate_dispatch(plan)
        if result.get("workloads_requested") != list(budgets) or result.get("run_id") in run_ids:
            raise ValueError("Window receipt reused a run ID or changed its workload selection")
        run_ids.add(result.get("run_id"))
        verify_window_receipts(plan, result, directory)
        receipts[window] = {
            "dispatch": dispatch_report(plan, result),
            "closeout": native_closeout(plan_raw, result_raw, directory),
        }
    report["native_windows"] = {
        window: receipts.get(window, {"status": "missing"}) for window in CAMPAIGN_WINDOWS
    }
    return report["native_windows"]
