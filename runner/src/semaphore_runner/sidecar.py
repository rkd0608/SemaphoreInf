"""Real-engine runner path over generated envelopes and the documented duplex wire."""

import hashlib
import json

from semaphore.session.v0.session_pb2 import Envelope
from semaphore_adapters.playback import PlaybackLedger
from semaphore_adapters.sidecar import Sidecar, UnsupportedCapability

from .lease import LeaseClient


class SidecarRunner:
    """Fence each engine emission; map platform output receipts to actual engine audio time."""

    def __init__(
        self,
        session_id: str,
        runner_id: str,
        epoch: int,
        leases: LeaseClient,
        sidecar: Sidecar,
        *,
        clock,
        strict_receipts: bool = False,
    ) -> None:
        """Keep platform and engine identities/cursors separate."""
        self.session_id, self.runner_id, self.epoch = session_id, runner_id, epoch
        self.leases, self.sidecar, self.clock = leases, sidecar, clock
        self.playback = PlaybackLedger(session_id)
        self.output: dict[int, tuple[str, int]] = {}
        self.generated_ms: dict[str, int] = {}
        self.heard_ms: dict[str, int] = {}
        self.fenced = False
        self.engine_seq = 0
        self.engine_session_id = ""
        self.resume_token = ""
        self.strict_receipts = strict_receipts
        self.pending_receipts: dict[int, tuple[str, str]] = {}
        self.completed_responses: set[str] = set()
        self.pending_events: dict[int, tuple[str, str]] = {}
        self.acknowledged_engine_seq = 0
        self.last_emission_seq = 0
        self.last_emission_clock_ns = 0

    async def _confirm(self, expected: int | None = None) -> None:
        if self.fenced:
            raise RuntimeError("runner_fenced")
        try:
            lease = self.leases.refresh(self.session_id, self.runner_id)
            if (
                lease.epoch != (self.epoch if expected is None else expected)
                or lease.session_id != self.session_id
                or lease.runner_id != self.runner_id
                or lease.deadline_ns <= self.clock()
            ):
                raise RuntimeError("lease_unconfirmed")
        except Exception:
            self.fenced = True
            await self.sidecar.close()
            raise

    async def open(self, session: dict) -> None:
        """Open the real engine only after directory confirmation."""
        await self._confirm()
        info = await self.sidecar.open(session)
        self.engine_session_id = info.get("id", "")
        if (
            not isinstance(self.engine_session_id, str)
            or not 0 < len(self.engine_session_id) <= 256
        ):
            self.fenced = True
            await self.sidecar.close()
            raise RuntimeError("native_session_identity_missing")
        self.resume_token = self.sidecar.resume_token

    async def next_output(self) -> Envelope:
        """Receive engine JSON, then reconfirm authority before exposing the event."""
        while True:
            event = await self.sidecar.receive()
            await self._confirm()
            seq = event.get("server_event_seq", 0)
            if type(seq) is not int or seq < 0:
                raise ValueError("invalid_engine_event_sequence")
            if seq and seq <= self.engine_seq:
                continue  # Journal replay is at-least-once; never expose duplicates as new output.
            if self.strict_receipts and seq and self.engine_seq and seq != self.engine_seq + 1:
                raise RuntimeError("engine_event_sequence_gap")
            if self.strict_receipts and event["type"] in {
                "session.resync_required",
                "session.expired",
                "session.replaced",
                "session.closed",
            }:
                raise RuntimeError("native_session_state_lost")
            if seq:
                if len(self.pending_events) >= 1024:
                    raise RuntimeError("native_event_receipt_limit")
                self.pending_events[seq] = (event["type"], self._event_digest(event))
            if self.strict_receipts and event["type"] == "response.output_audio.delta":
                response, duration = self._audio_identity(event)
                if seq < 1 or len(self.pending_receipts) >= 1024:
                    raise RuntimeError("unreceipted_output_limit")
                if response not in self.generated_ms and len(self.generated_ms) >= 128:
                    raise RuntimeError("unacknowledged_response_limit")
                if duration < self.generated_ms.get(response, 0):
                    raise ValueError("engine_audio_duration_regressed")
                self.generated_ms[response] = duration
                self.pending_receipts[seq] = (response, self._event_digest(event))
            if self.strict_receipts and event["type"] == "response.done":
                response = event.get("response_id") or event.get("response", {}).get("id")
                if response in self.generated_ms:
                    self.completed_responses.add(response)
                    self._prune()
            self.engine_seq = max(self.engine_seq, seq)
            return Envelope(
                session_id=self.session_id,
                lease_epoch=self.epoch,
                kind=event["type"],
                payload_json=json.dumps(event).encode(),
            )

    def _check_receipt(self, env: Envelope) -> int:
        if env.session_id != self.session_id or env.lease_epoch != self.epoch:
            raise ValueError("stale_output_receipt")
        event = json.loads(env.payload_json)
        seq = event.get("server_event_seq", 0)
        if type(seq) is not int or seq < 0 or event.get("type") != env.kind:
            raise ValueError("invalid_native_event_receipt")
        if seq and (
            self.pending_events.get(seq) != (env.kind, self._event_digest(event))
            or next(iter(self.pending_events), None) != seq
        ):
            raise ValueError("native_event_receipt_not_next_generated_output")
        return seq

    async def acknowledge_event(self, env: Envelope) -> None:
        """Trim only verified consumed native events, without advancing heard playback.

        Probe callers are the final consumer. Production callers use confirm_emission
        after the authenticated gateway accepts output. Neither is durable host recovery.
        """
        await self._confirm()
        seq = self._check_receipt(env)
        if seq:
            await self.sidecar.send({"type": "session.event_ack", "server_event_seq": seq})
            await self._confirm()
            del self.pending_events[seq]
            self.acknowledged_engine_seq = seq

    async def confirm_emission(self, env: Envelope) -> None:
        """Bind a stamped gateway receipt to native output, then acknowledge its journal."""
        await self._confirm()
        if env.seq <= self.last_emission_seq or env.session_clock_ns < self.last_emission_clock_ns:
            raise ValueError("nonmonotone_output_receipt")
        self._check_receipt(env)
        if env.kind == "response.output_audio.delta":
            self.record_output(env)
        await self.acknowledge_event(env)
        self.last_emission_seq = env.seq
        self.last_emission_clock_ns = env.session_clock_ns

    def record_output(self, env: Envelope) -> None:
        """Bind gateway sequence receipts to engine response audio durations."""
        if env.session_id != self.session_id or env.lease_epoch != self.epoch:
            raise ValueError("stale_output_receipt")
        event = json.loads(env.payload_json)
        response_id, duration = self._audio_identity(event)
        if self.strict_receipts:
            native_seq = event.get("server_event_seq")
            expected = self.pending_receipts.get(native_seq)
            if expected != (response_id, self._event_digest(event)):
                raise ValueError("output_receipt_not_generated_by_engine")
            if len(self.output) >= 1024 or len(self.playback.emitted_chunks) >= 1025:
                raise RuntimeError("unacknowledged_output_limit")
        # v0.32.0 realtime metadata.audio_duration_ms is a cumulative response cursor,
        # not a delta. Summing 800, 1800, 2800 would falsely acknowledge 5400 ms.
        if not self.strict_receipts and duration < self.generated_ms.get(response_id, 0):
            raise ValueError("engine_audio_duration_regressed")
        total = duration
        if not self.strict_receipts:
            self.generated_ms[response_id] = total
        self.output[env.seq] = (response_id, int(total))
        self.playback.record_emission(
            chunk_index=len(self.output),
            start_seq=env.seq,
            end_seq=env.seq,
            emitted_clock_ns=env.session_clock_ns,
            byte_length=len(env.payload_json),
        )
        if self.strict_receipts:
            del self.pending_receipts[native_seq]

    @staticmethod
    def _event_digest(event: dict) -> str:
        return hashlib.sha256(
            json.dumps(event, sort_keys=True, separators=(",", ":")).encode()
        ).hexdigest()

    @staticmethod
    def _audio_identity(event: dict) -> tuple[str, int]:
        response_id = event.get("response_id")
        duration = event.get("metadata", {}).get("audio_duration_ms")
        if (
            not isinstance(response_id, str)
            or not response_id
            or len(response_id) > 256
            or type(duration) is not int
            or not 0 <= duration < 2**63
        ):
            raise UnsupportedCapability("engine_audio_duration_mapping_unavailable")
        return response_id, duration

    def _prune(self) -> None:
        frontier = self.playback.frontier_end_seq
        self.output = {seq: value for seq, value in self.output.items() if seq > frontier}
        self.playback.compact()
        pending = {response for response, _ in self.pending_receipts.values()}
        for response in tuple(self.completed_responses):
            if response not in pending and self.heard_ms.get(response, 0) >= self.generated_ms.get(
                response, 0
            ):
                self.completed_responses.remove(response)
                self.generated_ms.pop(response, None)
                self.heard_ms.pop(response, None)

    async def handle(self, env: Envelope) -> None:
        """Translate typed heard-content acks; media/control payloads remain opaque JSON."""
        await self._confirm()
        if env.session_id != self.session_id or env.lease_epoch != self.epoch:
            raise ValueError("stale_or_wrong_session")
        if env.kind == "response.output_audio.delta":
            self.record_output(env)
        elif env.WhichOneof("platform_event") == "playback_ack":
            ack = env.playback_ack
            self.playback.merge_ack(
                start_seq=ack.chunk_start_seq,
                end_seq=ack.chunk_end_seq,
                played_through_clock_ns=ack.played_through_clock_ns,
            )
            frontier = self.playback.frontier_end_seq
            for seq, (response_id, played_ms) in self.output.items():
                if seq <= frontier and played_ms > self.heard_ms.get(response_id, 0):
                    await self.sidecar.acknowledge_playback(
                        response_id=response_id, played_ms=played_ms
                    )
                    self.heard_ms[response_id] = played_ms
            if self.strict_receipts:
                self._prune()
        else:
            event = json.loads(env.payload_json)
            event["type"] = env.kind
            await self.sidecar.send(event)

    async def rebind(self, epoch: int) -> None:
        """Resume the engine, then explicitly truncate every unheard response remainder."""
        if epoch <= self.epoch:
            raise ValueError("epoch_must_advance")
        if self.strict_receipts and (self.pending_receipts or self.pending_events):
            raise RuntimeError("rebind_unreceipted_output_gap")
        await self._confirm(expected=epoch)
        caps = self.sidecar.session_info.get("capabilities", {})
        unheard = [
            r for r, generated in self.generated_ms.items() if generated > self.heard_ms.get(r, 0)
        ]
        if unheard and not caps.get("supports_audio_truncate", False):
            self.fenced = True
            await self.sidecar.close()
            raise UnsupportedCapability("heard_history_truncation_unsupported")
        await self.sidecar.resume(
            session_id=self.engine_session_id,
            resume_token=self.resume_token,
            last_event_seq=self.acknowledged_engine_seq
            if self.strict_receipts
            else self.engine_seq,
        )
        for response_id in unheard:
            await self.sidecar.acknowledge_playback(
                response_id=response_id, played_ms=self.heard_ms.get(response_id, 0), truncate=True
            )
        self.playback.mark_remainder_cancelled()
        self.resume_token = getattr(self.sidecar, "resume_token", self.resume_token)
        self.epoch = epoch
