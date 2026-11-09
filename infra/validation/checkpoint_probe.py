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
    trailing = 0
    async with asyncio.timeout(timeout_s):
        while True:
            elapsed = time.monotonic() - started
            if sent == len(chunks) and elapsed >= sent + trailing:
                # A live client keeps streaming after the user stops: a duplex model often answers
                # only once it hears the end of speech, and it can only generate as units arrive.
                seq += 1
                trailing += 1
                await runner.handle(
                    Envelope(
                        session_id=runner.session_id,
                        lease_epoch=runner.epoch,
                        kind="input_audio_buffer.append",
                        seq=seq,
                        session_clock_ns=time.monotonic_ns(),
                        payload_json=json.dumps(
                            {
                                "audio": base64.b64encode(SILENCE_CHUNK).decode(),
                                "format": "pcm16",
                                "sample_rate_hz": 16000,
                                "duration_ms": 1000,
                                "is_speech": False,
                            }
                        ).encode(),
                    )
                )
                result["checkpoint_input_seq"] = seq
                progress.update(trailing_silence_chunks=trailing, last_input_seq=seq)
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
            kinds = progress.setdefault("event_kinds", {})
            if event.kind in kinds or len(kinds) < 32:
                kinds[event.kind] = kinds.get(event.kind, 0) + 1
            identity = payload.get("response_id") or payload.get("response", {}).get("id")
            if event.kind == "error":
                raise RuntimeError("checkpoint_engine_error_during_new_turn")
            if identity and identity not in excluded and event.kind == "response.created":
                fresh_ids.add(identity)
            if identity in fresh_ids and event.kind == "response.output_audio_transcript.delta":
                keep_transcript(progress.setdefault("transcripts", {}), identity, payload)
            if identity in fresh_ids and event.kind == "response.output_audio.delta":
                progress.setdefault("first_fresh_audio_s", round(time.monotonic() - started, 3))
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


SILENCE_CHUNK = bytes(32000)  # 1 s of 16 kHz PCM16 silence
MAX_TURN_CLOSE_CYCLES = 6
TURN_CLOSE_SILENCE_S = 2
TRANSCRIPT_CHARS = 480  # bounded public-fixture model output text, per response
MAX_TRANSCRIPTS = 8
UNPAUSED_SCENARIOS = ("resident_control", "unpaused_closure")
# A complete long answer can take more than a minute (H100 arm 07); completion stays required.
FOLLOWUP_TURN_TIMEOUT_S = 120
FOLLOWUP_PATH = "/cache/checkpoint-followup-distinct.pcm"


def keep_transcript(transcripts: dict, identity: str, payload: dict) -> None:
    """Append a bounded transcript delta for a fresh response; never unbounded model output."""
    delta = payload.get("delta")
    if not isinstance(delta, str) or (
        identity not in transcripts and len(transcripts) >= MAX_TRANSCRIPTS
    ):
        return
    transcripts[identity] = (transcripts.get(identity, "") + delta)[:TRANSCRIPT_CHARS]


def followup_stimulus(stimulus: bytes) -> tuple[bytes, dict]:
    """The post-boundary utterance: a verified distinct one by default, or the first replayed.

    A byte-identical repeat of a question the model chose not to answer goes unanswered even in a
    never-paused session (H100 arms 03, 08), so it cannot test state continuity.
    """
    import hashlib

    kind = os.environ.get("SEMA_CHECKPOINT_FOLLOWUP", "distinct")
    if kind == "same":
        return stimulus, {"kind": "same"}
    if kind != "distinct":
        raise RuntimeError("checkpoint_unknown_followup")
    data = Path(FOLLOWUP_PATH).read_bytes()
    digest = hashlib.sha256(data).hexdigest()
    if digest != os.environ.get("SEMA_CHECKPOINT_FOLLOWUP_SHA256") or not data or len(data) % 32000:
        raise RuntimeError("checkpoint_followup_stimulus_mismatch")
    return data, {"kind": "distinct", "pcm_sha256": digest, "seconds": len(data) // 32000}


RESPONSE_ACTIVITY = frozenset(
    {
        "response.created",
        "response.output_audio.delta",
        "response.output_audio.done",
        "response.done",
    }
)


async def stream_silence(runner, result: dict, seconds: int, *, timeout_s: float = 45) -> dict:
    """Act as a live duplex client: keep pacing silence until the model is idle again.

    A duplex model generates only as input units arrive, so a response it starts (for example to
    user speech it had not answered yet) cannot finish if the client stops streaming. Send at least
    ``seconds`` chunks, then keep one per second until no response is open, playback is confirmed
    and there has been no response activity for 1.5 s (the model's own ``listen`` does not count).
    Nothing here forces a terminator, cancels output or mutates native state.
    """
    playback = SimulatedPlayback()
    excluded = set(result.get("checkpoint_response_ids", []))
    seen, done, statuses, transcripts = set(), set(), {}, {}
    seq = result.get("checkpoint_input_seq", max(runner.output, default=0) + 100)
    started, sent, audio_bytes, last_activity = time.monotonic(), 0, 0, time.monotonic()
    async with asyncio.timeout(timeout_s):
        while True:
            now = time.monotonic()
            # Every response seen is done and all of its audio is confirmed played. Unlike
            # ``playback.complete``, no response at all (the model kept listening) is idle too.
            played = all(playback.confirmed.get(i, 0) >= playback.sent.get(i, 0) for i in seen)
            idle = sent >= seconds and seen == done and played and now - last_activity >= 1.5
            if not idle and now - started >= sent:
                seq += 1
                await runner.handle(
                    Envelope(
                        session_id=runner.session_id,
                        lease_epoch=runner.epoch,
                        kind="input_audio_buffer.append",
                        seq=seq,
                        session_clock_ns=time.monotonic_ns(),
                        payload_json=json.dumps(
                            {
                                "audio": base64.b64encode(SILENCE_CHUNK).decode(),
                                "format": "pcm16",
                                "sample_rate_hz": 16000,
                                "duration_ms": 1000,
                                "is_speech": False,
                            }
                        ).encode(),
                    )
                )
                sent += 1
                result["checkpoint_input_seq"] = seq
            if idle:
                result["checkpoint_response_ids"] = sorted(excluded | seen)
                return {
                    "silence_chunks": sent,
                    "audio_bytes": audio_bytes,
                    "responses": sorted(seen),
                    "response_statuses": statuses,
                    "transcripts": transcripts,
                    "playback_confirmed": True,
                    "elapsed_s": round(now - started, 3),
                }
            try:
                async with asyncio.timeout(0.2):
                    event = await runner.next_output()
            except TimeoutError:
                continue
            if event.kind in RESPONSE_ACTIVITY:
                last_activity = time.monotonic()
            await runner.acknowledge_event(event)
            payload = json.loads(event.payload_json)
            identity = payload.get("response_id") or payload.get("response", {}).get("id")
            if event.kind == "error":
                raise RuntimeError("checkpoint_engine_error_during_turn_close")
            if identity and identity not in excluded and event.kind == "response.created":
                seen.add(identity)
            if identity in seen and event.kind == "response.output_audio_transcript.delta":
                keep_transcript(transcripts, identity, payload)
            if identity in seen and event.kind == "response.output_audio.delta":
                audio_bytes += await playback.consume(runner.sidecar, identity, payload)
            if event.kind == "playback.acknowledged":
                playback.observe(payload)
            if identity in seen and event.kind == "response.done":
                response = payload.get("response", {})
                statuses[identity] = response.get("status", payload.get("status"))
                done.add(identity)


def boundary_not_reached(report: dict) -> bool:
    """Only the read-only pre-dispatch settlement check may return the session to serving."""
    diagnostic = report.get("worker_readiness_failure") or {}
    return report.get("ok") is False and diagnostic.get("phase") == "settlement_precheck"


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
        unpaused = os.environ.get("SEMA_CHECKPOINT_SCENARIO") in UNPAUSED_SCENARIOS
        if unpaused:
            reports["pause_control"] = {"status": "not_exercised", "scope": "unpaused_control_arm"}
            reports["component_capture"] = {"status": "not_exercised", "reason": "unpaused_control"}
            if os.environ.get("SEMA_CHECKPOINT_SCENARIO") == "unpaused_closure":
                # The closure arms' live-client silence, without any pause, inspect or resume.
                reports["unpaused_turn_close"] = await stream_silence(
                    runner, result, TURN_CLOSE_SILENCE_S
                )
        else:
            scenario = os.environ.get("SEMA_CHECKPOINT_SCENARIO")
            settling = scenario in ("settlement_capture", "settlement_resume")
            closing = settling or scenario == "closure_resume"
            cycles = reports["turn_close_cycles"] = []
            for cycle in range(MAX_TURN_CLOSE_CYCLES + 1):
                operation_id = uuid4().hex
                paused = await pause_when_idle(control, reports, operation_id, generation)
                if paused.get("ok") is not True or paused["barrier"]["phase"] != "paused":
                    raise RuntimeError("checkpoint_native_idle_pause_failed")
                if paused["barrier"]["frontier"].get("input_seq", 0) <= 0:
                    raise RuntimeError("checkpoint_pause_requires_initialized_input_frontier")
                generation = paused["barrier"]["state_generation"]
                inventory = await control("inspect")
                if inventory.get("ok") is True:
                    break
                last = cycle == MAX_TURN_CLOSE_CYCLES
                if not (closing and boundary_not_reached(inventory)) or last:
                    raise RuntimeError("checkpoint_native_inventory_failed")
                # Nothing was dispatched: the paused boundary is reversible. Continue serving.
                resumed = await control(
                    "resume",
                    label=f"turn_close_resume_{cycle}",
                    operation_id=operation_id,
                    generation=generation,
                )
                if resumed.get("ok") is not True or resumed["barrier"]["phase"] != "running":
                    raise RuntimeError("checkpoint_turn_close_resume_failed")
                generation = resumed["barrier"]["state_generation"]
                cycles.append(
                    {
                        "cycle": cycle,
                        "readiness": inventory["worker_readiness_failure"],
                        "silence": await stream_silence(runner, result, TURN_CLOSE_SILENCE_S),
                    }
                )
            sweep_error = inventory.get("inventory", {}).get("native_inventory_error")
            if sweep_error is not None:
                # Never a pass: the run fails after collecting the independent evidence below.
                reports["native_inventory"] = {"status": "fail", "error": sweep_error}
            if settling:
                capture_evidence = inventory.get("inventory", {}).get("validation_capture", {})
                transition = (
                    capture_evidence.get("real_cuda_pending_owner_before"),
                    capture_evidence.get("pending_owner_drained_after"),
                )
                expected = ("unverified", "unverified") if sweep_error else (True, True)
                if transition != expected:
                    raise RuntimeError("checkpoint_settlement_cuda_owner_transition_missing")
                settlement = (
                    inventory.get("inventory", {})
                    .get("validation_capture", {})
                    .get("host_settlement", {})
                )
                if (
                    settlement.get("status") != "settled"
                    or settlement.get("session_id") != runner.engine_session_id
                    or settlement.get("operation_id") != operation_id
                    or settlement.get("state_generation") != generation
                    or settlement.get("native_lease_generation")
                    != paused["barrier"]["native_lease_generation"]
                    or settlement.get("frontier") != paused["barrier"]["frontier"]
                    or settlement.get("checkpoint_supported") is not False
                    or settlement.get("admission_eligible") is not False
                ):
                    raise RuntimeError("checkpoint_settlement_receipt_missing_or_mismatched")
                reports["host_settlement"] = settlement
            require_capture_receipt(inventory, reports)
            capture = inventory.get("inventory", {}).get("validation_capture", {})
            if scenario == "settlement_capture":
                # Recorded now, judged after the follow-up turn, like the sweep diagnostics.
                reports["stage_components"] = capture.get("stage_components")
                reports["native_request_shapes"] = capture.get("native_request_shapes")
            # The baseline never invokes capture; uncertain capture cannot resume.
            resumed = await control("resume", operation_id=operation_id, generation=generation)
            if resumed.get("ok") is not True or resumed["barrier"]["phase"] != "running":
                raise RuntimeError("checkpoint_native_resident_resume_failed")

        after = {"ok": False}
        try:
            key = "unpaused_followup_audio" if unpaused else "post_resume_audio"
            followup, reports["followup_stimulus"] = await asyncio.to_thread(
                followup_stimulus, stimulus
            )
            reports[key] = await exercise_turn(
                runner, result, followup, require_completion=True, timeout_s=FOLLOWUP_TURN_TIMEOUT_S
            )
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
        if reports.get("native_inventory", {}).get("status") == "fail":
            raise RuntimeError("checkpoint_native_inventory_failed")
        if "stage_components" in reports and not stage_components_passed(
            reports["stage_components"]
        ):
            raise RuntimeError("checkpoint_stage_component_capture_failed")


STAGE_COMPONENTS = frozenset(
    {"talker_state", "talker_kv", "talker_request", "code2wav", "code2wav_request"}
)


def stage_components_passed(components) -> bool:
    """Every Talker/Code2Wav component at the settled boundary passed; anything missing fails."""
    return (
        type(components) is dict
        and set(components) == STAGE_COMPONENTS
        and all(type(v) is dict and v.get("status") == "pass" for v in components.values())
    )


def require_capture_receipt(inventory: dict, reports: dict) -> None:
    """Separate baseline serving from strict capture without waiving a failed capture."""
    if os.environ.get("SEMA_CHECKPOINT_SCENARIO") == "closure_resume":
        capture = inventory["inventory"].get("validation_capture", {})
        if capture.get("components") or capture.get("host_settlement") is not None:
            raise RuntimeError("closure_control_must_not_settle_or_capture")
        reports["component_capture"] = {"status": "not_exercised", "reason": "closure_control_arm"}
        return
    if os.environ.get("SEMA_CHECKPOINT_SCENARIO") == "settlement_resume":
        if inventory["inventory"].get("validation_capture", {}).get("components"):
            raise RuntimeError("settle_only_arm_must_not_capture")
        reports["component_capture"] = {"status": "not_exercised", "reason": "settle_only_ab_arm"}
        return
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
    control_arm = os.environ.get("SEMA_CHECKPOINT_SCENARIO") in UNPAUSED_SCENARIOS
    turn = "unpaused_followup_audio" if control_arm else "post_resume_audio"
    controls = (
        probe.get("native_controls", {}).get(turn, {}).get("status") == "pass"
        and probe.get("native_controls", {}).get("live_continuation", {}).get("status") == "pass"
    )
    release_required = os.environ.get("SEMA_CHECKPOINT_REQUIRE_NATIVE_RELEASE") == "1"
    release_pass = probe.get("native_release_confirmed") is True
    return {
        "status": "pass"
        if serving
        and controls
        and not other_errors
        and (not release_required or (release_pass and not release_errors))
        else "fail",
        "native_release_required": release_required,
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
