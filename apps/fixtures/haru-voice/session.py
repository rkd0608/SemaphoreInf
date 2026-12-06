"""One platform session is one Haru conversation (Plan 31 M0 voice fixture).

Haru's demo server registers a conversation over HTTP (character card and voice) and then runs
it on `GET /api/chat?session_id=...`. The platform gateway only proxies a WebSocket, so this
wrapper does the registration inside the container: on each WebSocket at /session it creates a
conversation with the pinned card and voice, opens Haru's chat socket, and copies binary frames
both ways unchanged (0x00 handshake, 0x01 Ogg/Opus 24 kHz, 0x02 text, 0x06 ping).

GET /health answers 200 only after the model is loaded and the voice is registered, so the
platform never admits a session to a replica that cannot talk yet.
"""

from __future__ import annotations

import argparse
import asyncio
import logging
from pathlib import Path

import aiohttp
from aiohttp import web

logger = logging.getLogger("haru-session")

# A fixed character, so every run hears the same prompt. Built with Haru's own card template
# when the package is present (in the image); tests pass their own.
PERSONA = {
    "persona": "Haru works at a public garden's visitor desk. She is friendly and brief.",
    "name": "Haru",
    "gender": "female",
    "other_name": "Sam",
    "relationship": "A visitor calling the garden's desk.",
    "situation": "A short phone call to plan a visit.",
}
READY_POLL_S = 2.0
CONNECT_TIMEOUT_S = 30.0


def default_card() -> str:
    from haru.prompt import card_templates, render_card

    return render_card(PERSONA, card_templates()["templates"]["en"])


class SessionWrapper:
    def __init__(self, haru: str, voice: bytes, card: str):
        self.haru = haru.rstrip("/")
        self.voice = voice
        self.card = card
        self.reference_id: str | None = None
        self.http: aiohttp.ClientSession | None = None

    def build_app(self) -> web.Application:
        app = web.Application()
        app.cleanup_ctx.append(self._lifespan)
        app.router.add_get("/health", self.handle_health)
        app.router.add_get("/session", self.handle_session)
        return app

    async def _lifespan(self, _app: web.Application):
        self.http = aiohttp.ClientSession(timeout=aiohttp.ClientTimeout(total=CONNECT_TIMEOUT_S))
        task = asyncio.create_task(self._prepare())
        yield
        task.cancel()
        await self.http.close()

    async def _prepare(self) -> None:
        """Wait for the model, then register the voice once; health stays 503 until then."""
        while True:
            try:
                async with self.http.get(f"{self.haru}/api/ready") as reply:
                    if reply.status == 200 and (await reply.json()).get("ready"):
                        break
            except (aiohttp.ClientError, TimeoutError, ValueError):
                pass
            await asyncio.sleep(READY_POLL_S)
        while self.reference_id is None:
            try:
                async with self.http.post(f"{self.haru}/api/reference_audio", data=self.voice) as reply:
                    body = await reply.json()
                    if reply.status != 200 or not body.get("id"):
                        raise ValueError(f"voice refused: {reply.status} {body}")
                    self.reference_id = body["id"]
                    logger.info("voice registered (%.1f s)", body.get("seconds", 0))
            except (aiohttp.ClientError, TimeoutError, ValueError) as error:
                logger.warning("voice registration failed: %s", error)
                await asyncio.sleep(READY_POLL_S)

    async def handle_health(self, _request: web.Request) -> web.Response:
        if self.reference_id is None:
            return web.json_response({"ready": False}, status=503)
        return web.json_response({"ready": True})

    async def _conversation(self) -> str:
        body = {"system_prompt": self.card, "reference_audio_id": self.reference_id}
        async with self.http.post(f"{self.haru}/api/session", json=body) as reply:
            answer = await reply.json()
            if reply.status != 200 or not answer.get("id"):
                raise ValueError(f"conversation refused: {reply.status} {answer}")
            return answer["id"]

    async def handle_session(self, request: web.Request) -> web.StreamResponse:
        if self.reference_id is None:
            return web.json_response({"error": "not ready"}, status=503)
        try:
            conversation = await self._conversation()
            upstream = await self.http.ws_connect(f"{self.haru}/api/chat?session_id={conversation}", max_msg_size=0)
        except (aiohttp.ClientError, TimeoutError, ValueError) as error:
            logger.warning("session setup failed: %s", error)
            return web.json_response({"error": "conversation setup failed"}, status=503)
        client = web.WebSocketResponse(max_msg_size=0)
        await client.prepare(request)
        try:
            await _pump(client, upstream)
        finally:
            await upstream.close()
            await client.close()
        return client


async def _copy(source, target) -> None:
    async for message in source:
        if message.type == aiohttp.WSMsgType.BINARY:
            await target.send_bytes(message.data)
        elif message.type == aiohttp.WSMsgType.TEXT:
            await target.send_str(message.data)
        elif message.type in (aiohttp.WSMsgType.ERROR, aiohttp.WSMsgType.CLOSE):
            break


async def _pump(client, upstream) -> None:
    """Copy both directions until either side ends; then end the other."""
    tasks = [asyncio.create_task(_copy(client, upstream)), asyncio.create_task(_copy(upstream, client))]
    _, pending = await asyncio.wait(tasks, return_when=asyncio.FIRST_COMPLETED)
    for task in pending:
        task.cancel()
    await asyncio.gather(*pending, return_exceptions=True)


def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--haru", required=True, help="Haru demo server URL")
    parser.add_argument("--voice", type=Path, required=True, help="voice reference clip")
    parser.add_argument("--card", type=Path, help="character card text (default: the pinned persona)")
    parser.add_argument("--port", type=int, default=8080)
    args = parser.parse_args()
    logging.basicConfig(level=logging.INFO, format="%(asctime)s %(name)s: %(message)s")
    card = args.card.read_text() if args.card else default_card()
    wrapper = SessionWrapper(args.haru, args.voice.read_bytes(), card)
    web.run_app(wrapper.build_app(), host="0.0.0.0", port=args.port, print=None, access_log=None)


if __name__ == "__main__":
    main()
