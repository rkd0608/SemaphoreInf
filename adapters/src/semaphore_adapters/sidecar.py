"""Pinned vLLM-Omni duplex WebSocket binding; no engine implementation imports.

Contract: https://docs.vllm.ai/projects/vllm-omni/en/v0.32.0/serving/realtime_duplex_api/
Platform sequence acknowledgments are not engine playback milliseconds. Callers must supply
measured response playback offsets; this binding never guesses that mapping.
"""

import asyncio
import json
from urllib.parse import parse_qsl, urlencode, urlsplit, urlunsplit

from websockets.asyncio.client import connect


class UnsupportedCapability(RuntimeError):
    """The documented engine wire cannot provide the requested operation."""


class Sidecar:
    """Bounded asynchronous wire client pinned to a deployment's explicit engine revision."""

    def __init__(
        self,
        url: str,
        *,
        engine_revision: str,
        timeout: float = 10,
        headers: dict[str, str] | None = None,
    ) -> None:
        """Require an explicit deployment pin rather than silently accepting latest."""
        if not engine_revision or engine_revision in {"latest", "main", "HEAD"}:
            raise ValueError("an immutable engine revision is required")
        parts = urlsplit(url)
        if parts.scheme not in {"ws", "wss"}:
            raise ValueError("sidecar requires ws(s)")
        query = dict(parse_qsl(parts.query))
        query["duplex"] = "1"
        self.url = urlunsplit(parts._replace(query=urlencode(query)))
        self.engine_revision = engine_revision
        self.timeout = timeout
        self.headers = dict(headers or {})
        self.socket = None
        self.session_info: dict = {}
        self.resume_token = ""

    async def open(self, session: dict) -> dict:
        """Send the documented nested session.update handshake and capture negotiated flags."""
        self.socket = await connect(
            self.url,
            open_timeout=self.timeout,
            max_size=1 << 20,
            max_queue=32,
            close_timeout=2,
            additional_headers=self.headers,
        )
        try:
            await self.send({"type": "session.update", "session": session})
            async with asyncio.timeout(self.timeout):
                event = await self.receive()
            if event.get("type") != "session.created":
                raise RuntimeError(f"engine handshake rejected: {event.get('type')}")
            self.session_info = event.get("session", event)
            self.resume_token = event.get("resume_token", "")
            return self.session_info
        except BaseException:
            await self.close()
            raise

    async def send(self, event: dict) -> None:
        """Send one JSON text event under a bounded deadline."""
        if self.socket is None:
            raise RuntimeError("sidecar_not_connected")
        async with asyncio.timeout(self.timeout):
            await self.socket.send(json.dumps(event))

    async def receive(self) -> dict:
        """Read one JSON object; engine error events remain explicit caller-visible data."""
        if self.socket is None:
            raise RuntimeError("sidecar_not_connected")
        raw = await self.socket.recv()
        if not isinstance(raw, str):
            raise ValueError("engine emitted a binary frame")
        event = json.loads(raw)
        if not isinstance(event, dict) or not isinstance(event.get("type"), str):
            raise ValueError("invalid engine event")
        return event

    async def acknowledge_playback(
        self, *, response_id: str, played_ms: int, truncate: bool = False
    ) -> None:
        """Forward actual player measurements in the engine's documented millisecond domain."""
        if not response_id or played_ms < 0:
            raise ValueError("playback requires response identity and nonnegative offset")
        await self.send(
            {
                "type": "playback.ack",
                "response_id": response_id,
                "played_ms": played_ms,
                "committed_ms": played_ms,
                "truncate": truncate,
            }
        )

    async def resume(self, *, session_id: str, resume_token: str, last_event_seq: int) -> dict:
        """Reattach an engine-resident session using its own replay cursor and token."""
        if not self.session_info.get("capabilities", {}).get("supports_session_resume", False):
            raise UnsupportedCapability("engine_session_resume_unsupported")
        await self.close()
        parts = urlsplit(self.url)
        query = dict(parse_qsl(parts.query))
        query["autostart"] = "0"
        self.socket = await connect(
            urlunsplit(parts._replace(query=urlencode(query))),
            open_timeout=self.timeout,
            max_size=1 << 20,
            max_queue=32,
            additional_headers=self.headers,
            close_timeout=2,
        )
        await self.send(
            {
                "type": "session.resume",
                "session_id": session_id,
                "resume_token": resume_token,
                "last_received_server_event_seq": last_event_seq,
            }
        )
        async with asyncio.timeout(self.timeout):
            event = await self.receive()
        if event["type"] != "session.resumed":
            raise RuntimeError(f"engine resume failed: {event['type']}")
        self.resume_token = event.get("resume_token", self.resume_token)
        return event

    async def checkpoint(self) -> bytes:
        """Refuse fake state export: the duplex wire has no generic checkpoint API."""
        raise UnsupportedCapability("engine_checkpoint_export_unavailable")

    async def pause(self) -> None:
        """Refuse to equate interruption with a reversible generation pause."""
        raise UnsupportedCapability("engine_lossless_pause_unverified")

    async def terminate(self, *, session_id: str) -> None:
        """Require explicit successful resource cleanup for the exact native session.

        The caller must stop its normal receive loop first. EOF, a timeout, an error,
        or another session's acknowledgement never proves this session was removed.
        Upstream v0.32.0 emits session.closed even when stage cleanup fails. Only
        our versioned engine extension can add resources_released=true after success;
        an unextended terminal event therefore cannot free platform reservations.
        """
        if not session_id or self.session_info.get("id") != session_id or self.socket is None:
            raise RuntimeError("native_session_absence_unconfirmed")
        async with asyncio.timeout(3):
            await self.send({"type": "session.close"})
            # Already in-flight output can precede the terminal acknowledgement.
            # Bound both elapsed time and work; do not forward discarded output.
            for _ in range(256):
                event = await self.receive()
                if event["type"] == "error":
                    raise RuntimeError("native_close_rejected")
                if event["type"] == "session.closed":
                    if event.get("session_id") != session_id:
                        raise RuntimeError("native_close_identity_mismatch")
                    if event.get("resources_released") is not True:
                        raise RuntimeError("native_resource_release_unconfirmed")
                    return
            raise RuntimeError("native_close_event_limit")

    async def close(self) -> None:
        """Release the transport, preserving engine resident-session reconnect semantics."""
        if self.socket is not None:
            socket, self.socket = self.socket, None
            await socket.close()
