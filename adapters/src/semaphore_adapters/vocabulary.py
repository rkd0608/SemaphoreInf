"""Canonical event-kind vocabulary (plan 02 sec 7/13, ADR-013 wall 1).

Rules enforced here and by the conformance G1 group:
- One vocabulary only: OpenAI-Realtime-aligned event kinds plus the typed platform extensions
  (``session.resumed``, ``session.state_lost``, ``session.taken_over`` — ADR-013 wall 1). No
  third vocabulary is invented anywhere, and every emitted/accepted kind must be a member below.
- Engine-side frames mirror the documented vLLM-Omni duplex wire (plan 02 sec 13, ADR-006):
  WS ``/v1/realtime?duplex=1`` semantics. The same engine kinds grow the platform vocabulary
  outward; capability negotiation decides which of them an adapter may use (flags only).
- The gateway mints the client-facing vendor JSON from the typed Envelope (ADR-013 wall 1);
  media chunk bytes stay opaque (``payload_json``), ADR-013 wall 3.
"""

from enum import StrEnum

__all__ = [
    "ALL_KINDS",
    "MIRRORED_PLATFORM_KINDS",
    "EngineEventKind",
    "GatewayEventKind",
    "PlatformEventKind",
    "dupe_check",
]


class StrVocabulary(StrEnum):
    """Base for kind enums; string values are the wire names (OpenAI-aligned, no renames)."""


class GatewayEventKind(StrEnum):
    """Event kinds the adapter accepts inbound from the gateway (client-facing semantics)."""

    SESSION_UPDATE = "session.update"
    INPUT_AUDIO_BUFFER_APPEND = "input_audio_buffer.append"
    INPUT_AUDIO_BUFFER_COMMIT = "input_audio_buffer.commit"
    INPUT_AUDIO_BUFFER_CLEAR = "input_audio_buffer.clear"
    RESPONSE_CANCEL = "response.cancel"
    PLAYBACK_ACK = "playback.ack"
    SESSION_RESUME = "session.resume"
    SESSION_CLOSE = "session.close"


class EngineEventKind(StrEnum):
    """Event kinds across the engine duplex wire (documented vLLM-Omni surfaces, plan 02 sec 13).

    Client->engine frames reuse the gateway kinds (mirrored outward per ADR-006); engine->client
    kinds are listed here. ``session.reject`` is the Shape-A "reject first" answer (plan 02 sec 4)
    and carries a capacity reason; ``error`` carries reason-coded detail (never silent).
    """

    SESSION_CREATED = "session.created"
    SESSION_RESUMED = "session.resumed"
    SESSION_REJECT = "session.reject"
    SESSION_CLOSED = "session.closed"
    RESPONSE_OUTPUT_AUDIO_DELTA = "response.output_audio.delta"
    RESPONSE_DONE = "response.done"
    ERROR = "error"


class PlatformEventKind(StrEnum):
    """The typed platform extensions (ADR-013 wall 1; events.proto oneof payloads)."""

    SESSION_RESUMED = "session.resumed"
    SESSION_STATE_LOST = "session.state_lost"
    SESSION_TAKEN_OVER = "session.taken_over"


ALL_KINDS: frozenset[str] = frozenset(
    {kind.value for kind in (*GatewayEventKind, *EngineEventKind, *PlatformEventKind)}
)

# Platform extension kind names that the engine duplex wire mirrors by design (plan 02 sec 13:
# "we mirror the engine's OpenAI-Realtime event vocabulary outward"). Same wire name, two
# boundaries: engine->adapter carries the engine's committed-range answer; gateway->client (typed
# ResumeAccepted oneof payload) carries the platform's accepted resume. Anything OUTSIDE this
# allowlist colliding between enums is a vocabulary-drift failure, detected at import time.
MIRRORED_PLATFORM_KINDS: frozenset[str] = frozenset({PlatformEventKind.SESSION_RESUMED.value})


def dupe_check() -> None:
    """Fail fast at import when kind enums drift: collisions must be documented mirrors only."""
    renamed = {kind.value: kind.name for kind in (*GatewayEventKind, *EngineEventKind)}
    for kind in PlatformEventKind:
        if kind.value in renamed and kind.value not in MIRRORED_PLATFORM_KINDS:
            raise ValueError(
                f"platform extension kind {kind.value} collides with "
                f"{renamed[kind.value]} - platform extensions are oneof-payload backed and "
                "must not double as plain kinds (events.proto; ADR-013 wall 1)"
            )


dupe_check()
