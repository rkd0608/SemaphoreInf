"""Replay captured real-engine acknowledgment metadata to verify the acceptance boundary."""

import json
from pathlib import Path

from infra.validation.probe import truncation_confirmed


def test_captured_ack_matches_heard_frontier():
    report = json.loads(
        (Path(__file__).parents[3] / "docs/verification/gpu-attempt-03.json").read_text()
    )
    session = report["phases"][-1]["session"]
    initial, truncated = session["playback_confirmations"]
    response = initial["item_id"].removeprefix("item_")
    heard = {response: initial["played_ms"]}
    generated = {response: truncated["playback"]["generated_ms"]}
    assert truncation_confirmed(truncated, heard, generated)
    assert not truncation_confirmed(initial, heard, generated)
    assert not truncation_confirmed(
        {**truncated, "played_ms": 0, "committed_ms": 0}, heard, generated
    )
    assert not truncation_confirmed({**truncated, "item_id": "item_unknown"}, heard, generated)
