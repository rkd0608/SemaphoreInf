"""Compatibility imports from the generated protocol; no handwritten contract mirror."""

from semaphore.session.v0.events_pb2 import (
    PlaybackAck as PlaybackAckPayload,
)
from semaphore.session.v0.events_pb2 import (
    RejectionReason,
    StateLossReason,
)
from semaphore.session.v0.events_pb2 import (
    ResumeAccepted as ResumeAcceptedPayload,
)
from semaphore.session.v0.events_pb2 import (
    ResumeRequest as ResumeRequestPayload,
)
from semaphore.session.v0.events_pb2 import (
    SessionTakenOver as SessionTakenOverPayload,
)
from semaphore.session.v0.events_pb2 import (
    StateLost as StateLostPayload,
)
from semaphore.session.v0.session_pb2 import Envelope as EnvelopeData

__all__ = [
    "EnvelopeData",
    "PlaybackAckPayload",
    "RejectionReason",
    "ResumeAcceptedPayload",
    "ResumeRequestPayload",
    "SessionTakenOverPayload",
    "StateLossReason",
    "StateLostPayload",
]
