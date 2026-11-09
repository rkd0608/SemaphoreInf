"""Gate A: one continuous native session on the patched frozen profile, then a slot-reuse check.

The session itself is ``probe.continuous_soak`` with the run-contract bounds in
``qualification.SoakEvidence``. This module only sizes the run, keeps its telemetry durable
in the container cache and judges it. Slot reuse is a separate verdict that never changes
the Gate A result.
"""

import argparse
import asyncio
import json
import os
import sys
import tempfile
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
if not __package__:
    sys.path.insert(0, str(ROOT))

from infra.validation.probe import continuous_soak, gpu_sample, session_probe  # noqa: E402

CONTINUOUS_SECONDS = {"continuous_fail_fast": 900, "continuous_hour": 3600}
REANCHOR_MARKER = "MiniCPM-o duplex window reanchored"
PROGRESS_LIMIT_BYTES = 4 * 1024 * 1024
PROGRESS_DIR = Path("/tmp")
REUSE_PROBE_S = 90
URL = "ws://127.0.0.1:8099/v1/realtime?duplex=1"


def seconds_for(scenario: str) -> int:
    """Session length for a known Gate A run; anything else refuses."""
    if scenario not in CONTINUOUS_SECONDS:
        raise ValueError("unknown_continuous_scenario")
    return CONTINUOUS_SECONDS[scenario]


def progress_file(run_id: str) -> Path:
    """Container-local disk, not the shared cache volume: same container, simple rename."""
    if len(run_id) != 32 or any(c not in "0123456789abcdef" for c in run_id):
        raise ValueError("invalid_checkpoint_run_id")
    return PROGRESS_DIR / f"checkpoint-{run_id}-continuous-progress.json"


def write_progress(path: Path, report: dict) -> None:
    """Replace one bounded progress file atomically; a reader never sees a partial write."""
    data = (json.dumps(report) + "\n").encode()
    if len(data) > PROGRESS_LIMIT_BYTES:
        raise ValueError("continuous_progress_too_large")
    handle, temporary = tempfile.mkstemp(dir=path.parent, prefix=".progress-")
    try:
        with os.fdopen(handle, "wb") as stream:
            stream.write(data)
        os.replace(temporary, path)
    finally:
        Path(temporary).unlink(missing_ok=True)


def progress_writer(path: Path):
    """Best-effort telemetry: a failed write is counted, never allowed to fail the session."""
    failures = {"count": 0}

    def write(report: dict) -> None:
        try:
            write_progress(path, {**report, "progress_write_failures": failures["count"]})
        except Exception:
            failures["count"] += 1

    write.failures = failures
    return write


def window_reanchors(log_text: str) -> int:
    """Count applied Stage-0 duplex window compactions recorded by the engine."""
    return sum(1 for line in log_text.splitlines() if REANCHOR_MARKER in line)


def reuse_verdict(probe: dict) -> dict:
    """A second session in the freed slot must produce real audio and release natively."""
    errors = probe.get("errors") or []
    ok = bool(probe.get("audio_bytes")) and probe.get("native_release_confirmed") is True
    return {
        "status": "pass" if ok and not errors else "fail",
        "audio_bytes": probe.get("audio_bytes", 0),
        "native_release_confirmed": probe.get("native_release_confirmed") is True,
        "errors": errors,
    }


def evaluate(scenario: str, soak: dict, reuse: dict | None) -> dict:
    """Gate A needs the bounded session and its native release; reuse is reported separately."""
    released = soak.get("native_release_confirmed") is True
    return {
        "status": "pass" if soak.get("pass") is True and released else "fail",
        "gate": "A",
        "scenario": scenario,
        "requested_s": CONTINUOUS_SECONDS[scenario],
        "soak": soak,
        "native_release_status": "pass" if released else "unverified",
        "slot_reuse": reuse if reuse is not None else {"status": "not_attempted"},
        "qualification_complete": False,
        "scope": (
            "one continuous native session, local test authority, simulated playback clock; "
            "whole-device memory, not a per-session allocator profile"
        ),
    }


async def run(
    url: str, pins: dict, ref_audio: bytes, stimulus: bytes, scenario: str, progress: Path
) -> dict:
    """Run the continuous session, then reuse its slot only after native release."""
    soak = await continuous_soak(
        url, pins, ref_audio, stimulus, seconds_for(scenario), progress=progress_writer(progress)
    )
    reuse = None
    # Only a released slot can be reused; otherwise native capacity is still held.
    if soak.get("native_release_confirmed") is True:
        try:
            reuse = reuse_verdict(await session_probe(url, pins, ref_audio, REUSE_PROBE_S))
        except Exception as exc:
            reuse = {"status": "fail", "error_type": type(exc).__name__}
    return evaluate(scenario, soak, reuse)


def self_check() -> dict:
    """CPU canary in the exact image: sizing, verdicts, durable progress and window counting."""
    assert seconds_for("continuous_fail_fast") == 900 and seconds_for("continuous_hour") == 3600
    released = {"pass": True, "native_release_confirmed": True}
    assert evaluate("continuous_hour", released, {"status": "fail"})["status"] == "pass"
    assert (
        evaluate("continuous_hour", {**released, "native_release_confirmed": False}, None)["status"]
        == "fail"
    )
    assert reuse_verdict({"audio_bytes": 1, "native_release_confirmed": True})["status"] == "pass"
    with tempfile.TemporaryDirectory() as directory:
        path = Path(directory) / "progress.json"
        progress_writer(path)({"elapsed_s": 60})
        assert json.loads(path.read_text()) == {"elapsed_s": 60, "progress_write_failures": 0}
        broken = progress_writer(Path(directory) / "missing" / "progress.json")
        broken({"elapsed_s": 60})  # must not raise into the session loop
        assert broken.failures["count"] == 1
    assert PROGRESS_DIR.is_dir() and progress_file("0" * 32).parent == PROGRESS_DIR
    assert window_reanchors(f"x {REANCHOR_MARKER}: count=1 delta=8\ny") == 1
    return {"continuous_session_canary": True}


def main() -> None:
    """Run inside the job's process bound and always write a final report."""
    parser = argparse.ArgumentParser()
    parser.add_argument("--model-path", type=Path, required=True)
    parser.add_argument("--output", type=Path, required=True)
    parser.add_argument("--progress", type=Path, required=True)
    parser.add_argument("--scenario", choices=sorted(CONTINUOUS_SECONDS), required=True)
    parser.add_argument("--stimulus", type=Path, default=Path("/cache/qualification-input.pcm"))
    args = parser.parse_args()
    pins = json.loads((ROOT / "infra/validation/pins.json").read_text())
    seconds = seconds_for(args.scenario)

    async def bounded():
        # Session, release, slot reuse and reporting, inside the job's own process timeout.
        async with asyncio.timeout(seconds + 420):
            return await run(
                URL,
                pins,
                (args.model_path / "assets/HT_ref_audio.wav").read_bytes(),
                args.stimulus.read_bytes(),
                args.scenario,
                args.progress,
            )

    try:
        result = asyncio.run(bounded())
        result["hardware"] = gpu_sample()
    except Exception as exc:
        result = {
            "status": "fail",
            "error_type": type(exc).__name__,
            "error": str(exc),
            "qualification_complete": False,
        }
    args.output.write_text(json.dumps(result, indent=2) + "\n")
    print(f"Continuous native session ({args.scenario}): {result['status']}", flush=True)
    raise SystemExit(0 if result["status"] == "pass" else 1)


if __name__ == "__main__":
    main()
