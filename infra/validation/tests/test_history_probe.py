"""Exercise the real runner against an in-memory engine wire without cloud access."""

import asyncio
import base64

import pytest
from semaphore_adapters.sidecar import Sidecar

from infra.validation import probe


class EngineWire:
    terminate = Sidecar.terminate

    def __init__(self, *args, status="completed", **kwargs):
        self.status = status
        self.session_info = {
            "id": "native-session",
            "capabilities": {"supports_audio_truncate": True},
        }
        self.resume_token = "local-only"
        self.socket = self
        self.events = asyncio.Queue()
        self.sent = []
        self.closed = False

    async def open(self, config):
        for index in range(1, 4):
            self.events.put_nowait(
                {
                    "type": "response.output_audio.delta",
                    "response_id": "resp_1",
                    "metadata": {"audio_duration_ms": index * 1000},
                    "delta": base64.b64encode(b"audio").decode(),
                }
            )
        return self.session_info

    async def send(self, event):
        self.sent.append(event)
        if event["type"] == "session.close":
            self.events.put_nowait(
                {
                    "type": "session.closed",
                    "session_id": self.session_info["id"],
                    "resources_released": True,
                }
            )
        if event["type"] == "response.cancel":
            self.events.put_nowait({"type": "response.done", "response_id": "resp_1"})
        if event["type"] == "conversation.item.retrieve":
            self.events.put_nowait(
                {
                    "type": "conversation.item.retrieved",
                    "item": {
                        "id": "item_resp_1",
                        "role": "assistant",
                        "status": self.status,
                        "content": [],
                    },
                }
            )

    async def receive(self):
        return await self.events.get()

    async def acknowledge_playback(self, *, response_id, played_ms, truncate=False):
        self.events.put_nowait(
            {
                "type": "playback.acknowledged",
                "event": {
                    "item_id": "item_" + response_id,
                    "played_ms": played_ms,
                    "committed_ms": played_ms,
                    "truncate": truncate,
                    "history_committed": False,
                },
            }
        )

        if truncate:
            self.events.put_nowait(
                {
                    "type": "conversation.item.retrieved",
                    "item": {
                        "id": "item_resp_1",
                        "role": "assistant",
                        "status": self.status,
                        "content": [{"transcript": "premature history must not pass"}],
                    },
                }
            )

    async def resume(self, **kwargs):
        return {"type": "session.resumed"}

    async def close(self):
        self.closed = True
        self.socket = None


@pytest.mark.parametrize("status", ["completed", "cancelled"])
def test_probe_waits_for_terminal_and_inspects_target_history(monkeypatch, status):
    wire = EngineWire(status=status)
    monkeypatch.setattr(probe, "Sidecar", lambda *a, **kw: wire)
    monkeypatch.setattr(probe, "gpu_sample", lambda: [])
    result = asyncio.run(
        probe.session_probe(
            "ws://local",
            {"engine_commit": "pinned", "model": "test"},
            b"voice",
            5,
            inspect_history=True,
        )
    )
    assert result["pass"] and wire.closed
    assert result["event_counts"]["response.done"] == 1
    assert result["history_inspection"]["status"] == status
    assert result["history_reply_metadata"][0]["status"] == status
    assert result["history_reply_metadata"][0]["after_response_terminal"] is False
    assert result["history_reply_metadata"][-1]["after_response_terminal"] is True
    assert result["history_inspection"]["transcript_characters"] == 0
    assert result["history_inspection"]["exact_heard_prefix_verified"] is False
    assert [event["type"] for event in wire.sent][-3:] == [
        "response.cancel",
        "conversation.item.retrieve",
        "session.close",
    ]


@pytest.mark.parametrize(
    "change",
    [
        {"id": "other"},
        {"status": "in_progress"},
        {"status": "failed"},
        {"role": "user"},
    ],
)
def test_history_rejects_unrelated_or_unfinished_items(change):
    event = {
        "type": "conversation.item.retrieved",
        "item": {
            "id": "target",
            "status": "completed",
            "role": "assistant",
            **change,
        },
    }
    assert probe.inspected_history(event, "target") is None


def test_endurance_stops_on_first_failure(monkeypatch):
    calls = []

    async def fail(*args, **kwargs):
        calls.append(1)
        return {"pass": False}

    monkeypatch.setattr(probe, "session_probe", fail)
    result = asyncio.run(probe.endurance_probe("ws://local", {}, b"voice", 3600))
    assert not result["pass"]
    assert len(calls) == 1 and result["concurrent_sessions"] == []
