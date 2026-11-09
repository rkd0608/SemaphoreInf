"""Weights-free checks against whole installed native modules before the loaded-model test."""

import asyncio
from types import SimpleNamespace


def run() -> None:
    """Exercise actual native host bookkeeping, serialization and settlement fencing on CPU."""
    import torch
    from vllm.v1.serial_utils import MsgpackDecoder, MsgpackEncoder
    from vllm_omni.engine.duplex.session.quiesce import BarrierError, DedicatedTurnBarrier
    from vllm_omni.model_executor.duplex_sampling import DuplexSamplingHelper
    from vllm_omni.model_executor.models.minicpmo_4_5.minicpmo_4_5_omni import (
        MiniCPMO45OmniForConditionalGeneration,
        _generator_rewind,
        _MiniCPMO45PendingSamples,
    )
    from vllm_omni.worker.deferred_settlement import (
        pending_append_context,
        require_settled,
        validate_operation,
        validate_receipt,
    )

    info = {
        "duplex": {
            "data_plane": True,
            "session_id": "cpu-settlement",
            "epoch": 1,
            "seq": 7,
            "payload": {"is_speech": True},
        }
    }
    runner = SimpleNamespace(
        input_batch=SimpleNamespace(req_ids=["request"]),
        requests={},
        model_intermediate_buffer={"request": info},
    )
    helper = DuplexSamplingHelper()
    helper.refresh_active_request(runner, "request")
    row = helper.rows(runner)[0]
    assert row.seq == 7 and row.payload is info["duplex"]["payload"]
    assert "epoch" not in row.payload and "seq" not in row.payload
    pending_append_context(runner, "request", row.payload, "cpu-settlement", (1, 7))

    model = MiniCPMO45OmniForConditionalGeneration.__new__(MiniCPMO45OmniForConditionalGeneration)
    torch.nn.Module.__init__(model)
    state = SimpleNamespace(
        generated_tokens=[4],
        current_turn_ended=True,
        pending_terminator_token=None,
        last_terminator_token=None,
        pending_speech_response_open=False,
        pending_speech_context=False,
    )
    model._minicpmo45_duplex_data_plane_helper = SimpleNamespace(sessions={"cpu-settlement": state})
    model._minicpmo45_duplex_row_sessions = {99: "saved"}
    model._minicpmo45_duplex_row_payloads = {99: {"saved": True}}
    saved = model._minicpmo45_duplex_row_sessions, model._minicpmo45_duplex_row_payloads
    for hit in (0, 1):
        generator = torch.Generator().manual_seed(123)
        before = generator.get_state().clone()
        rewind = _generator_rewind(generator)
        torch.rand(8, generator=generator)
        after = generator.get_state().clone()
        waited = []
        model._minicpmo45_duplex_pending_samples = _MiniCPMO45PendingSamples(
            host=torch.tensor([[13, 7, hit]]),
            event=SimpleNamespace(synchronize=lambda waited=waited: waited.append(True)),
            row_idxs=[0],
            stage2=[True],
            rewinds={0: rewind},
            token_ids={"turn_eos_token_id": 13},
            row_sessions={0: "cpu-settlement"},
            row_payloads={0: {"epoch": 1, "seq": 7}},
        )
        prior_tokens = list(state.generated_tokens)
        model._commit_minicpmo45_duplex_pending_samples(session_ids={"cpu-settlement"})
        assert waited == [True] and model._minicpmo45_duplex_pending_samples is None
        assert state.generated_tokens == (prior_tokens if hit else [*prior_tokens, 7])
        assert state.current_turn_ended is True and state.last_terminator_token == 13
        assert torch.equal(generator.get_state(), before if hit else after)
        assert model._minicpmo45_duplex_row_sessions is saved[0]
        assert model._minicpmo45_duplex_row_payloads is saved[1]
    operation = {
        "operation_id": "a" * 32,
        "native_lease_generation": 1,
        "state_generation": 1,
        "frontier": {
            "input_seq": 8,
            "input_turn_seq": 3,
            "turn_epoch": 1,
            "accepted_model_output_seq": 35,
        },
    }
    binding = {"session_id": "cpu-settlement", "profile_sha256": "b" * 64}
    receipt = {
        **operation,
        "status": "settled",
        **binding,
        "request_ids": ["request"],
        "scope": "stage0_host_settlement_only",
        "checkpoint_supported": False,
        "admission_eligible": False,
    }
    validate_operation(operation)
    wire = MsgpackDecoder().decode(MsgpackEncoder().encode(receipt))
    validate_receipt(wire, binding, operation, ["request"])
    try:
        require_settled(SimpleNamespace(_deferred_settlement={"phase": "uncertain"}))
    except RuntimeError:
        pass
    else:
        raise AssertionError("uncertain worker was not fenced")

    async def check_barrier():
        async def pause():
            return None

        async def forbidden_resume():
            raise AssertionError("uncertain settlement dispatched resume")

        barrier = DedicatedTurnBarrier(
            assert_idle=lambda: None,
            confirm_native_lease=lambda generation: None,
            pause_stages=pause,
            resume_stages=forbidden_resume,
            watermark=lambda: dict(operation["frontier"]),
        )
        await barrier.quiesce(
            operation_id=operation["operation_id"],
            native_lease_generation=1,
            expected_state_generation=0,
        )

        async def failed_commit():
            raise RuntimeError("expected CPU canary effect uncertainty")

        try:
            await barrier.settle(
                operation_id=operation["operation_id"],
                native_lease_generation=1,
                state_generation=1,
                dispatch=failed_commit,
            )
        except RuntimeError:
            pass
        assert barrier.settlement_uncertain and barrier.blocks_input
        for action in (
            lambda: barrier.resume(
                operation_id=operation["operation_id"],
                native_lease_generation=1,
                state_generation=1,
            ),
            barrier.release_after_close,
        ):
            try:
                await action()
            except BarrierError:
                pass
            else:
                raise AssertionError("uncertain barrier was reopened")

    asyncio.run(check_barrier())
