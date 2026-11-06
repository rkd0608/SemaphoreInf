"""Ephemeral container job for exact-source CPU preflight and a bounded real-model checkpoint."""

import argparse
import asyncio
import hashlib
import importlib.util
import json
import os
import py_compile
import subprocess
import sys
import time
import urllib.request
from pathlib import Path
from uuid import uuid4

ROOT = Path(__file__).resolve().parents[2]
for _directory in (ROOT, ROOT / "adapters/src", ROOT / "runner/src", ROOT / "protocol/python"):
    sys.path.insert(0, str(_directory))

from infra.validation.job import CACHE, PINS, decoder_package_path, prepare  # noqa: E402

POSTLUDE = """
# Disposable validation instrumentation; not part of the production patch series.
import os as _checkpoint_os
if _checkpoint_os.environ.get("SEMA_CHECKPOINT_HOOK") == "1":
    from infra.validation.checkpoint_hooks import install as _checkpoint_install
    from infra.validation.checkpoint_hooks import install_manager as _checkpoint_install_manager
    _checkpoint_install(DuplexOrchestrator)
    _checkpoint_install_manager(DuplexSessionManager)
"""
WORKER_POSTLUDE = """
# Disposable validation-only named RPC. No generic callable serialization is enabled.
import os as _checkpoint_worker_os
if _checkpoint_worker_os.environ.get("SEMA_CHECKPOINT_HOOK") == "1":
    from infra.validation.checkpoint_hooks import install_worker as _checkpoint_install_worker
    _checkpoint_install_worker(OmniGPUWorkerBase)
"""


def sha(data: bytes) -> str:
    """Hash exact source/config bytes."""
    return hashlib.sha256(data).hexdigest()


def harness_canary() -> dict:
    """Import the actual GPU job/probe in a fresh interpreter during CPU preparation."""
    env = {
        **os.environ,
        "PYTHONPATH": str(ROOT),
    }
    # checkpoint_job must bootstrap application paths on its own, exactly as in
    # the separate GPU container. A prior CPU call must not mask missing imports.
    completed = subprocess.run(
        [
            sys.executable,
            "-c",
            "from infra.validation import checkpoint_job; "
            "from infra.validation.checkpoint_probe import lifecycle, evaluate; "
            "from infra.validation.checkpoint_server import install_bridge; "
            "from infra.validation.checkpoint_hooks import capture_components; "
            "from semaphore.session.v0.session_pb2 import Envelope; "
            "from semaphore_runner.sidecar import SidecarRunner",
        ],
        env=env,
        capture_output=True,
        text=True,
        timeout=30,
        check=False,
    )
    if completed.returncode != 0:
        raise RuntimeError("checkpoint_fresh_process_import_failed:" + completed.stderr[-4000:])
    return {"fresh_process_job_probe_protocol_imports": True}


def instrumentation_canary() -> dict:
    """Execute the installed orchestrator postlude on CPU before allocating a GPU."""
    started = time.monotonic()
    command = [
        sys.executable,
        "-c",
        "import faulthandler; faulthandler.dump_traceback_later(25, repeat=True); "
        "from vllm_omni.engine.duplex_orchestrator import DuplexSessionManager; "
        "assert getattr(DuplexSessionManager._put_result, "
        "'_semaphore_validation_live_progress', False); "
        "from vllm_omni.engine.duplex.session.engine_session import DuplexEngineSession; "
        "from vllm_omni.engine.duplex.contracts import DuplexFence; "
        "s=DuplexEngineSession.__new__(DuplexEngineSession); s.session_id='cpu-counter'; "
        "s.accepted_fence=DuplexFence(s.session_id,epoch=1,turn_id=1); "
        "s.input_seq=8; s.input_turn_seq=2; s._append_turn_key=(1,1,0); "
        "f=DuplexFence(s.session_id,epoch=1,turn_id=2); "
        "s.commit_append(s.prepare_append(f)); assert (s.input_seq,s.input_turn_seq)==(9,1); "
        "s.commit_append(s.prepare_append(f)); assert (s.input_seq,s.input_turn_seq)==(10,2); "
        "from vllm_omni.protocol.duplex.events import PlaybackAcknowledged; "
        "from infra.validation.resume_evidence import SimulatedPlayback; "
        "p=SimulatedPlayback(); p.sent['cpu-wire']=20; p.nonzero_audio=True; "
        "p.observe(PlaybackAcknowledged(details={'type':'playback.acknowledged',"
        "'item_id':'item_cpu-wire','played_ms':20,'committed_ms':20,"
        "'truncate':False}).to_realtime()); "
        "assert p.complete({'cpu-wire'}); "
        "faulthandler.cancel_dump_traceback_later()",
    ]
    try:
        completed = subprocess.run(
            command,
            env={**os.environ, "PYTHONPATH": str(ROOT), "SEMA_CHECKPOINT_HOOK": "1"},
            capture_output=True,
            text=True,
            timeout=90,
            check=False,
        )
    except subprocess.TimeoutExpired as exc:
        detail = exc.stderr or ""
        if isinstance(detail, bytes):
            detail = detail.decode(errors="replace")
        raise RuntimeError("checkpoint_native_instrumentation_timeout:" + detail[-16000:]) from exc
    if completed.returncode:
        raise RuntimeError(
            "checkpoint_native_instrumentation_import_failed:" + completed.stderr[-4000:]
        )
    return {
        "installed_orchestrator_manager_instrumentation_imported": True,
        "native_session_append_counter_canary": True,
        "native_serialized_playback_confirmation_canary": True,
        "elapsed_s": round(time.monotonic() - started, 3),
        "slow_import_trace_emitted": "Timeout (0:00:25)" in completed.stderr,
    }


def checked_path(root: Path, name: str) -> Path:
    """Disallow path traversal and symlinks in both staged and installed source trees."""
    value = Path(name)
    if value.is_absolute() or not value.parts or ".." in value.parts:
        raise ValueError("checkpoint_unsafe_path")
    path = root / value
    if any(parent.is_symlink() for parent in [path, *path.parents] if parent != root.parent):
        raise ValueError("checkpoint_symlink_refused:" + name)
    return path


def install_overlay(root: Path = ROOT, package_roots: dict[str, Path] | None = None) -> dict:
    """Validate ALL base/dependency bytes before writing the reviewed runtime overlay."""
    inventory = json.loads((root / "checkpoint-bundle.json").read_text())
    for name, expected in inventory.items():
        if sha(checked_path(root, name).read_bytes()) != expected:
            raise ValueError("checkpoint_bundle_changed:" + name)
    manifest = json.loads((root / "engine/manifest.json").read_text())
    lock = json.loads((root / "infra/engine/qualification/single-session-v1.lock.json").read_text())
    if sha((root / "engine/manifest.json").read_bytes()) != lock["engine_manifest_sha256"]:
        raise ValueError("checkpoint_manifest_profile_mismatch")
    deploy = root / "infra/engine/qualification/single-session-v1.resolved.json"
    if sha(deploy.read_bytes()) != lock["resolved_deploy_sha256"]:
        raise ValueError("checkpoint_profile_changed")
    if package_roots is None:
        package_roots = {}
        for package in ("vllm", "vllm_omni"):
            spec = importlib.util.find_spec(package)
            if spec is None or not spec.submodule_search_locations:
                raise ValueError("checkpoint_runtime_package_missing:" + package)
            package_roots[package] = Path(next(iter(spec.submodule_search_locations))).parent
    dependency_files = dict(manifest["reviewed_vllm_dependency"]["files"])
    dependency_files.update(lock["source_dependencies"])
    for name, expected in dependency_files.items():
        path = checked_path(package_roots[Path(name).parts[0]], name)
        if sha(path.read_bytes()) != expected:
            raise ValueError("checkpoint_runtime_dependency_mismatch:" + name)
    writes = []
    for entry in manifest["files"]:
        name = entry["path"]
        if not name.startswith("vllm_omni/"):
            continue
        target = checked_path(package_roots["vllm_omni"], name)
        source = checked_path(root / "engine-source", name)
        if sha(source.read_bytes()) != entry["patched_sha256"]:
            raise ValueError("checkpoint_runtime_patch_changed:" + name)
        base = entry["base_sha256"]
        if (base is None and target.exists()) or (
            base is not None and (not target.is_file() or sha(target.read_bytes()) != base)
        ):
            raise ValueError("checkpoint_runtime_base_mismatch:" + name)
        writes.append((target, source.read_bytes()))
    for target, data in writes:
        target.parent.mkdir(parents=True, exist_ok=True)
        target.write_bytes(data)
        if sha(target.read_bytes()) != sha(data):
            raise ValueError("checkpoint_runtime_write_mismatch")
        if target.suffix == ".py":
            py_compile.compile(str(target), doraise=True)
    # Add a separately fingerprinted diagnostic wrapper to reach private native
    # capture utilities. It does not replace guards, owner state or inference.
    hook = checked_path(package_roots["vllm_omni"], "vllm_omni/engine/duplex_orchestrator.py")
    hook.write_text(hook.read_text() + POSTLUDE)
    py_compile.compile(str(hook), doraise=True)
    worker_hook = checked_path(package_roots["vllm_omni"], "vllm_omni/worker/base.py")
    worker_hook.write_text(worker_hook.read_text() + WORKER_POSTLUDE)
    py_compile.compile(str(worker_hook), doraise=True)
    return {
        "manifest_sha256": sha((root / "engine/manifest.json").read_bytes()),
        "profile_sha256": sha(deploy.read_bytes()),
        "runtime_files": len(writes),
        "dependency_files": len(dependency_files),
        "bundle_inventory_sha256": sha((root / "checkpoint-bundle.json").read_bytes()),
        "validation_instrumentation_sha256": sha(hook.read_bytes()),
        "validation_worker_instrumentation_sha256": sha(worker_hook.read_bytes()),
        "production_image_qualified": False,
    }


def gpu(
    run_id: str,
    attestation: dict,
    *,
    scenario: str | None = None,
    startup_timeout_s: int = 600,
    probe_timeout_s: int = 300,
) -> dict:
    """Start the frozen deployment, exercise real I/O and native state controls, stop it."""
    prepared_path = CACHE / f"checkpoint-{run_id}-prepared.json"
    prepared = json.loads(prepared_path.read_text())
    if prepared["pins"] != PINS or prepared["attestation"] != attestation:
        raise ValueError("checkpoint_cpu_gpu_candidate_mismatch")
    from infra.validation.probe import gpu_sample

    hardware = gpu_sample()
    if (
        len(hardware) != 1
        or "H100" not in hardware[0]["name"]
        or hardware[0]["memory_total_mib"] < 75000
    ):
        return {
            "status": "fail",
            "error": "checkpoint_hardware_mismatch",
            "hardware_before": hardware,
            "engine_started": False,
            "engine_stopped": True,
        }
    paths = [
        str(ROOT),
        *[str(ROOT / p) for p in ("adapters/src", "runner/src", "protocol/python")],
        decoder_package_path(),
    ]
    env = {
        **os.environ,
        "PYTHONPATH": ":".join(paths),
        "HF_HUB_OFFLINE": "1",
        "TRANSFORMERS_OFFLINE": "1",
        "SEMA_CHECKPOINT_TOKEN": uuid4().hex,
        "SEMA_CHECKPOINT_HOOK": "1",
        "SEMA_CHECKPOINT_PROFILE_SHA256": attestation["profile_sha256"],
        "SEMA_CHECKPOINT_MODEL_REVISION": PINS["model_revision"],
        "SEMA_CHECKPOINT_SCENARIO": scenario
        or os.environ.get("SEMA_CHECKPOINT_SCENARIO", "component_capture"),
    }
    command = [
        sys.executable,
        "-m",
        "infra.validation.checkpoint_server",
        "serve",
        prepared["model_path"],
        "--omni",
        "--host",
        "127.0.0.1",
        "--port",
        "8099",
        "--served-model-name",
        PINS["model"],
        "--trust-remote-code",
        "--revision",
        PINS["model_revision"],
        "--deploy-config",
        str(ROOT / "infra/engine/qualification/single-session-v1.resolved.json"),
    ]
    log_path = CACHE / f"checkpoint-{run_id}-engine.log"
    result = {"hardware_before": hardware, "status": "fail", "engine_stopped": False}
    with log_path.open("w") as log:
        engine = subprocess.Popen(
            command, stdout=log, stderr=subprocess.STDOUT, env=env, start_new_session=True
        )
        started = time.monotonic()
        try:
            deadline = started + startup_timeout_s
            while time.monotonic() < deadline:
                if engine.poll() is not None:
                    raise RuntimeError(f"checkpoint_engine_startup_exit:{engine.returncode}")
                try:
                    with urllib.request.urlopen(
                        "http://127.0.0.1:8099/health", timeout=2
                    ) as response:
                        if response.status == 200:
                            break
                except OSError:
                    time.sleep(1)
            else:
                raise TimeoutError("checkpoint_startup_deadline")
            result["startup_s"] = round(time.monotonic() - started, 3)
            print(
                f"Patched model server ready after {result['startup_s']}s; starting checks.",
                flush=True,
            )
            probe_path = CACHE / f"checkpoint-{run_id}-probe.json"
            probe = subprocess.run(
                [
                    sys.executable,
                    "-m",
                    "infra.validation.checkpoint_probe",
                    "--model-path",
                    prepared["model_path"],
                    "--output",
                    str(probe_path),
                    "--timeout-s",
                    str(min(270, probe_timeout_s - 20)),
                ],
                env=env,
                timeout=probe_timeout_s,
                check=False,
            )
            result["probe"] = json.loads(probe_path.read_text())
            if probe.returncode == 0 and result["probe"].get("status") == "pass":
                result["status"] = "pass"
        except Exception as exc:
            result.update(error_type=type(exc).__name__, error=str(exc))
        finally:
            # Terminate the entire owned process group, including native workers.
            import signal

            for sig, wait in ((signal.SIGTERM, 15), (signal.SIGKILL, 5)):
                try:
                    os.killpg(engine.pid, sig)
                except ProcessLookupError:
                    pass
                try:
                    engine.wait(timeout=wait)
                except subprocess.TimeoutExpired:
                    continue
                if sig == signal.SIGKILL:
                    result["engine_stopped"] = True
            if not result["engine_stopped"]:
                result["status"] = "fail"
    if result["status"] == "fail":
        result["engine_log_tail"] = log_path.read_text(errors="replace")[-16000:]
    result["hardware_after"] = gpu_sample()
    return result


def resident_comparison(run_id: str, attestation: dict) -> dict:
    """Compare fresh control/treatment processes in one allocation; stop on any failure."""
    prepared = (CACHE / f"checkpoint-{run_id}-prepared.json").read_bytes()
    result = {
        "status": "fail",
        "scope": "paired_resident_continuation_not_checkpoint_recovery",
        "arms": [],
        "qualification_complete": False,
    }
    for scenario in ("resident_control", "resident_baseline"):
        arm_id = sha((run_id + ":" + scenario).encode())[:32]
        (CACHE / f"checkpoint-{arm_id}-prepared.json").write_bytes(prepared)
        try:
            arm = gpu(
                arm_id, attestation, scenario=scenario, startup_timeout_s=300, probe_timeout_s=220
            )
        except Exception as exc:
            arm = {
                "status": "fail",
                "error_type": type(exc).__name__,
                "error": str(exc),
                "engine_stopped": False,
            }
        arm.update(scenario=scenario, run_id=arm_id)
        result["arms"].append(arm)
        # Container retirement is later; require the first full process group
        # gone and device memory back to its measured starting point before reuse.
        before, after = arm.get("hardware_before", []), arm.get("hardware_after", [])
        clean = (
            arm.get("engine_stopped") is True
            and len(before) == len(after) == 1
            and before[0]["uuid"] == after[0]["uuid"]
            and after[0]["memory_used_mib"] == before[0]["memory_used_mib"]
        )
        arm["fresh_process_boundary_confirmed"] = clean
        if arm.get("status") != "pass" or not clean:
            return result
    result["status"] = "pass"
    return result


def main() -> None:
    """Write a final per-invocation report, including failures before model startup."""
    parser = argparse.ArgumentParser()
    parser.add_argument("phase", choices=("prepare", "gpu", "bridge", "canary"))
    parser.add_argument("--run-id", required=True)
    args = parser.parse_args()
    if len(args.run_id) != 32 or any(c not in "0123456789abcdef" for c in args.run_id):
        raise ValueError("invalid_checkpoint_run_id")
    CACHE.mkdir(exist_ok=True)
    result = {
        "run_id": args.run_id,
        "phase": args.phase,
        "status": "fail",
        "qualification_complete": False,
    }
    try:
        attestation = install_overlay()
        result["attestation"] = attestation
        print("Installed runtime source/dependency hashes verified.", flush=True)
        if args.phase in {"bridge", "canary"}:
            from infra.validation.checkpoint_server import bridge_canary

            result["bridge_canary"] = asyncio.run(bridge_canary())
            if args.phase == "canary":
                result["harness_canary"] = harness_canary()
                result["instrumentation_canary"] = instrumentation_canary()
                from infra.validation.checkpoint_hooks import binding_transport_canary

                result["binding_transport_canary"] = binding_transport_canary()
            result["status"] = "pass"
        elif args.phase == "prepare":
            result["harness_canary"] = harness_canary()
            result["instrumentation_canary"] = instrumentation_canary()
            from infra.validation.checkpoint_server import bridge_canary

            result["bridge_canary"] = asyncio.run(bridge_canary())
            from infra.validation.checkpoint_hooks import binding_transport_canary

            result["binding_transport_canary"] = binding_transport_canary()
            prepared = {**prepare(), "attestation": attestation}
            (CACHE / f"checkpoint-{args.run_id}-prepared.json").write_text(
                json.dumps(prepared, indent=2)
            )
            result.update(
                status="pass",
                versions=prepared["versions"],
                decoder_symbols=prepared["decoder_symbols"],
                download_bytes=prepared["download_bytes"],
            )
        else:
            if os.environ.get("SEMA_CHECKPOINT_SCENARIO") == "resident_comparison":
                result.update(resident_comparison(args.run_id, attestation))
            else:
                result.update(gpu(args.run_id, attestation))
    except Exception as exc:
        result.update(status="fail", error_type=type(exc).__name__, error=str(exc))
    (CACHE / f"checkpoint-{args.run_id}-{args.phase}.json").write_text(
        json.dumps(result, indent=2) + "\n"
    )
    print(f"Checkpoint {args.phase}: {result['status']}", flush=True)
    raise SystemExit(0 if result["status"] == "pass" else 1)


if __name__ == "__main__":
    main()
