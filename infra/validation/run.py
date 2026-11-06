"""Cost-bounded cloud validation launcher: CPU preparation before one short GPU attempt."""

import argparse
import fcntl
import io
import json
import math
import os
import sys
import time
import zipfile
from pathlib import Path
from uuid import uuid4

import modal

ROOT = Path(__file__).resolve().parents[2]
if not __package__:
    sys.path.insert(0, str(ROOT))
from infra.validation.preflight import current_readiness  # noqa: E402 -- direct script entry point

PINS = json.loads((Path(__file__).parent / "pins.json").read_text())


def reserve_budget(path: Path, ceiling: float, amount: float, gpu: bool) -> str:
    """Reserve cumulatively before cloud access; failed attempts retain their envelope."""
    if not all(math.isfinite(value) and value > 0 for value in (ceiling, amount)):
        raise ValueError("budget and reservation must be finite and positive")
    path.parent.mkdir(parents=True, exist_ok=True)
    with path.open("a+") as stream:
        fcntl.flock(stream, fcntl.LOCK_EX)
        stream.seek(0)
        raw = stream.read()
        state = (
            json.loads(raw)
            if raw
            else {"basis": "reserved compute, not actual billing", "entries": []}
        )
        approved = state.get("approved_compute_allowance_usd", ceiling)
        if not math.isfinite(approved) or approved <= 0 or ceiling > approved:
            raise ValueError("requested budget exceeds recorded approval; no cloud job launched")
        total = sum(entry["reserved_usd"] for entry in state["entries"])
        if total + amount > ceiling:
            raise ValueError(
                f"cumulative compute envelope {total + amount:.3f} exceeds "
                f"budget {ceiling:.2f}; no cloud job launched"
            )
        identity = uuid4().hex
        state["entries"].append({"id": identity, "reserved_usd": round(amount, 6), "gpu": gpu})
        stream.seek(0)
        stream.truncate()
        stream.write(json.dumps(state, indent=2) + "\n")
        stream.flush()
        os.fsync(stream.fileno())
        return identity


def bundle() -> bytes:
    """Upload allowlisted source, excluding credentials, caches and repository metadata."""
    output = io.BytesIO()
    with zipfile.ZipFile(output, "w", zipfile.ZIP_DEFLATED) as archive:
        for directory in ["adapters/src", "runner/src", "protocol/python"]:
            for path in (ROOT / directory).rglob("*"):
                if path.is_file() and not {".venv", "__pycache__"}.intersection(path.parts):
                    archive.write(path, path.relative_to(ROOT))
        for name in ["probe.py", "qualification.py", "job.py", "pins.json"]:
            path = ROOT / "infra/validation" / name
            archive.write(path, path.relative_to(ROOT))
    return output.getvalue()


def upload(sandbox, payload: bytes) -> None:
    """Transfer the allowlisted source bundle through the sandbox process stream."""
    process = sandbox.exec(
        "python",
        "-c",
        "import io,sys,zipfile;zipfile.ZipFile(io.BytesIO(sys.stdin.buffer.read()))"
        '.extractall("/work/semaphore")',
        timeout=60,
    )
    process.stdin.write(payload)
    process.stdin.write_eof()
    process.stdin.drain()
    if process.wait() != 0:
        raise RuntimeError(process.stderr.read())


class ValidationJobError(RuntimeError):
    """Retain invocation and last in-memory checkpoint when the remote stream is lost."""

    def __init__(self, detail: str, job_run_id: str, last_progress: dict | None) -> None:
        """Carry failure evidence without creating progress files."""
        super().__init__(detail)
        self.job_run_id = job_run_id
        self.last_progress = last_progress


def execute(
    sandbox,
    phase: str,
    endurance: bool = False,
    qualification: bool = False,
    invocation_id: str | None = None,
) -> dict:
    """Execute a bounded job and read only its metadata report."""
    invocation_id = invocation_id or uuid4().hex
    process = sandbox.exec(
        "python",
        "/work/semaphore/infra/validation/job.py",
        phase,
        "--run-id",
        invocation_id,
        *(["--endurance-seconds", "3600"] if endurance and phase == "gpu" else []),
        *(["--qualification-seconds", "3600"] if qualification and phase == "gpu" else []),
        timeout=1200 if phase == "prepare" else (4620 if endurance or qualification else 810),
    )
    # Keep the latest checkpoint in memory, not an extra progress file or JSONL recorder.
    last_progress = None
    try:
        for line in process.stdout:
            try:
                event = json.loads(line)
            except ValueError:
                event = {}
            if event.get("phase") == "single_session_soak":
                last_progress = event
                print(
                    f"Soak: {event['elapsed_s']:.0f}s, {event['audio_chunks']} audio chunks",
                    flush=True,
                )
            else:
                print(line, end="", flush=True)
        code = process.wait()
    except Exception as exc:
        raise ValidationJobError(str(exc), invocation_id, last_progress) from exc
    try:
        read = sandbox.exec("cat", f"/cache/{phase}-result.json", timeout=30)
        raw = read.stdout.read()
        if read.wait() != 0:
            raise RuntimeError("validation job did not produce a report")
        report = json.loads(raw)
        if report.get("job_run_id") != invocation_id:
            raise RuntimeError("stale validation report does not match this invocation")
        if phase == "gpu" and report.get("status") == "fail":
            diagnostic = sandbox.exec("tail", "-c", "16000", "/cache/engine.log", timeout=30)
            report["engine_log_tail"] = diagnostic.stdout.read()
            diagnostic.wait()
        if code != 0 and report.get("status") != "fail":
            raise RuntimeError("validation job exited without a reason-coded failure")
        return report
    except Exception as exc:
        raise ValidationJobError(str(exc), invocation_id, last_progress) from exc


def main() -> None:
    """Run CPU prep by default; --gpu-smoke opts into a bounded paid GPU attempt."""
    parser = argparse.ArgumentParser()
    mode = parser.add_mutually_exclusive_group()
    mode.add_argument("--gpu-smoke", action="store_true")
    mode.add_argument("--gpu-endurance", action="store_true")
    mode.add_argument(
        "--gpu-baseline",
        "--gpu-qualification",
        dest="gpu_qualification",
        action="store_true",
        help="public history + continuous hour only; does not seal Wave 2",
    )
    mode.add_argument(
        "--gpu-seal",
        action="store_true",
        help="full Wave-2 run; blocked until real state probes exist",
    )
    parser.add_argument("--plan-only", action="store_true")
    parser.add_argument("--budget-usd", type=float, default=5)
    parser.add_argument("--output", type=Path, default=ROOT / "docs/verification/gpu-attempt.json")
    parser.add_argument(
        "--budget-ledger", type=Path, default=ROOT / "docs/verification/gpu-budget.json"
    )
    args = parser.parse_args()
    ready = current_readiness()
    if args.gpu_seal:
        # Must precede reservation, cloud auth, image build and any upload. The
        # current binding cannot qualify recovery by spending more GPU time.
        if args.plan_only:
            print(json.dumps(ready, indent=2))
            return
        raise ValueError("full Wave-2 GPU qualification blocked: " + ", ".join(ready["blockers"]))
    # Conservative compute envelope, not an account-wide billing cap. No retries or scaling.
    gpu = args.gpu_smoke or args.gpu_endurance or args.gpu_qualification
    gpu_seconds = 4800 if args.gpu_endurance or args.gpu_qualification else 900
    # 4 physical CPU cores + 32 GiB at current Sandbox rates are ~$1.34/h.
    # Reserve $1.50/h for CPU preparation and $7/h for the same resources plus H100.
    estimate = 1.5 * (1200 / 3600) + (7.0 * (gpu_seconds / 3600) if gpu else 0)
    if not math.isfinite(args.budget_usd) or args.budget_usd <= 0:
        raise ValueError("budget must be finite and positive")
    if args.plan_only:
        prior = (
            json.loads(args.budget_ledger.read_text())
            if args.budget_ledger.exists()
            else {"entries": []}
        )
        total = sum(entry["reserved_usd"] for entry in prior["entries"])
        print(
            json.dumps(
                {
                    "gpu": "H100" if gpu else None,
                    "gpu_lifetime_seconds": gpu_seconds if gpu else 0,
                    "additional_compute_envelope_usd": round(estimate, 6),
                    "cumulative_compute_envelope_usd": round(total + estimate, 6),
                    "within_requested_ceiling": total + estimate <= args.budget_usd,
                    "within_recorded_approval": total + estimate
                    <= prior.get("approved_compute_allowance_usd", args.budget_usd),
                    "cpu_prepare_rate_usd_per_hour": 1.5,
                    "gpu_container_rate_usd_per_hour": 7.0,
                    "cloud_contacted": False,
                    "wave2_readiness": ready,
                },
                indent=2,
            )
        )
        return
    if estimate > args.budget_usd:
        raise ValueError("requested compute envelope exceeds budget")
    if gpu and ready["baseline_blockers"]:
        raise ValueError("GPU prerequisite blocked: " + ", ".join(ready["baseline_blockers"]))
    reservation = reserve_budget(args.budget_ledger, args.budget_usd, estimate, gpu)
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
    payload = bundle()
    report = {
        "pins": PINS,
        "qualification_complete": False,
        "budget_usd": args.budget_usd,
        "budget_reservation_id": reservation,
        "conservative_compute_envelope_usd": round(estimate, 3),
        "compute_rate_basis": {
            "cpu_prepare_usd_per_hour": 1.5,
            "gpu_container_usd_per_hour": 7.0,
            "source": "https://modal.com/pricing",
            "checked_on": "2026-11-04",
        },
        "phases": [],
    }
    started = time.monotonic()
    for phase in ["prepare", "gpu"] if gpu else ["prepare"]:
        print(json.dumps({"phase": phase, "action": "starting", "gpu": phase == "gpu"}), flush=True)
        sandbox = None
        invocation_id = uuid4().hex
        result = {
            "status": "fail",
            "phase": phase,
            "job_run_id": invocation_id,
            "error": "validation_interrupted",
        }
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
                timeout=gpu_seconds if phase == "gpu" else 1200,
                idle_timeout=60,
                volumes={"/cache": volume},
                env={
                    "HF_HOME": "/cache/hf",
                    "HF_HUB_DISABLE_TELEMETRY": "1",
                    "VLLM_CACHE_ROOT": "/cache/vllm",
                    "TRITON_CACHE_DIR": "/cache/triton",
                },
            )
            upload(sandbox, payload)
            result = execute(
                sandbox, phase, args.gpu_endurance, args.gpu_qualification, invocation_id
            )
            result["sandbox_id"] = sandbox.object_id
        except Exception as exc:
            result = {
                "status": "fail",
                "phase": phase,
                "error_type": type(exc).__name__,
                "error": str(exc),
                "job_run_id": getattr(exc, "job_run_id", invocation_id),
                "last_checkpoint": getattr(exc, "last_progress", None),
            }
            if sandbox is not None:
                try:
                    result["pre_cleanup_exit_code"] = sandbox.poll()
                except Exception as status_exc:
                    result["pre_cleanup_status_error"] = str(status_exc)
        finally:
            if sandbox is not None:
                try:
                    sandbox.terminate(wait=True)
                    result["sandbox_terminated"] = True
                except Exception as cleanup_exc:
                    result["status"] = "fail"
                    result["cleanup_error"] = str(cleanup_exc)
                    result["sandbox_terminated"] = False
                result["sandbox_id"] = sandbox.object_id
        report["phases"].append(result)
        args.output.parent.mkdir(parents=True, exist_ok=True)
        args.output.write_text(json.dumps(report, indent=2))
        if "measurement_profile" in result:
            measurements = args.output.with_name(args.output.stem + "-observations.json")
            measurements.write_text(json.dumps(result["measurement_profile"], indent=2))
        if result.get("status") == "fail":
            break
    report["elapsed_s"] = round(time.monotonic() - started, 3)
    args.output.write_text(json.dumps(report, indent=2))
    print(
        json.dumps({"report": str(args.output), "status": report["phases"][-1]["status"]}),
        flush=True,
    )
    raise SystemExit(1 if report["phases"][-1]["status"] == "fail" else 0)


if __name__ == "__main__":
    main()
