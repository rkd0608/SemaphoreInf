"""Actual model/runner/socket checkpoint, plus native state controls on that same session."""

import argparse
import asyncio
import base64
import json
import os
import time
from pathlib import Path
from uuid import uuid4

import httpx
from semaphore.session.v0.session_pb2 import Envelope

from infra.validation.probe import gpu_sample, session_probe
from infra.validation.resume_evidence import SimulatedPlayback, require_native_advance

ROOT = Path(__file__).resolve().parents[2]


async def exercise_turn(
    runner, result: dict, stimulus: bytes, *, require_completion: bool, timeout_s: float = 60
) -> dict:
    """Keep bounded turn progress in the final report, including failed post-resume attempts."""
    progress = {
        "require_completion": require_completion,
        "status": "running",
        "phase": "prepare",
        "input_chunks_sent": 0,
        "input_commit_sent": False,
        "audio_bytes": 0,
        "fresh_response_count": 0,
        "completed_response_count": 0,
    }
    result.setdefault("turn_attempts", []).append(progress)
    started = time.monotonic()
    try:
        reply = await _exercise_turn(
            runner,
            result,
            stimulus,
            require_completion=require_completion,
            progress=progress,
            timeout_s=timeout_s,
        )
        progress["status"] = "pass"
        return reply
    except TimeoutError as exc:
        progress["status"] = "timeout"
        raise RuntimeError("checkpoint_turn_timeout:" + progress["phase"]) from exc
    except Exception:
        progress["status"] = "fail"
        raise
    finally:
        progress["elapsed_s"] = round(time.monotonic() - started, 3)


async def _exercise_turn(
    runner,
    result: dict,
    stimulus: bytes,
    *,
    require_completion: bool,
    progress: dict,
    timeout_s: float,
) -> dict:
    """Establish a new real input turn, excluding old queued audio from progress evidence."""
    if not stimulus or len(stimulus) % 32000:
        raise RuntimeError("checkpoint_invalid_pinned_stimulus")
    excluded = set(result.get("checkpoint_response_ids", [])) | set(runner.generated_ms)
    for item in result.get("history_reply_metadata", []):
        excluded.add(item.get("item_id", "").removeprefix("item_"))
    fresh_ids, terminal = set(), set()
    playback = SimulatedPlayback()
    seq = result.get("checkpoint_input_seq", max(runner.output, default=0) + 100)
    started, sent, audio_bytes = time.monotonic(), 0, 0
    chunks = [stimulus[i : i + 32000] for i in range(0, len(stimulus), 32000)]
    async with asyncio.timeout(timeout_s):
        while True:
            elapsed = time.monotonic() - started
            if sent < len(chunks) and elapsed >= sent:
                seq += 1
                progress["phase"] = "input_append"
                await runner.handle(
                    Envelope(
                        session_id=runner.session_id,
                        lease_epoch=runner.epoch,
                        kind="input_audio_buffer.append",
                        seq=seq,
                        session_clock_ns=time.monotonic_ns(),
                        payload_json=json.dumps(
                            {
                                "audio": base64.b64encode(chunks[sent]).decode(),
                                "format": "pcm16",
                                "sample_rate_hz": 16000,
                                "duration_ms": 1000,
                                "is_speech": True,
                            }
                        ).encode(),
                    )
                )
                sent += 1
                result["checkpoint_input_seq"] = seq
                progress.update(input_chunks_sent=sent, last_input_seq=seq)
                if sent == len(chunks):
                    seq += 1
                    progress["phase"] = "input_commit"
                    await runner.handle(
                        Envelope(
                            session_id=runner.session_id,
                            lease_epoch=runner.epoch,
                            kind="input_audio_buffer.commit",
                            seq=seq,
                            session_clock_ns=time.monotonic_ns(),
                            payload_json=b'{"final":true}',
                        )
                    )
                    progress["input_commit_sent"] = True
                result["checkpoint_input_seq"] = seq
            progress["phase"] = "waiting_for_output"
            try:
                async with asyncio.timeout(0.2):
                    event = await runner.next_output()
            except TimeoutError:
                continue
            await runner.acknowledge_event(event)
            payload = json.loads(event.payload_json)
            progress["last_event_kind"] = event.kind
            identity = payload.get("response_id") or payload.get("response", {}).get("id")
            if event.kind == "error":
                raise RuntimeError("checkpoint_engine_error_during_new_turn")
            if identity and identity not in excluded and event.kind == "response.created":
                fresh_ids.add(identity)
            if identity in fresh_ids and event.kind == "response.output_audio.delta":
                progress["phase"] = "playback_ack_send"
                audio_bytes += await playback.consume(runner.sidecar, identity, payload)
            if event.kind == "playback.acknowledged":
                playback.observe(payload)
            if identity in fresh_ids and event.kind == "response.done":
                status = payload.get("response", {}).get("status", payload.get("status"))
                if status != "completed":
                    raise RuntimeError("checkpoint_new_turn_not_naturally_completed")
                terminal.add(identity)
            progress.update(
                audio_bytes=audio_bytes,
                fresh_response_count=len(fresh_ids),
                completed_response_count=len(terminal),
                playback_sent_ms=dict(playback.sent),
                playback_confirmed_ms=dict(playback.confirmed),
            )
            if (
                sent == len(chunks)
                and audio_bytes > 0
                and playback.complete(fresh_ids)
                and (not require_completion or (fresh_ids and terminal == fresh_ids))
            ):
                result["checkpoint_response_ids"] = sorted(excluded | fresh_ids)
                return {
                    "status": "pass",
                    "audio_bytes": audio_bytes,
                    "new_response_ids": sorted(fresh_ids),
                    "completed_response_ids": sorted(terminal),
                    "input_chunks": sent,
                    "elapsed_s": round(elapsed, 3),
                    "playback_confirmed": True,
                    "playback_scope": "simulated_test_consumer_not_acoustic_playback",
                }


async def lifecycle(runner, wire, result: dict) -> None:
    """Test real idle-turn controls, stale ownership and post-resume model audio."""
    if not (
        result["audio_bytes"]
        and result["resumed"]
        and result["truncate_confirmed"]
        and result.get("late_ack_cannot_expand_history")
        and not result["errors"]
    ):
        raise RuntimeError("checkpoint_history_not_ready_for_controls")
    result["serving_history_verified_before_controls"] = True
    reports = result["native_controls"] = {}
    stimulus = await asyncio.to_thread(Path("/cache/qualification-input.pcm").read_bytes)
    # The public history test intentionally cancels its response and advances the
    # native epoch, retiring its stage owners. Capture must use a new owned turn.
    reports["pre_capture_turn"] = await exercise_turn(
        runner, result, stimulus, require_completion=True
    )
    async with httpx.AsyncClient(timeout=50) as client:

        async def control(action: str, *, label: str | None = None, **kwargs):
            response = await client.post(
                "http://127.0.0.1:8099/_checkpoint/control",
                headers={"x-checkpoint-token": os.environ["SEMA_CHECKPOINT_TOKEN"]},
                json={"session_id": runner.engine_session_id, "action": action, **kwargs},
            )
            response.raise_for_status()
            value = response.json()
            reports[label or action + ("_stale" if kwargs.get("stale_lease") else "")] = value
            return value

        current = await control("query")
        if current.get("ok") is not True or current["barrier"]["phase"] != "running":
            raise RuntimeError("checkpoint_initial_barrier_query_failed")
        generation = current["barrier"]["state_generation"]
        stale = await control("query", stale_lease=True)
        if stale.get("ok") is not False or stale.get("error_code") != "stale_generation":
            raise RuntimeError("checkpoint_stale_native_lease_not_refused")
        owned = await control("inspect", label="owners_before_pause")
        if owned.get("ok") is not True or not owned.get("inventory", {}).get("stages"):
            raise RuntimeError("checkpoint_live_stage_owners_missing_before_pause")
        unpaused = os.environ.get("SEMA_CHECKPOINT_SCENARIO") == "resident_control"
        if unpaused:
            reports["pause_control"] = {"status": "not_exercised", "scope": "unpaused_control_arm"}
            reports["component_capture"] = {"status": "not_exercised", "reason": "unpaused_control"}
        else:
            operation_id = uuid4().hex
            paused = await pause_when_idle(control, reports, operation_id, generation)
            if paused.get("ok") is not True or paused["barrier"]["phase"] != "paused":
                raise RuntimeError("checkpoint_native_idle_pause_failed")
            if paused["barrier"]["frontier"].get("input_seq", 0) <= 0:
                raise RuntimeError("checkpoint_pause_requires_initialized_input_frontier")
            generation = paused["barrier"]["state_generation"]
            inventory = await control("inspect")
            if inventory.get("ok") is not True:
                raise RuntimeError("checkpoint_native_inventory_failed")
            require_capture_receipt(inventory, reports)
            # The baseline never invokes capture; uncertain capture cannot resume.
            resumed = await control("resume", operation_id=operation_id, generation=generation)
            if resumed.get("ok") is not True or resumed["barrier"]["phase"] != "running":
                raise RuntimeError("checkpoint_native_resident_resume_failed")

        after = {"ok": False}
        try:
            key = "unpaused_followup_audio" if unpaused else "post_resume_audio"
            reports[key] = await exercise_turn(runner, result, stimulus, require_completion=True)
        finally:
            # Pure metadata diagnostics run even after a failed turn. No capture,
            # cancellation, second pause or input mutation is attempted here.
            try:
                async with asyncio.timeout(5):
                    after = await control("query", label="progress_after_followup_turn")
            except Exception as exc:
                reports["progress_after_followup_turn"] = {
                    "ok": False,
                    "error_type": type(exc).__name__,
                }
        reports["live_continuation"] = require_native_advance(
            current, after, runner.engine_session_id
        )


def require_capture_receipt(inventory: dict, reports: dict) -> None:
    """Separate baseline serving from strict capture without waiving a failed capture."""
    if os.environ.get("SEMA_CHECKPOINT_SCENARIO") == "resident_baseline":
        if "validation_capture" in inventory["inventory"]:
            raise RuntimeError("baseline_must_not_invoke_component_capture")
        reports["component_capture"] = {
            "status": "not_exercised",
            "reason": "missing settlement provider; baseline tests resident pause/resume only",
        }
        return
    components = inventory["inventory"].get("validation_capture", {}).get("components", {})
    if set(components) != {"stage0", "ar_kv", "ar_request"} or any(
        part.get("status") != "pass" for part in components.values()
    ):
        raise RuntimeError("checkpoint_native_component_capture_failed")
    reports["component_capture"] = {"status": "pass"}


async def pause_when_idle(control, reports: dict, operation_id: str, generation: int) -> dict:
    """Wait briefly for known pre-dispatch busy owners; uncertain native effects never retry."""
    transient = {
        "session_mailbox_not_idle",
        "session_response_not_idle",
        "session_append_not_idle",
        "session_response_task_not_idle",
        "session_background_work_not_idle",
        "session_continuation_timer_active",
        "session_input_buffer_not_idle",
        "session_committed_input_pending",
        "session_transcription_not_idle",
        "session_history_calibration_active",
    }
    attempts = reports["pause_attempts"] = []
    for _ in range(20):
        value = await control("pause", operation_id=operation_id, generation=generation)
        attempts.append(value)
        if value.get("ok") is True:
            return value
        if (
            value.get("error_code") != "failed_precondition"
            or value.get("error_message") not in transient
        ):
            return value
        query = await control("query", label="pause_wait_query")
        state = query.get("barrier") or {}
        if (
            query.get("ok") is not True
            or state.get("phase") != "running"
            or state.get("state_generation") != generation
        ):
            raise RuntimeError("checkpoint_pause_retry_requires_reconciliation")
        await asyncio.sleep(0.1)
    raise RuntimeError("checkpoint_idle_boundary_not_observed")


def evaluate(probe: dict) -> dict:
    """Keep unverified native release explicit, separate from this narrower serving result."""
    release_errors = [
        e
        for e in probe["errors"]
        if isinstance(e, str) and e.startswith("native_close_unconfirmed:")
    ]
    other_errors = [e for e in probe["errors"] if e not in release_errors]
    serving = bool(
        probe["audio_bytes"]
        and probe["resumed"]
        and probe["truncate_confirmed"]
        and probe.get("late_ack_cannot_expand_history")
        and (not other_errors or probe.get("serving_history_verified_before_controls") is True)
    )
    control_arm = os.environ.get("SEMA_CHECKPOINT_SCENARIO") == "resident_control"
    turn = "unpaused_followup_audio" if control_arm else "post_resume_audio"
    controls = (
        probe.get("native_controls", {}).get(turn, {}).get("status") == "pass"
        and probe.get("native_controls", {}).get("live_continuation", {}).get("status") == "pass"
    )
    return {
        "status": "pass" if serving and controls and not other_errors else "fail",
        "probe": probe,
        "serving_history_status": "pass" if serving else "fail",
        "native_control_status": "pass" if controls else "fail",
        "resident_pause_resume_status": (
            "not_exercised" if control_arm else "pass" if controls else "fail"
        ),
        "native_release_status": "pass" if probe.get("native_release_confirmed") else "unverified",
        "qualification_complete": False,
        "scenario": os.environ.get("SEMA_CHECKPOINT_SCENARIO", "component_capture"),
        "component_capture_status": probe.get("native_controls", {}).get(
            "component_capture", {"status": "not_reached"}
        )["status"],
        "all_stage_restore": "unsupported",
        "scope": "single real session, local test authority, simulated playback clock",
    }


def main() -> None:
    """Run within a second independent time bound and always preserve a final result."""
    parser = argparse.ArgumentParser()
    parser.add_argument("--model-path", type=Path, required=True)
    parser.add_argument("--output", type=Path, required=True)
    parser.add_argument("--timeout-s", type=int, default=270)
    args = parser.parse_args()
    if not 60 <= args.timeout_s <= 270:
        parser.error("probe timeout must be between 60 and 270 seconds")
    pins = json.loads((ROOT / "infra/validation/pins.json").read_text())

    async def run():
        async with asyncio.timeout(args.timeout_s):
            return await session_probe(
                "ws://127.0.0.1:8099/v1/realtime?duplex=1",
                pins,
                (args.model_path / "assets/HT_ref_audio.wav").read_bytes(),
                90,
                inspect_history=True,
                require_history_proof=True,
                before_close=lifecycle,
            )

    try:
        result = evaluate(asyncio.run(run()))
        result["hardware"] = gpu_sample()
    except Exception as exc:
        result = {
            "status": "fail",
            "error_type": type(exc).__name__,
            "error": str(exc),
            "qualification_complete": False,
        }
    args.output.write_text(json.dumps(result, indent=2) + "\n")
    print(f"Real-model integration checks: {result['status']}", flush=True)
    raise SystemExit(0 if result["status"] == "pass" else 1)


if __name__ == "__main__":
    main()
