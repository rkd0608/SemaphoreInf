"""Documented native session-close acknowledgements, separate from transport close."""

import asyncio
import json

import pytest
from semaphore_adapters.sidecar import Sidecar
from websockets.asyncio.server import serve
from websockets.exceptions import ConnectionClosed


@pytest.mark.parametrize(
    "mode",
    [
        "ack",
        "legacy",
        "cleanup_failed",
        "truthy",
        "wrong_session",
        "disconnect",
        "error",
        "silence",
        "flood",
    ],
)
def test_native_release_requires_matching_ack(mode):
    async def run():
        async def engine(socket):
            async for raw in socket:
                request = json.loads(raw)
                if request["type"] == "session.update":
                    await socket.send(
                        json.dumps({"type": "session.created", "session": {"id": "native"}})
                    )
                elif request["type"] == "session.close":
                    if mode == "disconnect":
                        return
                    if mode == "error":
                        await socket.send(json.dumps({"type": "error", "code": "rejected"}))
                    elif mode == "silence":
                        continue
                    elif mode == "flood":
                        for _ in range(256):
                            await socket.send(json.dumps({"type": "response.listen"}))
                    else:
                        await socket.send(json.dumps({"type": "response.listen"}))
                        await socket.send(
                            json.dumps(
                                {
                                    "type": "session.closed",
                                    "session_id": "other" if mode == "wrong_session" else "native",
                                    **(
                                        {}
                                        if mode == "legacy"
                                        else {
                                            "resources_released": (
                                                False
                                                if mode == "cleanup_failed"
                                                else "true"
                                                if mode == "truthy"
                                                else True
                                            )
                                        }
                                    ),
                                }
                            )
                        )

        async with serve(engine, "127.0.0.1", 0) as server:
            port = server.sockets[0].getsockname()[1]
            wire = Sidecar(f"ws://127.0.0.1:{port}", engine_revision="a" * 40)
            await wire.open({"model": "protocol-fixture"})
            try:
                if mode == "ack":
                    await wire.terminate(session_id="native")
                else:
                    expected = (
                        ConnectionClosed
                        if mode == "disconnect"
                        else (TimeoutError if mode == "silence" else RuntimeError)
                    )
                    with pytest.raises(expected):
                        async with asyncio.timeout(0.2):
                            await wire.terminate(session_id="native")
            finally:
                await wire.close()
            with pytest.raises(RuntimeError, match="absence_unconfirmed"):
                await wire.terminate(session_id="native")

    asyncio.run(run())
