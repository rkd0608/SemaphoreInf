"""Invocation-bound CPU prepare and GPU voice job inside the exact app image."""

import argparse
import asyncio
import hashlib
import io
import json
import math
import os
import re
import secrets
import signal
import subprocess
import sys
import time
import urllib.request
import wave
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
sys.path.insert(0, str(ROOT))
from infra.validation.native_voice import resample_pcm16, voice_session  # noqa: E402

CACHE = Path("/cache")
BINARY = ROOT / "bin/sema-app"


def digest(data):
    """SHA-256 a pinned input."""
    return hashlib.sha256(data).hexdigest()


def pinned_snapshot(cache):
    """The probe's pinned model snapshot in the shared cache (standard Hugging Face layout).

    The app serves this local folder: an engine given a repo id may re-resolve another
    revision offline (B5 run 1), while a local path is exactly the pinned commit.
    """
    folder = "models--" + cache["repo"].replace("/", "--")
    return CACHE / cache["cache_subdir"] / folder / "snapshots" / cache["revision"]


def validate_bundle(plan):
    """Validate the uploaded executable and immutable app/probe contracts."""
    BINARY.chmod(0o755)
    if digest(BINARY.read_bytes()) != plan["binary_sha256"]:
        raise ValueError("app_binary_digest_mismatch")
    for path, expected in (
        (plan["app_spec"], plan["app_spec_file_sha256"]),
        (plan["probe"], plan["probe_sha256"]),
    ):
        if digest((ROOT / path).read_bytes()) != expected:
            raise ValueError("app_or_probe_digest_mismatch")
    receipt = json.loads((ROOT / "receipt.json").read_text())
    if receipt["image"] != plan["image"] or receipt["spec_sha256"] != plan["spec_sha256"]:
        raise ValueError("outer_receipt_binding_mismatch")
    checked = subprocess.run(
        [
            str(BINARY),
            "validate",
            "--spec",
            str(ROOT / plan["app_spec"]),
            "--container-receipt",
            str(ROOT / "receipt.json"),
        ],
        capture_output=True,
        text=True,
        timeout=30,
        check=True,
    )
    if json.loads(checked.stdout)["spec_sha256"] != plan["spec_sha256"]:
        raise ValueError("defaulted_spec_digest_mismatch")
    return receipt


def prepare(plan, run_id):
    """Check the exact image on CPU and cache pinned weights plus native wire input."""
    from huggingface_hub import snapshot_download
    from websockets.asyncio.client import connect  # noqa: F401 -- exact-image import canary

    contract = json.loads((ROOT / plan["probe"]).read_text())
    spec = json.loads((ROOT / plan["app_spec"]).read_text())
    cache = contract["model_cache"]
    model, revision = cache["repo"], cache["revision"]
    snapshot = pinned_snapshot(cache)
    # B5 run 1: a repo id made the engine re-resolve 'main' offline; serve the pinned folder.
    if spec["command"][2] != str(snapshot):
        raise ValueError("app_must_serve_the_pinned_local_snapshot")
    fetched = snapshot_download(
        model, revision=revision, cache_dir=str(CACHE / cache["cache_subdir"])
    )
    if Path(fetched).resolve() != snapshot.resolve():
        raise ValueError("pinned_snapshot_path_mismatch")
    if not (snapshot / "config.json").is_file():
        raise ValueError("pinned_snapshot_incomplete")
    # Loading the app command's help on CPU detects unsupported flags before GPU time.
    help_result = subprocess.run(
        [*spec["command"], "--help=all"], capture_output=True, text=True, timeout=120, check=True
    )
    for flag in ("--revision", "--omni", "--deploy-config", "--served-model-name"):
        if flag not in help_result.stdout + help_result.stderr:
            raise ValueError("app_command_flag_missing:" + flag)
    config_path = Path(spec["command"][spec["command"].index("--deploy-config") + 1])
    if not config_path.is_file():
        raise ValueError("app_bundled_config_missing")
    stimulus = contract["stimulus"]
    with urllib.request.urlopen(stimulus["url"], timeout=60) as response:
        wav_bytes = response.read(8 * 1024 * 1024 + 1)
    if digest(wav_bytes) != stimulus["sha256"]:
        raise ValueError("stimulus_digest_mismatch")
    with wave.open(io.BytesIO(wav_bytes)) as audio:
        if (
            audio.getnchannels() != 1
            or audio.getsampwidth() != 2
            or audio.getframerate() != stimulus["source_sample_rate_hz"]
        ):
            raise ValueError("stimulus_format_mismatch")
        pcm = resample_pcm16(
            audio.readframes(audio.getnframes()),
            audio.getframerate(),
            stimulus["wire_sample_rate_hz"],
        )
    if not pcm or len(pcm) % 2:
        raise ValueError("prepared_wire_pcm_invalid")
    prepared = {
        "run_id": run_id,
        "plan_sha256": plan["plan_sha256"],
        "pcm_sha256": digest(pcm),
        "pcm_bytes": len(pcm),
        "sample_rate_hz": stimulus["wire_sample_rate_hz"],
        "config_sha256": digest(config_path.read_bytes()),
        "resampler": "dc_normalized_blackman_sinc_32tap",
        "model": model,
        "revision": revision,
    }
    (CACHE / f"app-{run_id}-input.pcm").write_bytes(pcm)
    (CACHE / f"app-{run_id}-prepared.json").write_text(json.dumps(prepared))
    return {
        "status": "pass",
        "prepared": prepared,
        "canaries": {
            "binary": True,
            "spec_receipt": True,
            "command_help": True,
            "bundled_config": True,
            "native_voice_import": True,
        },
    }


def hardware():
    """Read stable device identity and memory for every visible GPU."""
    out = subprocess.run(
        [
            "nvidia-smi",
            "--query-gpu=uuid,name,memory.total,memory.used",
            "--format=csv,noheader,nounits",
        ],
        capture_output=True,
        text=True,
        timeout=20,
        check=True,
    ).stdout
    result = []
    for line in out.strip().splitlines():
        uuid, name, total, used = (part.strip() for part in line.split(","))
        result.append({"uuid": uuid, "name": name, "total_mib": int(total), "used_mib": int(used)})
    return result


def control(path, token):
    """Read authenticated local operator state without storing its bearer."""
    request = urllib.request.Request(
        "http://127.0.0.1:8097" + path, headers={"Authorization": "Bearer " + token}
    )
    with urllib.request.urlopen(request, timeout=3) as response:
        return json.load(response)


def wait_ready(process, token, timeout, *, minimum_restarts=0, usage_count=0):
    """Wait only for healthy, accounted, nonquarantined capacity."""
    deadline = time.monotonic() + timeout
    while time.monotonic() < deadline:
        if process.poll() is not None:
            raise RuntimeError("entry_exited_before_ready")
        try:
            state, usage = control("/status", token), control("/usage", token)
            if usage["admission"]["failed_replicas"]:
                raise RuntimeError("entry_replica_quarantined")
            if (
                state["ready"]
                and (state.get("execution") or {}).get("restarts", -1) >= minimum_restarts
                and sum(row["sessions"] for row in usage["usage"]) == usage_count
            ):
                return state
        except (OSError, ValueError):
            pass
        time.sleep(0.5)
    raise RuntimeError("entry_readiness_deadline")


def stop_entry(process):
    """Stop the gateway and await its independent runtime/baseline cleanup."""
    if process.poll() is None:
        os.killpg(process.pid, signal.SIGTERM)
    try:
        code = process.wait(timeout=120)
    except subprocess.TimeoutExpired:
        os.killpg(process.pid, signal.SIGKILL)
        process.wait(timeout=10)
        raise RuntimeError("entry_shutdown_unconfirmed_after_escalation") from None
    if code != 0:
        raise RuntimeError("entry_shutdown_failed")


def gpu(plan, run_id):
    """Exercise the app/gateway, automatic restart and second fresh voice response."""
    prepared = json.loads((CACHE / f"app-{run_id}-prepared.json").read_text())
    pcm = (CACHE / f"app-{run_id}-input.pcm").read_bytes()
    if (
        prepared["run_id"] != run_id
        or prepared["plan_sha256"] != plan["plan_sha256"]
        or digest(pcm) != prepared["pcm_sha256"]
    ):
        raise ValueError("prepared_inputs_not_bound_to_this_run")
    contract = json.loads((ROOT / plan["probe"]).read_text())
    if not (pinned_snapshot(contract["model_cache"]) / "config.json").is_file():
        raise ValueError("pinned_snapshot_missing")
    before = hardware()
    if (
        len(before) != 2
        or len({row["uuid"] for row in before}) != 2
        or any("H100" not in row["name"] or row["total_mib"] < 75000 for row in before)
    ):
        raise ValueError("exact_two_h100_hardware_required")
    token, session_token = secrets.token_hex(32), secrets.token_hex(32)
    env = {
        **os.environ,
        "SEMA_APP_CONTROL_TOKEN": token,
        "SEMA_APP_SESSION_TOKEN": session_token,
        "HF_HUB_OFFLINE": "1",
    }
    report = {"status": "fail", "hardware_before": before, "sessions": []}
    process = None
    log_path = CACHE / f"app-{run_id}-entry.log"
    usage_path = CACHE / f"app-{run_id}-usage.jsonl"
    try:
        with log_path.open("w") as log:
            process = subprocess.Popen(
                [
                    str(BINARY),
                    "contained-gateway",
                    "--spec",
                    str(ROOT / plan["app_spec"]),
                    "--container-receipt",
                    str(ROOT / "receipt.json"),
                    "--gpus",
                    ",".join(row["uuid"] for row in before),
                    "--tenant",
                    "b5-proof",
                    "--usage-log",
                    str(usage_path),
                ],
                env=env,
                stdout=log,
                stderr=log,
                start_new_session=True,
            )
            first_ready = wait_ready(process, token, 1800)
            report["initial_execution"] = first_ready["execution"]
            report["sessions"].append(
                asyncio.run(
                    voice_session(
                        "ws://127.0.0.1:8080/v1/apps/"
                        + json.loads((ROOT / plan["app_spec"]).read_text())["name"]
                        + "/sessions",
                        session_token,
                        contract,
                        pcm,
                        90,
                    )
                )
            )
            second_ready = wait_ready(process, token, 1890, minimum_restarts=1, usage_count=1)
            report["restart_execution"] = second_ready["execution"]

            async def finish_gateway():
                """End the second connection by gateway shutdown, without a third load."""
                await asyncio.to_thread(stop_entry, process)

            report["sessions"].append(
                asyncio.run(
                    voice_session(
                        "ws://127.0.0.1:8080/v1/apps/"
                        + json.loads((ROOT / plan["app_spec"]).read_text())["name"]
                        + "/sessions",
                        session_token,
                        contract,
                        pcm,
                        60,
                        before_close=finish_gateway,
                    )
                )
            )
        sessions = report["sessions"]
        for key in ("gateway_session_id", "native_session_id", "response_id"):
            if sessions[0][key] == sessions[1][key]:
                raise RuntimeError("fresh_session_identity_not_observed")
        baseline = first_ready["execution"]["idle_baseline_mib"]
        if second_ready["execution"]["idle_baseline_mib"] != baseline or baseline != {
            row["uuid"]: row["used_mib"] for row in before
        }:
            raise RuntimeError("restart_baseline_identity_mismatch")
        report["status"] = "pass"
    finally:
        if process is not None:
            try:
                stop_entry(process)
                report["entry_exit_code"] = process.poll()
            except Exception as exc:
                report.update(status="fail", cleanup_error_type=type(exc).__name__)
        after = hardware()
        report["hardware_after"] = after
        if report["status"] != "pass" and log_path.exists():
            report["entry_log_tail"] = (
                log_path.read_text(errors="replace")[-12000:]
                .replace(token, "[redacted]")
                .replace(session_token, "[redacted]")
            )
        baseline = report.get("initial_execution", {}).get("idle_baseline_mib", {})
        if (
            {row["uuid"] for row in after} != {row["uuid"] for row in before}
            or not baseline
            or any(row["used_mib"] > baseline.get(row["uuid"], -1) for row in after)
        ):
            report["status"] = "fail"
            report["gpu_idle_baseline_confirmed"] = False
        else:
            report["gpu_idle_baseline_confirmed"] = True
        rows = (
            [json.loads(line) for line in usage_path.read_text().splitlines()]
            if usage_path.exists()
            else []
        )
        report["usage"] = rows
        app_name = json.loads((ROOT / plan["app_spec"]).read_text())["name"]
        if (
            len(rows) != 2
            or any(
                row["tenant_id"] != "b5-proof"
                or row["app"] != app_name
                or not math.isfinite(row["session_minutes"])
                or row["session_minutes"] <= 0
                for row in rows
            )
            or {row["session_id"] for row in rows}
            != {session["gateway_session_id"] for session in report["sessions"]}
        ):
            report["status"] = "fail"
        # Persist partial failure evidence before an exception can leave this function.
        (CACHE / f"app-{run_id}-gpu-detail.json").write_text(json.dumps(report, indent=2))
    return report


def main():
    """Persist an invocation-bound report even if preparation or serving fails."""
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("phase", choices=("prepare", "gpu"))
    parser.add_argument("--run-id", required=True)
    args = parser.parse_args()
    if len(args.run_id) != 32 or any(c not in "0123456789abcdef" for c in args.run_id):
        raise ValueError("invalid_run_id")
    plan = json.loads((ROOT / "plan.json").read_text())
    report = {
        "phase": args.phase,
        "run_id": args.run_id,
        "plan_sha256": plan["plan_sha256"],
        "status": "fail",
    }
    try:
        receipt = validate_bundle(plan)
        if receipt["run_id"] != args.run_id:
            raise ValueError("receipt_run_id_mismatch")
        report.update(
            prepare(plan, args.run_id) if args.phase == "prepare" else gpu(plan, args.run_id)
        )
    except Exception as exc:
        report.update(error_type=type(exc).__name__)
        detail_code = str(exc)
        if re.fullmatch(r"[A-Za-z0-9_:.-]{1,200}", detail_code):
            report["failure_code"] = detail_code
        detail = CACHE / f"app-{args.run_id}-gpu-detail.json"
        if args.phase == "gpu" and detail.exists():
            report.update(json.loads(detail.read_text()))
            report["status"] = "fail"
    CACHE.mkdir(exist_ok=True)
    (CACHE / f"app-{args.run_id}-{args.phase}.json").write_text(json.dumps(report, indent=2) + "\n")
    print(json.dumps({"phase": args.phase, "status": report["status"]}), flush=True)


if __name__ == "__main__":
    main()
