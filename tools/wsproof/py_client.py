"""Server-client checks for CORE-03a with the Python websockets library (bearer header carrier)."""

import asyncio
import json
import os
import sys
import urllib.request

import websockets
from websockets.exceptions import ConnectionClosed, InvalidStatus

GW, PAGE = sys.argv[1], sys.argv[2]
KEY = os.environ["FIXTURE_KEY"]
BEARER = {"Authorization": f"Bearer {KEY}"}


def grant():
    """Mint a fresh single-use grant from the fixture, as an app backend would."""
    with urllib.request.urlopen(f"http://localhost:{PAGE}/grant") as response:
        return response.read().decode()


async def refused(path, headers=None, protocols=None, origin=None):
    """Return the HTTP status of a refused handshake, or "opened" if it was accepted."""
    try:
        async with websockets.connect(
            f"ws://127.0.0.1:{GW}{path}",
            additional_headers=headers or {},
            subprotocols=protocols,
            origin=origin,
        ):
            return "opened"
    except InvalidStatus as error:
        return error.response.status_code


async def main():
    """Run the bearer-header checks and print the results as JSON."""
    results = {"client": f"python-websockets {websockets.__version__}"}
    url = f"ws://127.0.0.1:{GW}/v1/apps/echo/sessions?room=py"
    async with websockets.connect(
        url, additional_headers=BEARER, subprotocols=["chat.v2"], max_size=2**21
    ) as ws:
        blob = bytes(range(256)) * 4000
        await ws.send("text frame")
        await ws.send(blob)
        results["bearer_echo"] = {
            "subprotocol": ws.subprotocol,
            "text_ok": await ws.recv() == "text frame",
            "binary_ok": await ws.recv() == blob,
        }
        await ws.close(4005, "py-bye")
    results["bearer_client_close_sent"] = 4005
    async with websockets.connect(url, additional_headers=BEARER) as ws:
        await ws.send("close:4010:server-done")
        try:
            await ws.recv()
        except ConnectionClosed as closed:
            results["app_close_received"] = {"code": closed.rcvd.code, "reason": closed.rcvd.reason}
    async with websockets.connect(
        f"ws://127.0.0.1:{GW}/v1/apps/echo/sessions",
        additional_headers={"Authorization": f"Bearer {grant()}"},
    ) as ws:
        await ws.send("grant-over-header")
        results["grant_bearer_echo_ok"] = await ws.recv() == "grant-over-header"
    results["refusals"] = {
        "no_credential": await refused("/v1/apps/echo/sessions"),
        "bearer_plus_browser_carrier": await refused(
            "/v1/apps/echo/sessions", BEARER, ["sema-grant." + grant()]
        ),
        "key_in_query": await refused(f"/v1/apps/echo/sessions?k={KEY}", BEARER),
        "access_token_query": await refused("/v1/apps/echo/sessions?access_token=x", BEARER),
        "foreign_origin": await refused(
            "/v1/apps/echo/sessions", BEARER, origin="https://evil.test"
        ),
        "reserved_namespace": await refused("/v1/apps/echo/sessions", BEARER, ["sema-debug"]),
        "unknown_app": await refused("/v1/apps/missing/sessions", BEARER),
    }
    print(json.dumps(results, indent=2))


asyncio.run(main())
