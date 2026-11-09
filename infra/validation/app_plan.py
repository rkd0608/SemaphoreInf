"""Offline B5 app-container proof plan. This tool has no cloud launch operation."""

import argparse
import hashlib
import json
import os
import subprocess
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
SOURCES = (
    "go.mod",
    "go.sum",
    "cmd/sema-app/main.go",
    "pkg/appspec/appspec.go",
    "pkg/agent/app_replica.go",
    "pkg/agent/container_entry.go",
    "pkg/agent/engine_restart.go",
    "pkg/appcontrol/control.go",
    "pkg/appcontrol/pool.go",
    "pkg/appcontrol/usage.go",
    "pkg/gateway/app_proxy.go",
    "infra/validation/app_plan.py",
    "infra/validation/app_run.py",
    "infra/validation/app_job.py",
    "infra/validation/native_voice.py",
)
CPU_S = 1800
GPU_S = 4200


def sha(path):
    """Hash one pinned input."""
    return hashlib.sha256(path.read_bytes()).hexdigest()


def snapshot_path(cache):
    """The pinned snapshot folder, as the container sees the shared cache volume."""
    folder = "models--" + cache["repo"].replace("/", "--")
    return f"/cache/{cache['cache_subdir']}/{folder}/snapshots/{cache['revision']}"


def flag_value(command, flag):
    """The value after one flag, or None when the flag is absent."""
    return command[command.index(flag) + 1] if flag in command else None


def check_model_cache(spec, contract):
    """Refuse a spec that would let the engine re-resolve the model by name (B5 run 1)."""
    cache = contract["model_cache"]
    command = spec["command"]
    if len(command) < 3 or command[2] != snapshot_path(cache):
        raise ValueError("app_must_serve_the_pinned_local_snapshot")
    if flag_value(command, "--revision") != cache["revision"]:
        raise ValueError("app_revision_must_match_the_pinned_snapshot")
    if flag_value(command, "--served-model-name") != cache["repo"]:
        raise ValueError("served_model_name_must_match_the_probe_model")
    if contract["session_update"]["session"]["model"] != cache["repo"]:
        raise ValueError("probe_session_model_must_match_the_pinned_repo")


def plan(spec_path, probe_path, binary, cpu_evidence, ledger):
    """Read local evidence and emit a reviewable, unclaimed compute envelope."""
    data = binary.read_bytes()
    if data[:6] != b"\x7fELF\x02\x01" or int.from_bytes(data[18:20], "little") != 62:
        raise ValueError("linux_amd64_64bit_binary_required")
    env = {**os.environ, "GOPROXY": "off"}
    validation = subprocess.run(
        ["go", "run", "./cmd/sema-app", "validate", "--spec", str(spec_path)],
        cwd=ROOT,
        env=env,
        capture_output=True,
        text=True,
        check=True,
        timeout=90,
    )
    manifest = json.loads(validation.stdout)
    spec = json.loads(spec_path.read_text())
    probe = json.loads(probe_path.read_text())
    cpu = json.loads(cpu_evidence.read_text())
    gateway = cpu.get("gateway", {})
    if not (
        cpu.get("status") == "pass"
        and cpu.get("outer_image_verified")
        and cpu.get("container_removed")
        and cpu.get("app_stopped_before_outer_termination")
        and cpu.get("entry_exit_code") == 0
        and cpu.get("outer_alive_after_entry_shutdown")
        and cpu.get("gpu_used") is False
        and cpu.get("cloud_contacted") is False
        and gateway.get("sessions") == 2
        and gateway.get("opaque_text_binary")
        and gateway.get("fresh_after_each_close")
    ):
        raise ValueError("actual_cpu_container_entry_proof_required")
    if spec["gpu"] != {"type": "H100", "count": 2} or spec["scaling"]["max_replicas"] != 1:
        raise ValueError("this_bounded_campaign_requires_exact_two_H100_single_replica")
    if probe["stimulus"]["wire_sample_rate_hz"] != 24000:
        raise ValueError("wire_rate_must_match_the_pinned_client_contract")
    check_model_cache(spec, probe)
    state = json.loads(ledger.read_text())
    prior = round(sum(row["reserved_usd"] for row in state["entries"]), 6)
    # Proposed conservative rates include CPU/memory in BOTH phases. No allowance is raised here.
    cpu_hour, gpu_hour_each = 3.0, 7.0
    cost = round(cpu_hour * (CPU_S + GPU_S) / 3600 + gpu_hour_each * 2 * GPU_S / 3600, 6)
    return {
        "scope": "base_tier_app_container_serving_restart_reuse_not_qualification",
        "app_spec": str(spec_path.relative_to(ROOT)),
        "app_spec_file_sha256": sha(spec_path),
        "spec_sha256": manifest["spec_sha256"],
        "image": manifest["image"],
        "probe": str(probe_path.relative_to(ROOT)),
        "probe_sha256": sha(probe_path),
        "model_cache": {
            **probe["model_cache"],
            "snapshot_path": snapshot_path(probe["model_cache"]),
        },
        "binary_sha256": sha(binary),
        "binary_target": "linux/amd64",
        "sources": {name: sha(ROOT / name) for name in SOURCES},
        "local_cpu_proof": {
            "path": str(cpu_evidence.relative_to(ROOT)),
            "sha256": sha(cpu_evidence),
            "architecture": cpu["architecture"],
        },
        "provider_contract": {
            "runtime": "gvisor",
            "gpu": "H100!:2",
            "image": manifest["image"],
            "nested_docker": False,
            "container_receipt_owner": "outer launcher",
            "process_restart_gpu_baseline_owner": "in-container agent",
            "outer_termination_owner": "outer launcher",
            "sdk_version_inspected": "1.6.3",
        },
        "cpu_timeout_s": CPU_S,
        "gpu_timeout_s": GPU_S,
        "gpu_time_bounds": {
            "first_startup_s": 1800,
            "first_session_s": 90,
            "automatic_restart_startup_s": 1800,
            "second_session_s": 60,
            "cleanup_and_margin_s": 450,
        },
        "budget": {
            "prior_reserved_usd": prior,
            "additional_proposed_compute_envelope_usd": cost,
            "proposed_cumulative_reserved_usd": round(prior + cost, 6),
            "recorded_allowance_usd": state["approved_compute_allowance_usd"],
            "cpu_memory_envelope_usd_per_hour": cpu_hour,
            "gpu_envelope_usd_per_hour_each": gpu_hour_each,
            "includes_cpu_memory_in_gpu_phase": True,
            "rates_checked_date": "2026-11-08",
            "rates_source": "https://modal.com/pricing",
            "not_billed_spend": True,
            "within_current_allowance": round(prior + cost, 6)
            <= state["approved_compute_allowance_usd"],
            "allowance_raised": False,
            "authorization_claimed": False,
        },
        "pre_gpu_requirements": [
            "Local tests must pass; --run requires matching fresh authorization.",
            "CPU canary in exact image: binary, receipt, bundled config and command flags.",
            "CPU: fetch pinned model/WAV; prepare and hash native-contract 24 kHz PCM.",
            "User approval, pinned single-use authorization, allowance and resource registry.",
            "Fresh test credentials only in the launcher process environment.",
        ],
        "required_result": [
            "Exact two H100 devices with stable UUIDs; no fallback.",
            "Two fresh completed nonsilent voice responses through the admitted gateway.",
            "First close: automatic recycle, GPU idle baseline, restart before second admission.",
            "Two tenant/app usage records; no interpreted payloads in platform code.",
            "Process shutdown and same-device GPU baseline before outer termination.",
        ],
        "runtime_docs": [
            "https://modal.com/docs/guide/sandboxes",
            "https://modal.com/docs/sdk/py/latest/Sandbox",
            "https://modal.com/docs/guide/existing-images",
        ],
        "no_retries": True,
        "implementation_ready": True,
        "launch_ready": False,
        "cloud_contacted": False,
        "qualification_complete": False,
    }


def main():
    """Generate a plan without importing a provider SDK or contacting an account."""
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--spec", type=Path, default=ROOT / "apps/examples/qwen3_omni.json")
    parser.add_argument("--probe", type=Path, default=ROOT / "apps/probes/qwen3_omni_voice.json")
    parser.add_argument("--binary", type=Path, required=True)
    parser.add_argument("--cpu-evidence", type=Path, required=True)
    parser.add_argument("--ledger", type=Path, default=ROOT / "docs/verification/gpu-budget.json")
    parser.add_argument("--output", type=Path, required=True)
    args = parser.parse_args()
    result = plan(
        args.spec.resolve(),
        args.probe.resolve(),
        args.binary,
        args.cpu_evidence.resolve(),
        args.ledger,
    )
    args.output.write_text(json.dumps(result, indent=2) + "\n")
    print(
        json.dumps(
            {
                "launch_ready": False,
                "cloud_contacted": False,
                "additional_proposed_compute_envelope_usd": result["budget"][
                    "additional_proposed_compute_envelope_usd"
                ],
            }
        )
    )


if __name__ == "__main__":
    main()
