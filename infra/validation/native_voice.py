"""Native Realtime voice workload client; never imported by platform code."""

import array
import asyncio
import base64
import hashlib
import json
import math
import struct
import sys
from urllib.parse import urlencode


async def voice_session(url, token, contract, pcm, seconds, *, before_close=None, pace=True):
    """Require fresh nonsilent audio and natural completion for one committed turn."""
    from websockets.asyncio.client import connect

    if not pcm or len(pcm) % 2:
        raise ValueError("mono_pcm16_input_required")
    rate = contract["stimulus"]["wire_sample_rate_hz"]
    if rate != 24000:
        raise ValueError("native_contract_requires_24khz")
    target = url + "?" + urlencode(contract["query"])
    counts = {}
    audio = bytearray()
    response_id = None
    native_session_id = None
    audio_done = False
    gateway_session_id = None
    async with connect(
        target,
        additional_headers={"Authorization": "Bearer " + token},
        max_size=16 << 20,
        open_timeout=10,
        close_timeout=5,
    ) as wire:
        gateway_session_id = wire.response.headers.get("X-Semaphore-Session-ID")
        async with asyncio.timeout(seconds):
            await wire.send(json.dumps(contract["session_update"]))
            while True:
                event = json.loads(await wire.recv())
                kind = event.get("type")
                counts[kind] = counts.get(kind, 0) + 1
                if kind == "error":
                    raise RuntimeError("native_session_error_before_ready")
                if kind == "session.created":
                    native_session_id = event.get("session", {}).get("id")
                if kind == contract["ready_event"]:
                    break
            chunk_size = rate * 2 // 5
            for start in range(0, len(pcm), chunk_size):
                chunk = pcm[start : start + chunk_size]
                await wire.send(
                    json.dumps(
                        {
                            "type": contract["send_events"][0],
                            "audio": base64.b64encode(chunk).decode(),
                        }
                    )
                )
                if pace:
                    await asyncio.sleep(len(chunk) / (2 * rate))
            for kind in contract["send_events"][1:]:
                await wire.send(json.dumps({"type": kind}))
            while True:
                event = json.loads(await wire.recv())
                kind = event.get("type")
                counts[kind] = counts.get(kind, 0) + 1
                if kind == "error":
                    raise RuntimeError("native_session_error_during_response")
                if kind in ("response.output_audio.delta", "response.output_audio.done"):
                    identity = event.get("response_id")
                    if not identity or (response_id is not None and response_id != identity):
                        raise RuntimeError("missing_or_mixed_audio_response_identity")
                    response_id = identity
                if kind == "response.output_audio.delta":
                    audio.extend(base64.b64decode(event.get("delta", ""), validate=True))
                    if len(audio) > 32 * 1024 * 1024:
                        raise RuntimeError("voice_output_bound_exceeded")
                if kind == "response.output_audio.done":
                    audio_done = True
                if kind == "response.done":
                    response = event.get("response", {})
                    if (
                        response.get("id") != response_id
                        or response.get("status") != contract["require_response_status"]
                    ):
                        raise RuntimeError("response_not_naturally_completed")
                    break
            if any(not counts.get(kind) for kind in contract["required_output_events"]):
                raise RuntimeError("required_native_output_event_missing")
            if (
                not gateway_session_id
                or not native_session_id
                or not audio_done
                or not audio
                or len(audio) % 2
            ):
                raise RuntimeError("incomplete_voice_evidence")
            peak = max(abs(value[0]) for value in struct.iter_unpack("<h", audio))
            if peak == 0:
                raise RuntimeError("silent_audio_is_not_a_voice_response")
            result = {
                "status": "pass",
                "gateway_session_id": gateway_session_id,
                "native_session_id": native_session_id,
                "response_id": response_id,
                "audio_bytes": len(audio),
                "audio_sha256": hashlib.sha256(audio).hexdigest(),
                "audio_peak_pcm16": peak,
                "audio_done": True,
                "response_completed": True,
                "events": counts,
            }
        if before_close is not None:
            await before_close()
    return result


def resample_pcm16(samples, source_rate, target_rate):
    """Resample mono PCM with a DC-normalized 32-tap Blackman-windowed sinc."""
    if len(samples) % 2 or source_rate <= 0 or target_rate <= 0:
        raise ValueError("invalid_pcm_or_rate")
    values = array.array("h")
    values.frombytes(samples)
    if sys.byteorder != "little":
        values.byteswap()
    if not values:
        raise ValueError("empty_pcm_input")
    common = math.gcd(source_rate, target_rate)
    up, down = target_rate // common, source_rate // common
    cutoff, radius = min(1.0, target_rate / source_rate), 16
    phases = {}
    output = array.array("h")
    for index in range((len(values) * up + down - 1) // down):
        center, phase = divmod(index * down, up)
        if phase not in phases:
            fraction = phase / up
            taps = []
            for offset in range(-radius + 1, radius + 1):
                distance = offset - fraction
                if abs(distance) >= radius:
                    continue
                sinc = (
                    cutoff
                    if distance == 0
                    else math.sin(math.pi * cutoff * distance) / (math.pi * distance)
                )
                window = (
                    0.42
                    + 0.5 * math.cos(math.pi * distance / radius)
                    + 0.08 * math.cos(2 * math.pi * distance / radius)
                )
                taps.append((offset, sinc * window))
            phases[phase] = taps
        total, weight = 0.0, 0.0
        for offset, coefficient in phases[phase]:
            position = center + offset
            if 0 <= position < len(values):
                total += values[position] * coefficient
                weight += coefficient
        output.append(max(-32768, min(32767, round(total / weight))))
    if sys.byteorder != "little":
        output.byteswap()
    return output.tobytes()
