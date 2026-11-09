"""Single-claim app campaign; provider imports and calls follow authorization."""

import argparse
import fcntl
import hashlib
import io
import json
import math
import os
import sys
import zipfile
from datetime import UTC, datetime, timedelta
from pathlib import Path
from uuid import uuid4

ROOT = Path(__file__).resolve().parents[2]
sys.path.insert(0, str(ROOT))
from infra.validation import app_plan  # noqa: E402

STANDING = "standing_wave2_campaign_authorization"
JOBS = ("infra/validation/app_job.py", "infra/validation/native_voice.py")


def plan_digest(plan):
    """Bind the complete offline plan, excluding its transport-only digest field."""
    content = {key: value for key, value in plan.items() if key != "plan_sha256"}
    return hashlib.sha256(
        json.dumps(content, sort_keys=True, separators=(",", ":")).encode()
    ).hexdigest()


def local_path(name, prefix):
    """Refuse traversal and unallowlisted app/probe paths before any upload."""
    path = ROOT / name
    path.resolve().relative_to(ROOT)
    if not name.startswith(prefix) or path.suffix != ".json":
        raise ValueError("unallowlisted_campaign_input")
    return path


def validate(plan, binary):
    """Refuse stale code, inputs, CPU evidence or allocation bounds locally."""
    if set(plan["sources"]) != set(app_plan.SOURCES):
        raise ValueError("source_inventory_mismatch")
    for name, expected in plan["sources"].items():
        if app_plan.sha(ROOT / name) != expected:
            raise ValueError("stale_source:" + name)
    spec = local_path(plan["app_spec"], "apps/examples/")
    probe = local_path(plan["probe"], "apps/probes/")
    if (
        app_plan.sha(spec) != plan["app_spec_file_sha256"]
        or app_plan.sha(probe) != plan["probe_sha256"]
        or app_plan.sha(binary) != plan["binary_sha256"]
    ):
        raise ValueError("stale_app_probe_or_binary")
    evidence = ROOT / plan["local_cpu_proof"]["path"]
    evidence.resolve().relative_to(ROOT)
    if app_plan.sha(evidence) != plan["local_cpu_proof"]["sha256"]:
        raise ValueError("stale_cpu_evidence")
    contract = plan["provider_contract"]
    if (
        contract["gpu"] != "H100!:2"
        or contract["runtime"] != "gvisor"
        or contract["image"] != plan["image"]
        or plan["cpu_timeout_s"] != 1800
        or plan["gpu_timeout_s"] != 4200
        or not plan["no_retries"]
    ):
        raise ValueError("bounded_campaign_contract_mismatch")
    if not plan.get("implementation_ready"):
        raise ValueError("launcher_not_implementation_ready")
    expected = round(3.0 * (1800 + 4200) / 3600 + 7.0 * 2 * 4200 / 3600, 6)
    if plan["budget"]["additional_proposed_compute_envelope_usd"] != expected:
        raise ValueError("campaign_compute_envelope_mismatch")


def claim(ledger, key, plan, ceiling):
    """Atomically claim one explicit plan-pinned approval; do not raise allowance."""
    if not math.isfinite(ceiling) or ceiling <= 0:
        raise ValueError("finite_compute_ceiling_required")
    with ledger.open("r+") as file:
        fcntl.flock(file, fcntl.LOCK_EX)
        state = json.load(file)
        record = state.get(key)
        budget = plan["budget"]
        prior = round(sum(entry["reserved_usd"] for entry in state["entries"]), 6)
        cost = budget["additional_proposed_compute_envelope_usd"]
        if (
            not isinstance(record, dict)
            or not key.startswith("campaign_")
            or not key.endswith("_authorization")
            or not isinstance(state.get(STANDING), dict)
            or record.get("standing_authorization") != STANDING
            or record.get("maximum_attempts") != 1
            or record.get("no_retries") is not True
            or record.get("claimed_by")
            or not record.get("user_instruction")
            or record.get("plan_sha256") != plan_digest(plan)
            or record.get("prior_reserved_usd") != prior
            or prior != budget["prior_reserved_usd"]
            or not math.isfinite(cost)
            or cost <= 0
            or not math.isfinite(record.get("additional_reserved_compute_cap_usd", 0))
            or record.get("additional_reserved_compute_cap_usd", 0) < cost
            or ceiling > state["approved_compute_allowance_usd"]
            or round(prior + cost, 6) > ceiling
        ):
            raise ValueError("fresh_unclaimed_matching_app_authorization_and_allowance_required")
        identity = uuid4().hex
        record["claimed_by"] = identity
        state["entries"].append(
            {
                "id": identity,
                "reserved_usd": cost,
                "gpu": True,
                "authorization_key": key,
                "purpose": "one app-container voice serving/restart campaign",
                "plan_sha256": plan_digest(plan),
                "no_retries": True,
            }
        )
        file.seek(0)
        file.truncate()
        json.dump(state, file, indent=2)
        file.write("\n")
        file.flush()
        os.fsync(file.fileno())
    return identity


def registry_update(path, run_id, phase, owner, timeout, *, ids=None, resolved=False):
    """Record allocation intent before creation; clear only after terminal receipt."""
    identity = f"app-proof-{run_id}-{phase}"
    with path.open("r+") as file:
        fcntl.flock(file, fcntl.LOCK_EX)
        state = json.load(file)
        previous = next((row for row in state["active_resources"] if row["id"] == identity), None)
        rows = [row for row in state["active_resources"] if row["id"] != identity]
        if not resolved:
            rows.append(
                {
                    "id": identity,
                    "owner": owner,
                    "run_id": run_id,
                    "phase": phase,
                    "provider_ids": ids or [],
                    "deadline": previous["deadline"]
                    if previous
                    else (datetime.now(UTC) + timedelta(seconds=timeout)).isoformat(),
                    "cleanup": "Reconcile exact tags; record status; terminate(wait=True). "
                    "ambiguous creation remains unsafe.",
                }
            )
        state["active_resources"] = rows
        state["safe_to_handoff"] = not rows
        file.seek(0)
        file.truncate()
        json.dump(state, file, indent=2)
        file.write("\n")
        file.flush()
        os.fsync(file.fileno())


def bundle(plan, binary, receipt):
    """Ship only the executable, native workload, scripts and credential-free receipts."""
    files = {name: (ROOT / name).read_bytes() for name in JOBS}
    for name, data in files.items():
        if hashlib.sha256(data).hexdigest() != plan["sources"][name]:
            raise ValueError("stale_uploaded_job:" + name)
    for name, prefix in ((plan["app_spec"], "apps/examples/"), (plan["probe"], "apps/probes/")):
        files[name] = local_path(name, prefix).read_bytes()
    files["bin/sema-app"] = binary.read_bytes()
    files["plan.json"] = json.dumps({**plan, "plan_sha256": plan_digest(plan)}).encode()
    files["receipt.json"] = json.dumps(receipt).encode()
    output = io.BytesIO()
    with zipfile.ZipFile(output, "w", zipfile.ZIP_DEFLATED) as archive:
        for name, data in files.items():
            archive.writestr(name, data)
    return output.getvalue()


def upload(sandbox, payload):
    """Upload the fixed bundle without adding packages to the customer image."""
    process = sandbox.exec(
        "python",
        "-c",
        "import io,sys,zipfile;"
        'zipfile.ZipFile(io.BytesIO(sys.stdin.buffer.read())).extractall("/work/semaphore")',
        timeout=90,
    )
    process.stdin.write(payload)
    process.stdin.write_eof()
    process.stdin.drain()
    if process.wait() != 0:
        raise RuntimeError("bundle_upload_failed")


def execute(sandbox, phase, run_id, plan):
    """Fetch only a report tied to this invocation and immutable plan."""
    timeout = plan["cpu_timeout_s"] if phase == "prepare" else plan["gpu_timeout_s"]
    process = sandbox.exec(
        "python",
        "/work/semaphore/infra/validation/app_job.py",
        phase,
        "--run-id",
        run_id,
        timeout=timeout - 120,
    )
    for line in process.stdout:
        print(line, end="", flush=True)
    code = process.wait()
    read = sandbox.exec("cat", f"/cache/app-{run_id}-{phase}.json", timeout=20)
    raw = read.stdout.read()
    if read.wait() != 0:
        raise RuntimeError("invocation_report_missing")
    result = json.loads(raw)
    if (
        result.get("run_id") != run_id
        or result.get("phase") != phase
        or result.get("plan_sha256") != plan_digest(plan)
    ):
        raise RuntimeError("invocation_report_binding_mismatch")
    if code != 0:
        result["status"] = "fail"
    if phase == "prepare" and result.get("status") == "pass":
        prepared = result.get("prepared", {})
        if (
            prepared.get("run_id") != run_id
            or prepared.get("plan_sha256") != plan_digest(plan)
            or prepared.get("sample_rate_hz") != 24000
            or not prepared.get("pcm_sha256")
        ):
            raise RuntimeError("prepared_wire_input_receipt_missing")
    if phase == "gpu" and result.get("status") == "pass":
        sessions = result.get("sessions", [])
        if (
            result.get("entry_exit_code") != 0
            or result.get("gpu_idle_baseline_confirmed") is not True
            or len(sessions) != 2
            or not all(
                s.get("audio_done")
                and s.get("response_completed")
                and s.get("audio_bytes", 0) > 0
                and s.get("audio_peak_pcm16", 0) > 0
                for s in sessions
            )
        ):
            raise RuntimeError("gpu_proof_receipt_missing")
    return result


def launch(plan, binary, reservation, registry, owner, output, *, sdk=None):
    """One CPU phase then at most one GPU phase; unknown creation never retries."""
    run_id = uuid4().hex
    report = {
        "run_id": run_id,
        "plan_sha256": plan_digest(plan),
        "reservation_id": reservation,
        "phases": [],
        "status": "fail",
        "cloud_contacted": False,
        "qualification_complete": False,
    }
    try:
        validate(plan, binary)
        if sdk is None:
            import modal as sdk
        report["cloud_contact_attempted"] = True
        client = sdk.Client.from_credentials(
            os.environ["MODAL_TOKEN_ID"], os.environ["MODAL_TOKEN_SECRET"]
        )
        report["cloud_contacted"] = True
        app = sdk.App.lookup("semaphoreinf-gpu-validation", create_if_missing=True, client=client)
        image = sdk.Image.from_registry(plan["image"])
        volume = sdk.Volume.from_name(
            "semaphoreinf-validation-model-cache", create_if_missing=True, client=client
        )
        for phase in ("prepare", "gpu"):
            validate(plan, binary)
            timeout = plan["cpu_timeout_s"] if phase == "prepare" else plan["gpu_timeout_s"]
            tags = {"sema_run_id": run_id, "sema_phase": phase}
            registry_update(registry, run_id, phase, owner, timeout)
            result = {"run_id": run_id, "phase": phase, "status": "fail", "owned_containers": []}
            owned = []
            ambiguous = False
            try:
                try:
                    sandbox = sdk.Sandbox.create(
                        "sleep",
                        "infinity",
                        app=app,
                        client=client,
                        image=image,
                        tags=tags,
                        runtime="gvisor",
                        gpu="H100!:2" if phase == "gpu" else None,
                        cpu=(8, 8),
                        memory=(65536, 65536),
                        timeout=timeout,
                        volumes={"/cache": volume},
                        env={
                            "HF_HOME": "/cache/hf",
                            "HF_HUB_CACHE": "/cache/hf",
                            "HF_HUB_DISABLE_TELEMETRY": "1",
                            "VLLM_CACHE_ROOT": "/cache/vllm",
                        },
                    )
                    owned.append(sandbox)
                except Exception:
                    ambiguous = True
                    # Reconciliation is read-only; never repeat the create request.
                    owned = list(sdk.Sandbox.list(app_id=app.object_id, tags=tags, client=client))
                    raise
                registry_update(
                    registry, run_id, phase, owner, timeout, ids=[s.object_id for s in owned]
                )
                receipt = {
                    "run_id": run_id,
                    "container_id": sandbox.object_id,
                    "image": plan["image"],
                    "spec_sha256": plan["spec_sha256"],
                }
                upload(sandbox, bundle(plan, binary, receipt))
                result.update(execute(sandbox, phase, run_id, plan))
            except Exception as exc:
                result["error_type"] = type(exc).__name__
            finally:
                confirmed = bool(owned)
                if owned:
                    try:
                        registry_update(
                            registry,
                            run_id,
                            phase,
                            owner,
                            timeout,
                            ids=[s.object_id for s in owned],
                        )
                    except Exception as exc:
                        result.update(status="fail", registry_error_type=type(exc).__name__)
                for sandbox in owned:
                    cleanup = {"container_id": sandbox.object_id}
                    try:
                        cleanup["pre_cleanup_exit_code"] = sandbox.poll()
                        if cleanup["pre_cleanup_exit_code"] is not None:
                            result["status"] = "fail"
                    except Exception as exc:
                        cleanup["pre_cleanup_status_error"] = type(exc).__name__
                    try:
                        code = sandbox.terminate(wait=True)
                        cleanup["terminal_exit_code"] = code if code is not None else sandbox.poll()
                        cleanup["terminated"] = cleanup["terminal_exit_code"] is not None
                    except Exception as exc:
                        cleanup.update(terminated=False, error_type=type(exc).__name__)
                    confirmed = confirmed and cleanup["terminated"]
                    result["owned_containers"].append(cleanup)
                result["creation_ambiguous"] = ambiguous
                result["cleanup_confirmed"] = confirmed
                if not confirmed or ambiguous:
                    result["status"] = "fail"
                result["registry_reconciled"] = False
                if confirmed:
                    try:
                        registry_update(registry, run_id, phase, owner, timeout, resolved=True)
                        result["registry_reconciled"] = True
                    except Exception as exc:
                        result.update(status="fail", registry_error_type=type(exc).__name__)
                report["phases"].append(result)
                output.write_text(json.dumps(report, indent=2) + "\n")
            if result["status"] != "pass":
                break
        if len(report["phases"]) == 2 and all(
            row["status"] == "pass" and row["cleanup_confirmed"] for row in report["phases"]
        ):
            report["status"] = "pass"
    except Exception as exc:
        report["error_type"] = type(exc).__name__
    finally:
        report["cleanup_uncertain"] = any(
            not p["cleanup_confirmed"] or not p.get("registry_reconciled") for p in report["phases"]
        )
        output.write_text(json.dumps(report, indent=2) + "\n")
    return report


def settle(ledger, identity, report):
    """Record outcome/cleanup without pretending the reservation was billed spend."""
    with ledger.open("r+") as file:
        fcntl.flock(file, fcntl.LOCK_EX)
        state = json.load(file)
        entry = next(row for row in state["entries"] if row["id"] == identity)
        entry.update(result_status=report["status"], cleanup_uncertain=report["cleanup_uncertain"])
        file.seek(0)
        file.truncate()
        json.dump(state, file, indent=2)
        file.write("\n")
        file.flush()
        os.fsync(file.fileno())


def main():
    """Validate offline by default; explicit --run additionally requires a fresh ledger approval."""
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--plan", type=Path, required=True)
    parser.add_argument("--binary", type=Path, required=True)
    parser.add_argument("--run", action="store_true")
    parser.add_argument("--authorization", default="")
    parser.add_argument("--budget-usd", type=float, default=0)
    parser.add_argument("--ledger", type=Path, default=ROOT / "docs/verification/gpu-budget.json")
    parser.add_argument(
        "--registry", type=Path, default=ROOT / "docs/context/CONTINUATION_STATE.json"
    )
    parser.add_argument("--owner", default=os.environ.get("CODEX_THREAD_ID", ""))
    parser.add_argument("--output", type=Path)
    args = parser.parse_args()
    plan = json.loads(args.plan.read_text())
    validate(plan, args.binary)
    if not args.run:
        print(
            json.dumps(
                {
                    "valid": True,
                    "plan_sha256": plan_digest(plan),
                    "cloud_contacted": False,
                    "authorization_claimed": False,
                }
            )
        )
        return
    if (
        not args.owner
        or args.output is None
        or not os.environ.get("MODAL_TOKEN_ID")
        or not os.environ.get("MODAL_TOKEN_SECRET")
    ):
        raise ValueError(
            "owner_output_and_process_environment_test_credentials_required_before_claim"
        )
    # Verify report/registry storage before consuming the one launch claim.
    with args.registry.open("r+") as registry_file:
        registry_state = json.load(registry_file)
        if not isinstance(registry_state.get("active_resources"), list):
            raise ValueError("active_resource_registry_required")
    with args.output.open("x") as initial:
        json.dump(
            {
                "status": "not_launched",
                "plan_sha256": plan_digest(plan),
                "cloud_contacted": False,
                "authorization_claimed": False,
            },
            initial,
        )
    identity = claim(args.ledger, args.authorization, plan, args.budget_usd)
    args.output.write_text(
        json.dumps(
            {
                "status": "claimed_not_launched",
                "plan_sha256": plan_digest(plan),
                "reservation_id": identity,
                "cloud_contacted": False,
                "authorization_claimed": True,
            }
        )
        + "\n"
    )
    report = launch(plan, args.binary, identity, args.registry, args.owner, args.output)
    settle(args.ledger, identity, report)
    raise SystemExit(0 if report["status"] == "pass" else 1)


if __name__ == "__main__":
    main()
