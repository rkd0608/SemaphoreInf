"""Fixed synthetic speech workload for the internal Moshi rehearsal."""

import asyncio
import gzip
import hashlib
import time

from infra.validation.moshi_probe import AUDIO, FRAME, HANDSHAKE, RATE, peak

SECONDS = 60
SEQUENTIAL_ATTEMPTS = 20
MIN_SUCCESSFUL = 19
QUEUE_SECONDS = 2
REFUSAL_SECONDS = 3
CONNECT_SECONDS = 10
STARTUP_SECONDS = 1800
RECYCLE_SECONDS = 150
SANDBOX_SECONDS = 7200
SESSION_HEADER = "X-Semaphore-Session-ID"


def read_fixture(path, expected_digest):
    """Verify the pinned gzip and exact mono PCM16 payload before serving."""
    if hashlib.sha256(path.read_bytes()).hexdigest() != expected_digest:
        raise ValueError("s5_speech_digest_mismatch")
    size = SECONDS * RATE * 2
    with gzip.open(path, "rb") as stream:
        pcm = stream.read(size + 1)
    if len(pcm) != size or not peak(pcm):
        raise ValueError("s5_speech_invalid")
    return pcm


async def session(url, headers, codec, pcm, *, saturation=False):
    """Stream exact paced input, collect timings, and optionally challenge the only slot."""
    from websockets.asyncio.client import connect
    from websockets.exceptions import InvalidStatus, WebSocketException

    opts = {
        "additional_headers": headers,
        "open_timeout": CONNECT_SECONDS,
        "close_timeout": 2,
    }
    result = {"status": "fail", "session_id": None}
    requested = time.monotonic()
    try:
        async with connect(url, **opts) as ws:
            upgraded = time.monotonic()
            result["upgrade_ms"] = (upgraded - requested) * 1000
            result["session_id"] = ws.response.headers.get(SESSION_HEADER)
            if not result["session_id"]:
                raise ValueError("session_id_missing")
            message = await asyncio.wait_for(ws.recv(), CONNECT_SECONDS)
            if not isinstance(message, bytes) or message[:1] != bytes([HANDSHAKE]):
                raise ValueError("moshi_handshake_missing")

            input_started = asyncio.Event()
            last_audio = upgraded
            max_gap = 0.0
            sent = 0
            last_sent = None
            live_audio = None

            async def send():
                nonlocal sent, last_sent
                start = time.monotonic()
                for offset in range(0, len(pcm), FRAME * 2):
                    frame = pcm[offset : offset + FRAME * 2]
                    data = codec.encode(frame)
                    if data:
                        await ws.send(bytes([AUDIO]) + data)
                        sent += 1
                        last_sent = time.monotonic()
                        input_started.set()
                    target = start + (offset + len(frame)) / (2 * RATE)
                    await asyncio.sleep(max(0, target - time.monotonic()))

            async def receive():
                nonlocal last_audio, max_gap, live_audio
                while True:
                    frame = await ws.recv()
                    if not isinstance(frame, bytes) or frame[:1] != bytes([AUDIO]):
                        continue
                    decoded = codec.decode(frame[1:])
                    if not decoded:
                        continue
                    now = time.monotonic()
                    max_gap = max(max_gap, now - last_audio)
                    last_audio = now
                    if peak(decoded):
                        result.setdefault("first_audio_ms", (now - upgraded) * 1000)
                        if input_started.is_set() and live_audio is None:
                            live_audio = now

            async def challenge():
                await input_started.wait()
                start = time.monotonic()
                try:
                    async with connect(url, **{**opts, "open_timeout": REFUSAL_SECONDS}):
                        result["capacity_refused"] = False
                except InvalidStatus as exc:
                    response = exc.response
                    result["refusal_ms"] = (time.monotonic() - start) * 1000
                    result["capacity_refused"] = (
                        response.status_code == 503
                        and SESSION_HEADER not in response.headers
                        and result["refusal_ms"] <= REFUSAL_SECONDS * 1000
                    )

            sender = asyncio.create_task(send())
            receiver = asyncio.create_task(receive())
            overflow = asyncio.create_task(challenge()) if saturation else None
            tasks = [sender, receiver] + ([overflow] if overflow else [])
            try:
                done, _ = await asyncio.wait(
                    (sender, receiver),
                    timeout=len(pcm) / (RATE * 2) + 5,
                    return_when=asyncio.FIRST_COMPLETED,
                )
                if receiver in done:
                    receiver.result()  # A disconnect must not count as a completed session.
                if sender not in done:
                    raise TimeoutError("input_deadline")
                sender.result()
                if overflow:
                    await asyncio.wait_for(overflow, REFUSAL_SECONDS)
                audible_during_input = (
                    live_audio is not None and last_sent is not None and live_audio < last_sent
                )
                result.update(
                    frames_sent=sent,
                    duplex=audible_during_input,
                    longest_receive_gap_ms=max(max_gap, time.monotonic() - last_audio) * 1000,
                )
            finally:
                for task in tasks:
                    task.cancel()
                await asyncio.gather(*tasks, return_exceptions=True)
        if audible_during_input and sent and (not saturation or result.get("capacity_refused")):
            result["status"] = "pass"
    except (asyncio.TimeoutError, OSError, WebSocketException, ValueError) as exc:  # noqa: UP041 (Python 3.10)
        result["failure_type"] = type(exc).__name__
    return result


def usage_matches(sessions, usage, app):
    """Compare exact session identities, rejecting missing, duplicate, or foreign rows."""
    ids = [s["session_id"] for s in sessions]
    return (
        all(ids)
        and len(set(ids)) == len(ids)
        and sorted(ids) == sorted(row["session_id"] for row in usage)
        and all(row["app"] == app and row["session_minutes"] > 0 for row in usage)
    )


def summarize(sessions):
    """Report latency percentiles with the observed sample counts."""
    report = {"successful": sum(s["status"] == "pass" for s in sessions)}
    for key in ("upgrade_ms", "first_audio_ms", "longest_receive_gap_ms"):
        values = sorted(s[key] for s in sessions if key in s)
        n = len(values)
        report[key] = {
            "samples": n,
            "p50": values[(n + 1) // 2 - 1] if n else None,
            "p95": values[(n * 95 + 99) // 100 - 1] if n else None,
        }
    return report


def run_rehearsal(report, run_session, ready, wait, sql, usage):
    """Run the fixed traffic schedule with one settled generation per session."""
    sessions = report["sessions"]
    for index in range(SEQUENTIAL_ATTEMPTS + 1):
        generation = index + 1
        saturation = index == SEQUENTIAL_ATTEMPTS
        report["stage"] = "saturation" if saturation else f"session_{generation}"
        observation = run_session(saturation=saturation)
        sessions.append(observation)
        if not observation.get("session_id"):
            raise ValueError("s5_session_id_missing")
        report["stage"] = f"recycle_{generation}"
        wait(lambda generation=generation: ready(generation + 1), RECYCLE_SECONDS)
        wait(
            lambda generation=generation: sql("SELECT count(*) FROM app_usage") == str(generation),
            QUEUE_SECONDS + 5,
        )
        report["usage"] = usage() or []
        if not usage_matches(sessions, report["usage"], report["app"]):
            raise ValueError("s5_usage_mismatch")
        failures = sum(s["status"] != "pass" for s in sessions)
        if not saturation and failures > SEQUENTIAL_ATTEMPTS - MIN_SUCCESSFUL:
            raise ValueError("s5_success_threshold_unreachable")
    report["warm_summary"] = summarize(sessions[:-1])
    report["saturation"] = sessions[-1]["status"] == "pass"
    report["session_generations"] = sql(
        "SELECT string_agg(generation::text, ',' ORDER BY generation) FROM app_sessions"
    )
    expected = ",".join(str(i) for i in range(1, SEQUENTIAL_ATTEMPTS + 2))
    if report["session_generations"] != expected:
        raise ValueError("s5_session_generation_mismatch")
    if not report["saturation"]:
        raise ValueError("s5_saturation_failed")
