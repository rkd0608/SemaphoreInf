"""Lease-fenced runner core shared by local integration and process supervision."""

import json
import time
from collections.abc import Callable

from google.protobuf.json_format import MessageToJson
from semaphore.metering.v0.tick_pb2 import SessionProgress
from semaphore.session.v0.session_pb2 import Envelope
from semaphore_adapters.adapter import DuplexSessionAdapter
from semaphore_adapters.checkpoint import SnapshotStore

from .lease import Lease, LeaseClient  # noqa: F401 -- compatibility for local test callers


class Runner:
    """Emit output/ticks only after a successful refresh and before the confirmed deadline."""

    def __init__(
        self,
        session_id: str,
        runner_id: str,
        epoch: int,
        leases: LeaseClient,
        adapter: DuplexSessionAdapter,
        store: SnapshotStore,
        *,
        clock: Callable[[], int] = time.monotonic_ns,
        park: Callable[[], None] = lambda: None,
    ) -> None:
        """Start closed until authority confirms the supplied epoch."""
        self.session_id, self.runner_id, self.epoch = session_id, runner_id, epoch
        self.leases, self.adapter, self.store = leases, adapter, store
        self.adapter.lease_epoch = epoch
        self.clock, self.park = clock, park
        self.deadline_ns = 0
        self.fenced = False
        self.reason = "not_refreshed"
        self.source_seq = 0
        self.tick_seq = 0
        self.last_tick_ns: int | None = None

    def refresh(self) -> None:
        """Refresh before work; any mismatch/expiry fences permanently and parks."""
        if self.fenced:
            raise RuntimeError("runner_fenced")
        try:
            lease = self.leases.refresh(self.session_id, self.runner_id)
            if (
                lease.session_id != self.session_id
                or lease.runner_id != self.runner_id
                or lease.epoch != self.epoch
                or lease.deadline_ns <= self.clock()
            ):
                raise RuntimeError("lease_mismatch_or_expired")
            self.deadline_ns = lease.deadline_ns
            if self.last_tick_ns is None:
                self.last_tick_ns = self.clock()
        except Exception:
            self.fence("lease_refresh_failed")
            raise

    def admit(self) -> None:
        """Check the monotonic deadline immediately before each output or tick."""
        if self.fenced or self.deadline_ns <= self.clock():
            if not self.fenced:
                self.fence("lease_expired")
            raise RuntimeError("runner_fenced")

    def fence(self, reason: str) -> None:
        """Close emissions first, checkpoint if safe, and park even if checkpoint fails."""
        self.fenced, self.reason = True, reason
        self.adapter.fenced = True
        try:
            self.adapter.checkpoint(self.store, self.source_seq)
        finally:
            self.park()

    def restore(self) -> None:
        """Restore only after confirming the new owner; retain the snapshot's source cursor."""
        self.refresh()
        manifest = self.adapter.restore(self.store)
        self.source_seq = manifest.source_seq
        self.adapter.resume()

    def rebind(self, epoch: int) -> None:
        """Only authority-confirmed ownership may change the epoch of an intact runner."""
        if self.fenced or epoch <= self.epoch:
            raise RuntimeError("runner_rebind_refused")
        lease = self.leases.refresh(self.session_id, self.runner_id)
        if (
            lease.epoch != epoch
            or lease.deadline_ns <= self.clock()
            or lease.session_id != self.session_id
            or lease.runner_id != self.runner_id
        ):
            self.fence("rebind_unconfirmed")
            raise RuntimeError("runner_rebind_unconfirmed")
        self.adapter.resume()
        self.epoch, self.deadline_ns = epoch, lease.deadline_ns
        self.adapter.lease_epoch = epoch

    def handle(self, env: Envelope) -> list[Envelope]:
        """Consume generated envelopes, including gateway-stamped output receipts and acks."""
        self.refresh()
        if env.session_id != self.session_id or env.lease_epoch != self.epoch:
            raise ValueError("stale_or_wrong_session")
        self.source_seq = max(self.source_seq, env.seq)
        if env.kind == "response.output_audio.delta":
            self.adapter.playback.record_emission(
                chunk_index=len(self.adapter.playback.emitted_chunks),
                start_seq=env.seq,
                end_seq=env.seq,
                emitted_clock_ns=env.session_clock_ns,
                byte_length=len(env.payload_json),
            )
            return []
        if env.WhichOneof("platform_event") == "playback_ack":
            ack = env.playback_ack
            self.adapter.acknowledge(
                ack.chunk_start_seq, ack.chunk_end_seq, ack.played_through_clock_ns
            )
        else:
            self.adapter.send(env.kind, env.payload_json)
        return self.drain()

    def drain(self) -> list[Envelope]:
        """Delegate sequence/clock stamping to the gateway; keep engine turn epochs opaque."""
        import base64

        output = []
        for frame in self.adapter.drain():
            self.admit()
            try:
                payload = json.loads(frame.payload_json) if frame.payload_json else {}
            except (ValueError, UnicodeDecodeError):
                payload = {"delta": base64.b64encode(frame.payload_json).decode()}
            if not isinstance(payload, dict):
                payload = {"data": payload}
            payload["turn_epoch"] = frame.turn_epoch
            output.append(
                Envelope(
                    session_id=self.session_id,
                    lease_epoch=self.epoch,
                    kind=frame.kind,
                    payload_json=json.dumps(payload).encode(),
                )
            )
        return output

    def tick(self) -> Envelope:
        """Emit elapsed active time with a unique interval key; never bill while fenced."""
        self.admit()
        now = self.clock()
        elapsed = 0 if self.last_tick_ns is None else (now - self.last_tick_ns) / 1e9
        if elapsed < 0:
            raise RuntimeError("monotonic_clock_regressed")
        self.last_tick_ns = now
        self.tick_seq += 1
        tick = SessionProgress(
            session_id=self.session_id,
            lease_epoch=self.epoch,
            kind="active_seconds",
            seq_start=self.tick_seq,
            seq_end=self.tick_seq,
            value=elapsed,
        )
        return Envelope(
            session_id=self.session_id,
            lease_epoch=self.epoch,
            kind="session_progress",
            payload_json=MessageToJson(tick).encode(),
        )
