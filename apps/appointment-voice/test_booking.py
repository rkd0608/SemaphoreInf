"""Run with python -m unittest -v test_booking from the app directory."""

import asyncio
import os
import tempfile
import unittest
import uuid
from pathlib import Path
from unittest.mock import patch

from aiohttp import web
from aiohttp.test_utils import TestClient, TestServer
from booking import COOKIE, application


class BookingTest(unittest.IsolatedAsyncioTestCase):
    async def test_hosted_access_booking_cancel_restart_and_voice(self):
        public = "https://booking.example"
        access = "test-only-access-string-is-long"
        host = {"Host": "booking.example", "Origin": public}
        grants = []

        async def grant(request):
            self.assertEqual(request.headers["Authorization"], "Bearer test-key")
            self.assertEqual(await request.json(), {"max_duration_s": 900})
            grants.append(1)
            return web.json_response({"data": {"token": "one-use-grant"}})

        async def voice(request):
            self.assertEqual(request.headers["Authorization"], "Bearer one-use-grant")
            self.assertEqual(request.query["voice_prompt"], "NATF2.pt")
            self.assertNotIn("Wednesday at 10:00 AM", request.query["text_prompt"])
            socket = web.WebSocketResponse()
            await socket.prepare(request)
            await socket.send_bytes(b"\x00")
            frame = await socket.receive()
            await socket.send_bytes(frame.data)
            await socket.close()
            return socket

        fake = web.Application()
        fake.router.add_post("/v1/orgs/o/apps/a/session-grants", grant)
        fake.router.add_get("/v1/apps/a/sessions", voice)
        async with TestServer(fake) as provider:
            with (
                tempfile.TemporaryDirectory() as tmp,
                patch.dict(
                    os.environ,
                    {
                        "SEMA_API_ORIGIN": str(provider.make_url("/")).rstrip("/"),
                        "SEMA_API_KEY": "test-key",
                        "SEMA_ORG": "o",
                        "SEMA_APP": "a",
                    },
                ),
            ):
                folder = Path(tmp)
                database = folder / "booking.sqlite3"
                (folder / "index.html").write_text("Voice UI fixture")
                upstream = str(provider.make_url("/v1/apps/a/sessions")).replace("http:", "ws:")
                # TestServer uses plain loopback; the hosted configuration still requires WSS.
                hosted = application(
                    database,
                    "wss://voice.example/session",
                    folder,
                    origin=public,
                    access_code=access,
                    call_limit=1,
                )
                from booking import UPSTREAM

                hosted[UPSTREAM] = upstream
                async with TestClient(TestServer(hosted)) as desk:
                    self.assertIn(
                        "access code", (await (await desk.get("/", headers=host)).text()).lower()
                    )
                    self.assertEqual((await desk.get("/api/slots", headers=host)).status, 401)
                    login = await desk.post("/api/access", headers=host, json={"code": access})
                    self.assertEqual(login.status, 200)
                    self.assertTrue(login.cookies[COOKIE]["secure"])
                    self.assertTrue(login.cookies[COOKIE]["httponly"])
                    authorized = {**host, "Cookie": f"{COOKIE}={login.cookies[COOKIE].value}"}
                    self.assertIn(
                        "Voice UI fixture",
                        await (await desk.get("/?voice=1", headers=authorized)).text(),
                    )
                    request = {"slot": "wed-1000", "request_id": str(uuid.uuid4())}
                    competing = {**request, "request_id": str(uuid.uuid4())}
                    a, b = await asyncio.gather(
                        desk.post("/api/bookings", headers=authorized, json=request),
                        desk.post("/api/bookings", headers=authorized, json=competing),
                    )
                    self.assertEqual(sorted([a.status, b.status]), [200, 409])
                    winner, winning_request = (a, request) if a.status == 200 else (b, competing)
                    booked = await winner.json()
                    retry = await desk.post(
                        "/api/bookings", headers=authorized, json=winning_request
                    )
                    self.assertEqual(await retry.json(), booked)
                    async with desk.ws_connect("/api/chat", headers=authorized) as connection:
                        self.assertEqual((await connection.receive()).data, b"\x00")
                        await connection.send_bytes(b"\x01audio-test")
                        self.assertEqual((await connection.receive()).data, b"\x01audio-test")
                    cancelled = await desk.post(
                        "/api/cancellations", headers=authorized, json=booked
                    )
                    self.assertEqual(cancelled.status, 200)
                    old = await desk.post("/api/bookings", headers=authorized, json=winning_request)
                    self.assertEqual(old.status, 409)
                self.assertEqual(len(grants), 1)
                async with TestClient(TestServer(application(database))) as reopened:
                    self.assertEqual(len(await (await reopened.get("/api/slots")).json()), 3)
