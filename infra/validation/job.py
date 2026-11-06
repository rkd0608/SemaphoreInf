"""CPU preflight/download and bounded GPU engine startup for the pinned validation model."""

import argparse
import importlib.metadata
import importlib.util
import json
import os
import pydoc
import re
import subprocess
import sys
import time
import urllib.request
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
PINS = json.loads((ROOT / "infra/validation/pins.json").read_text())
CACHE = Path("/cache")


def decoder_package_path() -> str:
    """Expose the vocoder wheel's legacy namespaces without changing engine or weights."""
    spec = importlib.util.find_spec("stepaudio2")
    if spec is None or not spec.submodule_search_locations:
        raise RuntimeError("vocoder package is unavailable")
    package = Path(next(iter(spec.submodule_search_locations)))
    bridge = Path("/tmp/semaphore-vocoder-namespaces")
    bridge.mkdir(exist_ok=True)
    # Exposing the whole wheel directory would shadow the stepaudio2 package with
    # its stepaudio2.py module. Bridge only the two legacy config namespaces.
    for name in ["cosyvoice2", "flashcosyvoice"]:
        target = package / name
        if target.is_dir():
            link = bridge / name
            if not link.is_symlink():
                link.symlink_to(target, target_is_directory=True)
    return str(bridge)


def validate_decoder_symbols(model_path: str) -> list[str]:
    """Resolve every decoder YAML class on CPU, without constructing GPU state."""
    legacy_path = decoder_package_path()
    if legacy_path not in sys.path:
        sys.path.insert(0, legacy_path)
    config = Path(model_path) / "assets/token2wav/flow.yaml"
    names = sorted(set(re.findall(r"!(?:new|name|apply):([A-Za-z_][\w.]*)", config.read_text())))
    if not names:
        raise RuntimeError("decoder config declares no class symbols")
    for name in names:
        if pydoc.locate(name) is None:
            raise RuntimeError(f"decoder configuration class unavailable: {name}")
    return names


def source_canary() -> dict:
    """Import the complete uploaded probe and validate its cursor mapping on CPU."""
    for directory in [ROOT, ROOT / "adapters/src", ROOT / "runner/src", ROOT / "protocol/python"]:
        if str(directory) not in sys.path:
            sys.path.insert(0, str(directory))
    probe = importlib.import_module("infra.validation.probe")
    from semaphore.session.v0.session_pb2 import Envelope
    from semaphore_runner.sidecar import SidecarRunner

    from infra.validation.qualification import history_proof

    runner = SidecarRunner("canary", "cpu", 1, probe.ProbeAuthority(), None, clock=lambda: 0)
    for index, duration in enumerate([800, 1800, 2800], 1):
        runner.record_output(
            Envelope(
                session_id="canary",
                lease_epoch=1,
                seq=index,
                session_clock_ns=index,
                payload_json=json.dumps(
                    {"response_id": "r", "metadata": {"audio_duration_ms": duration}}
                ).encode(),
            )
        )
    if runner.generated_ms["r"] != 2800:
        raise RuntimeError("cumulative playback duration canary failed")
    proof = history_proof(
        {
            "id": "item_r",
            "role": "assistant",
            "status": "cancelled",
            "content": [{"type": "output_audio", "transcript": "heard"}],
        },
        item_id="item_r",
        text="heard unheard",
        marks=[{"audio_end_ms": 800, "text_chars": 5}],
        heard_ms=800,
    )
    if not proof["pass"]:
        raise RuntimeError("heard-prefix contract canary failed")
    return {
        "scope": "CPU fixtures only",
        "probe_imported": True,
        "cumulative_audio_ms": 2800,
        "history_fixture_passed": True,
    }


def prepare() -> dict:
    """Validate dependencies and cache pinned weights without reserving a GPU."""
    source_checks = source_canary()
    from huggingface_hub import snapshot_download
    from hyperpyyaml import load_hyperpyyaml

    # Reproduce the speech-decoder loader boundary on CPU. ruamel.yaml 0.19 breaks
    # HyperPyYAML 1.2.2's Loader (missing max_depth); never discover that on a GPU again.
    if load_hyperpyyaml("probe:\n  answer: 42\n") != {"probe": {"answer": 42}}:
        raise RuntimeError("speech decoder YAML canary failed")

    versions = {
        name: importlib.metadata.version(name)
        for name in ["vllm", "vllm-omni", "torch", "transformers", "HyperPyYAML", "ruamel.yaml"]
    }
    if (
        versions["vllm"].split("+")[0] != "0.32.0"
        or versions["vllm-omni"].split("+")[0] != "0.32.0"
    ):
        raise RuntimeError("engine versions do not match the pinned contract")
    # Fail on CPU before paying for a GPU when the model's required vocoder is absent.
    versions["stepaudio2-minicpmo"] = importlib.metadata.version("stepaudio2-minicpmo")
    path = snapshot_download(
        PINS["model"],
        revision=PINS["model_revision"],
        max_workers=4,
        allow_patterns=[
            "*.json",
            "*.py",
            "*.safetensors",
            "*.txt",
            "merges.txt",
            "vocab.json",
            "assets/token2wav/*",
            "assets/HT_ref_audio.wav",
        ],
    )
    decoder_symbols = validate_decoder_symbols(path)
    # Use the upstream response-required test input, not its reference speaker voice.
    from infra.validation.qualification import decode_stimulus

    with urllib.request.urlopen(PINS["stimulus"]["url"], timeout=30) as response:
        encoded = response.read(512000)
    pcm, stimulus_metadata = decode_stimulus(encoded, PINS["stimulus"]["sha256"])
    (CACHE / "qualification-input.pcm").write_bytes(pcm)
    result = {
        "source_canary": source_checks,
        "stimulus": {"source": PINS["stimulus"]["url"], **stimulus_metadata},
        "decoder_symbols": decoder_symbols,
        "legacy_decoder_package_path": decoder_package_path(),
        "status": "prepared",
        "pins": PINS,
        "versions": versions,
        "model_path": path,
        "download_bytes": sum(p.stat().st_size for p in Path(path).rglob("*") if p.is_file()),
    }
    (CACHE / "prepared.json").write_text(json.dumps(result, indent=2))
    return result


def gpu_probe(
    startup_seconds: int,
    probe_seconds: int,
    endurance_seconds: int = 0,
    qualification_seconds: int = 0,
) -> dict:
    """Require a completed CPU preparation, start the engine, probe, then always stop it."""
    prepared = json.loads((CACHE / "prepared.json").read_text())
    if prepared["pins"] != PINS:
        raise RuntimeError("cache pins differ; rerun CPU preparation")
    model_path = prepared["model_path"]
    command = [
        "vllm",
        "serve",
        model_path,
        "--omni",
        "--host",
        "127.0.0.1",
        "--port",
        "8099",
        "--served-model-name",
        PINS["model"],
        "--trust-remote-code",
    ]
    env = {
        **os.environ,
        "HF_HUB_OFFLINE": "1",
        "HF_HUB_DISABLE_TELEMETRY": "1",
        "PYTHONPATH": ":".join(
            [str(ROOT)]
            + [str(ROOT / p) for p in ["adapters/src", "runner/src", "protocol/python"]]
            + [decoder_package_path()]
        ),
    }
    CACHE.mkdir(exist_ok=True)
    with (CACHE / "engine.log").open("w") as log:
        engine = subprocess.Popen(command, stdout=log, stderr=subprocess.STDOUT, env=env)
        started = time.monotonic()
        try:
            deadline = started + startup_seconds
            while time.monotonic() < deadline:
                if engine.poll() is not None:
                    raise RuntimeError(f"engine exited during startup: {engine.returncode}")
                try:
                    with urllib.request.urlopen(
                        "http://127.0.0.1:8099/health", timeout=2
                    ) as response:
                        if response.status == 200:
                            break
                except OSError:
                    time.sleep(1)
            else:
                raise TimeoutError("bounded engine startup deadline reached")
            startup_elapsed = round(time.monotonic() - started, 3)
            print(
                json.dumps({"phase": "engine_ready", "startup_s": startup_elapsed}),
                flush=True,
            )
            (CACHE / "probe.json").unlink(missing_ok=True)
            probe = subprocess.run(
                [
                    sys.executable,
                    "-m",
                    "infra.validation.probe",
                    "--pins",
                    str(ROOT / "infra/validation/pins.json"),
                    "--model-path",
                    model_path,
                    "--seconds",
                    str(probe_seconds),
                    "--endurance-seconds",
                    str(endurance_seconds),
                    "--qualification-seconds",
                    str(qualification_seconds),
                    "--stimulus",
                    str(CACHE / "qualification-input.pcm"),
                    "--output",
                    str(CACHE / "probe.json"),
                ],
                env=env,
                timeout=(qualification_seconds or endurance_seconds) + 210
                if qualification_seconds or endurance_seconds
                else probe_seconds + 90,
                check=False,
            )
            result = json.loads((CACHE / "probe.json").read_text())
            result["engine_startup_s"] = startup_elapsed
            result["probe_exit_code"] = probe.returncode
            if probe.returncode != 0:
                result["status"] = "fail"
            result["runtime_versions"] = prepared["versions"]
            result["stimulus"] = prepared.get("stimulus")
            return result
        finally:
            engine.terminate()
            try:
                engine.wait(timeout=15)
            except subprocess.TimeoutExpired:
                engine.kill()
                engine.wait()


def main() -> None:
    """Write durable metadata before the host terminates its exact validation sandbox."""
    parser = argparse.ArgumentParser()
    parser.add_argument("phase", choices=["prepare", "gpu"])
    parser.add_argument("--run-id")
    parser.add_argument("--startup-seconds", type=int, default=600)
    parser.add_argument("--probe-seconds", type=int, default=90)
    parser.add_argument("--endurance-seconds", type=int, choices=[0, 3600], default=0)
    parser.add_argument("--qualification-seconds", type=int, choices=[0, 3600], default=0)
    args = parser.parse_args()
    try:
        result = (
            prepare()
            if args.phase == "prepare"
            else gpu_probe(
                args.startup_seconds,
                args.probe_seconds,
                args.endurance_seconds,
                args.qualification_seconds,
            )
        )
    except Exception as exc:
        result = {
            "status": "fail",
            "phase": args.phase,
            "pins": PINS,
            "error": str(exc),
            "error_type": type(exc).__name__,
            "qualification_complete": False,
        }
    result["job_run_id"] = args.run_id
    CACHE.mkdir(exist_ok=True)
    (CACHE / f"{args.phase}-result.json").write_text(json.dumps(result, indent=2))
    print(json.dumps(result), flush=True)
    raise SystemExit(1 if result["status"] == "fail" else 0)


if __name__ == "__main__":
    main()
