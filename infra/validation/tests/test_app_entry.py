"""Checks for the container-entry proof client, not a model protocol."""

import io

import pytest

from infra.validation.app_entry_probe import read_message


def test_streamed_websocket_fragments_preserve_message_bytes():
    """The gateway's streaming writer may fragment even a small message."""
    frames = bytes([1, 3]) + b"abc" + bytes([0, 2]) + b"de" + bytes([128, 1]) + b"f"
    assert read_message(None, io.BytesIO(frames)) == (1, b"abcdef")
    assert read_message(None, io.BytesIO(bytes([130, 3, 0, 255, 128]))) == (2, bytes([0, 255, 128]))


def test_continuation_without_message_is_refused():
    """Protocol errors must not turn into successful echo reports."""
    with pytest.raises(RuntimeError, match="invalid_message_fragment"):
        read_message(None, io.BytesIO(bytes([128, 1, 42])))
