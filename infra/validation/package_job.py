"""In-container job: serve one model package on GPU through the platform's generic path (plan 10).

prepare (CPU): validate the package, fetch the pinned model and stimulus, build the agent's launch
plan and engine config, and check the bundled supervisor binary. gpu: start the engine under
``sema-enginectl`` (the agent's EngineSupervisor), run a session from the package template,
release it by process restart, reuse the slot with a second session, then stop. No model-specific
code: everything comes from the package.
"""

import argparse
import asyncio
import importlib.util
import json
import os
import secrets
import signal
import subprocess
import sys
import time
import urllib.error
import urllib.request
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
for _directory in (ROOT, ROOT / "adapters/src", ROOT / "runner/src", ROOT / "protocol/python"):
    sys.path.insert(0, str(_directory))

from semaphore_adapters.model_package import launch_plan, load_package  # noqa: E402

CACHE = Path("/cache")
PORT = 8099
CONTROL = "127.0.0.1:8098"
ENGINECTL = ROOT / "bin/sema-enginectl"
# Second session length: a short reuse check, or the continuous-session run.
SECOND_SESSION_S = {"smoke": 60, "continuous": 600}
FIRST_SESSION_S = 90


def enginectl() -> str:
    """The bundled supervisor, made executable before every use.

    The bundle upload does not keep file modes and each phase runs in a fresh container; the
    first GPU smoke run failed on exactly this.
    """
    ENGINECTL.chmod(0o755)
    return str(ENGINECTL)


def package_path() -> Path:
    """The package shipped in the bundle, named by the launcher."""
    return ROOT / os.environ["SEMA_PACKAGE"]


def deploy_config_path(package) -> str:
    """Bundled configs live in the installed engine; pinned files ship in the bundle."""
    source = package.engine.deploy_config
    if source.bundled is not None:
        spec = importlib.util.find_spec("vllm_omni")
        if spec is None or not spec.submodule_search_locations:
            raise RuntimeError("package_engine_not_installed")
        path = Path(next(iter(spec.submodule_search_locations))) / "deploy" / source.bundled
    else:
        path = ROOT / source.path
    if not path.is_file():
        raise RuntimeError("package_deploy_config_missing")
    return str(path)


def gpu_sample() -> list[dict]:
    """Index, name and memory of every visible GPU."""
    out = subprocess.run(
        [
            "nvidia-smi",
            "--query-gpu=index,name,memory.total,memory.used",
            "--format=csv,noheader,nounits",
        ],
        capture_output=True,
        text=True,
        timeout=30,
        check=True,
    ).stdout
    rows = []
    for line in out.strip().splitlines():
        index, name, total, used = (part.strip() for part in line.split(","))
        rows.append(
            {
                "index": index,
                "name": name,
                "memory_total_mib": int(total),
                "memory_used_mib": int(used),
            }
        )
    return rows


def prepare(run_id: str) -> dict:
    """CPU phase: validate the package, fetch pinned inputs and check the launch plan."""
    from huggingface_hub import snapshot_download

    from infra.validation.qualification import decode_stimulus

    package = load_package(package_path())
    result = {
        "package": package.name,
        "model": package.model.id,
        "revision": package.model.revision,
    }
    deploy = deploy_config_path(package)
    started = time.monotonic()
    model_path = snapshot_download(
        package.model.id, revision=package.model.revision, cache_dir=str(CACHE / "hf")
    )
    result["model_download_s"] = round(time.monotonic() - started, 3)
    pins = json.loads((ROOT / "infra/validation/pins.json").read_text())
    with urllib.request.urlopen(pins["stimulus"]["url"], timeout=30) as response:
        pcm, metadata = decode_stimulus(response.read(), pins["stimulus"]["sha256"])
    (CACHE / f"pkg-{run_id}-input.pcm").write_bytes(pcm)
    result["stimulus"] = metadata
    gpus = [str(index) for index in range(package.engine.gpus)]
    plan = launch_plan(
        package, model_path=model_path, port=PORT, deploy_config_path=deploy, gpus=gpus
    )
    (CACHE / f"pkg-{run_id}-launch.json").write_text(json.dumps(plan, indent=2))
    check = subprocess.run(
        [enginectl(), "validate", "--launch", str(CACHE / f"pkg-{run_id}-launch.json")],
        capture_output=True,
        text=True,
        timeout=30,
        check=False,
    )
    if check.returncode != 0 or '"valid":true' not in check.stdout:
        raise RuntimeError("package_enginectl_validate_failed:" + check.stderr[-2000:])
    result["canaries"] = {
        "package_valid": True,
        "deploy_config_found": True,
        "enginectl_validate": True,
    }
    result["status"] = "pass"
    return result


def control(path: str, token: str, method: str = "POST", timeout: float = 1800) -> dict:
    """Call the supervisor endpoint; failures come back as data, not exceptions."""
    request = urllib.request.Request(
        f"http://{CONTROL}{path}", method=method, headers={"Authorization": f"Bearer {token}"}
    )
    try:
        with urllib.request.urlopen(request, timeout=timeout) as response:
            return json.loads(response.read())
    except urllib.error.HTTPError as exc:
        return {"ok": False, "status": exc.code, **json.loads(exc.read() or b"{}")}


def wait_ready(log: Path, process: subprocess.Popen, deadline_s: float) -> dict:
    """Wait for the supervisor ready line while the engine starts."""
    deadline = time.monotonic() + deadline_s
    while time.monotonic() < deadline:
        if process.poll() is not None:
            raise RuntimeError(f"package_enginectl_exit:{process.returncode}")
        for line in log.read_text(errors="replace").splitlines():
            if line.startswith('{"') and '"enginectl":"ready"' in line:
                return json.loads(line)
        time.sleep(2)
    raise TimeoutError("package_engine_startup_deadline")


async def session(template: dict, stimulus: bytes, seconds: int) -> dict:
    """One continuous native session opened from the package template."""
    from infra.validation.probe import continuous_soak

    pins = json.loads((ROOT / "infra/validation/pins.json").read_text())
    return await continuous_soak(
        f"ws://127.0.0.1:{PORT}/v1/realtime?duplex=1", pins, b"", stimulus, seconds, config=template
    )


def summary(report: dict) -> dict:
    """The bounded verdict fields of a session report."""
    keys = (
        "pass",
        "elapsed_s",
        "requested_s",
        "input_chunks",
        "audio_chunks",
        "max_input_gap_s",
        "max_output_gap_s",
        "errors",
        "native_release_confirmed",
        "observed_device_used_bytes_max",
    )
    return {key: report.get(key) for key in keys}


def gpu(run_id: str, scenario: str) -> dict:
    """GPU phase: serve, release by restart, reuse the slot, stop, report."""
    package = load_package(package_path())
    hardware = gpu_sample()
    result = {"hardware_before": hardware, "status": "fail", "steps": []}
    if (
        len(hardware) != package.engine.gpus
        or any(package.engine.gpu_type not in row["name"] for row in hardware)
        or any(row["memory_total_mib"] < 75000 for row in hardware)
    ):
        result["error"] = "package_hardware_mismatch"
        return result
    token = secrets.token_hex(32)
    log = CACHE / f"pkg-{run_id}-engine.log"
    stimulus = (CACHE / f"pkg-{run_id}-input.pcm").read_bytes()
    template = package.session.template
    env = {**os.environ, "SEMA_ENGINECTL_TOKEN": token, "HF_HUB_OFFLINE": "1"}
    process = None
    try:
        with log.open("w") as stream:
            process = subprocess.Popen(
                [
                    enginectl(),
                    "serve",
                    "--launch",
                    str(CACHE / f"pkg-{run_id}-launch.json"),
                    "--control",
                    CONTROL,
                ],
                stdout=stream,
                stderr=subprocess.STDOUT,
                env=env,
                start_new_session=True,
            )
        ready = wait_ready(log, process, 1200)
        result["startup_s"] = ready.get("startup_s")
        result["baseline_mib"] = ready.get("baseline_mib")
        print(f"Package engine ready after {result['startup_s']:.1f}s.", flush=True)
        first = asyncio.run(session(template, stimulus, FIRST_SESSION_S))
        result["steps"].append({"step": "session", **summary(first)})
        released = control("/restart", token)
        result["steps"].append({"step": "restart_release", **released})
        print(f"Restart release: {released.get('ok')} in {released.get('restart_s')}s", flush=True)
        if released.get("ok"):
            second = asyncio.run(session(template, stimulus, SECOND_SESSION_S[scenario]))
            result["steps"].append({"step": "slot_reuse_session", **summary(second)})
        sessions = [s for s in result["steps"] if s["step"] != "restart_release"]
        restarts = [s for s in result["steps"] if s["step"] == "restart_release"]
        if (
            len(sessions) == 2
            and all(s["pass"] for s in sessions)
            and all(r.get("ok") for r in restarts)
        ):
            result["status"] = "pass"
    except Exception as exc:
        result.update(error_type=type(exc).__name__, error=str(exc))
    finally:
        if process is not None:
            os.killpg(process.pid, signal.SIGTERM)
            try:
                process.wait(timeout=60)
            except subprocess.TimeoutExpired:
                os.killpg(process.pid, signal.SIGKILL)
                process.wait(timeout=10)
        result["engine_stopped"] = process is None or process.poll() is not None
        result["hardware_after"] = gpu_sample()
        if result["status"] == "fail" and log.exists():
            result["engine_log_tail"] = log.read_text(errors="replace")[-16000:]
    return result


def main() -> None:
    """Write a per-invocation report, including failures before model startup."""
    parser = argparse.ArgumentParser()
    parser.add_argument("phase", choices=("prepare", "gpu"))
    parser.add_argument("--run-id", required=True)
    args = parser.parse_args()
    if len(args.run_id) != 32 or any(c not in "0123456789abcdef" for c in args.run_id):
        raise ValueError("invalid_package_run_id")
    scenario = os.environ.get("SEMA_PACKAGE_SCENARIO", "smoke")
    if scenario not in SECOND_SESSION_S:
        raise ValueError("unknown_package_scenario")
    CACHE.mkdir(exist_ok=True)
    result = {"run_id": args.run_id, "phase": args.phase, "scenario": scenario, "status": "fail"}
    try:
        result.update(
            prepare(args.run_id) if args.phase == "prepare" else gpu(args.run_id, scenario)
        )
    except Exception as exc:
        result.update(status="fail", error_type=type(exc).__name__, error=str(exc)[-4000:])
    (CACHE / f"pkg-{args.run_id}-{args.phase}.json").write_text(json.dumps(result, indent=2) + "\n")
    print(f"Package {args.phase}: {result['status']}", flush=True)
    raise SystemExit(0 if result["status"] == "pass" else 1)


if __name__ == "__main__":
    main()
