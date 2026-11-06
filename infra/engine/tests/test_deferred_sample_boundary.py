"""Actual native deferred-sample commit semantics behind the observed GPU capture refusal."""

from types import SimpleNamespace
from unittest.mock import Mock

import pytest
import torch

from infra.engine.tests.test_quiesce import source_methods
from infra.engine.tests.test_state_inventory import MODEL, ast_module


@pytest.fixture
def deferred(source, monkeypatch):
    path = MODEL + "minicpmo_4_5_omni.py"
    module = ast_module(
        source, path, {"_MiniCPMO45PendingSamples"}, "deferred_sample_owner", monkeypatch
    )
    cls = source_methods(
        source,
        path,
        "MiniCPMO45OmniForConditionalGeneration",
        {"_commit_minicpmo45_duplex_pending_samples"},
    )
    model = cls()
    model._minicpmo45_duplex_row_sessions = {99: "saved"}
    model._minicpmo45_duplex_row_payloads = {99: {"saved": True}}
    return model, module._MiniCPMO45PendingSamples


@pytest.mark.parametrize("stage2,hit", [(True, 0), (True, 1), (False, 0)])
def test_native_host_commit_is_separate_from_device_pause_and_applies_once(deferred, stage2, hit):
    model, pending_type = deferred
    order = []
    generator = torch.Generator().manual_seed(1234)
    before_draw = generator.get_state().clone()
    if stage2:
        torch.rand(8, generator=generator)
    after_draw = generator.get_state().clone()

    def rewind():
        order.append("rewind")
        generator.set_state(before_draw)

    model._record_minicpmo45_duplex_generation_token = Mock(
        side_effect=lambda *a: order.append("generation")
    )
    model._record_minicpmo45_duplex_terminator = Mock(
        side_effect=lambda *a: order.append("terminator")
    )
    event = SimpleNamespace(synchronize=Mock(side_effect=lambda: order.append("event")))
    pending = pending_type(
        host=torch.tensor([[13, 7, hit]]),
        event=event,
        row_idxs=[2],
        stage2=[stage2],
        rewinds={0: rewind},
        token_ids={"end": 13},
        row_sessions={2: "native"},
        row_payloads={2: {"synthetic": True}},
    )
    model._minicpmo45_duplex_pending_samples = pending
    saved_sessions = model._minicpmo45_duplex_row_sessions
    saved_payloads = model._minicpmo45_duplex_row_payloads

    # A device fence alone has no code path that applies this Python owner.
    device_fence = Mock()
    device_fence()
    assert model._minicpmo45_duplex_pending_samples is pending and not order
    model._commit_minicpmo45_duplex_pending_samples(session_ids={"native"})
    assert model._minicpmo45_duplex_pending_samples is None
    assert order == [
        "event",
        *(["rewind"] if stage2 and hit else ["generation"] if stage2 else []),
        "terminator",
    ]
    expected_rng = before_draw if stage2 and hit else after_draw
    assert torch.equal(generator.get_state(), expected_rng)
    assert model._minicpmo45_duplex_row_sessions is saved_sessions
    assert model._minicpmo45_duplex_row_payloads is saved_payloads
    prior = order.copy()
    model._commit_minicpmo45_duplex_pending_samples(session_ids={"native"})
    assert order == prior and event.synchronize.call_count == 1


def test_native_commit_does_not_touch_a_batch_without_the_selected_session(deferred):
    model, pending_type = deferred
    event = SimpleNamespace(synchronize=Mock())
    pending = pending_type(
        host=torch.tensor([[13, 7, 0]]),
        event=event,
        row_idxs=[2],
        stage2=[True],
        rewinds={},
        token_ids={},
        row_sessions={2: "foreign"},
        row_payloads={},
    )
    model._minicpmo45_duplex_pending_samples = pending
    model._commit_minicpmo45_duplex_pending_samples(session_ids={"native"})
    assert model._minicpmo45_duplex_pending_samples is pending
    event.synchronize.assert_not_called()


def test_failed_native_event_commit_cannot_be_blindly_retried_as_success(deferred):
    model, pending_type = deferred
    event = SimpleNamespace(synchronize=Mock(side_effect=RuntimeError("event wait failed")))
    pending = pending_type(
        host=torch.tensor([[13, 7, 0]]),
        event=event,
        row_idxs=[2],
        stage2=[True],
        rewinds={},
        token_ids={},
        row_sessions={2: "native"},
        row_payloads={},
    )
    model._minicpmo45_duplex_pending_samples = pending
    model._record_minicpmo45_duplex_generation_token = Mock()
    with pytest.raises(RuntimeError, match="event wait failed"):
        model._commit_minicpmo45_duplex_pending_samples(session_ids={"native"})
    # Native code clears the field before waiting. A coordinator must retain the
    # original owner and an uncertain receipt; an empty field is not success.
    assert model._minicpmo45_duplex_pending_samples is None
    model._record_minicpmo45_duplex_generation_token.assert_not_called()
    model._commit_minicpmo45_duplex_pending_samples(session_ids={"native"})
    assert event.synchronize.call_count == 1
