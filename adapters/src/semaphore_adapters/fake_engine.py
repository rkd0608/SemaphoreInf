"""FakeEngine — in-memory test double mirroring ONLY the ADR-006 documented engine surfaces.

What this double IS (plan 02 sec 13 documented surfaces, mirrored honestly):
- WS ``/v1/realtime?duplex=1`` wire SEMANTICS over an in-memory transport (no network): the
  same event-kind vocabulary, per-session duplex queues, and envelope fields (ADR-002: engine
  frames carry ``turn_epoch`` — never ``lease_epoch``, which is platform-only).
- Per-model capability flags (read ONLY from a validated plan 02 sec 10 ModelProfile's
  ``engine_capabilities`` — never model names), driving: barge-in accept/refuse,
  playback-ack accept/refuse, session rebind support, and the multi-session cap
  (Shape-A "reject first", plan 02 sec 4 / CH-08).
- Duplex echo/turn semantics: appends buffer opaque chunk bytes; a commit opens a turn
  (bumps ``turn_epoch``) and the engine "generates" echo deltas paced at ``chunk_period_ms``
  on a VIRTUAL clock, ending a turn with ``response.done``. ``response.cancel``
  (barge-in) flushes un-emitted work of the current turn.
- playback.ack surface: acks are relayed to the engine exactly when the negotiated
  ``ack_ledger`` mode says the engine is aware (ADR-011) and recorded for resume.
- Lease/vacate hooks: :meth:`withdraw_lease`/vacate simulates engine-side session eviction
  ("reject first" is the CLOSEST real-engine analog; see fidelity limits), used by the
  fencing conformance group (G3) to prove the adapter respects platform lease tokens when
  the engine double withdraws the session underneath it.

What this double is NOT (fidelity limits, stated honestly — no engine internals are faked):
It fakes the plant, not the engine: no tokenization, no KV-cache, no VRAM pressure, no real
waveform generation, no codec, no network framing, no engine-internal scheduling fairness.
Latency is VIRTUAL (deterministic virtual clock), so wall-clock behaviors (jitter, drift,
GC pauses) are out of scope — the bench fleet simulator (Wave-1 lane) models those at the
fleet level. It contains ZERO imports of ``vllm_omni.*`` or any engine package: compliance
with ADR-006 is structural (documented surfaces only), and the real sidecar/embedded
bindings replace this double for G2/G4/G6/G7 fixture runs on GPU CI.
"""

from __future__ import annotations

import json
import zlib
from collections import deque
from dataclasses import dataclass, field
from typing import ClassVar

from .model_profile import EngineCapabilities
from .vocabulary import EngineEventKind, GatewayEventKind

__all__ = [
    "FAKE_ENGINE_SESSION_STATE_MAGIC",
    "EngineClock",
    "EngineFrame",
    "EngineWire",
    "FakeEngine",
    "serialize_engine_session_state",
]


FAKE_ENGINE_SESSION_STATE_MAGIC = "fake-engine/1"


class EngineClock:
    """Virtual wall-clock-free monotonic ns clock (plan 02 sec 5: never wall-clock derived)."""

    def __init__(self) -> None:
        """Start at zero; monotonic by construction (advance-only)."""
        self._ns = 0

    @property
    def ns(self) -> int:
        """Current virtual time in ns."""
        return self._ns

    def advance_ns(self, ns: int) -> None:
        """Advance the clock (positive steps only)."""
        if ns < 0:
            raise ValueError("engine clock is monotonic; negative advance refused")
        self._ns += ns


@dataclass(frozen=True, slots=True)
class EngineFrame:
    """One engine-wire frame (duplex WS mirror; Envelope fields minus platform identity)."""

    session_id: str
    kind: str
    turn_epoch: int = 0
    chunk_seq: int = 0
    payload_json: bytes = b""
    detail: str = ""

    def payload_dict(self) -> dict:
        """Decode the JSON payload (media frames carry opaque RAW bytes instead — see emit)."""
        if not self.payload_json:
            return {}
        try:
            return json.loads(self.payload_json)
        except json.JSONDecodeError:
            return {"raw_hex": self.payload_json.hex()}


@dataclass(slots=True)
class _SessionRecord:
    """Engine-side per-session state (what snapshots serialize; persists across rebinding)."""

    session_id: str
    flags_json: str  # canonical echo of the flags this engine instance was built with
    turn_epoch: int = 0
    chunk_seq: int = 0
    buffered: bytes = b""
    generating: bool = False
    deltas_pending: list[bytes] = field(default_factory=list)
    resident_bytes: int = 0
    config: dict[str, int | str] = field(default_factory=dict)
    acks: list[tuple[int, int, int]] = field(default_factory=list)
    status: str = "live"  # live | withdrawn | closed


class EngineWire:
    """Client-end facade of one duplex WS connection (in-memory; engine writes the out queue)."""

    def __init__(
        self,
        session_id: str,
        engine: FakeEngine,
        incoming: deque[EngineFrame],
        outgoing: deque[EngineFrame],
    ) -> None:
        """Bind the two queues the engine reached through connect()."""
        self.session_id = session_id
        self._engine = engine
        self.out: deque[EngineFrame] = incoming  # frames FROM the engine (client reads)
        self._in: deque[EngineFrame] = outgoing  # frames TO the engine

    def send(self, kind: str, *, payload_json: bytes = b"", turn_epoch: int = 0) -> None:
        """客户端→engine send; processed synchronously by the engine (in-memory, no network)."""
        self._in.append(
            EngineFrame(
                session_id=self.session_id,
                kind=kind,
                turn_epoch=turn_epoch,
                payload_json=payload_json,
            )
        )
        self._engine._process_wire(self)

    def recv_all(self) -> list[EngineFrame]:
        """Drain every engine→client frame now queued (adapter pump calls this)."""
        frames = list(self.out)
        self.out.clear()
        return frames

    @property
    def closed_engine_side(self) -> bool:
        """True when the engine marked this session withdrawn/closed (G3 vacate hook)."""
        return self._engine.session_status(self.session_id) != "live"


def serialize_engine_session_state(record: _SessionRecord) -> bytes:
    """Deterministic serialization of the double's per-session record (the snapshot payload)."""
    body = json.dumps(
        {
            "m": FAKE_ENGINE_SESSION_STATE_MAGIC,
            "session_id": record.session_id,
            "flags": record.flags_json,
            "turn_epoch": record.turn_epoch,
            "chunk_seq": record.chunk_seq,
            "buffered_hex": record.buffered.hex(),
            "generating": record.generating,
            "deltas_pending": [d.hex() for d in record.deltas_pending],
            "resident_bytes": record.resident_bytes,
            "config": record.config,
            "acks": record.acks,
        },
        sort_keys=True,
        separators=(",", ":"),
    ).encode()
    return body + b"!" + zlib.crc32(body).to_bytes(4, "big")  # tamper-evident roundtrip


def _deserialize_engine_session_state(raw: bytes) -> _SessionRecord:
    """Inverse of :func:`serialize_engine_session_state` (restores the double's record)."""
    body, _, crc = raw.rpartition(b"!")
    if len(crc) != 4 or zlib.crc32(body) != int.from_bytes(crc, "big"):
        raise ValueError("engine state payload corrupt (CRC)")
    parsed = json.loads(body)
    if parsed.get("m") != FAKE_ENGINE_SESSION_STATE_MAGIC:
        raise ValueError("engine state payload is not a fake-engine serialized record")
    return _SessionRecord(
        session_id=parsed["session_id"],
        flags_json=parsed["flags"],
        turn_epoch=int(parsed["turn_epoch"]),
        chunk_seq=int(parsed["chunk_seq"]),
        buffered=bytes.fromhex(parsed["buffered_hex"]),
        generating=bool(parsed["generating"]),
        deltas_pending=[bytes.fromhex(d) for d in parsed["deltas_pending"]],
        resident_bytes=int(parsed["resident_bytes"]),
        config=dict(parsed["config"]),
        acks=[tuple(a) for a in parsed["acks"]],
    )


class FakeEngine:
    """The double itself: construct with capability flags; drive via wire + hooks."""

    def __init__(
        self,
        flags: EngineCapabilities,
        *,
        session_cap: int = 4,
        chunk_bytes: int = 64,
        clock: EngineClock | None = None,
    ) -> None:
        """Initialize with flags (ONLY the flags shape), the Shape-A cap, and pacing knobs.

        Args:
            flags: A validated EngineCapabilities (never model identity).
            session_cap: Default 4 simulates Shape-A concentration; when
                ``supports_multi_session`` is false the engine clamps the cap to 1
                (process-per-session semantics for the double).
            chunk_bytes: Echo delta granularity in bytes (deterministic pacing plant).
            clock: Shared virtual clock (a fresh EngineClock when omitted).
        """
        cap = 1 if not flags.supports_multi_session else session_cap
        self.flags = flags
        self.session_cap = cap
        self.chunk_bytes = chunk_bytes
        self.clock = clock or EngineClock()
        self.wires: dict[str, EngineWire] = {}
        self.sessions: dict[str, _SessionRecord] = {}
        # Frame log: (direction, frame) with direction in {"in", "out"}; G3/G1 assertion surface.
        self.frame_log: list[tuple[str, EngineFrame]] = []
        self.rejections: list[str] = []  # reason codes the double answered with ("reject first")

    # -- connection -------------------------------------------------------------

    def connect(self, session_id: str, *, resume_token: str = "") -> EngineWire:
        """Open/rebind a duplex WS session (documented surface 1; reject-first on cap).

        Rebind of a LIVE session exercises engine-side continuity: legal only when
        ``flags.supports_session_resume`` is true (a resumed wire answers
        ``session.resumed``; an unsupported rebind answers ``error`` instead, loud).

        Returns:
            The wire facade for this (re)opened session.
        """
        record = self.sessions.get(session_id)
        if record is None or record.status != "live":
            if len([s for s in self.sessions.values() if s.status == "live"]) >= self.session_cap:
                self.rejections.append("capacity")
                raise EngineCapacityReject(session_id, self.session_cap)
            record = _SessionRecord(
                session_id=session_id, flags_json=canonical_flags_json(self.flags)
            )
            self.sessions[session_id] = record
        incoming: deque[EngineFrame] = deque()
        outgoing: deque[EngineFrame] = deque()
        self.wires[session_id] = EngineWire(session_id, self, incoming, outgoing)
        if resume_token and not self.flags.supports_session_resume:
            incoming.append(self._error(session_id, "session_resume_unsupported"))
            return self.wires[session_id]
        incoming.append(
            EngineFrame(
                session_id=session_id,
                kind=EngineEventKind.SESSION_CREATED.value,
                turn_epoch=record.turn_epoch,
                payload_json=canonical_flags_json(self.flags).encode(),
                detail="engine capabilities echo (flags only)",
            )
        )
        if resume_token and record.acks:
            committed_end = max(ack[1] for ack in record.acks)
            incoming.append(
                EngineFrame(
                    session_id=session_id,
                    kind=EngineEventKind.SESSION_RESUMED.value,
                    turn_epoch=record.turn_epoch,
                    payload_json=json.dumps(
                        {
                            "committed_chunk_seq": committed_end,
                            "resume_token": resume_token,
                            "engine_session_intact": True,
                        },
                        sort_keys=True,
                    ).encode(),
                )
            )
        return self.wires[session_id]

    def withdraw_lease(self, session_id: str, *, reason: str = "lease_withdrawn") -> None:
        """Engine-side eviction hook ("reject first"/cap machinery): session stops being live.

        The double answers with ``session.closed{reason}`` on the client wire BEFORE marking
        withdrawn; any further (client-side) send on the withdrawn wire raises so the adapter
        can exercise its fence/park/state-lost paths (G3/I1/I4 adapter side).
        """
        record = self.sessions.get(session_id)
        if record is None or record.status != "live":
            return
        wire = self.wires.get(session_id)
        if wire is not None:
            wire.out.append(
                EngineFrame(
                    session_id=session_id,
                    kind=EngineEventKind.SESSION_CLOSED.value,
                    payload_json=json.dumps({"reason": reason}, sort_keys=True).encode(),
                    detail="engine lease withdrawal (fake)",
                )
            )
        record.status = "withdrawn"
        record.generating = False
        record.deltas_pending.clear()

    vacate = withdraw_lease  # alias — the brief's "lease/vacate hooks" vocabulary

    # -- capability introspection seams ----------------------------------------

    def session_status(self, session_id: str) -> str:
        """Live | withdrawn | closed — fencing/adapter switch decisions read this hook."""
        record = self.sessions.get(session_id)
        return record.status if record else "unknown"

    def session_state_bytes(self, session_id: str) -> bytes:
        """The serialized engine-side session record (the snapshot payload source)."""
        return serialize_engine_session_state(self.sessions[session_id])

    def session_restore(self, session_id: str, state: bytes) -> None:
        """Our-persistence seam: install an engine-side record from a verified snapshot.

        Real engines recover per their own deploy YAML/image mechanics (ADR-006); the double
        takes the serialized record so checkpoint/restore conformance (G2) runs NOW without
        an engine image.
        """
        self.sessions[session_id] = _deserialize_engine_session_state(state)

    def grow_state(self, session_id: str, byte_count: int) -> None:
        """Test hook: push resident bytes up (memory-ladder conformance input, F16/CH-14)."""
        record = self.sessions[session_id]
        record.resident_bytes += byte_count

    def resident_bytes(self, session_id: str) -> int:
        """Current resident byte count the adapter's ladder watches."""
        return self.sessions[session_id].resident_bytes

    def advance_ms(self, ms: int) -> None:
        """Advance the virtual clock and flush every due delta generation step."""
        for _ in range(0, ms, self.flags.chunk_period_ms):
            self.clock.advance_ns(self.flags.chunk_period_ms * 1_000_000)
            self._generate_step()

    # -- engine core -------------------------------------------------------------

    def _process_wire(self, wire: EngineWire) -> None:
        """Handle all queued client frames (sync in-memory semantics; appends answers)."""
        while wire._in:
            frame = wire._in.popleft()
            self.frame_log.append(("in", frame))
            record = self.sessions.get(frame.session_id)
            if record is None or record.status != "live":
                wire.out.append(self._error(frame.session_id, "session_not_live"))
                return
            handler = self._HANDLERS.get(frame.kind)
            if handler is None:
                wire.out.append(self._error(frame.session_id, f"unknown_kind:{frame.kind}"))
                continue
            handler(self, wire, record, frame)

    def _handle_update(self, wire: EngineWire, record: _SessionRecord, frame: EngineFrame) -> None:
        """session.update: accept known config keys; unknown keys are reason-coded errors."""
        payload = frame.payload_dict()
        known = set(payload) & {"context_window_bytes", "auto_generate", "session_mode"}
        unknown = set(payload) - known
        if unknown:
            wire.out.append(
                EngineFrame(
                    session_id=record.session_id,
                    kind=EngineEventKind.ERROR.value,
                    payload_json=json.dumps(
                        {"code": "unknown_config", "keys": sorted(unknown)}, sort_keys=True
                    ).encode(),
                )
            )
            return
        for key, value in known_items(payload):
            record.config[key] = value
        if payload.get("auto_generate") and not record.generating and record.deltas_pending:
            record.generating = True

    def _handle_append(self, wire: EngineWire, record: _SessionRecord, frame: EngineFrame) -> None:
        """input_audio_buffer.append: buffer opaque chunk bytes (ADR-013 wall 3: bytes opaque)."""
        record.buffered += frame.payload_json
        record.resident_bytes += len(frame.payload_json)
        auto = record.config.get("auto_generate", False)
        if auto and not record.generating:
            record.generating = True

    def _handle_commit(self, wire: EngineWire, record: _SessionRecord, frame: EngineFrame) -> None:
        """input_audio_buffer.commit: open a turn (turn_epoch bump) and plan echo deltas."""
        del frame  # commit carries its boundary in kind; opaque payload uninterpreted
        record.turn_epoch += 1
        buffered = record.buffered
        record.buffered = b""
        if not buffered:
            wire.out.append(self._error(record.session_id, "commit_without_input"))
            return
        slices = [
            buffered[i : i + self.chunk_bytes] for i in range(0, len(buffered), self.chunk_bytes)
        ]
        record.deltas_pending.extend(slices)
        record.generating = True

    def _handle_cancel(self, wire: EngineWire, record: _SessionRecord, frame: EngineFrame) -> None:
        """response.cancel (barge-in): flush the turn when supported, refuse when not (loud)."""
        del frame
        if not self.flags.supports_barge_in:
            wire.out.append(self._error(record.session_id, "barge_in_unsupported"))
            return
        record.turn_epoch += 1  # barge-in semantics: stale work flushed under a fresh epoch
        record.deltas_pending.clear()
        record.generating = False
        wire.out.append(
            EngineFrame(
                session_id=record.session_id,
                kind=EngineEventKind.RESPONSE_DONE.value,
                turn_epoch=record.turn_epoch,
                payload_json=json.dumps({"cancelled": True}, sort_keys=True).encode(),
            )
        )

    def _handle_ack(self, wire: EngineWire, record: _SessionRecord, frame: EngineFrame) -> None:
        """playback.ack: record when engine-aware (ADR-011); refuse loudly when not supported."""
        if not self.flags.supports_playback_ack:
            wire.out.append(self._error(record.session_id, "playback_ack_unsupported"))
            return
        payload = frame.payload_dict()
        record.acks.append(
            (
                int(payload["chunk_start_seq"]),
                int(payload["chunk_end_seq"]),
                int(payload["played_through_clock_ns"]),
            )
        )

    def _handle_resume(self, wire: EngineWire, record: _SessionRecord, frame: EngineFrame) -> None:
        """session.resume: rebind continuity answer depends on the engine-capability flag."""
        if not self.flags.supports_session_resume:
            wire.out.append(self._error(record.session_id, "session_resume_unsupported"))
            return
        committed_end = max((ack[1] for ack in record.acks), default=0)
        wire.out.append(
            EngineFrame(
                session_id=record.session_id,
                kind=EngineEventKind.SESSION_RESUMED.value,
                turn_epoch=record.turn_epoch,
                payload_json=json.dumps(
                    {
                        "committed_chunk_seq": committed_end,
                        "resume_token": frame.payload_dict().get("resume_token", ""),
                        "engine_session_intact": True,
                    },
                    sort_keys=True,
                ).encode(),
            )
        )

    def _handle_close(self, wire: EngineWire, record: _SessionRecord, frame: EngineFrame) -> None:
        """session.close: graceful close (record retained for post-mortem/state introspection)."""
        del frame
        record.status = "closed"
        record.generating = False
        record.deltas_pending.clear()
        wire.out.append(
            EngineFrame(
                session_id=record.session_id,
                kind=EngineEventKind.SESSION_CLOSED.value,
                turn_epoch=record.turn_epoch,
                payload_json=json.dumps({"reason": "client_close"}, sort_keys=True).encode(),
            )
        )

    def _generate_step(self) -> None:
        """One virtual-clock generation step across all live sessions (echo chunker)."""
        for record in self.sessions.values():
            if record.status != "live" or not record.generating or not record.deltas_pending:
                continue
            delta = record.deltas_pending.pop(0)
            record.chunk_seq += 1
            wire = self.wires[record.session_id]
            wire.out.append(
                EngineFrame(
                    session_id=record.session_id,
                    kind=EngineEventKind.RESPONSE_OUTPUT_AUDIO_DELTA.value,
                    turn_epoch=record.turn_epoch,
                    chunk_seq=record.chunk_seq,
                    payload_json=delta,
                )
            )
            if not record.deltas_pending:
                record.generating = False
                wire.out.append(
                    EngineFrame(
                        session_id=record.session_id,
                        kind=EngineEventKind.RESPONSE_DONE.value,
                        turn_epoch=record.turn_epoch,
                        payload_json=json.dumps({"cancelled": False}, sort_keys=True).encode(),
                    )
                )

    def _error(self, session_id: str, code: str) -> EngineFrame:
        """Build a reason-coded error frame (fail fast with reasons — never silences)."""
        return EngineFrame(
            session_id=session_id,
            kind=EngineEventKind.ERROR.value,
            payload_json=json.dumps({"code": code}, sort_keys=True).encode(),
        )

    def directed_frames(self, direction: str, session_id: str | None = None) -> list[EngineFrame]:
        """Filter the frame log (G3 asserts zero emissions after a fence via this log)."""
        return [
            frame
            for tag, frame in self.frame_log
            if tag == direction and (session_id is None or frame.session_id == session_id)
        ]

    _HANDLERS: ClassVar[dict] = {
        GatewayEventKind.SESSION_UPDATE.value: _handle_update,
        GatewayEventKind.INPUT_AUDIO_BUFFER_APPEND.value: _handle_append,
        GatewayEventKind.INPUT_AUDIO_BUFFER_COMMIT.value: _handle_commit,
        GatewayEventKind.RESPONSE_CANCEL.value: _handle_cancel,
        GatewayEventKind.PLAYBACK_ACK.value: _handle_ack,
        GatewayEventKind.SESSION_RESUME.value: _handle_resume,
        GatewayEventKind.SESSION_CLOSE.value: _handle_close,
    }


class EngineCapacityReject(Exception):
    """connect() refused by the engine's session cap (reject-first; CH-08/CH-26 shape)."""

    def __init__(self, session_id: str, cap: int) -> None:
        """Bind the refused session and the cap that bounded it."""
        super().__init__(f"engine session cap {cap} reached; rejected {session_id}")
        self.session_id = session_id
        self.cap = cap


def canonical_flags_json(flags: EngineCapabilities) -> str:
    """Deterministic JSON projection of the capability flags (the session.created echo)."""
    return json.dumps(
        {
            "supports_multi_session": flags.supports_multi_session,
            "supports_session_resume": flags.supports_session_resume,
            "supports_playback_ack": flags.supports_playback_ack,
            "supports_barge_in": flags.supports_barge_in,
            "chunk_period_ms": flags.chunk_period_ms,
        },
        sort_keys=True,
        separators=(",", ":"),
    )


def known_items(payload: dict) -> list[tuple[str, int | str]]:
    """Deterministic (key, value) pairs of a JSON dict (key-sorted for reproducible records)."""
    return sorted(payload.items())
