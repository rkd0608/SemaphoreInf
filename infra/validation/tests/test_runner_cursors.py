"""The pinned engine reports cumulative durations and at-least-once replay cursors."""

import asyncio
import json

import pytest
from semaphore.session.v0.session_pb2 import Envelope
from semaphore_adapters.sidecar import UnsupportedCapability
from semaphore_runner.sidecar import SidecarRunner

from infra.validation.probe import ProbeAuthority


def runner(wire):
    return SidecarRunner("s", "r", 1, ProbeAuthority(), wire, clock=lambda: 0)


def receipt(seq, duration):
    return Envelope(
        session_id="s",
        lease_epoch=1,
        seq=seq,
        session_clock_ns=seq,
        payload_json=json.dumps(
            {"response_id": "response", "metadata": {"audio_duration_ms": duration}}
        ).encode(),
    )


def test_cumulative_duration_never_double_counts_audio():
    value = runner(None)
    for seq, duration in enumerate([800, 1800, 2800], 1):
        value.record_output(receipt(seq, duration))
    assert value.generated_ms == {"response": 2800}
    assert value.output[1] == ("response", 800)
    assert value.output[3] == ("response", 2800)
    with pytest.raises(ValueError, match="regressed"):
        value.record_output(receipt(4, 1800))
    assert value.generated_ms["response"] == 2800
    for invalid in [True, -1, 1.5, 2**63, None]:
        with pytest.raises(UnsupportedCapability):
            value.record_output(receipt(4, invalid))


def test_journal_replay_deduplicates_before_assigning_new_platform_output():
    class Wire:
        def __init__(self):
            self.events = iter([1, 1, 2])

        async def receive(self):
            return {"type": "response.listen", "server_event_seq": next(self.events)}

    async def run():
        value = runner(Wire())
        first, second = await value.next_output(), await value.next_output()
        assert json.loads(first.payload_json)["server_event_seq"] == 1
        assert json.loads(second.payload_json)["server_event_seq"] == 2
        assert value.engine_seq == 2

    asyncio.run(run())
