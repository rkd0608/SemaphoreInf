"""Wave 2 contracts, snapshots, heard-history, fencing and sidecar wire regression tests."""

import asyncio
import json
from dataclasses import replace
from pathlib import Path

import pytest
from semaphore.session.v0 import events_pb2, session_pb2
from semaphore_adapters.adapter import DuplexSessionAdapter
from semaphore_adapters.checkpoint import (
    CrashDuringWriteStore,
    MemorySnapshotStore,
    RestoreFailure,
    snapshot,
    verify_and_restore,
)
from semaphore_adapters.fake_engine import FakeEngine
from semaphore_adapters.file_store import FileSnapshotStore
from semaphore_adapters.lead import LeadHysteresis
from semaphore_adapters.memory import MemoryLadderSeam, MemoryShed, run_ladder
from semaphore_adapters.model_profile import ProfileLoadError, load_profile, load_profile_text
from semaphore_adapters.name_branching_guard import scan_module
from semaphore_adapters.negotiation import negotiate
from semaphore_adapters.playback import PlaybackLedger
from semaphore_adapters.sidecar import Sidecar, UnsupportedCapability
from semaphore_runner.runtime import Lease, Runner
from websockets.asyncio.server import serve

PROFILE = Path(__file__).parents[1] / "profiles/fake_duplex.yaml"


def test_strict_yaml_and_flags_only_negotiation():
    p = load_profile(PROFILE)
    assert negotiate(p).deployment_shape == "shape_a"
    doc = PROFILE.read_text()
    for old, new in [
        ("chunk_period_ms: 20", 'chunk_period_ms: "20"'),
        ("binding: sidecar", "binding: mystery"),
        ("pause_capable: true", "pause_capable: 1"),
    ]:
        with pytest.raises(ProfileLoadError):
            load_profile_text(doc.replace(old, new))
    with pytest.raises(ProfileLoadError):
        load_profile_text(doc + "unexpected: 1\n")
    assert scan_module(PROFILE.parents[1] / "src/semaphore_adapters") == ()


def test_proto_identity_and_oneof_roundtrip():
    e = session_pb2.Envelope(
        session_id="s",
        lease_epoch=2,
        kind="playback.ack",
        playback_ack=events_pb2.PlaybackAck(
            chunk_start_seq=3, chunk_end_seq=4, played_through_clock_ns=100
        ),
    )
    assert session_pb2.Envelope.FromString(e.SerializeToString()) == e
    assert e.WhichOneof("platform_event") == "playback_ack"


def ledger():
    p = PlaybackLedger("s")
    for i, seq in enumerate([2, 4, 7]):
        p.record_emission(
            chunk_index=i, start_seq=seq, end_seq=seq, emitted_clock_ns=seq * 10, byte_length=3
        )
    return p


def test_reordered_ack_commits_only_heard_output():
    p = ledger()
    p.merge_ack(start_seq=4, end_seq=4, played_through_clock_ns=40)
    assert p.frontier_end_seq == 0
    p.merge_ack(start_seq=2, end_seq=2, played_through_clock_ns=20)
    assert p.frontier_end_seq == 4
    assert p.mark_remainder_cancelled() == 7
    assert len(p.emitted_chunks) == 2
    p.merge_ack(start_seq=2, end_seq=4, played_through_clock_ns=40)
    assert p.ack_dedupes == 1


@pytest.mark.parametrize("start,end,clock", [(2, 99, 1000), (3, 4, 100), (4, 4, 1), (9, 1, 100)])
def test_forged_or_invalid_playback_ack(start, end, clock):
    with pytest.raises(ValueError):
        ledger().merge_ack(start_seq=start, end_seq=end, played_through_clock_ns=clock)


@pytest.mark.parametrize("disk", [False, True])
def test_snapshot_roundtrip_and_corrupt_fallback(tmp_path, disk):
    store = FileSnapshotStore(tmp_path) if disk else MemorySnapshotStore()
    first = snapshot(
        store, "s", payload=b"old", state_schema_version=1, state_epoch=1, source_seq=1
    )
    last = snapshot(store, "s", payload=b"new", state_schema_version=1, state_epoch=2, source_seq=2)
    if disk:
        (tmp_path / last.blob_ref).write_bytes(b"corrupt")
    else:
        store._blobs[last.blob_ref] = b"corrupt"
    restored = verify_and_restore(store, "s", declared_schema_version=1)
    assert restored.payload == b"old" and restored.manifest == first
    with pytest.raises(RestoreFailure, match="SCHEMA_MIGRATION_FAILED"):
        verify_and_restore(store, "s", declared_schema_version=2)
    with pytest.raises(ValueError, match="stale"):
        snapshot(store, "s", payload=b"zombie", state_schema_version=1, state_epoch=1, source_seq=1)


def test_manifest_last_crash_and_metadata_validation():
    store = CrashDuringWriteStore()
    m = snapshot(store, "s", payload=b"old", state_schema_version=1, state_epoch=1, source_seq=1)
    store.arm_crash_after_blob()
    with pytest.raises(OSError):
        snapshot(store, "s", payload=b"torn", state_schema_version=1, state_epoch=2, source_seq=2)
    assert store.manifests("s") == (m,)
    store._manifests["s"] = [replace(m, byte_size=999)]
    with pytest.raises(RestoreFailure, match="STATE_UNRECOVERABLE"):
        verify_and_restore(store, "s", declared_schema_version=1)


def test_fake_engine_roundtrip_preserves_pending_bytes():
    p = load_profile(PROFILE)
    engine = FakeEngine(p.engine_capabilities, chunk_bytes=2)
    a = DuplexSessionAdapter("s", p, engine)
    a.send("input_audio_buffer.append", b"abcdef")
    a.send("input_audio_buffer.commit", b"")
    store = MemorySnapshotStore()
    a.checkpoint(store, 3)
    engine.advance_ms(100)
    a.drain()
    a.restore(store)
    engine.advance_ms(100)
    chunks = [f.payload_json for f in a.drain() if f.kind == "response.output_audio.delta"]
    assert b"".join(chunks) == b"abcdef"


def test_lead_hysteresis_and_unpausable_waste():
    p = load_profile(PROFILE)
    engine = FakeEngine(p.engine_capabilities)
    a = DuplexSessionAdapter("s", p, engine)
    assert a.on_media_lead(600_000_000) == "lead_high"
    assert not engine.sessions["s"].generating
    assert a.on_media_lead(400_000_000) == "lead_high"
    assert a.on_media_lead(100_000_000) == "nominal"
    p = p.model_copy(update={"policy": p.policy.model_copy(update={"pause_capable": False})})
    a = DuplexSessionAdapter("t", p, engine)
    assert a.on_media_lead(600_000_000) == "not_packable" and a.waste == 1
    with pytest.raises(ValueError):
        LeadHysteresis(lead_high_ns=1, lead_low_ns=2, underrun_ns=0)


def test_memory_ladder_actual_effect_and_honest_shed():
    p = load_profile(PROFILE)
    seam = MemoryLadderSeam(
        on_truncate=lambda n: n,
        on_summarize=lambda n: n,
        on_compress=lambda n: n,
        on_offload=lambda n: n // 2,
        on_recompute=lambda n: 0,
    )
    out = run_ladder(p, seam, resident_bytes=6000)
    assert out.resident_bytes == 3000 and out.offloaded_bytes == 3000
    p = p.model_copy(update={"policy": p.policy.model_copy(update={"memory_policies": []})})
    with pytest.raises(MemoryShed):
        run_ladder(p, seam, resident_bytes=6000)


class Authority:
    def __init__(self):
        self.now = 1
        self.epoch = 1
        self.fail = False

    def refresh(self, session_id, runner_id):
        if self.fail:
            raise ConnectionError("directory unreachable")
        return Lease(session_id, runner_id, self.epoch, 100)


def runner_fixture(store=None):
    p = load_profile(PROFILE)
    adapter = DuplexSessionAdapter("s", p, FakeEngine(p.engine_capabilities))
    auth = Authority()
    parks = []
    r = Runner(
        "s",
        "r",
        1,
        auth,
        adapter,
        store or MemorySnapshotStore(),
        clock=lambda: auth.now,
        park=lambda: parks.append(True),
    )
    return r, auth, parks


def test_runner_closes_before_refresh_and_after_expiry():
    r, auth, parks = runner_fixture()
    r.refresh()
    assert r.tick().lease_epoch == 1
    auth.now = 101
    with pytest.raises(RuntimeError):
        r.tick()
    assert parks and r.fenced
    auth.now = 1
    with pytest.raises(RuntimeError):
        r.refresh()


def test_runner_parks_even_when_checkpoint_fails():
    store = CrashDuringWriteStore()
    store.arm_crash_after_blob()
    r, auth, parks = runner_fixture(store)
    auth.fail = True
    with pytest.raises(OSError):
        r.refresh()
    assert r.fenced and parks


def test_runner_ack_receipts_rebind_and_fenced_ticks():
    r, auth, _ = runner_fixture()
    r.refresh()
    r.handle(
        session_pb2.Envelope(
            session_id="s",
            lease_epoch=1,
            kind="response.output_audio.delta",
            seq=2,
            session_clock_ns=20,
        )
    )
    r.handle(
        session_pb2.Envelope(
            session_id="s",
            lease_epoch=1,
            kind="playback.ack",
            playback_ack=events_pb2.PlaybackAck(
                chunk_start_seq=2, chunk_end_seq=2, played_through_clock_ns=20
            ),
        )
    )
    assert r.adapter.playback.frontier_end_seq == 2
    auth.epoch = 2
    r.rebind(2)
    assert r.tick().lease_epoch == 2
    with pytest.raises(ValueError):
        r.handle(session_pb2.Envelope(session_id="s", lease_epoch=1, kind="session.update"))


def test_sidecar_against_real_websocket_transport():
    async def run():
        seen = []

        async def engine(socket):
            async for raw in socket:
                event = json.loads(raw)
                seen.append(event)
                if event["type"] == "session.update":
                    await socket.send(
                        json.dumps(
                            {
                                "type": "session.created",
                                "session": {
                                    "id": "engine-s",
                                    "capabilities": {"supports_session_resume": True},
                                },
                            }
                        )
                    )
                elif event["type"] == "session.resume":
                    assert "autostart=0" in socket.request.path
                    await socket.send(json.dumps({"type": "session.resumed"}))

        async with serve(engine, "127.0.0.1", 0) as server:
            port = server.sockets[0].getsockname()[1]
            sidecar = Sidecar(f"ws://127.0.0.1:{port}/v1/realtime", engine_revision="v0.32.0")
            await sidecar.open({"model": "test", "playback_commit_policy": "ack_only"})
            await sidecar.acknowledge_playback(response_id="r", played_ms=40, truncate=True)
            await sidecar.resume(session_id="engine-s", resume_token="token", last_event_seq=4)
            with pytest.raises(UnsupportedCapability):
                await sidecar.checkpoint()
            with pytest.raises(UnsupportedCapability):
                await sidecar.pause()
            await sidecar.close()
        assert seen[1]["played_ms"] == 40 and seen[1]["truncate"]
        assert seen[2]["last_received_server_event_seq"] == 4

    asyncio.run(run())


def test_new_owner_snapshot_cannot_be_overwritten_by_zombie(tmp_path):
    store = FileSnapshotStore(tmp_path)
    snapshot(
        store,
        "s",
        payload=b"new-owner",
        state_schema_version=1,
        state_epoch=2,
        source_seq=10,
        lease_epoch=2,
    )
    with pytest.raises(ValueError, match="stale"):
        snapshot(
            store,
            "s",
            payload=b"zombie",
            state_schema_version=1,
            state_epoch=3,
            source_seq=11,
            lease_epoch=1,
        )
    assert verify_and_restore(store, "s", declared_schema_version=1).payload == b"new-owner"


def test_checkpoint_restores_heard_ledger(tmp_path):
    r, _, _ = runner_fixture(FileSnapshotStore(tmp_path))
    r.adapter.playback = ledger()
    r.adapter.playback.merge_ack(start_seq=2, end_seq=4, played_through_clock_ns=40)
    r.adapter.checkpoint(r.store, 8)
    r.adapter.playback = PlaybackLedger("s")
    r.adapter.restore(r.store)
    assert r.adapter.playback.frontier_end_seq == 4
    r.adapter.resume()
    assert r.adapter.playback.cancelled_remainder_seq == 7


def test_real_runner_maps_playback_and_fences_on_authority_loss():
    from semaphore_runner.sidecar import SidecarRunner

    class Wire:
        def __init__(self):
            self.session_info = {"capabilities": {"supports_audio_truncate": True}}
            self.acks = []
            self.closed = False

        async def acknowledge_playback(self, **kwargs):
            self.acks.append(kwargs)

        async def resume(self, **kwargs):
            return {"type": "session.resumed"}

        async def close(self):
            self.closed = True

    async def run():
        auth, wire = Authority(), Wire()
        r = SidecarRunner("s", "r", 1, auth, wire, clock=lambda: auth.now)
        receipt = session_pb2.Envelope(
            session_id="s",
            lease_epoch=1,
            kind="response.output_audio.delta",
            seq=2,
            session_clock_ns=20,
            payload_json=json.dumps(
                {"response_id": "resp", "metadata": {"audio_duration_ms": 40}}
            ).encode(),
        )
        await r.handle(receipt)
        await r.handle(
            session_pb2.Envelope(
                session_id="s",
                lease_epoch=1,
                kind="playback.ack",
                playback_ack=events_pb2.PlaybackAck(
                    chunk_start_seq=2, chunk_end_seq=2, played_through_clock_ns=20
                ),
            )
        )
        assert wire.acks[-1]["played_ms"] == 40
        receipt.seq, receipt.session_clock_ns = 3, 30
        receipt.payload_json = json.dumps(
            {"response_id": "resp", "metadata": {"audio_duration_ms": 80}}
        ).encode()
        await r.handle(receipt)
        auth.epoch = 2
        await r.rebind(2)
        assert wire.acks[-1] == {"response_id": "resp", "played_ms": 40, "truncate": True}
        auth.fail = True
        with pytest.raises(ConnectionError):
            await r.handle(receipt)
        assert r.fenced and wire.closed

    asyncio.run(run())
