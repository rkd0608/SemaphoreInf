"""Local booking desk and an opaque PersonaPlex WebSocket bridge."""

import asyncio
import hashlib
import hmac
import json
import os
import sqlite3
import time
import uuid
from contextlib import closing
from pathlib import Path
from urllib.parse import quote, urlsplit

from aiohttp import ClientError, ClientSession, WSMsgType, web

ROOT = Path(__file__).resolve().parent
SLOTS = {
    "wed-1000": "Wednesday at 10:00 AM",
    "wed-1430": "Wednesday at 2:30 PM",
    "thu-1100": "Thursday at 11:00 AM",
}
DB = web.AppKey("database", Path)
CLIENT = web.AppKey("client", ClientSession)
UPSTREAM = web.AppKey("voice_upstream", str)
UI = web.AppKey("voice_ui", Path)
ORIGIN = web.AppKey("public_origin", str)
ACCESS = web.AppKey("access_code", str)
CALL_LIMIT = web.AppKey("call_limit", asyncio.Semaphore)
SCHEDULE = web.AppKey("schedule", dict)
COOKIE = "booking_access"


def auth_signature(code, expires):
    return hmac.new(code.encode(), f"booking-v1:{expires}".encode(), hashlib.sha256).hexdigest()


def signed_in(request):
    if ACCESS not in request.app:
        return True
    expires, _, signature = request.cookies.get(COOKIE, "").partition(".")
    return (
        len(expires) == 10
        and expires.isascii()
        and expires.isdigit()
        and int(expires) > time.time()
        and hmac.compare_digest(
            signature.encode(), auth_signature(request.app[ACCESS], expires).encode()
        )
    )


def request_origin(request):
    return request.app.get(ORIGIN) or f"{request.scheme}://{request.host}"


@web.middleware
async def local_host(request, handler):
    try:
        hostname = urlsplit(f"//{request.host}").hostname
    except ValueError:
        hostname = None
    public = request.app.get(ORIGIN)
    if public and request.host != urlsplit(public).netloc:
        raise web.HTTPForbidden()
    if not public and hostname not in {"127.0.0.1", "localhost", "::1"}:
        raise web.HTTPForbidden()
    if request.path not in {"/healthz", "/api/access"} and not signed_in(request):
        if request.path == "/":
            return web.FileResponse(ROOT / "access.html", headers={"Cache-Control": "no-store"})
        raise web.HTTPUnauthorized()
    return await handler(request)


async def authorize(request):
    if ACCESS not in request.app:
        raise web.HTTPNotFound()
    if request.headers.get("Origin") != request_origin(request):
        raise web.HTTPForbidden()
    try:
        payload = await request.json()
        code = payload["code"].encode()
    except (AttributeError, KeyError, TypeError, ValueError) as error:
        raise web.HTTPBadRequest() from error
    if not hmac.compare_digest(code, request.app[ACCESS].encode()):
        raise web.HTTPUnauthorized(text="Incorrect access code")
    expires = str(int(time.time()) + 4 * 3600)
    response = web.json_response({"ok": True}, headers={"Cache-Control": "no-store"})
    response.set_cookie(
        COOKIE,
        f"{expires}.{auth_signature(request.app[ACCESS], expires)}",
        secure=True,
        httponly=True,
        samesite="Strict",
        max_age=4 * 3600,
    )
    return response


def connect(path):
    return sqlite3.connect(path, timeout=5)


def init(path):
    with closing(connect(path)) as db, db:
        db.execute("""
            CREATE TABLE IF NOT EXISTS bookings (
                slot TEXT PRIMARY KEY, request_id TEXT NOT NULL UNIQUE, code TEXT NOT NULL
            )
        """)
        db.execute("""
            CREATE TABLE IF NOT EXISTS cancellations (
                request_id TEXT PRIMARY KEY
            )
        """)
        db.execute("CREATE UNIQUE INDEX IF NOT EXISTS booking_code ON bookings(code)")


def availability(path, schedule):
    with closing(connect(path)) as db:
        booked = {row[0] for row in db.execute("SELECT slot FROM bookings")}
    return [{"id": key, "label": label} for key, label in schedule.items() if key not in booked]


def reserve(path, slot, request_id):
    with closing(connect(path)) as db, db:
        db.execute("BEGIN IMMEDIATE")
        if db.execute("SELECT 1 FROM cancellations WHERE request_id = ?", (request_id,)).fetchone():
            raise web.HTTPConflict(text="This appointment was cancelled. Choose a time again.")
        retry = db.execute(
            "SELECT slot, code FROM bookings WHERE request_id = ?", (request_id,)
        ).fetchone()
        if retry:
            if retry[0] != slot:
                raise web.HTTPConflict(text="Request ID already used for a different slot")
            return retry[1]
        code = uuid.uuid4().hex[:12].upper()
        try:
            db.execute("INSERT INTO bookings VALUES (?, ?, ?)", (slot, request_id, code))
        except sqlite3.IntegrityError as error:
            raise web.HTTPConflict(text="That time has already been booked") from error
        return code


async def list_slots(request):
    return web.json_response(availability(request.app[DB], request.app[SCHEDULE]))


async def healthy(_):
    return web.json_response({"ok": True})


async def book(request):
    sender = request.headers.get("Origin")
    if request.content_type != "application/json" or (
        (sender or ORIGIN in request.app) and sender != request_origin(request)
    ):
        raise web.HTTPForbidden()
    try:
        body = await request.json()
        if not isinstance(body, dict) or body.get("slot") not in request.app[SCHEDULE]:
            raise ValueError
        slot = body["slot"]
        request_id = str(uuid.UUID(body["request_id"]))
    except (TypeError, KeyError, ValueError) as error:
        raise web.HTTPBadRequest(text="Supply a valid slot and confirmation request ID") from error
    code = reserve(request.app[DB], slot, request_id)
    return web.json_response({"confirmation": code, "appointment": request.app[SCHEDULE][slot]})


async def cancel(request):
    if request.headers.get("Origin") != request_origin(request):
        raise web.HTTPForbidden()
    try:
        body = await request.json()
        code = body["confirmation"].strip().upper()
    except (AttributeError, KeyError, TypeError, ValueError) as error:
        raise web.HTTPBadRequest(text="Enter the confirmation code") from error
    if len(code) != 12 or any(char not in "0123456789ABCDEF" for char in code):
        raise web.HTTPBadRequest(text="Enter the confirmation code")
    with closing(connect(request.app[DB])) as db, db:
        db.execute("BEGIN IMMEDIATE")
        record = db.execute("SELECT request_id FROM bookings WHERE code = ?", (code,)).fetchone()
        if not record:
            raise web.HTTPNotFound(text="No active booking matches that code")
        db.execute("INSERT INTO cancellations VALUES (?)", record)
        db.execute("DELETE FROM bookings WHERE code = ?", (code,))
    return web.json_response({"cancelled": True})


def role_prompt(path, schedule):
    available = ", ".join(slot["label"] for slot in availability(path, schedule)) or "none"
    return (
        "You are the friendly phone receptionist for a bicycle repair shop. You book repair "
        "drop-off appointments. Speak briefly, let the caller interrupt, and repeat their "
        "preferred time. The available times when this call began are: "
        f"{available}. Ask the caller to select a time and click Confirm on the booking desk. "
        "You cannot write to the calendar. Never say a booking succeeded or invent a code. "
        "If the caller wants a time outside this list, offer one of the listed times."
    )


async def voice(request):
    upstream = request.app[UPSTREAM]
    if not upstream:
        raise web.HTTPServiceUnavailable(text="No PersonaPlex endpoint is configured")
    if request.headers.get("Origin") != request_origin(request):
        raise web.HTTPForbidden()
    if request.app[CALL_LIMIT].locked():
        raise web.HTTPTooManyRequests(text="All voice lines are in use")
    async with request.app[CALL_LIMIT]:
        return await relay_call(request, upstream)


async def relay_call(request, upstream):
    headers = {}
    api = os.getenv("SEMA_API_ORIGIN")
    if api:
        org = quote(os.environ["SEMA_ORG"], safe="")
        app = quote(os.environ["SEMA_APP"], safe="")
        async with request.app[CLIENT].post(
            f"{api.rstrip('/')}/v1/orgs/{org}/apps/{app}/session-grants",
            headers={"Authorization": f"Bearer {os.environ['SEMA_API_KEY']}"},
            json={"max_duration_s": 900},
            timeout=10,
        ) as response:
            if response.status >= 400:
                raise web.HTTPBadGateway(text="Sema session grant refused")
            data = (await response.json())["data"]
        headers["Authorization"] = f"Bearer {data['token']}"

    async def pump(source, target):
        async for message in source:
            if message.type == WSMsgType.BINARY:
                await target.send_bytes(message.data)
            elif message.type == WSMsgType.TEXT:
                await target.send_str(message.data)
            else:
                break

    started = time.monotonic()
    try:
        async with request.app[CLIENT].ws_connect(
            upstream,
            headers=headers,
            params={
                "text_prompt": role_prompt(request.app[DB], request.app[SCHEDULE]),
                "voice_prompt": "NATF2.pt",
            },
            heartbeat=20,
        ) as server:
            browser = web.WebSocketResponse(heartbeat=20)
            await browser.prepare(request)
            tasks = [
                asyncio.create_task(pump(browser, server)),
                asyncio.create_task(pump(server, browser)),
            ]
            try:
                await asyncio.wait(tasks, return_when=asyncio.FIRST_COMPLETED)
            finally:
                for task in tasks:
                    task.cancel()
                await asyncio.gather(*tasks, return_exceptions=True)
                await browser.close()
                print(
                    json.dumps(
                        {
                            "event": "voice_connection_closed",
                            "seconds": round(time.monotonic() - started, 3),
                        }
                    ),
                    flush=True,
                )
            return browser
    except ClientError as error:
        raise web.HTTPBadGateway(text="PersonaPlex connection failed") from error


async def client_session(app):
    async with ClientSession() as client:
        app[CLIENT] = client
        yield


async def index(request):
    if request.query.get("voice") == "1":
        return await voice_index(request)
    return web.FileResponse(ROOT / "desk.html")


async def voice_index(request):
    if UI not in request.app:
        raise web.HTTPServiceUnavailable(text="Set VOICE_UI_DIR to NVIDIA's extracted browser UI")
    return web.FileResponse(request.app[UI] / "index.html")


def application(
    db_path, upstream="", ui=None, *, origin="", access_code="", call_limit=2, schedule=None
):
    init(db_path)
    if origin:
        parsed = urlsplit(origin)
        if (
            parsed.scheme != "https"
            or not parsed.hostname
            or parsed.path
            or parsed.query
            or parsed.fragment
            or parsed.username
        ):
            raise ValueError("BOOKING_PUBLIC_ORIGIN must be an HTTPS origin with no path")
        if len(access_code) < 24:
            raise ValueError("the hosted desk needs a high-entropy BOOKING_ACCESS_CODE")
        if upstream and urlsplit(upstream).scheme != "wss":
            raise ValueError("the hosted voice endpoint must use wss")
    if call_limit < 1:
        raise ValueError("BOOKING_MAX_CALLS must be positive")
    if schedule is None:
        schedule = SLOTS
    if not isinstance(schedule, dict) or any(
        not isinstance(key, str) or not key or not isinstance(label, str) or not label.strip()
        for key, label in schedule.items()
    ):
        raise ValueError("the booking schedule must map slot IDs to display labels")
    app = web.Application(client_max_size=4096, middlewares=[local_host])
    app[DB], app[UPSTREAM] = db_path, upstream
    app[CALL_LIMIT] = asyncio.Semaphore(call_limit)
    app[SCHEDULE] = dict(schedule)
    if origin:
        app[ORIGIN], app[ACCESS] = origin, access_code
    app.cleanup_ctx.append(client_session)
    app.router.add_get("/", index)
    app.router.add_get("/healthz", healthy)
    app.router.add_post("/api/access", authorize)
    app.router.add_get("/api/slots", list_slots)
    app.router.add_post("/api/bookings", book)
    app.router.add_post("/api/cancellations", cancel)
    app.router.add_get("/api/chat", voice)
    app.router.add_get("/voice/", voice_index)
    if ui:
        app[UI] = ui
        if (ui / "assets").is_dir():
            app.router.add_static("/assets/", ui / "assets")
        for name in ("favicon.ico", "favicon-16x16.png", "favicon-32x32.png"):
            path = ui / name
            if path.is_file():

                async def favicon(_, file=path):
                    return web.FileResponse(file)

                app.router.add_get(f"/{name}", favicon)
    return app


if __name__ == "__main__":
    ui_dir = os.getenv("VOICE_UI_DIR")
    origin = os.getenv("BOOKING_PUBLIC_ORIGIN", "")
    schedule_path = os.getenv("BOOKING_SCHEDULE_FILE")
    web.run_app(
        application(
            Path(os.environ.get("BOOKING_DB", "appointments.sqlite3")),
            os.environ.get("VOICE_WS", ""),
            Path(ui_dir).resolve() if ui_dir else None,
            origin=origin,
            access_code=os.getenv("BOOKING_ACCESS_CODE", ""),
            call_limit=int(os.getenv("BOOKING_MAX_CALLS", "2")),
            schedule=json.loads(Path(schedule_path).read_text()) if schedule_path else None,
        ),
        host="0.0.0.0" if origin else "127.0.0.1",
        port=int(os.getenv("BOOKING_PORT", "8092")),
    )
