"""CPU proof of the Moshi duplex probe: framing and the duplex criterion, not the model."""

import asyncio

import pytest
from websockets.asyncio.server import serve

from infra.validation import moshi_probe


class Identity:
    """Codec stand-in: bytes in, same bytes out."""

    def encode(self, pcm):
        return pcm

    def decode(self, data):
        return data


async def run_against(handler):
    async with serve(handler, "127.0.0.1", 0) as server:
        port = server.sockets[0].getsockname()[1]
        return await moshi_probe.duplex_session(
            f"ws://127.0.0.1:{port}/api/chat", {}, Identity(), seconds=1.2
        )


def test_duplex_server_passes():
    async def duplex(ws):
        await ws.send(bytes([moshi_probe.HANDSHAKE]))
        async for message in ws:
            if message[:1] == bytes([moshi_probe.AUDIO]):
                await ws.send(message)  # speaks while listening
                await ws.send(bytes([moshi_probe.TEXT]) + b"ok ")

    result = asyncio.run(run_against(duplex))
    assert result["status"] == "pass" and result["overlap"] and result["peak_pcm16"] > 0
    assert result["text"].startswith("ok") and result["frames_sent"] >= 14


def test_turn_taking_server_fails_the_duplex_check():
    async def half_duplex(ws):
        await ws.send(bytes([moshi_probe.HANDSHAKE]))
        received = []
        try:
            while True:
                received.append(await asyncio.wait_for(ws.recv(), timeout=0.5))
        except TimeoutError:
            for message in received:  # answers only after the user stops talking
                await ws.send(message)
        await asyncio.sleep(2)

    result = asyncio.run(run_against(half_duplex))
    assert result["status"] == "fail" and not result["overlap"]


def test_missing_handshake_is_refused():
    async def rude(ws):
        await ws.send(bytes([moshi_probe.AUDIO]) + b"\x01\x00")
        await asyncio.sleep(1)

    try:
        asyncio.run(run_against(rude))
    except ValueError as error:
        assert "moshi_handshake_missing" in str(error)
    else:
        raise AssertionError("probe accepted a stream without the handshake")


def test_real_sphn_streaming_roundtrip():
    """Use Moshi's actual Opus API, not the injectable identity stand-in."""
    pytest.importorskip("sphn")
    pytest.importorskip("numpy")
    codec = moshi_probe.SphnCodec()
    pcm = moshi_probe.tone(2)
    decoded = bytearray()
    for offset in range(0, len(pcm), moshi_probe.FRAME * 2):
        encoded = codec.encode(pcm[offset : offset + moshi_probe.FRAME * 2])
        if encoded:
            decoded.extend(codec.decode(encoded))
    assert len(decoded) >= moshi_probe.RATE * 2
    assert moshi_probe.peak(bytes(decoded)) > 1000
