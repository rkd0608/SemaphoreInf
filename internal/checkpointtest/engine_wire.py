"""Local documented-wire fixture for real sidecar process tests; never a model engine."""

import asyncio
import json
import os
import signal

from websockets.asyncio.server import serve


async def main() -> None:
    """Expose a localhost protocol fixture and stop on the supervising test's signal."""
    done = asyncio.Event()
    loop = asyncio.get_running_loop()
    for sig in (signal.SIGINT, signal.SIGTERM):
        loop.add_signal_handler(sig, done.set)

    async def connection(socket):
        sequence = 0
        async for raw in socket:
            event = json.loads(raw)
            if event["type"] == "session.update":
                await socket.send(
                    json.dumps(
                        {
                            "type": "session.created",
                            "resume_token": "wire-fixture",
                            "session": {
                                "id": "native-session",
                                "capabilities": {
                                    "supports_session_resume": True,
                                    "supports_audio_truncate": True,
                                },
                            },
                        }
                    )
                )
                # Native output arrives with no subsequent client/parent input.
                await asyncio.sleep(0.05)
                sequence += 1
                await socket.send(
                    json.dumps({"type": "response.listen", "server_event_seq": sequence})
                )
            elif event["type"] == "input_audio_buffer.append":
                sequence += 1
                await socket.send(
                    json.dumps(
                        {
                            "type": "response.output_audio.delta",
                            "server_event_seq": sequence,
                            "response_id": "response",
                            "delta": "AA==",
                            "metadata": {"audio_duration_ms": 400},
                        }
                    )
                )
            elif event["type"] == "session.resume":
                sequence = event["last_received_server_event_seq"]
                await socket.send(
                    json.dumps({"type": "session.resumed", "resume_token": "new-token"})
                )
            elif event["type"] == "session.close":
                mode = os.environ.get("SEMA_TEST_NATIVE_CLOSE", "ack")
                if mode == "disconnect":
                    return
                await socket.send(
                    json.dumps(
                        {
                            "type": "session.closed",
                            "session_id": "native-session",
                            "reason": "client_close",
                            **({} if mode == "legacy" else {"resources_released": mode == "ack"}),
                        }
                    )
                )
                return

    async with serve(connection, "127.0.0.1", 0) as server:
        print(server.sockets[0].getsockname()[1], flush=True)
        await done.wait()


if __name__ == "__main__":
    asyncio.run(main())
