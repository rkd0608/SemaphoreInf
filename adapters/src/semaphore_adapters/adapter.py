"""Capability-driven fake-engine adapter used by the executable conformance suite."""

import json

from .checkpoint import SnapshotManifest, SnapshotStore, snapshot, verify_and_restore
from .fake_engine import FakeEngine
from .lead import LeadHysteresis, LeadState
from .model_profile import CheckpointBoundary, ModelProfile
from .negotiation import can_checkpoint_at, negotiate
from .playback import PlaybackLedger


class DuplexSessionAdapter:
    """Host one fake engine session without claiming real model state support."""

    def __init__(self, session_id: str, profile: ModelProfile, engine: FakeEngine) -> None:
        """Open the engine and initialize independent playback/backpressure state."""
        self.session_id = session_id
        self.profile = profile
        self.engine = engine
        self.negotiated = negotiate(profile)
        self.wire = engine.connect(session_id)
        self.playback = PlaybackLedger(session_id)
        self.fenced = False
        self.waste = 0
        self.state_epoch = 0
        self.lease_epoch = 1
        self.lead = LeadHysteresis(lead_high_ns=500_000_000, lead_low_ns=200_000_000, underrun_ns=0)

    def send(self, kind: str, payload: bytes) -> None:
        """Reject traffic after fencing or engine eviction."""
        if self.fenced or self.wire.closed_engine_side:
            self.fenced = True
            raise RuntimeError("adapter_fenced")
        self.wire.send(kind, payload_json=payload)

    def drain(self) -> list:
        """Return engine output only while the adapter still owns its session."""
        if self.fenced or self.wire.closed_engine_side:
            self.fenced = True
            return []
        return self.wire.recv_all()

    def on_media_lead(self, lead_ns: int) -> str:
        """Pause fake generation at high lead; unpausable profiles record waste."""
        transition = self.lead.observe(lead_ns)
        if not transition.changed:
            return transition.state.value
        if not self.profile.policy.pause_capable:
            if transition.state is LeadState.LEAD_HIGH:
                self.waste += 1
            return "not_packable"
        self.engine.sessions[self.session_id].generating = (
            transition.state is not LeadState.LEAD_HIGH
        )
        return transition.state.value

    def checkpoint(
        self,
        store: SnapshotStore,
        source_seq: int,
        boundary: CheckpointBoundary = CheckpointBoundary.PAUSE_ONLY,
    ) -> None:
        """Export fake state only at a declared safe boundary."""
        if not can_checkpoint_at(self.profile, boundary):
            raise RuntimeError("checkpoint_boundary_unsupported")
        previous = store.manifests(self.session_id)
        next_epoch = max(self.state_epoch, previous[-1].state_epoch if previous else 0) + 1
        payload = json.dumps(
            {
                "engine_hex": self.engine.session_state_bytes(self.session_id).hex(),
                "playback": self.playback.export_state(),
            }
        ).encode()
        snapshot(
            store,
            self.session_id,
            payload=payload,
            state_schema_version=self.profile.persistence.state_schema_version,
            state_epoch=next_epoch,
            source_seq=source_seq,
            lease_epoch=self.lease_epoch,
        )
        self.state_epoch = next_epoch

    def restore(self, store: SnapshotStore) -> SnapshotManifest:
        """Restore verified fake state; real engines require separate hooks."""
        restored = verify_and_restore(
            store,
            self.session_id,
            declared_schema_version=self.profile.persistence.state_schema_version,
        )
        payload = json.loads(restored.payload)
        self.engine.session_restore(self.session_id, bytes.fromhex(payload["engine_hex"]))
        self.playback = PlaybackLedger.from_state(self.session_id, payload["playback"])
        self.state_epoch = restored.manifest.state_epoch
        self.wire = self.engine.connect(self.session_id)
        return restored.manifest

    def resume(self) -> None:
        """Cancel unheard work before retaining only the committed fake history."""
        if not self.negotiated.resume_legal.enabled:
            raise RuntimeError("session_state_unrecoverable")
        self.engine.sessions[self.session_id].deltas_pending.clear()
        self.engine.sessions[self.session_id].generating = False
        self.playback.mark_remainder_cancelled()

    def acknowledge(self, start: int, end: int, clock_ns: int) -> None:
        """Merge a typed platform ack; fake wire mapping is explicitly fake-only."""
        self.playback.merge_ack(start_seq=start, end_seq=end, played_through_clock_ns=clock_ns)
        if self.profile.engine_capabilities.supports_playback_ack:
            self.send(
                "playback.ack",
                json.dumps(
                    {
                        "chunk_start_seq": start,
                        "chunk_end_seq": end,
                        "played_through_clock_ns": clock_ns,
                    }
                ).encode(),
            )
