"""Launch one model package on GPU through the generic platform path (plan 10, M3).

Plans offline by default. ``--run`` claims a single-use, package-pinned authorization from the
budget ledger, prepares on CPU, then runs at most one GPU allocation sized by the package, and
always records provider status before terminating owned sandboxes.
"""

import argparse
import fcntl
import hashlib
import io
import json
import os
import subprocess
import sys
import tempfile
import zipfile
from pathlib import Path
from uuid import uuid4

ROOT = Path(__file__).resolve().parents[2]
if not __package__:
    sys.path.insert(0, str(ROOT))
for _directory in (ROOT / "adapters/src", ROOT / "runner/src", ROOT / "protocol/python"):
    sys.path.insert(0, str(_directory))

from semaphore_adapters.model_package import load_package  # noqa: E402

STANDING = "standing_wave2_campaign_authorization"
# scenario -> (cpu_s, gpu_s): CPU prepare includes the model download; GPU covers startup
# (<=900 s), a 90 s session, a restart release (<=900 s), the second session and margin.
SCENARIOS = {"smoke": (1800, 2100), "continuous": (1800, 2700)}
CPU_USD_PER_HOUR = 1.5
GPU_USD_PER_HOUR = 7.0
HARNESS = ("package_job.py", "probe.py", "qualification.py", "pins.json")


def digest(data: bytes) -> str:
    """SHA-256 of bytes."""
    return hashlib.sha256(data).hexdigest()


def envelope(scenario: str, gpus: int) -> float:
    """Conservative list-rate envelope for one scenario on the package GPU count."""
    cpu_s, gpu_s = SCENARIOS[scenario]
    return round(CPU_USD_PER_HOUR * cpu_s / 3600 + GPU_USD_PER_HOUR * gpus * gpu_s / 3600, 6)


def build_enginectl(target: Path) -> None:
    """Cross-compile the agent's supervisor for the Linux container (static, no cgo)."""
    env = {**os.environ, "GOOS": "linux", "GOARCH": "amd64", "CGO_ENABLED": "0"}
    subprocess.run(
        ["go", "build", "-trimpath", "-o", str(target), "./cmd/sema-enginectl"],
        cwd=ROOT,
        env=env,
        check=True,
    )


def bundle(package: Path, enginectl: bytes) -> bytes:
    """Allowlisted sources only: no credentials, caches, virtual environments or git metadata."""
    files: dict[str, bytes] = {}
    for folder in ("adapters/src", "runner/src", "protocol/python"):
        for path in sorted((ROOT / folder).rglob("*.py")):
            if not {"__pycache__", ".venv"}.intersection(path.parts):
                files[str(path.relative_to(ROOT))] = path.read_bytes()
    for name in HARNESS:
        files["infra/validation/" + name] = (ROOT / "infra/validation" / name).read_bytes()
    files[str(package.resolve().relative_to(ROOT))] = package.read_bytes()
    files["bin/sema-enginectl"] = enginectl
    files["package-bundle.json"] = json.dumps(
        {name: digest(data) for name, data in sorted(files.items())}, sort_keys=True
    ).encode()
    output = io.BytesIO()
    with zipfile.ZipFile(output, "w", zipfile.ZIP_DEFLATED) as archive:
        for name, data in sorted(files.items()):
            archive.writestr(name, data)
    return output.getvalue()


def plan(package_path: Path, scenario: str, ledger: Path, budget: float) -> dict:
    """Offline plan: what one run would pin, cost and check; no cloud contact."""
    package = load_package(package_path)
    state = json.loads(ledger.read_text())
    prior = round(sum(entry["reserved_usd"] for entry in state["entries"]), 6)
    cost = envelope(scenario, package.engine.gpus)
    cpu_s, gpu_s = SCENARIOS[scenario]
    return {
        "scope": "generic_package_serving_not_qualification",
        "package": str(package_path.resolve().relative_to(ROOT)),
        "package_sha256": digest(package_path.read_bytes()),
        "package_name": package.name,
        "model": package.model.id,
        "model_revision": package.model.revision,
        "engine_image": package.engine.image,
        "gpu": f"{package.engine.gpu_type}!:{package.engine.gpus}",
        "gpus": package.engine.gpus,
        "scenario": scenario,
        "cpu_timeout_s": cpu_s,
        "gpu_timeout_s": gpu_s,
        "additional_compute_envelope_usd": cost,
        "prior_reserved_usd": prior,
        "cumulative_reserved_usd": round(prior + cost, 6),
        "within_recorded_approval": round(prior + cost, 6)
        <= state["approved_compute_allowance_usd"],
        "within_requested_ceiling": round(prior + cost, 6) <= budget,
        "rates": {
            "cpu_container_usd_per_hour": CPU_USD_PER_HOUR,
            "gpu_usd_per_hour_each": GPU_USD_PER_HOUR,
        },
        "no_retries": True,
        "cloud_contacted": False,
        "qualification_complete": False,
    }


def claim(ledger: Path, key: str, evidence: dict, budget: float) -> str:
    """Claim one unused, package-pinned authorization and reserve its envelope atomically."""
    with ledger.open("r+") as stream:
        fcntl.flock(stream, fcntl.LOCK_EX)
        state = json.load(stream)
        record = state.get(key)
        total = round(sum(entry["reserved_usd"] for entry in state["entries"]), 6)
        cost = evidence["additional_compute_envelope_usd"]
        if (
            not key.startswith("campaign_")
            or not key.endswith("_authorization")
            or not isinstance(state.get(STANDING), dict)
            or not isinstance(record, dict)
            or record.get("standing_authorization") != STANDING
            or record.get("claimed_by")
            or record.get("maximum_attempts") != 1
            or any(
                record.get(name) != evidence[name]
                for name in ("package_sha256", "scenario", "gpus", "cpu_timeout_s", "gpu_timeout_s")
            )
            or record.get("prior_reserved_usd") != total
            or record.get("additional_reserved_compute_cap_usd", 0) < cost
            or budget > state["approved_compute_allowance_usd"]
            or round(total + cost, 6) > budget
        ):
            raise ValueError("package_run_requires_unclaimed_matching_authorization_and_budget")
        identity = uuid4().hex
        record["claimed_by"] = identity
        state["entries"].append(
            {
                "id": identity,
                "reserved_usd": cost,
                "gpu": True,
                "purpose": f"one {evidence['package_name']} {evidence['scenario']} package run",
                "authorization_key": key,
                "no_retries": True,
            }
        )
        stream.seek(0)
        stream.truncate()
        stream.write(json.dumps(state, indent=2) + "\n")
    return identity


def execute(sandbox, phase: str, run_id: str, timeout_s: int) -> dict:
    """Stream job progress and fetch its invocation-bound report."""
    process = sandbox.exec(
        "python",
        "/work/semaphore/infra/validation/package_job.py",
        phase,
        "--run-id",
        run_id,
        timeout=timeout_s - 60,
    )
    for line in process.stdout:
        print(line, end="", flush=True)
    code = process.wait()
    read = sandbox.exec("cat", f"/cache/pkg-{run_id}-{phase}.json", timeout=15)
    raw = read.stdout.read()
    if read.wait() != 0:
        raise RuntimeError("package_report_missing")
    report = json.loads(raw)
    if report.get("run_id") != run_id or report.get("phase") != phase:
        raise RuntimeError("package_report_identity_mismatch")
    if code != 0 and report.get("status") != "fail":
        raise RuntimeError("package_exit_report_mismatch")
    return report


def launch(evidence: dict, payload: bytes, reservation: str, output: Path) -> dict:
    """Prepare on CPU, then at most one GPU phase; always terminate owned sandboxes."""
    import modal

    from infra.validation.run import upload

    if not os.environ.get("MODAL_TOKEN_ID") or not os.environ.get("MODAL_TOKEN_SECRET"):
        raise ValueError("Modal test credentials must be configured in the local environment")
    report = {
        **evidence,
        "reservation_id": reservation,
        "phases": [],
        "status": "fail",
        "cloud_contact_attempted": True,
    }
    run_id = uuid4().hex
    try:
        client = modal.Client.from_credentials(
            os.environ["MODAL_TOKEN_ID"], os.environ["MODAL_TOKEN_SECRET"]
        )
        app = modal.App.lookup("semaphoreinf-gpu-validation", create_if_missing=True, client=client)
        image = modal.Image.from_registry(evidence["engine_image"])
        volume = modal.Volume.from_name(
            "semaphoreinf-validation-model-cache", create_if_missing=True, client=client
        )
        report["cloud_contacted"] = True
        for phase in ("prepare", "gpu"):
            sandbox = None
            result = {"run_id": run_id, "phase": phase, "status": "fail"}
            timeout = evidence["cpu_timeout_s"] if phase == "prepare" else evidence["gpu_timeout_s"]
            try:
                sandbox = modal.Sandbox.create(
                    "sleep",
                    "infinity",
                    app=app,
                    client=client,
                    image=image,
                    gpu=evidence["gpu"] if phase == "gpu" else None,
                    cpu=(8, 8),
                    memory=(65536, 65536),
                    timeout=timeout,
                    idle_timeout=60,
                    volumes={"/cache": volume},
                    env={
                        "HF_HOME": "/cache/hf",
                        "HF_HUB_DISABLE_TELEMETRY": "1",
                        "VLLM_CACHE_ROOT": "/cache/vllm",
                        "SEMA_PACKAGE": evidence["package"],
                        "SEMA_PACKAGE_SCENARIO": evidence["scenario"],
                    },
                )
                upload(sandbox, payload)
                result = execute(sandbox, phase, run_id, timeout)
            except Exception as exc:
                result.update(status="fail", error_type=type(exc).__name__, error=str(exc)[-4000:])
            finally:
                if sandbox is not None:
                    result["sandbox_id"] = sandbox.object_id
                    try:
                        result["pre_cleanup_exit_code"] = sandbox.poll()
                    except Exception as status_exc:
                        result["pre_cleanup_status_error"] = type(status_exc).__name__
                    try:
                        sandbox.terminate(wait=True)
                        result["sandbox_terminated"] = True
                    except Exception as exc:
                        result.update(
                            status="fail", sandbox_terminated=False, cleanup_error=str(exc)
                        )
                report["phases"].append(result)
                output.write_text(json.dumps(report, indent=2) + "\n")
            if result.get("status") != "pass":
                break
        if len(report["phases"]) == 2 and all(p["status"] == "pass" for p in report["phases"]):
            report["status"] = "pass"
    except Exception as exc:
        report.update(error_type=type(exc).__name__, error=str(exc))
    finally:
        output.write_text(json.dumps(report, indent=2) + "\n")
    return report


def main() -> None:
    """Plan offline by default; --run claims a recorded authorization first."""
    parser = argparse.ArgumentParser()
    parser.add_argument("--package", type=Path, required=True)
    parser.add_argument("--scenario", choices=sorted(SCENARIOS), default="smoke")
    parser.add_argument("--run", action="store_true")
    parser.add_argument("--authorization", default="")
    parser.add_argument("--budget-usd", type=float, required=True)
    parser.add_argument(
        "--budget-ledger", type=Path, default=ROOT / "docs/verification/gpu-budget.json"
    )
    parser.add_argument("--output", type=Path)
    args = parser.parse_args()
    evidence = plan(args.package, args.scenario, args.budget_ledger, args.budget_usd)
    if not args.run:
        print(json.dumps(evidence, indent=2))
        return
    if args.output is None or args.output.exists():
        parser.error("--run needs a new --output report path")
    with tempfile.TemporaryDirectory() as directory:
        binary = Path(directory) / "sema-enginectl"
        build_enginectl(binary)
        payload = bundle(args.package, binary.read_bytes())
    reservation = claim(args.budget_ledger, args.authorization, evidence, args.budget_usd)
    report = launch(
        {**evidence, "authorization_key": args.authorization}, payload, reservation, args.output
    )
    print(f"Package run {report['status']}: {args.output}", flush=True)
    raise SystemExit(0 if report["status"] == "pass" else 1)


if __name__ == "__main__":
    main()
