"""The barrier frontier must count accepted model output, not config observations."""

import json
import threading
from collections import deque
from types import SimpleNamespace
from unittest.mock import Mock

import pytest

from infra.engine.tests.test_quiesce import source_methods


class Event:
    type = "response.listen"

    def to_realtime(self):
        return {"type": self.type}


class Audio(Event):
    type, delta = "response.output_audio.delta", "AA=="


class Error(Event):
    type, related_event_id = "error", ""


class Done(Event):
    type = "response.done"


class Updated(Event):
    type, session = "session.updated", {}


class Closed(Event):
    type = "session.closed"


def test_native_delivery_frontier_counts_only_accepted_model_events(source):
    cls = source_methods(
        source,
        "vllm_omni/engine/duplex/delivery.py",
        "DuplexOutputBuffer",
        {"__init__", "put", "accepted_model_output_seq", "observation_seq"},
        {
            "json": json,
            "threading": threading,
            "deque": deque,
            "_PendingEvent": SimpleNamespace,
            "SessionClosed": Closed,
            "AudioDelta": Audio,
            "ErrorEvent": Error,
            "ResponseDone": Done,
            "SessionUpdated": Updated,
            "MODEL_OUTPUT_EVENTS": {Audio.type, Done.type, Event.type},
            "DuplexOutputOverflowError": RuntimeError,
        },
    )
    output = cls(max_bytes=65536, max_events=1)
    output._notify = Mock()
    assert output.put(Audio())
    assert output.accepted_model_output_seq() == 1 and output.observation_seq() == 0
    assert output.put(Error())  # Reserved control space; no model-content advancement.
    assert output.accepted_model_output_seq() == 1 and output.observation_seq() == 1
    assert output.put(Done())
    assert output.accepted_model_output_seq() == 2
    with pytest.raises(RuntimeError, match="pending output limit"):
        output.put(Audio())
    assert output.accepted_model_output_seq() == 2
    output._closed = True
    assert output.put(Audio()) is False and output.accepted_model_output_seq() == 2
