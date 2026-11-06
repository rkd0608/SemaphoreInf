"""Engine journal consumption is ordered, bounded and separate from heard playback."""

import asyncio
import json
import time

import pytest
from semaphore.session.v0.session_pb2 import Envelope
from semaphore_adapters.sidecar import Sidecar
from semaphore_runner.lease import ParentLease
from semaphore_runner.process import EngineProcess
from semaphore_runner.sidecar import SidecarRunner
from test_real_process import config, lease
from websockets.asyncio.server import serve


def test_consumed_control_event_ack_over_actual_native_websocket():
    async def run():
        received = []
        acked = asyncio.Event()

        async def engine(socket):
            async for raw in socket:
                event = json.loads(raw)
                received.append(event)
                if event["type"] == "session.update":
                    await socket.send(
                        json.dumps({"type": "session.created", "session": {"id": "n"}})
                    )
                    await socket.send(
                        json.dumps({"type": "response.listen", "server_event_seq": 1})
                    )
                elif event["type"] == "session.event_ack":
                    acked.set()

        async with serve(engine, "127.0.0.1", 0) as server:
            port = server.sockets[0].getsockname()[1]
            auth = ParentLease("s", "r", 1)
            auth.install(lease())
            wire = Sidecar(f"ws://127.0.0.1:{port}", engine_revision="a" * 40)
            value = SidecarRunner(
                "s", "r", 1, auth, wire, clock=time.monotonic_ns, strict_receipts=True
            )
            await value.open({"model": "test"})
            env = await value.next_output()
            assert not acked.is_set() and value.acknowledged_engine_seq == 0
            env.seq = 4
            await value.confirm_emission(env)
            async with asyncio.timeout(1):
                await acked.wait()
            assert received[-1] == {"type": "session.event_ack", "server_event_seq": 1}
            assert value.playback.frontier_end_seq == 0 and value.acknowledged_engine_seq == 1
            await wire.close()

    asyncio.run(run())


def test_receipts_cannot_skip_pending_control_or_claim_unheard_audio():
    async def run():
        class Wire:
            def __init__(self):
                self.sequence = 0
                self.acks = []

            async def receive(self):
                self.sequence += 1
                return {"type": "response.listen", "server_event_seq": self.sequence}

            async def send(self, event):
                self.acks.append(event)

        auth = ParentLease("s", "r", 1)
        auth.install(lease())
        wire = Wire()
        value = SidecarRunner(
            "s", "r", 1, auth, wire, clock=time.monotonic_ns, strict_receipts=True
        )
        first, second = await value.next_output(), await value.next_output()
        first.seq, second.seq = 1, 2
        with pytest.raises(ValueError, match="not_next_generated"):
            await value.confirm_emission(second)
        assert not wire.acks and value.acknowledged_engine_seq == 0
        await value.confirm_emission(first)
        second.seq = first.seq
        with pytest.raises(ValueError, match="nonmonotone"):
            await value.confirm_emission(second)
        second.seq = 2
        await value.confirm_emission(second)
        assert value.acknowledged_engine_seq == 2 and value.playback.frontier_end_seq == 0
        with pytest.raises(ValueError):
            await value.confirm_emission(second)
        for i in range(3000):
            env = await value.next_output()
            env.seq = i + 3
            await value.confirm_emission(env)
            assert not value.pending_events

    asyncio.run(run())


@pytest.mark.parametrize(
    "kind",
    [
        "session.event_ack",
        "session.resume",
        "session.close",
        "close_session",
        "close",
        "response.output_audio.delta",
    ],
)
def test_client_input_cannot_send_supervisor_controls(kind):
    async def run():
        value = EngineProcess("s", "r", 1, config())
        value.lease.install(lease())
        env = Envelope(session_id="s", lease_epoch=1, kind=kind, payload_json=b"{}")
        import base64

        with pytest.raises(ValueError, match="supervisor_owned"):
            await value.handle(
                {"op": "frame", "data": base64.b64encode(env.SerializeToString()).decode()}
            )

    asyncio.run(run())


@pytest.mark.parametrize(
    "terminal", ["session.resync_required", "session.expired", "session.replaced", "session.closed"]
)
def test_native_terminal_recovery_conditions_are_not_ordinary_output(terminal):
    async def run():
        class Wire:
            async def receive(self):
                return {"type": terminal, "server_event_seq": 1}

        auth = ParentLease("s", "r", 1)
        auth.install(lease())
        value = SidecarRunner(
            "s", "r", 1, auth, Wire(), clock=time.monotonic_ns, strict_receipts=True
        )
        with pytest.raises(RuntimeError, match="state_lost"):
            await value.next_output()

    asyncio.run(run())


def test_native_gap_and_unbounded_unconfirmed_output_fail_explicitly():
    async def run():
        class Wire:
            def __init__(self, gap=False):
                self.seq = 0
                self.gap = gap

            async def receive(self):
                self.seq += 1
                return {
                    "type": "response.listen",
                    "server_event_seq": self.seq + (1 if self.gap and self.seq > 1 else 0),
                }

        auth = ParentLease("s", "r", 1)
        auth.install(lease())
        value = SidecarRunner(
            "s", "r", 1, auth, Wire(gap=True), clock=time.monotonic_ns, strict_receipts=True
        )
        await value.next_output()
        with pytest.raises(RuntimeError, match="sequence_gap"):
            await value.next_output()
        value = SidecarRunner(
            "s", "r", 1, auth, Wire(), clock=time.monotonic_ns, strict_receipts=True
        )
        for _ in range(1024):
            await value.next_output()
        with pytest.raises(RuntimeError, match="receipt_limit"):
            await value.next_output()

    asyncio.run(run())


def test_resident_handoff_requires_confirmed_native_frontier():
    async def run():
        class Wire:
            resume_token = "next"

            def __init__(self):
                self.session_info = {"capabilities": {"supports_audio_truncate": True}}

            async def receive(self):
                return {"type": "response.listen", "server_event_seq": 1}

            async def send(self, event):
                assert event == {"type": "session.event_ack", "server_event_seq": 1}

            async def resume(self, **values):
                assert values["last_event_seq"] == 1

        auth = ParentLease("s", "r", 1)
        auth.install(lease())
        value = SidecarRunner(
            "s", "r", 1, auth, Wire(), clock=time.monotonic_ns, strict_receipts=True
        )
        env = await value.next_output()
        with pytest.raises(RuntimeError, match="unreceipted"):
            await value.rebind(2)
        env.seq = 1
        await value.confirm_emission(env)
        auth.install(lease(epoch=2))
        await value.rebind(2)
        assert value.epoch == 2

    asyncio.run(run())
