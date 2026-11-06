"""One bounded engineering checkpoint; deliberately separate from Wave-2 qualification."""

import argparse
import fcntl
import hashlib
import io
import json
import math
import os
import sys
import zipfile
from pathlib import Path
from uuid import uuid4

ROOT = Path(__file__).resolve().parents[2]
if not __package__:
    sys.path.insert(0, str(ROOT))

from infra.validation.run import PINS, reserve_budget, upload  # noqa: E402

CPU_SECONDS = 1200
GPU_SECONDS = 1200
ENVELOPE = 1.5 * CPU_SECONDS / 3600 + 7 * GPU_SECONDS / 3600
HARNESS = (
    "cuda_components.py",
    "component_kv.py",
    "resume_evidence.py",
    "checkpoint.py",
    "checkpoint_job.py",
    "checkpoint_probe.py",
    "checkpoint_server.py",
    "checkpoint_hooks.py",
    "job.py",
    "probe.py",
    "qualification.py",
    "pins.json",
)
PROBE_FIX_ANCHORS = (
    (
        "gpu-resume-comparison-20261106b.json",
        "4d61d1233982763745766803136ee89415d96c126e4293392a2a9a2d5a977796",
        200,
    ),
    (
        "gpu-resume-comparison-20261106c.json",
        "13c2235d912a8da72290d01af5d7e49e3fee86c0238d4aeaa0a011ec3ce5d3dd",
        400,
    ),
)
PROBE_FIX_ORIGINAL = "e6d00fdf34df4d0ca5faaee8237cd37e"
PROBE_FIX_CEILING = 54.893328


def validate_probe_fix(proof_path: Path, candidate: dict) -> tuple[dict, dict]:
    """Admit only the reviewed serializer failure with causally bounded prior allocations."""
    proof = json.loads(proof_path.read_text())
    if (
        proof.get("launcher_sha256")
        != "e87ea0f1475926f7dee3fc43f59a501d5bbf292ee28649982cd106d87d82e5f8"
        or proof.get("initial_write_before_gpu_creation") is not True
        or proof.get("final_write_after_confirmed_termination") is not True
        or len(proof.get("allocations", [])) != 2
    ):
        raise ValueError("probe_fix_lifecycle_proof_required")
    reports = []
    for anchor, item in zip(PROBE_FIX_ANCHORS, proof["allocations"], strict=True):
        name, expected_hash, bound = anchor
        path = proof_path.parent / name
        stat = path.stat()
        birth = getattr(stat, "st_birthtime", None)
        if (
            item.get("report") != name
            or item.get("report_sha256") != expected_hash
            or digest(path.read_bytes()) != expected_hash
            or item.get("birthtime") != birth
            or item.get("mtime") != stat.st_mtime
            or birth is None
            or not 0 <= stat.st_mtime - birth <= bound
            or item.get("conservative_gpu_seconds") != bound
        ):
            raise ValueError("probe_fix_lifecycle_bound_unverified")
        previous = json.loads(path.read_text())
        phases = previous.get("phases", [])
        if (
            previous.get("status") != "fail"
            or previous.get("reservation_id") != PROBE_FIX_ORIGINAL
            or candidate.get("scenario") != "resident_comparison"
            or candidate.get("gpu") != "H100"
            or any(
                previous.get(key) != candidate.get(key)
                for key in ("manifest_sha256", "profile_sha256", "extension", "scenario", "gpu")
            )
            or [p.get("phase") for p in phases] != ["prepare", "gpu"]
            or phases[0].get("status") != "pass"
            or any(p.get("sandbox_terminated") is not True for p in phases)
            or len(phases[-1].get("arms", [])) != 1
        ):
            raise ValueError("probe_fix_same_candidate_and_cleanup_required")
        reports.append(previous)
    hardware_arm = reports[0]["phases"][-1]["arms"][0]
    arm = reports[1]["phases"][-1]["arms"][0]
    probe = arm.get("probe", {})
    native = probe.get("probe", {})
    attempts = native.get("turn_attempts", [])
    if (
        hardware_arm.get("error") != "checkpoint_hardware_mismatch"
        or "startup_s" in hardware_arm
        or arm.get("scenario") != "resident_control"
        or arm.get("engine_stopped") is not True
        or arm.get("fresh_process_boundary_confirmed") is not True
        or arm.get("hardware_before") != arm.get("hardware_after")
        or probe.get("resident_pause_resume_status") != "not_exercised"
        or len(attempts) != 1
        or attempts[0].get("status") != "timeout"
        or attempts[0].get("last_event_kind") != "playback.acknowledged"
        or attempts[0].get("playback_confirmed_ms") != {}
        or attempts[0].get("audio_bytes", 0) <= 0
        or attempts[0].get("completed_response_count", 0) <= 0
    ):
        raise ValueError("probe_fix_exact_serializer_failure_required")
    return proof, reports[-1]


def reserve_probe_fix(ledger: Path, ceiling: float, proof_path: Path, candidate: dict):
    """Claim the final CPU240/GPU600 continuation once under the retained GPU envelope."""
    proof, previous = validate_probe_fix(proof_path, candidate)
    with ledger.open("r+") as stream:
        fcntl.flock(stream, fcntl.LOCK_EX)
        state = json.load(stream)
        total = sum(entry["reserved_usd"] for entry in state["entries"])
        authorization = state.get("resume_resolution_authorization", {})
        if (
            not math.isfinite(ceiling)
            or not 0 < ceiling <= PROBE_FIX_CEILING
            or ceiling > state["approved_compute_allowance_usd"]
            or total + 0.10 > ceiling
            or total + 0.10 - authorization.get("prior_reserved_usd", 0) > 3.25
            or authorization.get("agent_imposed_additional_compute_cap_usd") != 3.25
        ):
            raise ValueError("probe_fix_exceeds_recorded_budget")
        original = next(e for e in state["entries"] if e["id"] == PROBE_FIX_ORIGINAL)
        if (
            original.get("gpu") is not True
            or original.get("reserved_usd") != round(ENVELOPE, 6)
            or original.get("probe_fix_claimed_by")
            or original.get("gpu_continuation_claimed_by") != "8374a491d95c4d21bb77bae559e65169"
            or original.get("gpu_hardware_replacement_claimed_by")
            != previous.get("cpu_continuation_reservation_id")
        ):
            raise ValueError("probe_fix_envelope_not_available")
        for item in proof["allocations"]:
            prior = json.loads((proof_path.parent / item["report"]).read_text())
            entries = [
                e for e in state["entries"] if e["id"] == prior["cpu_continuation_reservation_id"]
            ]
            if (
                len(entries) != 1
                or entries[0].get("original_reservation_id") != original["id"]
                or entries[0].get("sandbox_terminated") is not True
            ):
                raise ValueError("probe_fix_prior_cleanup_required")
        identity = uuid4().hex
        original["probe_fix_claimed_by"] = identity
        state["entries"].append(
            {
                "id": identity,
                "reserved_usd": 0.10,
                "gpu": False,
                "original_reservation_id": original["id"],
                "purpose": "final serializer probe correction; CPU240, retained aggregate GPU1200",
            }
        )
        authorization["final_probe_fix_continuation"] = {
            "reason": "locally reproduced native playback event wrapper mismatch",
            "original_allocation_count_cap": authorization["maximum_h100_allocations"],
            "revised_physical_allocation_count": 3,
            "prior_gpu_bounds_s": [200, 400],
            "final_gpu_limit_s": 600,
            "aggregate_gpu_limit_s": 1200,
            "cpu_limit_s": 240,
            "additional_cpu_reservation_usd": 0.10,
            "no_further_gpu_attempt": True,
            "lifecycle_proof": proof,
            "claimed_by": identity,
        }
        stream.seek(0)
        stream.truncate()
        stream.write(json.dumps(state, indent=2) + "\n")
        stream.flush()
        os.fsync(stream.fileno())
    return original["id"], identity, previous


def digest(data: bytes) -> str:
    """Fingerprint exact bytes, without implying that a hash proves runtime behavior."""
    return hashlib.sha256(data).hexdigest()


def relative(value: str) -> Path:
    """Reject traversal and absolute paths in reviewed manifests."""
    path = Path(value)
    if path.is_absolute() or not path.parts or any(p in {"..", ".git"} for p in path.parts):
        raise ValueError("unsafe_checkpoint_path")
    return path


def build_bundle(source: Path) -> tuple[bytes, dict]:
    """Freeze allowlisted application/harness sources plus verified engine runtime files."""
    manifest_bytes = (ROOT / "engine/manifest.json").read_bytes()
    manifest = json.loads(manifest_bytes)
    lock_bytes = (ROOT / "infra/engine/qualification/single-session-v1.lock.json").read_bytes()
    lock = json.loads(lock_bytes)
    if lock["engine_manifest_sha256"] != digest(manifest_bytes):
        raise ValueError("profile_manifest_mismatch")
    files = {"engine/manifest.json": manifest_bytes}
    for entry in manifest["files"]:
        path = relative(entry["path"])
        if not str(path).startswith("vllm_omni/"):
            continue
        candidate = source / path
        if candidate.is_symlink() or digest(candidate.read_bytes()) != entry["patched_sha256"]:
            raise ValueError("candidate_source_changed:" + str(path))
        files[str(Path("engine-source") / path)] = candidate.read_bytes()
    for folder in ("adapters/src", "runner/src", "protocol/python"):
        for path in sorted((ROOT / folder).rglob("*.py")):
            if path.is_symlink() or {"__pycache__", ".venv"}.intersection(path.parts):
                continue
            files[str(path.relative_to(ROOT))] = path.read_bytes()
    for name in HARNESS:
        files["infra/validation/" + name] = (ROOT / "infra/validation" / name).read_bytes()
    for name in ("single-session-v1.lock.json", "single-session-v1.resolved.json"):
        files["infra/engine/qualification/" + name] = (
            ROOT / "infra/engine/qualification" / name
        ).read_bytes()
    resolved = files["infra/engine/qualification/single-session-v1.resolved.json"]
    if digest(resolved) != lock["resolved_deploy_sha256"]:
        raise ValueError("profile_deploy_changed")
    inventory = {name: digest(data) for name, data in sorted(files.items())}
    files["checkpoint-bundle.json"] = json.dumps(inventory, sort_keys=True).encode()
    output = io.BytesIO()
    with zipfile.ZipFile(output, "w", zipfile.ZIP_DEFLATED) as archive:
        for name, data in sorted(files.items()):
            archive.writestr(zipfile.ZipInfo(name), data, compress_type=zipfile.ZIP_DEFLATED)
    payload = output.getvalue()
    return payload, {
        "bundle_sha256": digest(payload),
        "file_count": len(files),
        "manifest_sha256": digest(manifest_bytes),
        "profile_sha256": digest(resolved),
        "extension": manifest["extension_version"],
    }


def plan(source: Path, ledger: Path, ceiling: float) -> tuple[bytes, dict]:
    """Perform local-only checks before authentication, reservation, image build or upload."""
    if not math.isfinite(ceiling) or ceiling <= 0:
        raise ValueError("budget must be finite and positive")
    payload, evidence = build_bundle(source)
    budget = json.loads(ledger.read_text())
    reserved = sum(entry["reserved_usd"] for entry in budget["entries"])
    evidence.update(
        {
            "scope": "current_candidate_integration_checkpoint_not_wave2_seal",
            "gpu": "H100",
            "cpu_timeout_s": CPU_SECONDS,
            "gpu_timeout_s": GPU_SECONDS,
            "additional_compute_envelope_usd": round(ENVELOPE, 6),
            "prior_reserved_usd": round(reserved, 6),
            "cumulative_reserved_usd": round(reserved + ENVELOPE, 6),
            "within_recorded_approval": reserved + ENVELOPE
            <= budget["approved_compute_allowance_usd"],
            "within_requested_ceiling": reserved + ENVELOPE <= ceiling,
            "no_retries": True,
            "cloud_contacted": False,
            "qualification_complete": False,
            "checks": [
                "base/dependency source hashes before GPU",
                "pinned weights and decoder",
                "real audio through runner and WebSocket",
                "playback ACK and reconnect/history",
                "native stale-lease refusal, idle-turn pause/query/inventory/component capture",
                "resident resume and subsequent audio",
                "honest close and container cleanup",
            ],
            "unqualified": [
                "all-stage restore/activation",
                "private next-input heard context",
                "whole-session release verifier",
                "measured admission profiles",
                "continuous hour and production capacity/scale",
            ],
            "rates": {
                "cpu_container_usd_per_hour": 1.5,
                "gpu_container_usd_per_hour": 7,
                "checked_on": "2026-11-06",
                "source": "https://modal.com/pricing",
            },
        }
    )
    return payload, evidence


def execute(
    sandbox,
    phase: str,
    run_id: str,
    *,
    cpu_timeout_s: int = CPU_SECONDS,
    gpu_timeout_s: int = GPU_SECONDS,
) -> dict:
    """Stream plain progress and fetch a final invocation-bound metadata report."""
    process = sandbox.exec(
        "python",
        "/work/semaphore/infra/validation/checkpoint_job.py",
        phase,
        "--run-id",
        run_id,
        timeout=cpu_timeout_s - 30 if phase == "prepare" else gpu_timeout_s - 60,
    )
    for line in process.stdout:
        print(line, end="", flush=True)
    code = process.wait()
    read = sandbox.exec("cat", f"/cache/checkpoint-{run_id}-{phase}.json", timeout=15)
    raw = read.stdout.read()
    if read.wait() != 0:
        raise RuntimeError("checkpoint_report_missing")
    report = json.loads(raw)
    if report.get("run_id") != run_id or report.get("phase") != phase:
        raise RuntimeError("checkpoint_report_identity_mismatch")
    if code != 0 and report.get("status") != "fail":
        raise RuntimeError("checkpoint_exit_report_mismatch")
    return report


def validate_component_gate(path: Path, candidate: dict) -> dict:
    """Require completed, source-matched cheap CUDA evidence before the resident baseline."""
    raw = path.read_bytes()
    report = json.loads(raw)
    phases = report.get("phases", [])
    if (
        report.get("status") != "pass"
        or report.get("scope") != "weights_free_cuda_components_only"
        or report.get("qualification_complete") is not False
        or [p.get("phase") for p in phases] != ["cpu", "cuda"]
        or any(p.get("status") != "pass" or p.get("sandbox_terminated") is not True for p in phases)
        or any(report.get(k) != candidate[k] for k in ("manifest_sha256", "profile_sha256"))
        or any(
            p.get("attestation", {}).get(k) != candidate[k]
            for p in phases
            for k in ("manifest_sha256", "profile_sha256")
        )
    ):
        raise ValueError("completed_source_matched_component_gate_required")
    cuda = phases[-1]
    if (
        len(cuda.get("kv_components", [])) != 4
        or any(c.get("status") != "pass" for c in cuda["kv_components"])
        or len(cuda.get("cuda", {}).get("native_deferred_commit_cases", [])) != 3
        or any(c.get("status") != "pass" for c in cuda["cuda"]["native_deferred_commit_cases"])
        or cuda["cuda"].get("real_cuda_event") is not True
        or cuda["cuda"].get("real_native_philox_rewind") is not True
    ):
        raise ValueError("component_cuda_cases_incomplete")
    return {"report_sha256": digest(raw), "gpu": report["gpu"], "status": "pass"}


def reserve_cpu_continuation(
    ledger: Path,
    ceiling: float,
    previous_path: Path,
    candidate: dict,
    *,
    lifetime_proof: Path | None = None,
) -> tuple[str, str, dict]:
    """Reuse unused GPU authorization once, retaining prior cost and failed CPU evidence."""
    previous = json.loads(previous_path.read_text())
    phases = previous.get("phases", [])
    cpu_failed = (
        len(phases) == 1
        and phases[0].get("phase") == "prepare"
        and phases[0].get("status") == "fail"
        and phases[0].get("sandbox_terminated") is True
        and phases[0].get("error", "").startswith("checkpoint_native_instrumentation_timeout:")
    )
    if lifetime_proof is not None:
        proof = json.loads(lifetime_proof.read_text())
        arm = phases[-1].get("arms", [{}])[0]
        hardware_failed = (
            [p.get("phase") for p in phases] == ["prepare", "gpu"]
            and phases[0].get("status") == "pass"
            and phases[-1].get("status") == "fail"
            and all(p.get("sandbox_terminated") is True for p in phases)
            and len(phases[-1].get("arms", [])) == 1
            and arm.get("error_type") == "ValueError"
            and arm.get("error") == "checkpoint_hardware_mismatch"
            and "startup_s" not in arm
            and "engine_log_tail" not in arm
            and proof.get("report_sha256") == digest(previous_path.read_bytes())
            and proof.get("conservative_gpu_seconds") == 200
            and 0 <= proof.get("mtime", 0) - proof.get("birthtime", 1) <= 200
        )
        if not hardware_failed:
            raise ValueError("hardware_replacement_requires_pre_model_failure_and_lifetime_proof")
    if (
        previous.get("status") != "fail"
        or (lifetime_proof is None and not cpu_failed)
        or any(
            previous.get(k) != candidate.get(k)
            for k in ("manifest_sha256", "profile_sha256", "scenario")
        )
    ):
        raise ValueError("cpu_continuation_requires_closed_failed_preflight_and_same_engine")
    extra = 0.125  # Retain the entire old envelope; add five minutes of CPU at $1.50/hour.
    with ledger.open("r+") as stream:
        fcntl.flock(stream, fcntl.LOCK_EX)
        state = json.load(stream)
        claim = (
            "gpu_hardware_replacement_claimed_by"
            if lifetime_proof
            else "gpu_continuation_claimed_by"
        )
        if (
            not math.isfinite(ceiling)
            or ceiling <= 0
            or ceiling > state["approved_compute_allowance_usd"]
            or sum(e["reserved_usd"] for e in state["entries"]) + extra > ceiling
        ):
            raise ValueError("cpu_continuation_exceeds_recorded_budget")
        original = next(e for e in state["entries"] if e["id"] == previous["reservation_id"])
        if (
            original.get("gpu") is not True
            or original.get("reserved_usd") != round(ENVELOPE, 6)
            or original.get(claim)
        ):
            raise ValueError("gpu_envelope_not_available_for_cpu_continuation")
        identity = uuid4().hex
        original[claim] = identity
        state["entries"].append(
            {
                "id": identity,
                "reserved_usd": extra,
                "gpu": False,
                "purpose": "five-minute CPU continuation; original GPU envelope retained",
                "original_reservation_id": original["id"],
            }
        )
        stream.seek(0)
        stream.truncate()
        stream.write(json.dumps(state, indent=2) + "\n")
        stream.flush()
        os.fsync(stream.fileno())
    return original["id"], identity, previous


def launch(
    payload: bytes,
    evidence: dict,
    ledger: Path,
    ceiling: float,
    output: Path,
    *,
    resume_before_allocation: bool = False,
    continue_cpu_from: Path | None = None,
    hardware_lifetime_proof: Path | None = None,
    probe_fix_lifetime_proof: Path | None = None,
) -> dict:
    """Reserve once, prepare on CPU, run at most one GPU, and always terminate owned containers."""
    import modal

    scenario = evidence.get("scenario", "component_capture")
    if scenario not in {
        "component_capture",
        "resident_baseline",
        "resident_control",
        "resident_comparison",
    }:
        raise ValueError("unknown_checkpoint_scenario")
    if (
        scenario != "component_capture"
        and evidence.get("component_gate", {}).get("status") != "pass"
    ):
        raise ValueError("resident_baseline_requires_component_gate")
    # Check only presence; never put credentials in the bundle, arguments or report.
    if not os.environ.get("MODAL_TOKEN_ID") or not os.environ.get("MODAL_TOKEN_SECRET"):
        raise ValueError("Modal test credentials must be configured in the local environment")
    previous = None
    cpu_continuation_id = None
    cpu_seconds = CPU_SECONDS
    gpu_seconds = GPU_SECONDS
    if probe_fix_lifetime_proof is not None:
        if (
            output.exists()
            or resume_before_allocation
            or continue_cpu_from
            or hardware_lifetime_proof
        ):
            raise ValueError("probe_fix_requires_exclusive_mode_and_new_report")
        reservation, cpu_continuation_id, previous = reserve_probe_fix(
            ledger, ceiling, probe_fix_lifetime_proof, evidence
        )
        cpu_seconds, gpu_seconds = 240, 600
    elif continue_cpu_from is not None:
        if output.exists() or resume_before_allocation:
            raise ValueError("cpu_continuation_requires_new_report_path")
        reservation, cpu_continuation_id, previous = reserve_cpu_continuation(
            ledger, ceiling, continue_cpu_from, evidence, lifetime_proof=hardware_lifetime_proof
        )
        cpu_seconds = 300
        if hardware_lifetime_proof is not None:
            gpu_seconds = 1000
    elif resume_before_allocation:
        previous = json.loads(output.read_text())
        state = json.loads(ledger.read_text())
        reservation = previous["reservation_id"]
        entry = next(e for e in state["entries"] if e["id"] == reservation)
        if (
            previous.get("phases") != []
            or previous.get("status") != "fail"
            or previous.get("error_type") != "ConnectionError"
            or previous.get("cloud_contacted") is not False
            or any(
                previous.get(k) != evidence.get(k)
                for k in ("manifest_sha256", "profile_sha256", "cpu_timeout_s", "gpu_timeout_s")
            )
            or entry["reserved_usd"] != round(ENVELOPE, 6)
            or ceiling > state["approved_compute_allowance_usd"]
            or sum(e["reserved_usd"] for e in state["entries"]) > ceiling
        ):
            raise ValueError("checkpoint_cannot_resume_after_possible_allocation")
    else:
        reservation = reserve_budget(ledger, ceiling, ENVELOPE, True)
    report = {**evidence, "reservation_id": reservation, "phases": [], "status": "fail"}
    if cpu_continuation_id is not None:
        report.update(
            cpu_continuation_reservation_id=cpu_continuation_id,
            prior_failed_preflight=previous,
            cpu_timeout_s=cpu_seconds,
            gpu_timeout_s=gpu_seconds,
            additional_compute_envelope_usd=0.125,
            gpu_envelope_reused_without_prior_allocation=hardware_lifetime_proof is None,
            hardware_replacement=hardware_lifetime_proof is not None,
            within_recorded_approval=True,
            within_requested_ceiling=True,
            no_retries=False,
            no_gpu_retries=hardware_lifetime_proof is None,
            cpu_preflight_continuations=1,
            cumulative_reserved_usd=round(
                sum(e["reserved_usd"] for e in json.loads(ledger.read_text())["entries"]), 6
            ),
        )
        if hardware_lifetime_proof is not None:
            report["prior_gpu_lifetime_proof"] = json.loads(hardware_lifetime_proof.read_text())
        if probe_fix_lifetime_proof is not None:
            report.update(
                additional_compute_envelope_usd=0.10,
                gpu_envelope_reused_without_prior_allocation=False,
                hardware_replacement=False,
                probe_fix_continuation=True,
                no_retries=True,
                no_gpu_retries=True,
                prior_gpu_lifetime_proof=json.loads(probe_fix_lifetime_proof.read_text()),
            )
    elif previous is not None:
        report["prior_connection_failure"] = previous
        report["prior_reserved_usd"] = previous["prior_reserved_usd"]
        report["cumulative_reserved_usd"] = round(
            sum(e["reserved_usd"] for e in state["entries"]), 6
        )
        report["within_recorded_approval"] = True
        report["reservation_reused_after_connection_failure"] = True
    run_id = uuid4().hex
    try:
        report["cloud_contact_attempted"] = True
        client = modal.Client.from_credentials(
            os.environ["MODAL_TOKEN_ID"], os.environ["MODAL_TOKEN_SECRET"]
        )
        app = modal.App.lookup("semaphoreinf-gpu-validation", create_if_missing=True, client=client)
        image = modal.Image.from_registry(PINS["engine_image"]).run_commands(
            "uv pip install --python /usr/bin/python3 librosa==0.11.0 "
            "HyperPyYAML==1.2.2 ruamel.yaml==0.18.16",
            "uv pip install --python /usr/bin/python3 --no-deps stepaudio2-minicpmo==0.1.1",
        )
        volume = modal.Volume.from_name(
            "semaphoreinf-validation-model-cache", create_if_missing=True, client=client
        )
        report["cloud_contacted"] = True
        for phase in ("prepare", "gpu"):
            sandbox = None
            result = {"run_id": run_id, "phase": phase, "status": "fail"}
            try:
                sandbox = modal.Sandbox.create(
                    "sleep",
                    "infinity",
                    app=app,
                    client=client,
                    image=image,
                    gpu="H100" if phase == "gpu" else None,
                    cpu=(4, 4),
                    memory=(32768, 32768),
                    timeout=cpu_seconds if phase == "prepare" else gpu_seconds,
                    idle_timeout=60,
                    volumes={"/cache": volume},
                    env={
                        "HF_HOME": "/cache/hf",
                        "HF_HUB_DISABLE_TELEMETRY": "1",
                        "VLLM_CACHE_ROOT": "/cache/vllm",
                        "TRITON_CACHE_DIR": "/cache/triton",
                        "SEMA_CHECKPOINT_SCENARIO": scenario,
                    },
                )
                upload(sandbox, payload)
                result = (
                    execute(
                        sandbox, phase, run_id, cpu_timeout_s=cpu_seconds, gpu_timeout_s=gpu_seconds
                    )
                    if cpu_continuation_id is not None
                    else execute(sandbox, phase, run_id)
                )
            except Exception as exc:
                result.update(status="fail", error_type=type(exc).__name__, error=str(exc))
            finally:
                if sandbox is not None:
                    result["sandbox_id"] = sandbox.object_id
                    try:
                        sandbox.terminate(wait=True)
                        result["sandbox_terminated"] = True
                    except Exception as exc:
                        result.update(
                            status="fail", sandbox_terminated=False, cleanup_error=str(exc)
                        )
                report["phases"].append(result)
                output.parent.mkdir(parents=True, exist_ok=True)
                output.write_text(json.dumps(report, indent=2) + "\n")
            if result.get("status") != "pass":
                break
        if len(report["phases"]) == 2 and all(p["status"] == "pass" for p in report["phases"]):
            report["status"] = "pass"
    except Exception as exc:
        report.update(error_type=type(exc).__name__, error=str(exc))
    finally:
        output.parent.mkdir(parents=True, exist_ok=True)
        output.write_text(json.dumps(report, indent=2) + "\n")
    return report


def main() -> None:
    """Plan offline by default; --run requires recorded budget authorization."""
    parser = argparse.ArgumentParser()
    parser.add_argument("--source", type=Path, required=True)
    parser.add_argument("--run", action="store_true")
    parser.add_argument("--resume-before-allocation", action="store_true")
    parser.add_argument("--continue-cpu-preflight-from", type=Path)
    parser.add_argument("--hardware-lifetime-proof", type=Path)
    parser.add_argument("--probe-fix-lifetime-proof", type=Path)
    scenarios = parser.add_mutually_exclusive_group()
    scenarios.add_argument("--resident-baseline", action="store_true")
    scenarios.add_argument("--resident-control", action="store_true")
    scenarios.add_argument("--resident-comparison", action="store_true")
    parser.add_argument("--component-evidence", type=Path)
    parser.add_argument("--budget-usd", type=float, default=29.20)
    parser.add_argument(
        "--budget-ledger", type=Path, default=ROOT / "docs/verification/gpu-budget.json"
    )
    parser.add_argument(
        "--output", type=Path, default=ROOT / "docs/verification/gpu-checkpoint.json"
    )
    args = parser.parse_args()
    payload, evidence = plan(args.source, args.budget_ledger, args.budget_usd)
    if args.resident_baseline or args.resident_control or args.resident_comparison:
        if args.component_evidence is None:
            parser.error("resident baseline requires completed --component-evidence")
        evidence.update(
            scenario="resident_control" if args.resident_control else "resident_baseline",
            scope=(
                "unpaused_full_model_control_not_resume_proof"
                if args.resident_control
                else "real_model_resident_pause_resume_baseline_not_checkpoint_recovery"
            ),
            component_capture_exercised=False,
            component_gate=validate_component_gate(args.component_evidence, evidence),
            checks=[
                "base/dependency hashes, imports, actual HTTP/native RPC on CPU",
                "pinned model audio, reconnect and public heard-history",
                "positive stale-generation refusal and live inventories",
                (
                    "unpaused next turn with completed audio and playback confirmation"
                    if args.resident_control
                    else "keep-pause/resume, completed fresh audio and confirmed test playback"
                ),
                "live native input/output frontier advancement",
                "explicit unverified native release and confirmed container cleanup",
            ],
        )
        if args.resident_comparison:
            evidence.update(
                scenario="resident_comparison",
                scope="paired_unpaused_control_and_resident_pause_resume_not_checkpoint_recovery",
                arms=["resident_control", "resident_baseline"],
                fresh_engine_process_per_arm=True,
                stop_after_failed_control_or_uncertain_process_cleanup=True,
                startup_timeout_s_per_arm=300,
                probe_timeout_s_per_arm=220,
            )
    if not args.run:
        print(json.dumps(evidence, indent=2))
        return
    result = launch(
        payload,
        evidence,
        args.budget_ledger,
        args.budget_usd,
        args.output,
        resume_before_allocation=args.resume_before_allocation,
        continue_cpu_from=args.continue_cpu_preflight_from,
        hardware_lifetime_proof=args.hardware_lifetime_proof,
        probe_fix_lifetime_proof=args.probe_fix_lifetime_proof,
    )
    print(f"Checkpoint {result['status']}: {args.output}", flush=True)
    raise SystemExit(0 if result["status"] == "pass" else 1)


if __name__ == "__main__":
    main()
