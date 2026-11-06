"""Production process configuration, fencing and unsupported-state regression checks."""

import asyncio
import importlib
import json
import subprocess
import sys
import time

import pytest
from semaphore.session.v0.events_pb2 import PlaybackAck
from semaphore.session.v0.session_pb2 import Envelope
from semaphore_adapters.playback import PlaybackLedger
from semaphore_adapters.sidecar import UnsupportedCapability
from semaphore_runner.lease import ParentLease
from semaphore_runner.process import EngineProcess, load_config
from semaphore_runner.sidecar import SidecarRunner
from websockets.asyncio.server import serve


def config(url="ws://127.0.0.1:9999/v1/realtime"):
    return {
        "engine_url": url,
        "engine_revision": "a" * 40,
        "model_revision": "b" * 40,
        "session": {"model": "pinned", "playback_commit_policy": "ack_only"},
    }


def lease(expires=None, epoch=1):
    return {
        "op": "lease",
        "session_id": "s",
        "runner_id": "r",
        "epoch": epoch,
        "model_revision": "b" * 40,
        "expires_at_unix_ns": expires or time.time_ns() + 2_000_000_000,
    }


def test_production_imports_do_not_load_test_engine():
    subprocess.run(
        [
            sys.executable,
            "-c",
            "import sys;import semaphore_runner.process;"
            "assert 'semaphore_adapters.fake_engine' not in sys.modules;"
            "assert 'semaphore_runner.runtime' not in sys.modules",
        ],
        check=True,
    )


def test_config_pins_transport_and_owned_policy(tmp_path):
    path = tmp_path / "config.json"
    for changes in [
        {},
        {"engine_revision": "latest"},
        {"model_revision": "main"},
        {"engine_url": "ws://example.com"},
        {"engine_url": "wss://u:p@example.com"},
        {"session": {"model": "other"}},
        {"unexpected": True},
    ]:
        path.write_text(json.dumps({**config(), **changes}))
        if changes:
            with pytest.raises(ValueError):
                load_config(path)
        else:
            assert load_config(path)["model_revision"] == "b" * 40
    path.write_text(" " * 65537)
    with pytest.raises(ValueError, match="too_large"):
        load_config(path)


def test_parent_lease_does_not_self_renew():
    mirror = ParentLease("s", "r", 1)
    assert mirror.refresh("s", "r").deadline_ns == 0
    mirror.install(lease())
    before = mirror.refresh("s", "r")
    assert before == mirror.refresh("s", "r")
    for change in [
        {"runner_id": "wrong"},
        {"epoch": True},
        {"epoch": 0},
        {"expires_at_unix_ns": time.time_ns() - 1},
    ]:
        with pytest.raises(ValueError):
            mirror.install({**lease(), **change})


def test_real_process_unarmed_expiry_and_overflow():
    async def run():
        async def engine(socket):
            async for _ in socket:
                await socket.send(json.dumps({"type": "session.created", "session": {"id": "n"}}))

        async with serve(engine, "127.0.0.1", 0) as server:
            port = server.sockets[0].getsockname()[1]
            value = EngineProcess("s", "r", 1, config(f"ws://127.0.0.1:{port}"))
            await value.handle(lease())
            with pytest.raises(UnsupportedCapability):
                await value.handle({"op": "checkpoint"})
            with pytest.raises(UnsupportedCapability):
                await value.handle({"op": "restore"})
            value.lease.deadline_ns = time.monotonic_ns() - 1
            await value.watchdog()
            assert value.failure == "lease_expired" and value.runner.fenced
            with pytest.raises(RuntimeError):
                await value.handle(lease())
            await value.stop_receiver()

            value = EngineProcess("s", "r", 1, config())
            with pytest.raises(RuntimeError):
                await value.handle({"op": "poll"})
            assert value.runner.fenced

            value = EngineProcess("s", "r", 1, config())

            async def output():
                return importlib.import_module("semaphore.session.v0.session_pb2").Envelope(
                    kind="x"
                )

            value.runner.next_output = output
            await value.receive()
            assert value.failure == "engine_output_overflow" and value.events.empty()

    asyncio.run(run())


def test_receipts_must_match_native_output_and_heard_state_is_bounded():
    async def run():
        class Wire:
            def __init__(self):
                self.events = iter(
                    [
                        {
                            "type": "response.output_audio.delta",
                            "server_event_seq": n,
                            "response_id": "response",
                            "metadata": {"audio_duration_ms": n * 400},
                        }
                        for n in (1, 2)
                    ]
                    + [{"type": "response.done", "server_event_seq": 3, "response_id": "response"}]
                )
                self.acks = []
                self.journal = []

            async def receive(self):
                return next(self.events)

            async def acknowledge_playback(self, **values):
                self.acks.append(values)

            async def send(self, event):
                self.journal.append(event)

        auth = ParentLease("s", "r", 1)
        auth.install(lease())
        wire = Wire()
        value = SidecarRunner(
            "s", "r", 1, auth, wire, clock=time.monotonic_ns, strict_receipts=True
        )
        first, second = await value.next_output(), await value.next_output()
        first.seq, first.session_clock_ns = 10, 10
        second.seq, second.session_clock_ns = 11, 11
        # Receiving later native chunks before the first gateway receipt is normal.
        await value.confirm_emission(first)
        changed = Envelope()
        changed.CopyFrom(second)
        changed.payload_json = changed.payload_json.replace(b"800", b"900")
        with pytest.raises(ValueError, match="not_next_generated"):
            await value.confirm_emission(changed)
        await value.confirm_emission(second)
        assert value.generated_ms["response"] == 800 and not value.pending_receipts
        await value.handle(
            Envelope(
                session_id="s",
                lease_epoch=1,
                kind="playback.ack",
                playback_ack=PlaybackAck(
                    chunk_start_seq=10, chunk_end_seq=11, played_through_clock_ns=11
                ),
            )
        )
        assert not value.output and len(value.playback.emitted_chunks) == 1
        terminal = await value.next_output()
        terminal.seq = 12
        terminal.session_clock_ns = 12
        await value.confirm_emission(terminal)
        assert not value.generated_ms and not value.heard_ms and not value.completed_responses
        assert wire.acks[-1]["played_ms"] == 800
        assert value.acknowledged_engine_seq == 3 and not value.pending_events
        assert [e["server_event_seq"] for e in wire.journal] == [1, 2, 3]

    asyncio.run(run())


def test_compaction_preserves_heard_prefix_and_old_ack_deduplication():
    ledger = PlaybackLedger("s")
    for seq in range(1, 10001):
        ledger.record_emission(
            chunk_index=seq, start_seq=seq, end_seq=seq, emitted_clock_ns=seq, byte_length=1
        )
        ledger.merge_ack(start_seq=seq, end_seq=seq, played_through_clock_ns=seq)
        ledger.compact()
        assert len(ledger.emitted_chunks) == 1
    before = ledger.committed_range()
    ledger.merge_ack(start_seq=1, end_seq=2, played_through_clock_ns=2)
    assert ledger.committed_range() == before
    restored = PlaybackLedger.from_state("s", ledger.export_state())
    assert restored.committed_range() == before
    assert restored.frontier_end_seq == 10000 and before.start_seq == 1
