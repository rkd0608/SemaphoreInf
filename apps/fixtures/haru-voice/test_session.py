"""The Haru session wrapper against a fake Haru demo server (no GPU, no model)."""

import asyncio
import importlib.util
import socket
from pathlib import Path

import aiohttp
from aiohttp import web

HERE = Path(__file__).resolve().parent
spec = importlib.util.spec_from_file_location("haru_session", HERE / "session.py")
session = importlib.util.module_from_spec(spec)
spec.loader.exec_module(session)

HANDSHAKE, AUDIO, TEXT = b"\x00", b"\x01", b"\x02"


class FakeHaru:
    """Haru's demo API: ready after `loads` polls, one voice, conversations, a chat socket."""

    def __init__(self, loads=2):
        self.loads = loads
        self.voices, self.conversations, self.chats = [], [], []

    def app(self):
        app = web.Application()
        app.router.add_get("/api/ready", self.ready)
        app.router.add_post("/api/reference_audio", self.voice)
        app.router.add_post("/api/session", self.conversation)
        app.router.add_get("/api/chat", self.chat)
        return app

    async def ready(self, _request):
        self.loads -= 1
        return web.json_response({"ready": self.loads <= 0})

    async def voice(self, request):
        self.voices.append(await request.read())
        return web.json_response({"id": "voice-1", "seconds": 12.0, "trimmed": False})

    async def conversation(self, request):
        body = await request.json()
        self.conversations.append(body)
        return web.json_response({"id": f"conv-{len(self.conversations)}"})

    async def chat(self, request):
        ws = web.WebSocketResponse()
        await ws.prepare(request)
        self.chats.append(request.query["session_id"])
        await ws.send_bytes(HANDSHAKE)
        await ws.send_bytes(AUDIO + b"frame-0")
        async for message in ws:
            if message.type == aiohttp.WSMsgType.BINARY and message.data[:1] == AUDIO:
                # One model frame per user frame, as Haru answers.
                await ws.send_bytes(AUDIO + b"reply:" + message.data[1:])
                await ws.send_bytes(TEXT + b"hello")
        return ws


def free_port():
    with socket.socket() as s:
        s.bind(("127.0.0.1", 0))
        return s.getsockname()[1]


async def serve(app, port):
    runner = web.AppRunner(app)
    await runner.setup()
    await web.TCPSite(runner, "127.0.0.1", port).start()
    return runner


def test_session_registers_a_conversation_and_relays_frames_unchanged(monkeypatch):
    monkeypatch.setattr(session, "READY_POLL_S", 0.01)

    async def scenario():
        fake = FakeHaru()
        haru_port, wrap_port = free_port(), free_port()
        haru = await serve(fake.app(), haru_port)
        wrapper = session.SessionWrapper(f"http://127.0.0.1:{haru_port}", b"RIFFvoice", "CARD")
        wrap = await serve(wrapper.build_app(), wrap_port)
        base = f"http://127.0.0.1:{wrap_port}"
        try:
            async with aiohttp.ClientSession() as client:
                # Not admittable until the model is loaded and the voice registered.
                async with client.get(f"{base}/session") as early:
                    assert early.status == 503
                for _ in range(200):
                    async with client.get(f"{base}/health") as health:
                        if health.status == 200:
                            break
                    await asyncio.sleep(0.01)
                assert health.status == 200 and fake.voices == [b"RIFFvoice"]

                async with client.ws_connect(f"{base}/session") as ws:
                    assert (await ws.receive_bytes()) == HANDSHAKE
                    assert (await ws.receive_bytes()) == AUDIO + b"frame-0"
                    await ws.send_bytes(AUDIO + b"page-1")
                    assert (await ws.receive_bytes()) == AUDIO + b"reply:page-1"
                    assert (await ws.receive_bytes()) == TEXT + b"hello"
                async with client.ws_connect(f"{base}/session") as ws:
                    assert (await ws.receive_bytes()) == HANDSHAKE
            # Each platform session is its own Haru conversation with the pinned card and voice.
            assert fake.chats == ["conv-1", "conv-2"]
            assert fake.conversations == [{"system_prompt": "CARD", "reference_audio_id": "voice-1"}] * 2
        finally:
            await wrap.cleanup()
            await haru.cleanup()

    asyncio.run(scenario())


def test_session_refuses_when_haru_will_not_open_a_conversation(monkeypatch):
    monkeypatch.setattr(session, "READY_POLL_S", 0.01)

    class Refusing(FakeHaru):
        async def conversation(self, request):
            return web.json_response({"error": "busy"}, status=500)

    async def scenario():
        fake = Refusing(loads=0)
        haru_port, wrap_port = free_port(), free_port()
        haru = await serve(fake.app(), haru_port)
        wrapper = session.SessionWrapper(f"http://127.0.0.1:{haru_port}", b"v", "CARD")
        wrap = await serve(wrapper.build_app(), wrap_port)
        try:
            async with aiohttp.ClientSession() as client:
                for _ in range(200):
                    if wrapper.reference_id:
                        break
                    await asyncio.sleep(0.01)
                async with client.get(f"http://127.0.0.1:{wrap_port}/session") as reply:
                    assert reply.status == 503
            assert fake.chats == []
        finally:
            await wrap.cleanup()
            await haru.cleanup()

    asyncio.run(scenario())
