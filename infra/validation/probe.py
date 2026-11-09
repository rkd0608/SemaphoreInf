"""Bounded real-engine smoke probe; records metadata, never raw user media."""

import argparse
import asyncio
import base64
import json
import subprocess
import time
from collections import Counter
from dataclasses import dataclass
from pathlib import Path
from uuid import UUID, uuid4

from semaphore.session.v0.events_pb2 import PlaybackAck
from semaphore.session.v0.session_pb2 import Envelope
from semaphore_adapters.sidecar import Sidecar
from semaphore_runner.lease import Lease
from semaphore_runner.sidecar import SidecarRunner

from infra.validation.qualification import SoakEvidence, history_proof, observation_profile


@dataclass
class ProbeAuthority:
    """Explicit local ownership mock; this probe does not certify the production directory."""

    epoch: int = 1

    def refresh(self, session_id: str, runner_id: str) -> Lease:
        """Return a bounded monotonic proof for the test's active owner."""
        return Lease(session_id, runner_id, self.epoch, time.monotonic_ns() + 10_000_000_000)


def gpu_sample() -> list[dict]:
    """Read the CUDA-assigned GPU by UUID; monitoring may otherwise enumerate host-wide devices."""
    import torch

    count = torch.cuda.device_count()
    if count != 1:
        raise RuntimeError("gpu_requires_one_cuda_visible_device:" + str(count))
    props = torch.cuda.get_device_properties(0)
    raw_uuid = props.uuid
    identity = (
        UUID(bytes=bytes(raw_uuid.bytes))
        if hasattr(raw_uuid, "bytes")
        else UUID(str(raw_uuid).removeprefix("GPU-"))
    )
    target = "GPU-" + str(identity)
    result = subprocess.run(
        [
            "nvidia-smi",
            "--id=" + target,
            "--query-gpu=name,uuid,memory.total,memory.used,utilization.gpu",
            "--format=csv,noheader,nounits",
        ],
        capture_output=True,
        text=True,
        check=True,
    )
    samples = []
    for line in result.stdout.splitlines():
        name, uuid, total, used, utilization = [x.strip() for x in line.split(",")]
        samples.append(
            {
                "name": name,
                "uuid": uuid,
                "memory_total_mib": int(total),
                "memory_used_mib": int(used),
                "gpu_utilization_pct": int(utilization),
            }
        )
    if len(samples) != 1 or samples[0]["uuid"].lower() != target.lower():
        raise RuntimeError("gpu_cuda_monitor_uuid_mismatch:" + json.dumps(samples))
    samples[0].update(
        cuda_name=props.name,
        cuda_total_memory_mib=props.total_memory // (1024 * 1024),
        cuda_uuid_verified=True,
    )
    return samples


def host_memory_sample() -> dict | None:
    """Read available Linux cgroup RAM counters; absence remains unknown, never zero."""
    for used_path, limit_path in [
        ("/sys/fs/cgroup/memory.current", "/sys/fs/cgroup/memory.max"),
        (
            "/sys/fs/cgroup/memory/memory.usage_in_bytes",
            "/sys/fs/cgroup/memory/memory.limit_in_bytes",
        ),
    ]:
        try:
            used = int(Path(used_path).read_text().strip())
            raw_limit = Path(limit_path).read_text().strip()
            limit = None if raw_limit == "max" else int(raw_limit)
        except (OSError, ValueError):
            continue
        return {"used_bytes": used, "limit_bytes": limit}
    return None


def truncation_confirmed(ack: dict, heard_ms: dict, generated_ms: dict) -> bool:
    """Accept only the known response and exact simulated-player playback frontier."""
    response = ack.get("response_id") or ack.get("item_id", "").removeprefix("item_")
    if ack.get("truncate") is not True or response not in generated_ms:
        return False
    expected = heard_ms.get(response, 0)
    return ack.get("played_ms") == expected and ack.get("committed_ms") == expected


def inspected_history(event: dict, item_id: str) -> dict | None:
    """Inspect a terminal target item; cancellation is terminal, not natural completion."""
    item = event.get("item", {})
    if (
        event.get("type") != "conversation.item.retrieved"
        or item.get("id") != item_id
        or item.get("status") not in {"completed", "cancelled"}
        or item.get("role") != "assistant"
    ):
        return None
    return {
        "item_id": item_id,
        "status": item["status"],
        "transcript_characters": sum(
            len(part.get("transcript", part.get("text", ""))) for part in item.get("content", [])
        ),
        "exact_heard_prefix_verified": False,
    }


def session_config(pins: dict, ref_audio: bytes) -> dict:
    """Use the pinned native-duplex workload with explicit player acknowledgments."""
    return {
        "model": pins["model"],
        "modalities": ["audio", "text"],
        "input_audio_format": "pcm16",
        "output_audio_format": "pcm16",
        "ref_audio": "data:audio/wav;base64," + base64.b64encode(ref_audio).decode(),
        "turn_detection": None,
        "playback_commit_policy": "ack_only",
        "idle_timeout_s": 120,
        "extra_body": {
            "auto_response": True,
            "force_listen_count": 0,
            "duplex_initial_user_text": "Hello. Please say a short friendly greeting.",
        },
    }


async def session_probe(
    url: str,
    pins: dict,
    ref_audio: bytes,
    seconds: int,
    *,
    inspect_history: bool = False,
    require_history_proof: bool = False,
    before_close=None,
) -> dict:
    """Generate real audio, acknowledge an emitted chunk, then reconnect without restarting."""
    session_id = "gpu-probe-" + uuid4().hex
    authority = ProbeAuthority()
    wire = Sidecar(url, engine_revision=pins["engine_commit"], timeout=30)
    runner = SidecarRunner(session_id, "probe-runner", 1, authority, wire, clock=time.monotonic_ns)
    start = time.monotonic()
    result = {
        "event_counts": Counter(),
        "audio_chunks": 0,
        "audio_bytes": 0,
        "resumed": False,
        "truncate_confirmed": False,
        "playback_confirmations": [],
        "history_reply_metadata": [],
        "errors": [],
        "memory_samples": [],
    }
    await runner.open(session_config(pins, ref_audio))
    result["capabilities"] = wire.session_info.get("capabilities", {})
    result["engine_session_id"] = runner.engine_session_id
    pcm = base64.b64encode(bytes(32000)).decode()
    seq = 0
    first_seq = None
    transcripts, marks = {}, {}
    late_ack_sent = False
    history_reads = 0
    target_item = ""
    terminal_responses = set()
    last_retrieve = 0
    history_deadline = None
    deadline = time.monotonic() + seconds
    last_send = 0
    last_sample = 0
    try:
        while time.monotonic() < deadline:
            now = time.monotonic()
            if history_deadline is not None and now >= history_deadline:
                result["errors"].append("final_history_inspection_timeout")
                break
            if (
                inspect_history
                and target_item
                and result["truncate_confirmed"]
                and target_item.removeprefix("item_") in terminal_responses
                and now - last_retrieve >= 1
            ):
                await wire.send({"type": "conversation.item.retrieve", "item_id": target_item})
                last_retrieve = now
            if not result["resumed"] and now - last_send >= 1:
                seq += 1
                await runner.handle(
                    Envelope(
                        session_id=session_id,
                        lease_epoch=authority.epoch,
                        kind="input_audio_buffer.append",
                        seq=seq,
                        session_clock_ns=time.monotonic_ns(),
                        payload_json=json.dumps(
                            {
                                "audio": pcm,
                                "format": "pcm16",
                                "sample_rate_hz": 16000,
                                "duration_ms": 1000,
                                "is_speech": False,
                            }
                        ).encode(),
                    )
                )
                last_send = now
            if now - last_sample >= 5:
                result["memory_samples"].append(
                    {"elapsed_s": round(now - start, 3), "gpus": gpu_sample()}
                )
                last_sample = now
            try:
                async with asyncio.timeout(0.25):
                    output = await runner.next_output()
            except TimeoutError:
                continue
            kind = output.kind
            await runner.acknowledge_event(output)
            result["event_counts"][kind] += 1
            payload = json.loads(output.payload_json)
            if kind == "response.output_audio_transcript.delta":
                response = payload.get("response_id")
                transcripts[response] = transcripts.get(response, "") + payload.get("delta", "")
            if kind == "response.output_audio.delta":
                marks.setdefault(payload.get("response_id"), []).extend(
                    payload.get("metadata", {}).get("audio_text_marks", [])
                )
            if kind == "playback.acknowledged":
                ack_event = payload.get("event", payload)
                result["playback_confirmations"].append(ack_event)
                if result["resumed"] and truncation_confirmed(
                    ack_event, runner.heard_ms, runner.generated_ms
                ):
                    result["truncate_confirmed"] = True
                    target_item = ack_event.get("item_id") or "item_" + ack_event["response_id"]
                    if history_deadline is None:
                        history_deadline = min(deadline, time.monotonic() + 30)
                        response_id = target_item.removeprefix("item_")
                        if inspect_history and response_id not in terminal_responses:
                            await wire.send({"type": "response.cancel", "response_id": response_id})
            if kind == "response.done":
                terminal_responses.add(
                    payload.get("response_id") or payload.get("response", {}).get("id")
                )
            if kind == "conversation.item.retrieved" and target_item:
                item = payload.get("item", {})
                result["history_reply_metadata"].append(
                    {
                        "item_id": item.get("id"),
                        "status": item.get("status"),
                        "role": item.get("role"),
                        "after_response_terminal": target_item.removeprefix("item_")
                        in terminal_responses,
                    }
                )
                history = inspected_history(payload, target_item)
                if history is not None and target_item.removeprefix("item_") in terminal_responses:
                    result["history_inspection"] = history
                    if require_history_proof:
                        response = target_item.removeprefix("item_")
                        proof = history_proof(
                            item,
                            item_id=target_item,
                            text=transcripts.get(response, ""),
                            marks=marks.get(response, []),
                            heard_ms=runner.heard_ms.get(response, 0),
                        )
                        result["stored_history_proof"] = proof
                        if not proof["pass"]:
                            result["errors"].append(proof["reason"])
                            break
                        history_reads += 1
                        if not late_ack_sent:
                            await wire.acknowledge_playback(
                                response_id=response, played_ms=int(runner.generated_ms[response])
                            )
                            late_ack_sent = True
                        elif history_reads >= 2:
                            result["late_ack_cannot_expand_history"] = True
            if kind == "error":
                result["errors"].append(payload.get("error", payload.get("code", "engine error")))
                break
            if kind == "response.output_audio.delta":
                seq += 1
                output.seq, output.session_clock_ns = seq, time.monotonic_ns()
                runner.record_output(output)
                result["audio_chunks"] += 1
                data = payload.get("delta", "")
                result["audio_bytes"] += len(base64.b64decode(data))
                if first_seq is None:
                    first_seq = seq
                    result["first_audio_s"] = round(time.monotonic() - start, 3)
                    # Test playback confirmation explicitly; this is a simulated player clock,
                    # not a claim that a human heard the synthetic test waveform.
                    await runner.handle(
                        Envelope(
                            session_id=session_id,
                            lease_epoch=authority.epoch,
                            kind="playback.ack",
                            playback_ack=PlaybackAck(
                                chunk_start_seq=seq,
                                chunk_end_seq=seq,
                                played_through_clock_ns=output.session_clock_ns,
                            ),
                        )
                    )
                elif not result["resumed"] and result["audio_chunks"] >= 3:
                    authority.epoch += 1
                    reconnect_start = time.monotonic()
                    await runner.rebind(authority.epoch)
                    result["resume_ms"] = round((time.monotonic() - reconnect_start) * 1000, 3)
                    result["resumed"] = True
            if result["resumed"] and result["truncate_confirmed"]:
                if (not inspect_history or result.get("history_inspection")) and (
                    not require_history_proof or result.get("late_ack_cannot_expand_history")
                ):
                    break
        if before_close is not None:
            # Engineering checkpoint hook, still on the same real native session.
            # Existing qualification callers retain their mandatory release check.
            await before_close(runner, wire, result)
    except Exception as exc:
        result["errors"].append({"type": type(exc).__name__, "detail": str(exc)})
    finally:
        try:
            await wire.terminate(session_id=runner.engine_session_id)
            result["native_release_confirmed"] = True
        except Exception as exc:
            result["native_release_confirmed"] = False
            result["errors"].append("native_close_unconfirmed:" + type(exc).__name__)
        await wire.close()
    result["duration_s"] = round(time.monotonic() - start, 3)
    result["pass"] = (
        result["audio_bytes"] > 0
        and result["resumed"]
        and result["truncate_confirmed"]
        and (not inspect_history or bool(result.get("history_inspection")))
        and (not require_history_proof or result.get("late_ack_cannot_expand_history", False))
        and not result["errors"]
        and result["native_release_confirmed"]
    )
    return result


def emit_progress(evidence, elapsed: float, progress) -> None:
    """Hand the partial evidence report to an optional durable progress sink."""
    if progress is not None:
        progress(evidence.report(elapsed))


async def continuous_soak(
    url: str,
    pins: dict,
    ref_audio: bytes,
    stimulus: bytes,
    seconds: int,
    *,
    clock=time.monotonic,
    progress=None,
    config: dict | None = None,
) -> dict:
    """Keep ONE native engine session active throughout a paced speech/silence workload.

    ``progress`` (optional) receives the partial evidence report every 60 s, so a
    caller can keep telemetry durable if the stream to the launcher breaks. ``config``
    (optional) is a model package's session template; by default the MiniCPM-o workload.
    """
    authority = ProbeAuthority()
    wire = Sidecar(url, engine_revision=pins["engine_commit"], timeout=10)
    session_id = "continuous-" + uuid4().hex
    runner = SidecarRunner(session_id, "soak-runner", 1, authority, wire, clock=time.monotonic_ns)
    if not stimulus or len(stimulus) % 32000:
        raise ValueError("stimulus must contain whole seconds of 16kHz mono PCM16")
    evidence = None
    report = {"pass": False, "native_release_confirmed": False}
    try:
        if config is None:
            config = session_config(pins, ref_audio)
            config["extra_body"].pop("duplex_initial_user_text", None)
            config["temperature"] = 0.0
            config["overlap_policy"] = "listen_only"
        else:
            # A model package's session template, used exactly as declared (plan 10).
            config = json.loads(json.dumps(config))
        await runner.open(config)
        started = clock()
        evidence = SoakEvidence(runner.engine_session_id, seconds)
        seq, sent, last_sample, last_report = 0, 0, -5, -60
        stimulus_chunks = [stimulus[i : i + 32000] for i in range(0, len(stimulus), 32000)]
        async with asyncio.timeout(seconds + 30):
            while clock() - started < seconds:
                elapsed = clock() - started
                if elapsed >= sent:
                    # Do not burst old audio after a stall; the cadence check fails closed.
                    chunk_index = sent % 30
                    speech = chunk_index < len(stimulus_chunks)
                    pcm = stimulus_chunks[chunk_index] if speech else bytes(32000)
                    seq += 1
                    await runner.handle(
                        Envelope(
                            session_id=session_id,
                            lease_epoch=authority.epoch,
                            kind="input_audio_buffer.append",
                            seq=seq,
                            session_clock_ns=time.monotonic_ns(),
                            payload_json=json.dumps(
                                {
                                    "audio": base64.b64encode(pcm).decode(),
                                    "format": "pcm16",
                                    "sample_rate_hz": 16000,
                                    "duration_ms": 1000,
                                    "is_speech": speech,
                                }
                            ).encode(),
                        )
                    )
                    evidence.input(clock() - started, runner.engine_session_id)
                    sent += 1
                    if speech and chunk_index == len(stimulus_chunks) - 1:
                        seq += 1
                        await runner.handle(
                            Envelope(
                                session_id=session_id,
                                lease_epoch=authority.epoch,
                                kind="input_audio_buffer.commit",
                                seq=seq,
                                session_clock_ns=time.monotonic_ns(),
                                payload_json=json.dumps({"final": True}).encode(),
                            )
                        )
                if elapsed - last_sample >= 5:
                    sample = gpu_sample()
                    if len(sample) != 1:
                        raise RuntimeError("expected exactly one GPU")
                    evidence.sample(elapsed, sample[0]["memory_used_mib"], host_memory_sample())
                    last_sample = elapsed
                if elapsed - last_report >= 60:
                    print(
                        json.dumps(
                            {
                                "phase": "single_session_soak",
                                "elapsed_s": round(elapsed),
                                "audio_chunks": evidence.audio_chunks,
                            }
                        ),
                        flush=True,
                    )
                    emit_progress(evidence, elapsed, progress)
                    last_report = elapsed
                if not evidence.check(elapsed):
                    break
                try:
                    async with asyncio.timeout(0.2):
                        output = await runner.next_output()
                except TimeoutError:
                    continue
                await runner.acknowledge_event(output)
                payload = json.loads(output.payload_json)
                if output.kind in {
                    "error",
                    "session.closed",
                    "session.expired",
                    "session.replaced",
                }:
                    evidence.errors.append("engine_" + output.kind)
                    break
                engine_id = payload.get("metadata", {}).get("session_id")
                if engine_id and engine_id != runner.engine_session_id:
                    evidence.errors.append("engine_session_changed")
                    break
                if output.kind == "response.output_audio.delta":
                    seq += 1
                    output.seq, output.session_clock_ns = seq, time.monotonic_ns()
                    runner.record_output(output)
                    evidence.output(clock() - started)
                    await runner.handle(
                        Envelope(
                            session_id=session_id,
                            lease_epoch=authority.epoch,
                            kind="playback.ack",
                            playback_ack=PlaybackAck(
                                chunk_start_seq=seq,
                                chunk_end_seq=seq,
                                played_through_clock_ns=output.session_clock_ns,
                            ),
                        )
                    )
        report = evidence.report(clock() - started)
    except Exception as exc:
        if evidence is None:
            report = {"pass": False, "error": type(exc).__name__ + ": " + str(exc)}
        else:
            evidence.errors.append(type(exc).__name__ + ": " + str(exc))
            report = evidence.report(clock() - started)
    finally:
        try:
            await wire.terminate(session_id=runner.engine_session_id)
            report["native_release_confirmed"] = True
        except Exception as exc:
            report["native_release_confirmed"] = False
            report["native_close_error"] = type(exc).__name__
            report["pass"] = False
        finally:
            await wire.close()
    return report


async def endurance_probe(url: str, pins: dict, ref_audio: bytes, seconds: int) -> dict:
    """Exercise fresh sessions repeatedly, then two together; fail fast on any failed cycle.

    This is session lifecycle endurance, not a single-session context/window soak or
    a useful-session-minutes economics benchmark. Every cycle requires real output.
    """
    started = time.monotonic()
    deadline = started + seconds
    result = {"cycles": [], "concurrent_sessions": [], "pass": False}
    try:
        async with asyncio.timeout(seconds + 180):
            while time.monotonic() < deadline:
                # Complete each bounded cycle; the last one may end after the target.
                cycle = await session_probe(url, pins, ref_audio, 90, inspect_history=True)
                result["cycles"].append(cycle)
                print(
                    json.dumps({"cycle": len(result["cycles"]), "pass": cycle["pass"]}), flush=True
                )
                if not cycle["pass"]:
                    return result
            result["concurrent_sessions"] = await asyncio.gather(
                *(session_probe(url, pins, ref_audio, 90, inspect_history=True) for _ in range(2))
            )
            result["pass"] = bool(result["cycles"]) and all(
                cycle["pass"] for cycle in result["concurrent_sessions"]
            )
    except TimeoutError:
        result["error"] = "endurance_deadline_exceeded"
    finally:
        result["elapsed_s"] = round(time.monotonic() - started, 3)
        result["requested_s"] = seconds
        result["single_session_soak_verified"] = False
        result["economics_qualified"] = False
    return result


def main() -> None:
    """Write a bounded smoke result; this command never labels a smoke test a soak pass."""
    parser = argparse.ArgumentParser()
    parser.add_argument("--pins", type=Path, required=True)
    parser.add_argument("--model-path", type=Path, required=True)
    parser.add_argument("--url", default="ws://127.0.0.1:8099/v1/realtime")
    parser.add_argument("--seconds", type=int, default=90)
    parser.add_argument("--output", type=Path, required=True)
    parser.add_argument("--endurance-seconds", type=int, default=0)
    parser.add_argument("--qualification-seconds", type=int, choices=[0, 3600], default=0)
    parser.add_argument("--stimulus", type=Path)
    args = parser.parse_args()
    report = {
        "pins": json.loads(args.pins.read_text()),
        "qualification_complete": False,
        "probe": "real_engine_smoke",
        "hardware": gpu_sample(),
    }
    try:
        ref_audio = (args.model_path / "assets/HT_ref_audio.wav").read_bytes()
        if args.qualification_seconds:
            if args.stimulus is None:
                raise ValueError("qualification requires CPU-prepared public stimulus")
            report["probe"] = "continuous_session_qualification_attempt"
            report["history_gate"] = asyncio.run(
                session_probe(
                    args.url,
                    report["pins"],
                    ref_audio,
                    args.seconds,
                    inspect_history=True,
                    require_history_proof=True,
                )
            )
            if report["history_gate"]["pass"]:
                report["soak"] = asyncio.run(
                    continuous_soak(
                        args.url,
                        report["pins"],
                        ref_audio,
                        args.stimulus.read_bytes(),
                        args.qualification_seconds,
                    )
                )
            report["status"] = "pass" if report.get("soak", {}).get("pass") else "fail"
            report["measurement_profile"] = observation_profile(report)
            report["qualification_status"] = "blocked_by_engine_state_contract"
            report["capability_gates"] = {
                "checkpoint_restore": {
                    "status": "unsupported",
                    "reason": "sidecar_no_state_export_import",
                },
                "lossless_pause": {
                    "status": "unsupported",
                    "reason": "sidecar_no_reversible_pause",
                },
                "packable": False,
            }
        elif args.endurance_seconds:
            report["probe"] = "session_lifecycle_endurance"
            report["endurance"] = asyncio.run(
                endurance_probe(args.url, report["pins"], ref_audio, args.endurance_seconds)
            )
            report["status"] = "pass" if report["endurance"]["pass"] else "fail"
        else:
            report["session"] = asyncio.run(
                session_probe(
                    args.url, report["pins"], ref_audio, args.seconds, inspect_history=True
                )
            )
            report["status"] = "pass" if report["session"]["pass"] else "fail"
    except Exception as exc:
        report.update(status="fail", error=str(exc), error_type=type(exc).__name__)
    args.output.write_text(json.dumps(report, indent=2))
    print(json.dumps({"status": report["status"], "output": str(args.output)}), flush=True)
    raise SystemExit(0 if report["status"] == "pass" else 1)


if __name__ == "__main__":
    main()
