"""Local checks for the internal Moshi workload and its release criteria."""

import asyncio
import http
import json
import os
import sys
from pathlib import Path

import pytest
from websockets.asyncio.server import serve
from websockets.datastructures import Headers
from websockets.http11 import Response

from infra.validation import moshi_probe, s3_job, s3_run, s5_moshi

FIXTURE = s3_run.ROOT / s3_run.PILOT_FIXTURE
FIXTURE_SHA256 = "1d86424bb70e761900a246063d9a3475a82ae6a8e823574292911df48b5413f2"


class Identity:
    def encode(self, pcm):
        return pcm

    def decode(self, data):
        return data


def test_fixed_speech_and_actual_moshi_opus_codec():
    pytest.importorskip("sphn")
    pytest.importorskip("numpy")
    pcm = s5_moshi.read_fixture(FIXTURE, FIXTURE_SHA256)
    with pytest.raises(ValueError, match="digest_mismatch"):
        s5_moshi.read_fixture(FIXTURE, "bad")
    assert len(pcm) == 60 * 24000 * 2
    assert moshi_probe.peak(pcm) > 1000
    codec = moshi_probe.SphnCodec()
    decoded = bytearray()
    for offset in range(0, len(pcm), moshi_probe.FRAME * 2):
        frame = codec.encode(pcm[offset : offset + moshi_probe.FRAME * 2])
        if frame:
            decoded.extend(codec.decode(frame))
    assert len(decoded) >= len(pcm) - 2 * moshi_probe.FRAME * 2
    assert moshi_probe.peak(decoded) > 1000


async def trial(mode):
    connections = 0

    def request(_ws, _request):
        nonlocal connections
        connections += 1
        if connections > 1:
            return Response(503, "Service Unavailable", Headers(), b"capacity")
        return None

    def response(_ws, _request, response):
        if response.status_code == 101:
            response.headers[s5_moshi.SESSION_HEADER] = "s5-test-id"

    async def echo(ws):
        await ws.send(b"\x00")
        seen = 0
        async for payload in ws:
            seen += 1
            if mode == "silent" or (mode == "last_frame" and seen < 4):
                await ws.send(bytes([moshi_probe.AUDIO]) + bytes(len(payload) - 1))
            else:
                await ws.send(payload)
            if mode == "disconnect":
                await ws.close()
                return

    async with serve(
        echo, "127.0.0.1", 0, process_request=request, process_response=response
    ) as server:
        port = server.sockets[0].getsockname()[1]
        return await s5_moshi.session(
            f"ws://127.0.0.1:{port}", {}, Identity(), moshi_probe.tone(0.32), saturation=True
        )


def test_saturation_preserves_audio_and_reports_capacity():
    result = asyncio.run(trial("echo"))
    assert result["status"] == "pass"
    assert result["session_id"] == "s5-test-id"
    assert result["capacity_refused"] and result["duplex"]
    assert result["frames_sent"] == 4
    assert 0 <= result["first_audio_ms"] < result["longest_receive_gap_ms"]


@pytest.mark.parametrize("mode", ["silent", "disconnect", "last_frame"])
def test_transport_frames_without_sustained_audio_do_not_pass(mode):
    result = asyncio.run(trial(mode))
    assert result["status"] == "fail"
    assert result["session_id"] == "s5-test-id"


def test_fixed_schedule_keeps_saturation_and_requires_exact_usage():
    report = {"app": "moshi", "sessions": []}
    rows = []
    capacity_challenges = []
    generations = []

    def session(*, saturation):
        capacity_challenges.append(saturation)
        session_id = str(len(capacity_challenges))
        rows.append({"session_id": session_id, "app": "moshi", "session_minutes": 1.0})
        status = "fail" if session_id == "1" else "pass"
        return {"status": status, "session_id": session_id, "upgrade_ms": float(session_id)}

    def ready(generation):
        generations.append(generation)
        return True

    def sql(query):
        if query.startswith("SELECT count"):
            return str(len(rows))
        return ",".join(row["session_id"] for row in rows)

    def wait(check, _timeout):
        assert check()

    s5_moshi.run_rehearsal(report, session, ready, wait, sql, lambda: rows)
    assert capacity_challenges == [False] * 20 + [True]
    assert generations == list(range(2, 23))
    assert report["warm_summary"]["successful"] == 19
    assert report["warm_summary"]["upgrade_ms"] == {"samples": 20, "p50": 10, "p95": 19}
    assert report["saturation"]
    assert not s5_moshi.usage_matches(report["sessions"], [*rows, rows[0]], "moshi")
    assert not s5_moshi.usage_matches(report["sessions"], rows[:-1], "moshi")


def test_plan_refuses_modified_workload(monkeypatch):
    proposal = {
        "kind": "s5-moshi",
        "workload": {"input_seconds": 60},
    }
    monkeypatch.setattr(s3_run, "plan", lambda _binary, pilot: proposal)
    with pytest.raises(ValueError, match="stale_or_changed"):
        s3_run.validate({**proposal, "workload": {"input_seconds": 20}}, Path("unused"))


def test_job_through_durable_gateway(monkeypatch, tmp_path):
    binary = os.environ.get("SEMA_TEST_S5_BINARY")
    pg_bin = os.environ.get("SEMA_TEST_S5_PG_BIN")
    if not binary or not pg_bin:
        pytest.skip("set SEMA_TEST_S5_BINARY and SEMA_TEST_S5_PG_BIN for the local process test")
    pytest.importorskip("sphn")
    port = s3_job.free_port()
    spec = json.loads((s3_run.ROOT / "apps/examples/echo.json").read_text())
    spec["scaling"]["max_replicas"] = 1
    spec.update(
        command=[sys.executable, "-m", "infra.validation.tests.test_s5_moshi", str(port)],
        port=port,
        env=[],
    )
    spec_path = tmp_path / "echo.json"
    spec_path.write_text(json.dumps(spec))
    original = s5_moshi.session

    async def shorter(url, headers, codec, pcm, *, saturation):
        return await original(
            url, headers, codec, pcm[: 4 * moshi_probe.RATE * 2], saturation=saturation
        )

    monkeypatch.setattr(s5_moshi, "session", shorter)
    monkeypatch.setattr(s5_moshi, "SEQUENTIAL_ATTEMPTS", 1)
    monkeypatch.setattr(s5_moshi, "MIN_SUCCESSFUL", 1)
    monkeypatch.setattr(s5_moshi, "STARTUP_SECONDS", 10)
    monkeypatch.setattr(s5_moshi, "RECYCLE_SECONDS", 10)
    report = s3_job.run(
        Path(binary),
        spec_path,
        [s3_run.ROOT / migration for migration in s3_run.PILOT_MIGRATIONS],
        cpu=True,
        container_id="cpu-local",
        run_id="s5-cpu",
        workdir=s3_run.ROOT,
        pg_bin=Path(pg_bin),
        pilot_fixture=FIXTURE,
        pilot_fixture_sha256=FIXTURE_SHA256,
    )
    assert report["status"] == "pass", report
    assert report["session_generations"] == "1,2"
    assert report["saturation"] and report["retired"] and report["inner_cleanup_confirmed"]


async def local_model(port):
    """CPU test server that echoes real Opus pages after the Moshi handshake."""

    def health(conn, request):
        if request.path == "/health":
            return conn.respond(http.HTTPStatus.OK, "ready\n")
        return None

    async def echo(ws):
        await ws.send(b"\x00")
        async for payload in ws:
            await ws.send(payload)

    async with serve(echo, "127.0.0.1", port, process_request=health):
        await asyncio.Future()


if __name__ == "__main__":
    asyncio.run(local_model(int(sys.argv[1])))
