"""Lease-fenced real-engine bridge; state operations require actual engine hooks."""

import argparse
import asyncio
import base64
import contextlib
import json
import os
import re
import sys
import time
from pathlib import Path
from urllib.parse import urlsplit

from google.protobuf.json_format import MessageToJson
from semaphore.metering.v0.tick_pb2 import SessionProgress
from semaphore.session.v0.session_pb2 import Envelope
from semaphore_adapters.sidecar import Sidecar, UnsupportedCapability

from .lease import ParentLease
from .sidecar import SidecarRunner

FRAME_LIMIT = 1 << 20
REQUEST_LIMIT = 2 << 20


def load_config(path: Path) -> dict:
    """Load bounded operator configuration with immutable deployment source pins."""
    with path.open("rb") as stream:
        raw = stream.read(65537)
    if len(raw) > 65536:
        raise ValueError("engine_config_too_large")
    config = json.loads(raw)
    if not isinstance(config, dict) or set(config) != {
        "engine_url",
        "engine_revision",
        "model_revision",
        "session",
    }:
        raise ValueError("invalid_engine_config_fields")
    for key in ("engine_revision", "model_revision"):
        if not isinstance(config[key], str) or not re.fullmatch(
            r"(?:[0-9a-f]{40}|[0-9a-f]{64}|sha256:[0-9a-f]{64})", config[key]
        ):
            raise ValueError("immutable_engine_and_model_pins_required")
    parts = urlsplit(config["engine_url"])
    if (
        parts.scheme not in {"ws", "wss"}
        or not parts.hostname
        or parts.username is not None
        or parts.password is not None
        or parts.fragment
        or (parts.scheme == "ws" and parts.hostname not in {"127.0.0.1", "::1"})
    ):
        raise ValueError("engine_requires_tls_or_explicit_loopback")
    session = config["session"]
    if (
        not isinstance(session, dict)
        or not isinstance(session.get("model"), str)
        or not session["model"]
    ):
        raise ValueError("operator_model_configuration_required")
    if session.get("playback_commit_policy") != "ack_only":
        raise ValueError("ack_only_playback_policy_required")
    return config


class EngineProcess:
    """Supervised sidecar transport with bounded output and an idle lease watchdog.

    Operator pins are provenance, not remote image attestation. Missing state hooks
    are refused; the process never synthesizes a checkpoint or silently cold-starts.
    """

    def __init__(self, session: str, runner: str, epoch: int, config: dict) -> None:
        """Start without engine access until the parent confirms a live lease."""
        self.lease = ParentLease(session, runner, epoch)
        self.config = config
        headers = {}
        if authorization := os.environ.get("SEMA_ENGINE_AUTHORIZATION"):
            headers["Authorization"] = authorization
        wire = Sidecar(
            config["engine_url"],
            engine_revision=config["engine_revision"],
            timeout=4,
            headers=headers,
        )
        self.runner = SidecarRunner(
            session, runner, epoch, self.lease, wire, clock=time.monotonic_ns, strict_receipts=True
        )
        self.events: asyncio.Queue[Envelope] = asyncio.Queue(maxsize=32)
        self.receiver: asyncio.Task | None = None
        self.opened = False
        self.failure = ""
        self.tick_seq = 0
        self.last_tick = 0
        self.native_stopped = False
        self.stopping = False

    async def fail(self, reason: str) -> None:
        """Fence first, discard undeliverable output and close the native transport."""
        self.failure = self.failure or reason
        self.runner.fenced = True
        while not self.events.empty():
            self.events.get_nowait()
        await self.runner.sidecar.close()

    async def stop_receiver(self) -> None:
        """Cancel recv before changing the socket and ownership epoch."""
        if self.receiver is not None:
            self.receiver.cancel()
            with contextlib.suppress(asyncio.CancelledError):
                await self.receiver
            self.receiver = None

    async def receive(self) -> None:
        """Receive without client commands; overflow is explicit state loss."""
        try:
            while True:
                env = await self.runner.next_output()
                if env.ByteSize() > FRAME_LIMIT:
                    raise ValueError("engine_output_too_large")
                self.events.put_nowait(env)
        except asyncio.CancelledError:
            raise
        except asyncio.QueueFull:
            await self.fail("engine_output_overflow")
        except Exception:
            await self.fail("engine_stream_lost")

    async def watchdog(self) -> None:
        """Fence idle sessions too; polling and traffic cannot extend a lease."""
        while not self.failure:
            await asyncio.sleep(0.025)
            if (
                not self.stopping
                and self.lease.deadline_ns
                and self.lease.deadline_ns <= time.monotonic_ns()
            ):
                await self.fail("lease_expired")

    async def handle(self, request: dict) -> dict:
        """Return only independently lease-checked output for a parent command."""
        if request.get("op") == "stop":
            return await self.stop_native(request)
        if self.failure:
            raise RuntimeError(self.failure)
        op = request.get("op")
        if op == "lease":
            if request.get("model_revision") != self.config["model_revision"]:
                raise ValueError("execution_model_pin_mismatch")
            if self.lease.deadline_ns and self.lease.deadline_ns <= time.monotonic_ns():
                await self.fail("lease_expired")
                raise RuntimeError(self.failure)
            changing = request.get("epoch") != self.runner.epoch
            if changing:
                await self.stop_receiver()
            self.lease.install(request)
            if not self.opened:
                await self.runner.open(self.config["session"])
                self.opened = True
                self.last_tick = time.monotonic_ns()
            elif changing:
                if not self.events.empty():
                    await self.fail("rebind_output_gap")
                    raise RuntimeError(self.failure)
                await self.runner.rebind(self.lease.epoch)
            await self.runner._confirm()
            if self.receiver is None:
                self.receiver = asyncio.create_task(self.receive())
            return {"ready": True, "frames": []}
        await self.runner._confirm()
        if op == "poll":
            frames = []
            total = 0
            while not self.events.empty() and total < FRAME_LIMIT:
                env = self.events.get_nowait()
                frames.append(base64.b64encode(env.SerializeToString()).decode())
                total += env.ByteSize()
            await self.runner._confirm()
            return {"frames": frames}
        if op in {"frame", "receipt"}:
            raw = base64.b64decode(request["data"], validate=True)
            if len(raw) > FRAME_LIMIT:
                raise ValueError("process_frame_too_large")
            env = Envelope.FromString(raw)
            if op == "receipt":
                await self.runner.confirm_emission(env)
                return {"frames": []}
            if env.kind == "session.update":
                raise ValueError("session_configuration_is_operator_owned")
            if env.kind in {
                "session.event_ack",
                "session.resume",
                "session.close",
                "close_session",
                "close",
                "response.output_audio.delta",
                "audio.playback_ack",
            }:
                raise ValueError("engine_control_is_supervisor_owned")
            await self.runner.handle(env)
            return {"frames": []}
        if op == "checkpoint":
            await self.runner.sidecar.checkpoint()
        if op == "restore":
            raise UnsupportedCapability("engine_checkpoint_import_unavailable")
        if op == "tick":
            now = time.monotonic_ns()
            self.tick_seq += 1
            tick = SessionProgress(
                session_id=self.lease.session_id,
                lease_epoch=self.runner.epoch,
                kind="active_seconds",
                seq_start=self.tick_seq,
                seq_end=self.tick_seq,
                value=(now - self.last_tick) / 1e9,
            )
            self.last_tick = now
            env = Envelope(
                session_id=self.lease.session_id,
                lease_epoch=self.runner.epoch,
                kind="session_progress",
                payload_json=MessageToJson(tick).encode(),
            )
            await self.runner._confirm()
            return {"frames": [base64.b64encode(env.SerializeToString()).decode()]}
        raise ValueError("unsupported_process_operation")

    async def stop_native(self, request: dict) -> dict:
        """Honor only an agent-authorized exact resident stop, without renewing execution."""
        if (
            request.get("session_id") != self.lease.session_id
            or request.get("runner_id") != self.lease.runner_id
            or request.get("model_revision") != self.config["model_revision"]
            or type(request.get("epoch")) is not int
            or not self.runner.epoch <= request["epoch"] < 2**63
            or not self.opened
        ):
            raise ValueError("native_stop_identity_mismatch")
        self.stopping = True
        self.runner.fenced = True
        await self.stop_receiver()
        while not self.events.empty():
            self.events.get_nowait()
        if not self.native_stopped:
            await self.runner.sidecar.terminate(session_id=self.runner.engine_session_id)
            self.native_stopped = True
        self.failure = "native_stopped"
        # Return the release proof before transport teardown can exhaust the
        # supervisor's RPC deadline. The parent still kills/reaps this child
        # before releasing capacity; serve.finally also closes native I/O.
        return {
            "native_stopped": True,
            "stop_epoch": request["epoch"],
            "native_session_id": self.runner.engine_session_id,
            "frames": [],
        }

    async def serve(self) -> None:
        """Read bounded commands and close native I/O on EOF or failure."""
        reader = asyncio.StreamReader(limit=REQUEST_LIMIT)
        transport, _ = await asyncio.get_running_loop().connect_read_pipe(
            lambda: asyncio.StreamReaderProtocol(reader), sys.stdin.buffer
        )
        monitor = asyncio.create_task(self.watchdog())
        try:
            while line := await reader.readline():
                try:
                    if len(line) > REQUEST_LIMIT:
                        raise ValueError("process_request_too_large")
                    request = json.loads(line)
                    if not isinstance(request, dict):
                        raise ValueError("invalid_process_request")
                    reply = await self.handle(request)
                    reply.update(
                        session_id=self.lease.session_id,
                        runner_id=self.lease.runner_id,
                        epoch=self.runner.epoch,
                        binding="sidecar",
                        model_revision=self.config["model_revision"],
                        native_session_id=self.runner.engine_session_id,
                        checkpoint_supported=False,
                        lossless_pause_supported=False,
                    )
                except UnsupportedCapability as exc:
                    reply = {"error": str(exc), "frames": []}
                except Exception:
                    await self.fail("runner_command_failed")
                    reply = {"error": self.failure, "frames": []}
                print(json.dumps(reply), flush=True)
        finally:
            monitor.cancel()
            with contextlib.suppress(asyncio.CancelledError):
                await monitor
            await self.stop_receiver()
            await self.fail("parent_closed")
            transport.close()


def main() -> None:
    """Require a pinned real engine; test mode is a separate explicit module."""
    parser = argparse.ArgumentParser()
    parser.add_argument("--session", required=True)
    parser.add_argument("--runner", required=True)
    parser.add_argument("--epoch", type=int, required=True)
    parser.add_argument("--engine-config", type=Path, required=True)
    args = parser.parse_args()
    if not args.session or not args.runner or not 0 < args.epoch < 2**63:
        parser.error("nonempty session/runner and a positive ownership epoch are required")
    config = load_config(args.engine_config)
    asyncio.run(EngineProcess(args.session, args.runner, args.epoch, config).serve())
