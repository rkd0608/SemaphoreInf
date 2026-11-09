"""Qualification evidence must reject approximate history and idle/recreated sessions."""

import asyncio
import base64

import pytest

from infra.validation import probe
from infra.validation.qualification import SoakEvidence, history_proof, percentile
from infra.validation.tests.test_history_probe import EngineWire


def item(text="Hello"):
    return {
        "id": "item_resp_1",
        "role": "assistant",
        "status": "cancelled",
        "content": [{"type": "output_audio", "transcript": text}],
    }


def prove(value, marks=None):
    return history_proof(
        value,
        item_id="item_resp_1",
        text="Hello unheard suffix",
        marks=marks if marks is not None else [{"audio_end_ms": 1000, "text_chars": 5}],
        heard_ms=1000,
    )


def test_exact_heard_prefix_never_uses_duration_interpolation():
    result = prove(item())
    assert result["pass"] and result["unheard_suffix_characters"] > 0
    assert not result["model_kv_context_verified"]
    assert not prove(item("Hello unheard suffix"))["pass"]
    assert not prove(item("Hell"))["pass"]
    assert not prove(item(), [])["pass"]
    assert not prove(item(), [{"audio_end_ms": 999, "text_chars": 5}])["pass"]
    assert not prove(
        item(), [{"audio_end_ms": 1000, "text_chars": 5}, {"audio_end_ms": 1000, "text_chars": 7}]
    )["pass"]
    bad = item()
    bad["content"].append({"type": "output_text", "text": "unheard suffix"})
    assert not prove(bad)["pass"]
    assert not prove({**item(), "id": "other"})["pass"]


def simulated_soak():
    evidence = SoakEvidence("one-engine-session", 3600)
    for second in range(3601):
        evidence.input(second, "one-engine-session")
        if second % 30 == 0:
            evidence.output(second)
        if second % 5 == 0:
            evidence.memory.append((second, 54000))
        assert evidence.check(second)
    return evidence


def test_only_continuous_active_measured_hour_can_pass():
    evidence = simulated_soak()
    result = evidence.report(3600)
    assert result["pass"] and result["requested_s"] == 3600
    assert result["audio_chunks"] > 100
    assert result["observed_device_used_bytes_p95"] == 54000 * 1024**2
    assert not result["packable"] and not result["per_session_allocator_reservation_verified"]
    assert not evidence.report(3599)["pass"]
    evidence.input(3601, "replacement-session")
    assert not evidence.report(3601)["pass"]


def test_idle_and_memory_growth_fail_early():
    evidence = SoakEvidence("one", 3600)
    evidence.input(0, "one")
    assert not evidence.check(91)
    evidence = simulated_soak()
    evidence.memory.append((3601, 57000))
    assert not evidence.report(3601)["pass"]
    assert "post_warmup_gpu_memory_growth" in evidence.errors


def test_percentile_preserves_actual_sample_values():
    values = [90, 10, 50]
    assert percentile(values, 0.95) == 90 and values == [90, 10, 50]
    with pytest.raises(ValueError):
        percentile([], 0.95)


class AlignedWire(EngineWire):
    async def open(self, config):
        for index, text in enumerate(["Hello", " unheard", " suffix"], 1):
            self.events.put_nowait(
                {
                    "type": "response.output_audio.delta",
                    "response_id": "resp_1",
                    "metadata": {
                        "audio_duration_ms": index * 1000,
                        "audio_text_marks": [
                            {"audio_end_ms": index * 1000, "text_chars": [5, 13, 20][index - 1]}
                        ],
                    },
                    "delta": base64.b64encode(b"audio").decode(),
                }
            )
            self.events.put_nowait(
                {
                    "type": "response.output_audio_transcript.delta",
                    "response_id": "resp_1",
                    "delta": text,
                }
            )
        return self.session_info

    async def send(self, event):
        if event["type"] == "conversation.item.retrieve":
            self.sent.append(event)
            self.events.put_nowait({"type": "conversation.item.retrieved", "item": item()})
        else:
            await super().send(event)


def test_real_runner_history_gate_requires_retrieval_after_late_full_ack(monkeypatch):
    wire = AlignedWire(status="cancelled")
    monkeypatch.setattr(probe, "Sidecar", lambda *a, **kw: wire)
    monkeypatch.setattr(probe, "gpu_sample", lambda: [])
    result = asyncio.run(
        probe.session_probe(
            "ws://local",
            {"engine_commit": "pin", "model": "test"},
            b"voice",
            5,
            inspect_history=True,
            require_history_proof=True,
        )
    )
    assert result["pass"] and result["stored_history_proof"]["pass"]
    assert result["late_ack_cannot_expand_history"] and wire.closed
    assert sum(event["type"] == "conversation.item.retrieve" for event in wire.sent) >= 2


class Clock:
    now = 0

    def __call__(self):
        return self.now


class StreamingWire(EngineWire):
    def __init__(self, clock):
        super().__init__()
        self.clock = clock
        self.open_count = 0

    async def open(self, config):
        self.open_count += 1
        self.config = config
        return self.session_info

    async def receive(self):
        if not self.events.empty():
            return await self.events.get()
        self.clock.now += 0.25
        return {
            "type": "response.output_audio.delta",
            "response_id": "resp_1",
            "metadata": {"audio_duration_ms": int(self.clock.now * 4) * 1000},
            "delta": "YQ==",
        }

    async def acknowledge_playback(self, **kwargs):
        pass


def test_continuous_soak_uses_one_open_session_with_paced_input(monkeypatch):
    clock = Clock()
    wire = StreamingWire(clock)
    monkeypatch.setattr(probe, "Sidecar", lambda *a, **kw: wire)
    monkeypatch.setattr(probe, "gpu_sample", lambda: [{"memory_used_mib": 54000}])
    result = asyncio.run(
        probe.continuous_soak(
            "ws://local",
            {"engine_commit": "pin", "model": "test"},
            b"voice",
            bytes(32000),
            5,
            clock=clock,
        )
    )
    assert result["pass"] and result["engine_session_id"] == "native-session"
    assert result["input_chunks"] == 5 and wire.open_count == 1 and wire.closed
    assert wire.config["temperature"] == 0.0
    assert "duplex_initial_user_text" not in wire.config["extra_body"]
    assert sum(event["type"] == "input_audio_buffer.commit" for event in wire.sent) == 1


def test_missing_identity_and_gaps_cannot_qualify():
    with pytest.raises(ValueError):
        SoakEvidence("", 3600)
    evidence = simulated_soak()
    evidence.sample(3620, 54000)
    assert not evidence.report(3620)["pass"]
    evidence = simulated_soak()
    evidence.input(3610, "one-engine-session")
    assert not evidence.report(3610)["pass"]


def test_observed_memory_cannot_silently_become_a_packable_profile():
    from infra.validation.qualification import observation_profile

    data = observation_profile(
        {
            "pins": {"engine_commit": "pin"},
            "soak": {"pass": True, "observed_device_used_bytes_p95": 54 * 1024**3},
            "history_gate": {"pass": True},
        }
    )
    assert data["memory"]["observed_device_used_bytes_p95"] == 54 * 1024**3
    assert not data["admission_eligible"] and not data["packable"]
    assert data["per_session_p95_reservation_bytes"] is None
    assert data["checkpoint_restore_cost_ms"] is None


def test_late_ack_restoring_unheard_suffix_fails_qualification(monkeypatch):
    class BadHistoryWire(AlignedWire):
        reads = 0

        async def send(self, event):
            if event["type"] == "conversation.item.retrieve":
                self.sent.append(event)
                self.reads += 1
                text = "Hello" if self.reads == 1 else "Hello unheard suffix"
                self.events.put_nowait({"type": "conversation.item.retrieved", "item": item(text)})
            else:
                await super().send(event)

    wire = BadHistoryWire(status="cancelled")
    monkeypatch.setattr(probe, "Sidecar", lambda *a, **kw: wire)
    monkeypatch.setattr(probe, "gpu_sample", lambda: [])
    result = asyncio.run(
        probe.session_probe(
            "ws://local",
            {"engine_commit": "pin", "model": "test"},
            b"voice",
            5,
            inspect_history=True,
            require_history_proof=True,
        )
    )
    assert not result["pass"] and wire.closed
    assert "heard_prefix_mismatch" in result["errors"]


def test_lost_native_close_ack_cannot_pass_history_or_soak(monkeypatch):
    async def unconfirmed(**kwargs):
        raise RuntimeError("native_close_unconfirmed")

    wire = AlignedWire(status="cancelled")
    wire.terminate = unconfirmed
    monkeypatch.setattr(probe, "Sidecar", lambda *a, **kw: wire)
    monkeypatch.setattr(probe, "gpu_sample", lambda: [{"memory_used_mib": 54000}])
    history = asyncio.run(
        probe.session_probe(
            "ws://local",
            {"engine_commit": "pin", "model": "test"},
            b"voice",
            5,
            inspect_history=True,
            require_history_proof=True,
        )
    )
    assert history["stored_history_proof"]["pass"]
    assert not history["pass"] and not history["native_release_confirmed"] and wire.closed
    clock = Clock()
    wire = StreamingWire(clock)
    wire.terminate = unconfirmed
    soak = asyncio.run(
        probe.continuous_soak(
            "ws://local",
            {"engine_commit": "pin", "model": "test"},
            b"voice",
            bytes(32000),
            5,
            clock=clock,
        )
    )
    assert soak["elapsed_s"] >= 5
    assert not soak["pass"] and not soak["native_release_confirmed"] and wire.closed


def test_question_fixture_verification_preserves_partial_final_second():
    import hashlib
    import io
    import wave

    from infra.validation.qualification import decode_stimulus

    pcm = b"\x12\x34" * 16001
    output = io.BytesIO()
    with wave.open(output, "wb") as target:
        target.setnchannels(1)
        target.setsampwidth(2)
        target.setframerate(16000)
        target.writeframes(pcm)
    encoded = output.getvalue()
    padded, metadata = decode_stimulus(encoded, hashlib.sha256(encoded).hexdigest())
    assert len(padded) == 64000 and padded[: len(pcm)] == pcm
    assert padded[len(pcm) :] == bytes(64000 - len(pcm))
    assert metadata["unpadded_bytes"] == len(pcm)
    with pytest.raises(ValueError, match="SHA256"):
        decode_stimulus(encoded, "0" * 64)


def test_host_ram_guard_stops_before_a_cgroup_limit_kill():
    evidence = SoakEvidence("session", 3600)
    evidence.sample(0, 55000, {"used_bytes": 94, "limit_bytes": 100})
    assert not evidence.errors
    evidence.sample(5, 55000, {"used_bytes": 95, "limit_bytes": 100})
    assert "host_memory_near_limit" in evidence.errors
    assert evidence.report(5)["host_memory_peak_bytes"] == 95


def test_continuous_soak_opens_a_package_template_exactly_as_declared(monkeypatch):
    clock = Clock()
    wire = StreamingWire(clock)
    monkeypatch.setattr(probe, "Sidecar", lambda *a, **kw: wire)
    monkeypatch.setattr(probe, "gpu_sample", lambda: [{"memory_used_mib": 54000}])
    template = {
        "model": "org/model",
        "modalities": ["audio", "text"],
        "turn_detection": None,
        "playback_commit_policy": "ack_only",
    }
    result = asyncio.run(
        probe.continuous_soak(
            "ws://local",
            {"engine_commit": "pin", "model": "test"},
            b"",
            bytes(32000),
            5,
            clock=clock,
            config=template,
        )
    )
    assert result["pass"] and wire.config == template and wire.config is not template
    assert "ref_audio" not in wire.config and "extra_body" not in wire.config
