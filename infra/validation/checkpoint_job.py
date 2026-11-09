"""Ephemeral container job for exact-source CPU preflight and a bounded real-model checkpoint."""

import argparse
import asyncio
import hashlib
import importlib.util
import json
import os
import py_compile
import re
import subprocess
import sys
import time
import urllib.request
from pathlib import Path
from uuid import uuid4

ROOT = Path(__file__).resolve().parents[2]
for _directory in (ROOT, ROOT / "adapters/src", ROOT / "runner/src", ROOT / "protocol/python"):
    sys.path.insert(0, str(_directory))

from infra.validation.checkpoint_continuous import CONTINUOUS_SECONDS  # noqa: E402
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


SETTLING_SCENARIOS = ("settlement_capture", "continuation_ab", "continuation_arm")
# The bundle root and our source packages, as the job process itself inserts them.
SOURCE_PATHS = (
    str(ROOT),
    *(str(ROOT / p) for p in ("adapters/src", "runner/src", "protocol/python")),
)
# Gate A runs: session length plus a bounded release, slot-reuse and report tail.
CONTINUOUS_TAIL_S = 480
CONTINUOUS_STARTUP_S = 600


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


_FAULTHANDLER_FRAME = re.compile(r'^\s+File ".*", line \d+ in \S')


def canary_failure(returncode: int, stderr: str) -> str:
    """Exit code plus stderr without faulthandler's periodic slow-import stack dumps.

    Those dumps fire every 25 s; kept raw, they pushed the real failure out of the
    4,000-character window (Gate A R1 relaunch, 2026-11-07).
    """
    kept = [
        line
        for line in stderr.splitlines()
        if not (
            line.startswith(("Timeout (", "Thread 0x", "Current thread 0x"))
            or _FAULTHANDLER_FRAME.match(line)
        )
    ]
    dumps = sum(1 for line in stderr.splitlines() if line.startswith("Timeout ("))
    return f"rc={returncode}:periodic_dumps={dumps}:" + "\n".join(kept)[-4000:]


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
    if os.environ.get("SEMA_CHECKPOINT_SCENARIO") in CONTINUOUS_SECONDS:
        # Gate A: the module's own self-check plus the installed window log line (patch 0057).
        command[-1] = command[-1].replace(
            "faulthandler.cancel_dump_traceback_later()",
            "from infra.validation.checkpoint_continuous import self_check, REANCHOR_MARKER; "
            "assert self_check() == {'continuous_session_canary': True}; "
            # Read the installed file instead of importing the heavy duplex package on CPU.
            "import pathlib, vllm_omni; "
            "assert REANCHOR_MARKER in (pathlib.Path(vllm_omni.__file__).parent / "
            "'model_executor/models/minicpmo_4_5/duplex/window_kv.py').read_text(); "
            "faulthandler.cancel_dump_traceback_later()",
        )
    if os.environ.get("SEMA_CHECKPOINT_SCENARIO") in SETTLING_SCENARIOS:
        command[-1] = command[-1].replace(
            "faulthandler.cancel_dump_traceback_later()",
            "from infra.validation.settlement_canary import run; run(); "
            "faulthandler.cancel_dump_traceback_later()",
        )
    if os.environ.get("SEMA_CHECKPOINT_REQUIRE_NATIVE_RELEASE") == "1":
        shape_canary = (
            "from vllm_omni.model_executor.state_inventory import validate_request_ids\n"
            "try:\n    validate_request_ids([])\n"
            "except ValueError as exc:\n"
            "    assert str(exc) == 'invalid_state_inventory_request_ids:count=0'\n"
            "else:\n    raise RuntimeError('native_request_shape_canary_did_not_refuse')\n"
            "import asyncio\nfrom types import SimpleNamespace\n"
            "from vllm_omni.engine.duplex.session.runner import DuplexSessionRunner\n"
            "r=DuplexSessionRunner.__new__(DuplexSessionRunner); seen=[]\n"
            "r._begin_close=lambda reason: seen.append('begin'); r._worker_stopped=False\n"
            "r.manager=SimpleNamespace(close_from_runner="
            "lambda runner, reason: seen.append('manager'))\n"
            "asyncio.run(r._on_close_command('cpu-wire-close'))\n"
            "assert seen == ['begin','manager'] and r._worker_stopped is True\n"
            # Patches 0054-0055: per-stage ledger and the exhaustive census report.
            "from collections import defaultdict\n"
            "from vllm_omni.engine import session_release as sr\n"
            "c=sr.Census(); c.check('kv_pool_policy', lambda: False)\n"
            "c.probe('model', sr.require, False, 'owner_remaining:_states')\n"
            "try:\n    c.close()\n"
            "except RuntimeError as exc:\n"
            "    assert str(exc) == 'session_release:kv_pool_policy;owner_remaining:_states'\n"
            "else:\n    raise RuntimeError('native_census_report_canary_did_not_refuse')\n"
            "assert sr.refusal_reasons('', Exception('Call to m method failed: "
            "session_release:a_b;request duplex-1 x')) == ['a_b', 'unparsed_refusal']\n"
            "sr._inspect_finished_ledger(SimpleNamespace(finished_req_ids_dict=None), 2)\n"
            "ar=SimpleNamespace(finished_req_ids_dict=defaultdict(set))\n"
            "sr._inspect_finished_ledger(ar, 0)\n"
            "try:\n    sr._inspect_finished_ledger(SimpleNamespace(finished_req_ids_dict={}), 2)\n"
            "except RuntimeError:\n    pass\n"
            "else:\n    raise RuntimeError('native_finished_ledger_canary_did_not_refuse')\n"
            "async def refuse():\n"
            "    raise Exception('Call to m method failed: '\n"
            "                    'session_release:finished_output_ledger')\n"
            "c=sr.Census(); asyncio.run(sr._probe_async(c, 'stage0:retire:', refuse()))\n"
            "assert c.reasons == ['stage0:retire:finished_output_ledger']\n"
            "from infra.validation.checkpoint_job import release_refusals\n"
            "line='x session_release_census_refused: ' + ';'.join(c.reasons)\n"
            "assert release_refusals(line) == c.reasons\n"
            # Patch 0056: the real sender module imports in this image, and only
            # the model's own default-voice pairs pass the vocoder census.
            "sender = sr.sender_callback()\n"
            "assert callable(sender) and sender.__name__ == 'tts2code2wav_async_chunk'\n"
            "from vllm_omni.worker import session_release as wr\n"
            "voc = SimpleNamespace(_default_prompt_id='HT_ref_audio',\n"
            "                      _default_prompt_wav='/d.wav',\n"
            "                      _default_prompt_normalized=('/n.wav', 'default-ref-x-24000'))\n"
            "pairs = {('HT_ref_audio', '/d.wav'): 1, ('default-ref-x-24000', '/n.wav'): 1}\n"
            "wr._vocoder_cache_default_only(voc, SimpleNamespace(_prompt_features=pairs), "
            "'_prompt_features')\n"
            "try:\n"
            "    wr._vocoder_cache_default_only(voc, SimpleNamespace(_prompt_features={"
            "('HT_ref_audio', '/session.wav'): 1}), '_prompt_features')\n"
            "except RuntimeError:\n    pass\n"
            "else:\n    raise RuntimeError('native_voice_identity_canary_did_not_refuse')\n"
            "runner = SimpleNamespace(_custom_process_func=sender,\n"
            "                         _custom_process_batch_func=None)\n"
            "assert wr._declared_worker_sender(1, runner)\n"
            "assert not wr._declared_worker_sender(0, runner)\n"
        )
        command[-1] = command[-1].replace(
            "faulthandler.cancel_dump_traceback_later()",
            "exec(" + repr(shape_canary) + "); faulthandler.cancel_dump_traceback_later()",
        )
    try:
        completed = subprocess.run(
            command,
            # Our packages exist only in the bundle, never in the image's site-packages; the
            # Gate A canary imports the session driver, which needs them (R1b, 2026-11-07).
            env={**os.environ, "PYTHONPATH": ":".join(SOURCE_PATHS), "SEMA_CHECKPOINT_HOOK": "1"},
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
            "checkpoint_native_instrumentation_import_failed:"
            + canary_failure(completed.returncode, completed.stderr)
        )
    return {
        "installed_orchestrator_manager_instrumentation_imported": True,
        "native_session_append_counter_canary": True,
        "native_serialized_playback_confirmation_canary": True,
        "native_request_list_shape_canary": os.environ.get("SEMA_CHECKPOINT_REQUIRE_NATIVE_RELEASE")
        == "1",
        "native_settlement_canary": os.environ.get("SEMA_CHECKPOINT_SCENARIO")
        in SETTLING_SCENARIOS,
        "native_ordered_close_handoff_canary": os.environ.get(
            "SEMA_CHECKPOINT_REQUIRE_NATIVE_RELEASE"
        )
        == "1",
        "native_release_census_report_canary": os.environ.get(
            "SEMA_CHECKPOINT_REQUIRE_NATIVE_RELEASE"
        )
        == "1",
        "native_release_source_identity_canary": os.environ.get(
            "SEMA_CHECKPOINT_REQUIRE_NATIVE_RELEASE"
        )
        == "1",
        "continuous_session_canary": os.environ.get("SEMA_CHECKPOINT_SCENARIO")
        in CONTINUOUS_SECONDS,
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


RELEASE_REFUSAL_MARKER = "session_release_census_refused: "
_RELEASE_WORD = r"_?[a-z][a-z0-9]{0,23}(?:_[a-z0-9]{1,24})*(?:=[0-9]{1,6})?|[A-Z][A-Za-z]{0,39}"
_RELEASE_REFUSAL = re.compile(rf"(?:{_RELEASE_WORD})(?:[:,](?:{_RELEASE_WORD}))*")


def release_refusals(log_text: str) -> list[str]:
    """Every reason from the engine's last failed release census, value-free and bounded.

    Mirrors the engine's own reason shape; anything else is reported as unparsed.
    """
    lines = [line for line in log_text.splitlines() if RELEASE_REFUSAL_MARKER in line]
    if not lines:
        return []
    text = lines[-1].split(RELEASE_REFUSAL_MARKER, 1)[1].strip()
    reasons = [
        part if len(part) <= 160 and _RELEASE_REFUSAL.fullmatch(part) else "unparsed_refusal"
        for part in (item.strip() for item in text.split(";"))
    ]
    return reasons[:40]


def progress_path(run_id: str) -> Path:
    """Gate A progress on container-local disk, readable by the launcher if the stream breaks."""
    from infra.validation.checkpoint_continuous import progress_file

    return progress_file(run_id)


def probe_command(
    scenario: str, model_path: str, output: Path, run_id: str, probe_timeout_s: int
) -> list[str]:
    """Gate A scenarios run the continuous session; every other scenario the lifecycle probe."""
    if scenario in CONTINUOUS_SECONDS:
        return [
            sys.executable,
            "-m",
            "infra.validation.checkpoint_continuous",
            "--model-path",
            model_path,
            "--output",
            str(output),
            "--progress",
            str(progress_path(run_id)),
            "--scenario",
            scenario,
        ]
    return [
        sys.executable,
        "-m",
        "infra.validation.checkpoint_probe",
        "--model-path",
        model_path,
        "--output",
        str(output),
        "--timeout-s",
        str(min(270, probe_timeout_s - 20)),
    ]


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
    paths = [*SOURCE_PATHS, decoder_package_path()]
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
        **followup_env(prepared),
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
                probe_command(
                    env["SEMA_CHECKPOINT_SCENARIO"],
                    prepared["model_path"],
                    probe_path,
                    run_id,
                    probe_timeout_s,
                ),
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
    if env["SEMA_CHECKPOINT_SCENARIO"] in CONTINUOUS_SECONDS:
        from infra.validation.checkpoint_continuous import window_reanchors

        result["duplex_window_reanchors"] = window_reanchors(log_path.read_text(errors="replace"))
        progress = progress_path(run_id)
        if result["status"] == "fail" and progress.exists():
            result["last_progress"] = json.loads(progress.read_text())
    if result["status"] == "fail":
        log_text = log_path.read_text(errors="replace")
        result["engine_log_tail"] = log_text[-16000:]
        refusals = release_refusals(log_text)
        if refusals:
            result["native_release_refusals"] = refusals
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


# Control A/B: identical live-client turn closure in every arm; only settlement differs.
AB_ARMS = (
    "closure_resume",
    "settlement_resume",
    "closure_resume",
    "settlement_resume",
    "closure_resume",
    "settlement_resume",
)
# Arm specs: a scenario follows up with the distinct utterance; "+same" replays the first one, the
# diagnostic that showed the model ignores a byte-identical repeat of a question it did not answer.
# unpaused_closure streams the same post-turn silence as closure_resume but never pauses.
ARM_SPECS = frozenset(
    {
        "closure_resume",
        "settlement_resume",
        "unpaused_closure",
        "closure_resume+same",
        "settlement_resume+same",
        "unpaused_closure+same",
    }
)
MAX_ARMS = len(AB_ARMS)
# A second, different response-required utterance from the same pinned upstream commit:
# the first speech segment (0.5-6.0 s) of the soft-interrupt fixture, padded to whole seconds.
FOLLOWUP_STIMULUS = {
    "url": (
        "https://raw.githubusercontent.com/vllm-project/vllm-omni/"
        + PINS["engine_commit"]
        + "/tests/assets/minicpmo_4_5/soft_interrupt_16k.wav"
    ),
    "sha256": "cadae6d0ddc510310f16f8775d6379f30a5195369ccb54ff10a8e3f9a1f4a2ea",
    "start_s": 0,
    "end_s": 7,
    "purpose": "distinct response-required follow-up utterance; not the reference voice",
}
FOLLOWUP_FILE = "checkpoint-followup-distinct.pcm"
AB_BUDGET_S = 2600  # inside the 2,700 s sandbox and its exec timeout (limit - 60 s)
AB_ARM_RESERVE_S = 560  # worst case: 300 s startup + 220 s probe + teardown


def arm_summary(arm: dict) -> dict:
    """Outcome fields for comparing arms; failures are data here, never a qualification."""
    probe = (arm.get("probe") or {}).get("probe") or {}
    controls = probe.get("native_controls", {})
    attempts = probe.get("turn_attempts", [])
    last = attempts[-1] if attempts else {}
    return {
        "scenario": arm.get("scenario"),
        "status": arm.get("status"),
        "turn_close_cycles": len(controls.get("turn_close_cycles", [])),
        "host_settlement": (controls.get("host_settlement") or {}).get("status"),
        "component_capture": (controls.get("component_capture") or {}).get("status"),
        "boundary_evidence": (
            ((controls.get("inspect") or {}).get("inventory") or {}).get("validation_capture") or {}
        ).get("boundary_evidence"),
        "resume_ok": (controls.get("resume") or {}).get("ok"),
        "post_resume_status": last.get("status") if len(attempts) > 1 else None,
        "post_resume_fresh_responses": last.get("fresh_response_count")
        if len(attempts) > 1
        else None,
        "post_resume_first_audio_s": last.get("first_fresh_audio_s") if len(attempts) > 1 else None,
        "post_resume_event_kinds": last.get("event_kinds") if len(attempts) > 1 else None,
        "followup_stimulus": (controls.get("followup_stimulus") or {}).get("kind"),
        "pre_turn_audio_bytes": attempts[0].get("audio_bytes") if attempts else None,
        "first_pause_latch": _first_pause_latch(controls),
        "turn_close_silence": _turn_close_silence(controls),
        "transcripts": {
            "pre_turn": attempts[0].get("transcripts") if attempts else None,
            "post_turn": last.get("transcripts") if len(attempts) > 1 else None,
        },
        "errors": probe.get("errors"),
    }


def _first_pause_latch(controls: dict) -> dict | None:
    """The turn-latch evidence at the first refused pause, when the model turn was still open."""
    cycles = controls.get("turn_close_cycles") or []
    latch = (cycles[0].get("readiness") or {}).get("latch") if cycles else None
    if not isinstance(latch, dict):
        return None
    pending = latch.get("pending_sample") or {}
    return {
        "current_turn_ended": latch.get("current_turn_ended"),
        "pending_speech_context": latch.get("pending_speech_context"),
        "pending_final": pending.get("final"),
    }


def _turn_close_silence(controls: dict) -> dict | None:
    """What the model did while the client streamed turn-closing silence, paused or not."""
    cycles = controls.get("turn_close_cycles") or []
    silence = controls.get("unpaused_turn_close") or (cycles[0].get("silence") if cycles else None)
    if not isinstance(silence, dict):
        return None
    return {
        "chunks": silence.get("silence_chunks"),
        "audio_bytes": silence.get("audio_bytes"),
        "responses": len(silence.get("responses") or []),
        "transcripts": silence.get("transcripts"),
    }


def parse_arms(value: str) -> tuple[str, ...]:
    """A bounded, ordered list of known arm specs; anything else refuses the whole run."""
    arms = tuple(value.split(",")) if value else ()
    if not 1 <= len(arms) <= MAX_ARMS or any(arm not in ARM_SPECS for arm in arms):
        raise ValueError("checkpoint_invalid_arms")
    return arms


def decode_followup(encoded: bytes) -> tuple[bytes, dict]:
    """Verify the pinned fixture and cut its exact speech slice; never decode afresh or resample."""
    import io
    import wave

    actual = sha(encoded)
    if actual != FOLLOWUP_STIMULUS["sha256"]:
        raise ValueError("followup_stimulus_sha256_mismatch")
    with wave.open(io.BytesIO(encoded)) as source:
        if (
            source.getframerate(),
            source.getnchannels(),
            source.getsampwidth(),
            source.getcomptype(),
        ) != (16000, 1, 2, "NONE"):
            raise ValueError("followup_stimulus_format_mismatch")
        pcm = source.readframes(source.getnframes())
    start, end = FOLLOWUP_STIMULUS["start_s"] * 32000, FOLLOWUP_STIMULUS["end_s"] * 32000
    sliced = pcm[start:end]
    if len(sliced) != end - start:
        raise ValueError("followup_stimulus_too_short")
    if not any(sliced):
        raise ValueError("followup_stimulus_without_speech")
    return sliced, {
        "source": FOLLOWUP_STIMULUS["url"],
        "wave_sha256": actual,
        "pcm_sha256": sha(sliced),
        "start_s": FOLLOWUP_STIMULUS["start_s"],
        "end_s": FOLLOWUP_STIMULUS["end_s"],
        "bytes": len(sliced),
    }


def followup_env(prepared: dict) -> dict:
    """The probe's follow-up selection: distinct by default, always bound to the prepared digest."""
    return {
        "SEMA_CHECKPOINT_FOLLOWUP": os.environ.get("SEMA_CHECKPOINT_FOLLOWUP", "distinct"),
        "SEMA_CHECKPOINT_FOLLOWUP_SHA256": (prepared.get("followup_stimulus") or {}).get(
            "pcm_sha256", ""
        ),
    }


def prepare_followup() -> dict:
    """Fetch the pinned follow-up fixture on CPU and stage its exact slice for the GPU phase."""
    with urllib.request.urlopen(FOLLOWUP_STIMULUS["url"], timeout=30) as response:
        encoded = response.read(1_048_576)
    pcm, metadata = decode_followup(encoded)
    (CACHE / FOLLOWUP_FILE).write_bytes(pcm)
    return metadata


def continuation_ab(run_id: str, attestation: dict, *, arms: tuple[str, ...] = AB_ARMS) -> dict:
    """Fresh-process arms in one allocation; continue past failed arms, never past unclean reuse."""
    prepared = (CACHE / f"checkpoint-{run_id}-prepared.json").read_bytes()
    followup_sha256 = (json.loads(prepared).get("followup_stimulus") or {}).get("pcm_sha256")
    outer_scenario = os.environ.get("SEMA_CHECKPOINT_SCENARIO")
    result = {
        "status": "fail",
        "scope": "diagnostic_continuation_ab_not_qualification",
        "arms": [],
        "summary": [],
        "qualification_complete": False,
    }
    started = time.monotonic()
    for index, spec in enumerate(arms):
        if time.monotonic() - started > AB_BUDGET_S - AB_ARM_RESERVE_S:
            result["stopped"] = "time_budget"
            break
        scenario, _, followup = spec.partition("+")
        followup = followup or "distinct"
        arm_id = sha(f"{run_id}:{index}:{spec}".encode())[:32]
        if followup == "distinct" and not followup_sha256:
            # Never substitute the first utterance for a missing distinct one.
            result["arms"].append(
                {
                    "status": "fail",
                    "error_type": "ValueError",
                    "error": "checkpoint_followup_stimulus_not_prepared",
                    "scenario": spec,
                    "arm_index": index,
                }
            )
            result["summary"].append(arm_summary(result["arms"][-1]))
            continue
        (CACHE / f"checkpoint-{arm_id}-prepared.json").write_bytes(prepared)
        os.environ["SEMA_CHECKPOINT_SCENARIO"] = scenario
        os.environ["SEMA_CHECKPOINT_FOLLOWUP"] = followup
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
        finally:
            if outer_scenario is None:
                os.environ.pop("SEMA_CHECKPOINT_SCENARIO", None)
            else:
                os.environ["SEMA_CHECKPOINT_SCENARIO"] = outer_scenario
            os.environ.pop("SEMA_CHECKPOINT_FOLLOWUP", None)
        arm.update(scenario=spec, run_id=arm_id, arm_index=index)
        before, after = arm.get("hardware_before", []), arm.get("hardware_after", [])
        clean = (
            arm.get("engine_stopped") is True
            and len(before) == len(after) == 1
            and before[0]["uuid"] == after[0]["uuid"]
            and after[0]["memory_used_mib"] == before[0]["memory_used_mib"]
        )
        arm["fresh_process_boundary_confirmed"] = clean
        result["arms"].append(arm)
        result["summary"].append(arm_summary(arm))
        if not clean:
            result["stopped"] = "unclean_process_boundary"
            return result
    complete = len(result["arms"]) == len(arms)
    result["status"] = "pass" if complete and "stopped" not in result else "fail"
    if any(
        arm.get("error") == "checkpoint_followup_stimulus_not_prepared" for arm in result["arms"]
    ):
        result["status"] = "fail"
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
            if os.environ.get("SEMA_CHECKPOINT_SCENARIO") == "continuation_arm":
                parse_arms(os.environ.get("SEMA_CHECKPOINT_ARMS", ""))  # refuse on CPU, not GPU
            # Every post-boundary turn follows up with the distinct utterance unless told "same".
            prepared["followup_stimulus"] = prepare_followup()
            result["followup_stimulus"] = prepared["followup_stimulus"]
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
            elif os.environ.get("SEMA_CHECKPOINT_SCENARIO") == "continuation_ab":
                result.update(continuation_ab(args.run_id, attestation))
            elif os.environ.get("SEMA_CHECKPOINT_SCENARIO") == "continuation_arm":
                arms = parse_arms(os.environ.get("SEMA_CHECKPOINT_ARMS", ""))
                result.update(continuation_ab(args.run_id, attestation, arms=arms))
            elif os.environ.get("SEMA_CHECKPOINT_SCENARIO") in CONTINUOUS_SECONDS:
                scenario = os.environ["SEMA_CHECKPOINT_SCENARIO"]
                result.update(
                    gpu(
                        args.run_id,
                        attestation,
                        scenario=scenario,
                        startup_timeout_s=CONTINUOUS_STARTUP_S,
                        probe_timeout_s=CONTINUOUS_SECONDS[scenario] + CONTINUOUS_TAIL_S,
                    )
                )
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
