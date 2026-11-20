"""Selected native host commit plus barrier/core/worker uncertainty fencing on CPU."""

import asyncio
import copy
import importlib.util
import json
import subprocess
import sys
from concurrent.futures import Future
from contextlib import suppress
from types import SimpleNamespace
from unittest.mock import AsyncMock, Mock

import pytest
import torch

from infra.engine.tests.test_executor_future_ownership import execution as execution
from infra.engine.tests.test_quiesce import make_barrier, source_methods
from infra.engine.tests.test_stage0_state_codec import codec as codec
from infra.engine.tests.test_stage0_worker_capture import capture as capture
from infra.engine.tests.test_state_inventory import MODEL
from infra.validation.checkpoint_server import describe_control, worker_readiness_failure


def test_pending_turn_eos_can_update_latch_but_initial_guard_still_refuses(settlement):
    c = settlement
    c.pending.host[0, 0] = 13  # turn_eos
    state = c.helper.sessions[c.binding["session_id"]]
    state.current_turn_ended = False
    expected = copy.copy(state)
    shadow = SimpleNamespace(
        _minicpmo45_duplex_state_for_row=lambda index: expected,
        _minicpmo45_duplex_payload_for_row=lambda index: {},
        _minicpmo45_chunk_terminator_token_ids=c.model._minicpmo45_chunk_terminator_token_ids,
    )
    c.model.__class__._record_minicpmo45_duplex_terminator(
        shadow, 0, int(c.pending.host[0, 0]), c.pending.token_ids
    )
    assert expected.current_turn_ended is True and state.current_turn_ended is False
    with pytest.raises(RuntimeError, match="stage0_capture_model_work_pending"):
        c.settle()
    assert state.current_turn_ended is False
    assert c.model._minicpmo45_duplex_pending_samples is c.pending
    c.pending.event.synchronize.assert_not_called()


@pytest.mark.parametrize("prefetch", [None, [], {"retained": object()}])
def test_capture_keeps_all_original_refusals_visible(settlement, prefetch):
    c = settlement
    c.helper._prefetched_vision = prefetch
    _, _, _, check = c.api.worker_boundary(
        c.worker, ["duplex-s.bmF0aXZlLXRlc3Qtc2Vzc2lvbg.e.1.r.stage0"], c.binding
    )
    with pytest.raises(RuntimeError, match="stage0_capture_model_work_pending:") as raised:
        check()
    report = json.loads(str(raised.value).split(":", 1)[1])
    assert report["phase"] == "capture_check"
    assert report["readiness"]["pending_samples_allowed_or_absent"] is False
    assert report["readiness"]["prefetch_empty_declared_dict"] is False
    assert c.helper._prefetched_vision is prefetch
    assert c.model._minicpmo45_duplex_pending_samples is c.pending
    c.worker.synchronize_device.assert_not_called()


def test_actual_native_utility_failure_reaches_validation_report(settlement, vllm_source):
    c = settlement
    c.helper.sessions[c.binding["session_id"]].current_turn_ended = False
    utility = source_methods(
        vllm_source,
        "vllm/v1/engine/core.py",
        "EngineCoreProc",
        {"_invoke_utility_method"},
        scope={"Future": Future, "logger": Mock()},
    )
    output, enqueue = SimpleNamespace(failure_message=None), Mock()
    utility._invoke_utility_method("omni_settle_deferred_samples", c.settle, output, enqueue)
    enqueue.assert_called_once_with(output)

    class Rejection(Exception):
        code = "failed_precondition"

    async def rejected():
        raise Rejection(output.failure_message)

    report = asyncio.run(describe_control(rejected(), Rejection))
    assert report["ok"] is False
    assert report["worker_readiness_failure"]["phase"] == "settlement_initial"
    # A reopened latch also means the model is not idle-listening.
    assert report["worker_readiness_failure"]["reasons"] == ["idle_listening", "turn_ended"]
    c.worker.synchronize_device.assert_not_called()


@pytest.mark.parametrize(
    "reason",
    ["execute_model_idle", "turn_ended", "staged_prefill_absent", "prefetch_empty_declared_dict"],
)
@pytest.mark.parametrize(
    "phase", ["settlement_initial", "settlement_fenced", "settlement_committed"]
)
def test_readiness_diagnostics_preserve_owners_and_denials(settlement, monkeypatch, reason, phase):
    c = settlement
    state = c.helper.sessions[c.binding["session_id"]]

    def inject():
        if reason == "execute_model_idle":
            c.worker.model_runner.execute_model_state = object()
        elif reason == "turn_ended":
            state.current_turn_ended = False
        elif reason == "staged_prefill_absent":
            state.staged_prefill = object()
        else:
            c.helper._prefetched_vision = {"retained": object()}

    boundary = c.api.worker_boundary

    def instrument_boundary(*args, **kwargs):
        owner, identity, binding, check = boundary(*args, **kwargs)

        def observe(actual_phase="capture_check"):
            if actual_phase == phase:
                inject()
            check(actual_phase)

        return owner, identity, binding, observe

    monkeypatch.setattr(c.api, "worker_boundary", instrument_boundary)
    with pytest.raises(RuntimeError, match="stage0_capture_model_work_pending:") as raised:
        c.settle()
    report = json.loads(str(raised.value).split(":", 1)[1])
    assert report["phase"] == phase
    expected = {reason, "idle_listening"} if reason == "turn_ended" else {reason}
    assert {key for key, ready in report["readiness"].items() if not ready} == expected
    assert c.core._deferred_settlement["phase"] == "uncertain"
    if phase == "settlement_initial":
        c.worker.synchronize_device.assert_not_called()
        assert not hasattr(c.worker, "_deferred_settlement")
    else:
        assert c.worker._deferred_settlement["phase"] == "uncertain"
        assert c.worker._deferred_settlement["pending"] is c.pending
    if phase != "settlement_committed":
        assert c.model._minicpmo45_duplex_pending_samples is c.pending
        c.pending.event.synchronize.assert_not_called()


@pytest.fixture(name="settlement")
def make_settlement(request, source, monkeypatch, deferred_settlement_module):
    c = request.getfixturevalue("capture")
    name = "native_settlement_policy"
    spec = importlib.util.spec_from_file_location(name, source / (MODEL + "duplex/policy.py"))
    policy = importlib.util.module_from_spec(spec)
    monkeypatch.setitem(sys.modules, name, policy)
    spec.loader.exec_module(policy)
    module = sys.modules[c.model.__class__.__module__]
    module.suppress = suppress
    module.MiniCPMO45DuplexPolicy = policy.MiniCPMO45DuplexPolicy
    cls = source_methods(
        source,
        "vllm_omni/worker/base.py",
        "OmniGPUWorkerBase",
        {
            "settle_deferred_samples",
            "stage0_settlement_readiness",
            "execute_model",
            "sample_tokens",
        },
    )
    c.worker.settle_deferred_samples = cls.settle_deferred_samples.__get__(c.worker)
    c.worker.stage0_settlement_readiness = cls.stage0_settlement_readiness.__get__(c.worker)
    c.worker.execute_model = cls.execute_model.__get__(c.worker)
    c.worker.sample_tokens = cls.sample_tokens.__get__(c.worker)
    cls = source_methods(
        source,
        "vllm_omni/engine/stage_engine_core_proc.py",
        "StageEngineCoreProc",
        {"omni_settle_deferred_samples", "omni_stage0_settlement_readiness", "resume_scheduler"},
    )
    c.core.omni_settle_deferred_samples = cls.omni_settle_deferred_samples.__get__(c.core)
    c.core.omni_stage0_settlement_readiness = cls.omni_stage0_settlement_readiness.__get__(c.core)
    c.core.resume_scheduler = cls.resume_scheduler.__get__(c.core)
    state = c.helper.sessions[c.binding["session_id"]]
    sampling_path = "vllm_omni/model_executor/duplex_sampling.py"
    assert (source / sampling_path).read_bytes() == subprocess.check_output(
        ["git", "-C", str(source), "show", "HEAD:" + sampling_path]
    )
    sampling_name = "vllm_omni.model_executor.duplex_sampling"
    spec = importlib.util.spec_from_file_location(sampling_name, source / sampling_path)
    sampling = importlib.util.module_from_spec(spec)
    monkeypatch.setitem(sys.modules, sampling_name, sampling)
    spec.loader.exec_module(sampling)
    runner = c.worker.model_runner
    runner.input_batch.req_ids = ["duplex-s.bmF0aXZlLXRlc3Qtc2Vzc2lvbg.e.1.r.stage0"]
    c.native_info = {
        "duplex": {
            "data_plane": True,
            "session_id": c.binding["session_id"],
            "epoch": 2,
            "seq": 7,
            "payload": {"is_speech": False},
        }
    }
    runner.model_intermediate_buffer = {
        "duplex-s.bmF0aXZlLXRlc3Qtc2Vzc2lvbg.e.1.r.stage0": c.native_info
    }
    helper = sampling.DuplexSamplingHelper()
    helper.refresh_active_request(runner, "duplex-s.bmF0aXZlLXRlc3Qtc2Vzc2lvbg.e.1.r.stage0")
    rows = helper.rows(runner)
    assert len(rows) == 1 and "epoch" not in rows[0].payload and "seq" not in rows[0].payload
    c.model.prepare_duplex_sampling(torch.empty(1), None, rows)
    c.model._minicpmo45_duplex_row_sessions = {99: "saved"}
    c.model._minicpmo45_duplex_row_payloads = {99: {"saved": True}}
    c.pending = module._MiniCPMO45PendingSamples(
        host=torch.tensor([[11, 7, 0]]),  # listen on a silence unit: idle
        event=SimpleNamespace(synchronize=Mock(), query=Mock(return_value=True)),
        row_idxs=[0],
        stage2=[True],
        rewinds={},
        token_ids={"turn_eos_token_id": 13, "listen_token_id": 11},
        row_sessions={0: rows[0].session_id},
        row_payloads={0: rows[0].payload},
    )
    c.model._minicpmo45_duplex_pending_samples = c.pending
    c.model._minicpmo45_native_duplex_token_ids_cache = c.pending.token_ids  # one token map
    state.pending_terminator_token = state.last_terminator_token = 11  # committed idle listen
    c.operation = {
        "operation_id": "a" * 32,
        "native_lease_generation": 1,
        "state_generation": 1,
        "frontier": {
            "input_seq": 8,
            "input_turn_seq": 3,
            "turn_epoch": 2,
            "accepted_model_output_seq": 35,
        },
    }
    c.settle = lambda: c.core.omni_settle_deferred_samples(
        ["duplex-s.bmF0aXZlLXRlc3Qtc2Vzc2lvbg.e.1.r.stage0"], c.binding, c.operation
    )
    c.module, c.state = module, state
    c.api_settlement = deferred_settlement_module
    return c


def test_settle_then_actual_read_only_capture_and_idempotent_receipt(settlement):
    c = settlement
    before = list(c.state.generated_tokens)
    receipt = c.settle()
    assert receipt["status"] == "settled" and receipt["checkpoint_supported"] is False
    assert c.state.generated_tokens == [*before, 7]
    assert c.state.current_turn_ended is True and c.state.last_terminator_token == 11
    assert c.pending.event.synchronize.call_count == 1
    assert c.model._minicpmo45_duplex_pending_samples is None
    assert c.settle() == receipt
    assert c.pending.event.synchronize.call_count == 1
    captured = c.core.omni_capture_stage0_component(
        ["duplex-s.bmF0aXZlLXRlc3Qtc2Vzc2lvbg.e.1.r.stage0"], c.binding
    )
    restored = c.codec.api.stage_stage0_restore(captured["component"], binding=c.codec.binding)
    assert restored.generated_tokens == c.state.generated_tokens
    assert c.worker._deferred_settlement["pending"] is None


@pytest.mark.parametrize("hit", [0, 1])
def test_actual_private_rng_rewind_or_preservation(settlement, hit):
    c = settlement
    generator = torch.Generator().manual_seed(12)
    before = generator.get_state().clone()
    rewind = c.module._generator_rewind(generator)
    torch.rand(8, generator=generator)
    after = generator.get_state().clone()
    c.pending.rewinds = {0: rewind}
    c.pending.host[0, 2] = hit
    c.settle()
    assert torch.equal(generator.get_state(), before if hit else after)


def test_no_pending_owner_and_consumed_generation_cannot_hide_new_work(settlement):
    c = settlement
    c.model._minicpmo45_duplex_pending_samples = None
    assert c.settle()["status"] == "settled"
    c.model._minicpmo45_duplex_pending_samples = c.pending
    with pytest.raises(RuntimeError, match="retry_owner_changed"):
        c.settle()
    assert c.pending.event.synchronize.call_count == 0


def test_another_operation_cannot_reuse_a_consumed_generation(settlement):
    c = settlement
    c.settle()
    c.operation["operation_id"] = "b" * 32
    with pytest.raises(RuntimeError, match="stale_generation"):
        c.settle()
    assert c.pending.event.synchronize.call_count == 1


@pytest.mark.parametrize(
    "fault", ["media_spoof", "foreign_payload", "foreign_session", "changed_at_fence"]
)
def test_real_native_outer_identity_and_media_alias_are_both_required(settlement, fault):
    c = settlement
    duplex = c.native_info["duplex"]
    if fault == "media_spoof":
        c.pending.row_payloads[0].update(epoch=2, seq=7)
        duplex["seq"] = 99
    elif fault == "foreign_payload":
        c.pending.row_payloads[0] = dict(duplex["payload"])
    elif fault == "foreign_session":
        duplex["session_id"] = "foreign"
    else:
        c.worker.synchronize_device.side_effect = lambda: duplex.update(seq=99)
    with pytest.raises(RuntimeError, match="pending_append_mismatch"):
        c.settle()
    c.pending.event.synchronize.assert_not_called()
    with pytest.raises(RuntimeError, match="uncertain"):
        c.core.resume_scheduler()
    if fault == "changed_at_fence":
        assert c.worker._deferred_settlement["pending"] is c.pending


def test_native_cached_metadata_fallback_without_intermediate_buffer(settlement):
    c = settlement
    runner = c.worker.model_runner
    runner.model_intermediate_buffer = {}
    runner.requests["duplex-s.bmF0aXZlLXRlc3Qtc2Vzc2lvbg.e.1.r.stage0"] = SimpleNamespace(
        additional_information_cpu=c.native_info
    )
    assert c.settle()["status"] == "settled"


@pytest.mark.parametrize(
    "fault",
    [
        "mixed",
        "append",
        "unknown_rewind",
        "active_output",
        "pending_model",
        "changed_owner",
        "event",
        "partial_host_update",
        "postcondition",
        "bad_receipt",
    ],
)
def test_refusal_or_ambiguous_effect_cannot_publish_resume_or_retry(settlement, fault):
    c = settlement
    if fault == "mixed":
        c.pending.row_sessions[1] = "foreign"
    elif fault == "append":
        c.native_info["duplex"]["seq"] = 99
    elif fault == "unknown_rewind":
        c.pending.rewinds[0] = lambda: None
    elif fault == "active_output":
        c.worker._async_output_registry.fail()
    elif fault == "pending_model":
        c.worker.model_runner.execute_model_state = object()
    elif fault == "changed_owner":
        c.worker.synchronize_device.side_effect = lambda: setattr(
            c.model, "_minicpmo45_duplex_pending_samples", None
        )
    elif fault == "event":
        c.pending.event.synchronize.side_effect = RuntimeError("event failed")
    elif fault == "partial_host_update":

        class FailingTokens(list):
            def append(self, token):
                super().append(token)
                raise RuntimeError("partially applied generation token")

        c.state.generated_tokens = FailingTokens(c.state.generated_tokens)
    elif fault == "postcondition":
        c.pending.host[0, 0] = 2
    elif fault == "bad_receipt":
        c.core.model_executor.collective_rpc = Mock(return_value=[{"status": "settled"}])
    with pytest.raises((RuntimeError, ValueError)):
        c.settle()
    with pytest.raises(RuntimeError, match="uncertain"):
        c.core.resume_scheduler()
    with pytest.raises(RuntimeError):
        c.core.omni_capture_stage0_component(
            ["duplex-s.bmF0aXZlLXRlc3Qtc2Vzc2lvbg.e.1.r.stage0"], c.binding
        )
    with pytest.raises(RuntimeError):
        c.settle()
    if fault == "postcondition":
        assert not hasattr(c.worker, "_deferred_settlement")  # refused before mutation
    if fault in {"event", "partial_host_update", "changed_owner"}:
        assert c.worker._deferred_settlement["pending"] is c.pending
        with pytest.raises(RuntimeError, match="uncertain"):
            c.api_settlement.require_settled(c.worker)
        with pytest.raises(RuntimeError, match="uncertain"):
            c.worker.execute_model(object())
        with pytest.raises(RuntimeError, match="uncertain"):
            c.worker.sample_tokens(None)


def test_actual_orchestrator_barrier_native_worker_and_capture_path(
    settlement, source, barrier_module
):
    async def run():
        c = settlement
        cls = source_methods(
            source,
            "vllm_omni/engine/duplex_orchestrator.py",
            "DuplexOrchestrator",
            {
                "settle_dedicated_session",
                "pause_dedicated_session",
                "_require_exclusive_state_control",
            },
        )
        port = cls()
        barrier, _owner, _pause, _resume = make_barrier(barrier_module)
        barrier.watermark = lambda: dict(c.operation["frontier"])
        barrier.pause_stages = lambda: port.pause_dedicated_session(c.binding["session_id"])

        async def utility(method, *args):
            assert method in ("omni_stage0_settlement_readiness", "omni_settle_deferred_samples")
            return getattr(c.core, method)(*args)

        port._state_control_frontend_count = 1
        port._membership = None
        port.duplex_session_config = SimpleNamespace(max_sessions=1)
        port.request_states = {}
        port.session_manager = SimpleNamespace(
            _state_barrier_session=c.binding["session_id"],
            runners={c.binding["session_id"]: SimpleNamespace(state_barrier=barrier)},
            _admitting={},
            _closing={},
        )
        port.stage_pools = [
            SimpleNamespace(
                stage_id=stage_id,
                is_distributed=False,
                stage_type="llm",
                stage_vllm_config=c.config,
                live_replica_ids=lambda: (0,),
                collective_rpc=AsyncMock(return_value=None),
                clients=[SimpleNamespace(call_utility_async=AsyncMock(side_effect=utility))],
            )
            for stage_id in range(3)
        ]
        await barrier.quiesce(
            operation_id="a" * 32, native_lease_generation=1, expected_state_generation=0
        )
        assert all(pool.collective_rpc.await_count == 1 for pool in port.stage_pools)
        receipt = await port.settle_dedicated_session(
            c.binding["session_id"], ["duplex-s.bmF0aXZlLXRlc3Qtc2Vzc2lvbg.e.1.r.stage0"], c.binding
        )
        assert receipt["status"] == "settled" and barrier.phase == "paused"
        c.core.omni_capture_stage0_component(
            ["duplex-s.bmF0aXZlLXRlc3Qtc2Vzc2lvbg.e.1.r.stage0"], c.binding
        )
        assert (
            await port.settle_dedicated_session(
                c.binding["session_id"],
                ["duplex-s.bmF0aXZlLXRlc3Qtc2Vzc2lvbg.e.1.r.stage0"],
                c.binding,
            )
            == receipt
        )
        calls = [
            call.args[0]
            for call in port.stage_pools[0].clients[0].call_utility_async.await_args_list
        ]
        assert calls.count("omni_settle_deferred_samples") == 1
        assert calls.count("omni_stage0_settlement_readiness") == 2
        with pytest.raises(RuntimeError, match=r"receipt_mismatch|stage0_capture"):
            await port.settle_dedicated_session(
                c.binding["session_id"],
                ["duplex-s.bmF0aXZlLXRlc3Qtc2Vzc2lvbg.e.1.r.stage0"],
                {**c.binding, "profile_sha256": "b" * 64},
            )
        await barrier.resume(operation_id="a" * 32, native_lease_generation=1, state_generation=1)
        assert not barrier.blocks_input

    asyncio.run(run())


@pytest.mark.parametrize(
    "failure", [None, "timeout", "cancel", "owner", "frontier", "receipt", "output"]
)
def test_barrier_settlement_poison_survives_late_success_and_close(barrier_module, failure):
    async def run():
        barrier, owner, _pause, resume = make_barrier(barrier_module, timeout_s=0.02)
        await barrier.quiesce(
            operation_id="a" * 32, native_lease_generation=1, expected_state_generation=0
        )
        late = asyncio.Future()
        receipt = {
            "status": "settled",
            "operation_id": "a" * 32,
            "state_generation": 1,
            "native_lease_generation": 1,
        }

        async def dispatch():
            assert barrier.blocks_input and barrier.phase == "settling"
            if failure == "timeout":
                return await asyncio.shield(late)
            if failure == "cancel":
                raise asyncio.CancelledError()
            if failure == "owner":
                owner.generation = 2
            if failure == "frontier":
                barrier.watermark = lambda: {"input_seq": 9}
            if failure == "receipt":
                return {**receipt, "state_generation": 2}
            if failure == "output":
                barrier.phase = "uncertain"
            return receipt

        args = {
            "operation_id": "a" * 32,
            "native_lease_generation": 1,
            "state_generation": 1,
            "dispatch": dispatch,
        }
        if failure:
            with pytest.raises((RuntimeError, TimeoutError, asyncio.CancelledError)):
                await barrier.settle(**args)
            if failure == "timeout":
                late.set_result(receipt)
                await asyncio.sleep(0)
            owner.generation = 1
            assert barrier.settlement_uncertain and barrier.blocks_input
            with pytest.raises(RuntimeError, match="process_retirement"):
                await barrier.resume(
                    operation_id="a" * 32, native_lease_generation=1, state_generation=1
                )
            with pytest.raises(RuntimeError, match="process_retirement"):
                await barrier.release_after_close()
            with pytest.raises(RuntimeError):
                await barrier.settle(**args)
            assert resume.await_count == 0
        else:
            assert await barrier.settle(**args) == receipt
            args["dispatch"] = AsyncMock(side_effect=AssertionError("must not repeat"))
            assert await barrier.settle(**args) == receipt
            await barrier.resume(
                operation_id="a" * 32, native_lease_generation=1, state_generation=1
            )
            assert not barrier.blocks_input

    asyncio.run(run())


def _refusal(settle):
    from infra.validation.checkpoint_server import worker_readiness_failure

    with pytest.raises(RuntimeError, match="stage0_capture_model_work_pending:") as raised:
        settle()
    report = json.loads(str(raised.value).split(":", 1)[1])
    decoded = worker_readiness_failure("Call failed: " + str(raised.value))
    assert decoded is not None and decoded.get("latch") == report.get("latch")
    return report


def test_latch_refusal_reports_completed_pending_turn_eos_without_mutation(settlement):
    c = settlement
    c.state.current_turn_ended = False
    c.state.last_terminator_token = None
    c.state.pending_terminator_token = None
    c.pending.host[0, 0] = 13  # turn_eos
    c.pending.event.query = Mock(return_value=True)
    before_tokens = list(c.state.generated_tokens)
    report = _refusal(c.settle)
    assert report["phase"] == "settlement_initial"
    assert report["latch"] == {
        "current_turn_ended": "false",
        "pending_speech_response_open": report["latch"]["pending_speech_response_open"],
        "pending_speech_context": report["latch"]["pending_speech_context"],
        "pending_terminator": "none",
        "last_terminator": "none",
        "pending_sample": {
            "event": "complete",
            "readable": True,
            "final": "turn_eos",
            "raw": "text",
            "hit": False,
            "stage2": True,
            "force_listen": False,
            "speech": "false",
            "turn_ended_after_commit": "true",
        },
    }
    assert c.state.current_turn_ended is False and c.state.generated_tokens == before_tokens
    assert c.state.last_terminator_token is None
    assert c.model._minicpmo45_duplex_pending_samples is c.pending
    c.pending.event.synchronize.assert_not_called()
    c.worker.synchronize_device.assert_not_called()


@pytest.mark.parametrize(
    ("query", "status"),
    [
        (Mock(return_value=False), "incomplete"),
        (Mock(side_effect=RuntimeError("cuda")), "unavailable"),
    ],
)
def test_latch_refusal_never_reads_or_waits_on_an_unfinished_event(settlement, query, status):
    c = settlement
    c.state.current_turn_ended = False
    c.pending.event.query = query
    report = _refusal(c.settle)
    assert report["latch"]["pending_sample"] == {"event": status, "readable": False}
    c.pending.event.synchronize.assert_not_called()
    assert c.model._minicpmo45_duplex_pending_samples is c.pending


def test_latch_refusal_with_ordinary_text_pending_keeps_latch_false(settlement):
    c = settlement
    c.state.current_turn_ended = False
    c.pending.host[0, 0] = 21
    c.pending.event.query = Mock(return_value=True)
    sample = _refusal(c.settle)["latch"]["pending_sample"]
    assert sample["final"] == "text" and sample["turn_ended_after_commit"] == "false"


def test_latch_evidence_is_absent_when_only_other_predicates_fail(settlement):
    c = settlement
    c.worker.model_runner.execute_model_state = object()
    report = _refusal(c.settle)
    assert "latch" not in report and report["readiness"]["execute_model_idle"] is False


def test_latch_refusal_without_pending_owner_and_bridge_decoding(settlement):
    c = settlement
    c.model._minicpmo45_duplex_pending_samples = None
    c.state.current_turn_ended = False
    _, _, _, check = c.api.worker_boundary(
        c.worker, ["duplex-s.bmF0aXZlLXRlc3Qtc2Vzc2lvbg.e.1.r.stage0"], c.binding
    )
    with pytest.raises(RuntimeError) as raised:
        check()
    message = "Call failed: " + str(raised.value)
    report = json.loads(str(raised.value).split(":", 1)[1])
    assert report["latch"]["pending_sample"] is None
    from infra.validation.checkpoint_server import worker_readiness_failure

    decoded = worker_readiness_failure(message)
    assert decoded["reasons"] == ["idle_listening", "turn_ended"]
    assert decoded["latch"] == report["latch"]


def test_readiness_precheck_reports_open_turn_without_fence_or_uncertainty(settlement):
    c = settlement
    c.state.current_turn_ended = False
    c.state.pending_terminator_token = None
    c.pending.host[0, 0] = 21  # ordinary text, as observed on H100
    c.pending.event.query = Mock(return_value=True)
    result = c.core.omni_stage0_settlement_readiness(
        ["duplex-s.bmF0aXZlLXRlc3Qtc2Vzc2lvbg.e.1.r.stage0"], c.binding
    )
    assert result["ready"] is False and result["schema_version"] == 1
    from infra.validation.checkpoint_server import worker_readiness_failure

    decoded = worker_readiness_failure(result["refusal"])
    assert decoded["phase"] == "settlement_precheck"
    assert decoded["reasons"] == ["idle_listening", "turn_ended"]
    assert decoded["latch"]["pending_sample"]["turn_ended_after_commit"] == "false"
    assert c.model._minicpmo45_duplex_pending_samples is c.pending
    c.pending.event.synchronize.assert_not_called()
    c.worker.synchronize_device.assert_not_called()
    assert getattr(c.core, "_deferred_settlement", None) is None
    assert not hasattr(c.worker, "_deferred_settlement")
    c.state.current_turn_ended = True
    # A closed latch is not enough: the latest decision is text, so the model is not idle-listening.
    closed = c.core.omni_stage0_settlement_readiness(
        ["duplex-s.bmF0aXZlLXRlc3Qtc2Vzc2lvbg.e.1.r.stage0"], c.binding
    )
    assert closed["ready"] is False
    assert worker_readiness_failure(closed["refusal"])["reasons"] == ["idle_listening"]
    c.pending.host[0, 0] = 11  # listen on a silence unit
    ready = c.core.omni_stage0_settlement_readiness(
        ["duplex-s.bmF0aXZlLXRlc3Qtc2Vzc2lvbg.e.1.r.stage0"], c.binding
    )
    assert ready["ready"] is True and ready["refusal"] is None
    # A ready boundary still reports its bounded classes for cross-run comparison.
    assert ready["evidence"]["current_turn_ended"] == "true"
    assert ready["evidence"]["pending_sample"]["final"] == "listen"
    assert ready["evidence"]["pending_sample"]["speech"] == "false"


def test_readiness_precheck_still_raises_on_owner_or_binding_mismatch(settlement):
    c = settlement
    with pytest.raises(RuntimeError, match="stage0_capture"):
        c.core.omni_stage0_settlement_readiness(
            ["duplex-s.bmF0aXZlLXRlc3Qtc2Vzc2lvbg.e.1.r.stage0"],
            {**c.binding, "session_id": "other-session"},
        )


@pytest.mark.parametrize(
    "result",
    [
        None,
        {"schema_version": 1, "ready": False, "refusal": None, "evidence": {}},
        {"schema_version": 1, "ready": True, "refusal": "x", "evidence": {}},
        {"schema_version": 1, "ready": False, "refusal": "something_else", "evidence": {}},
        {"schema_version": 2, "ready": True, "refusal": None, "evidence": {}},
        {"schema_version": 1, "ready": 1, "refusal": None, "evidence": {}},
        {"schema_version": 1, "ready": True, "refusal": None},
        {"schema_version": 1, "ready": True, "refusal": None, "evidence": []},
        {"schema_version": 1, "ready": True, "refusal": None, "evidence": {"x": "y" * 4096}},
    ],
)
def test_malformed_readiness_results_refuse(settlement, result):
    with pytest.raises(RuntimeError, match="stage0_settlement_readiness_result"):
        settlement.api.validate_readiness_result(result)


def test_orchestrator_refuses_open_boundary_before_dispatch_and_stays_resumable(
    settlement, source, barrier_module
):
    async def run():
        c = settlement
        cls = source_methods(
            source,
            "vllm_omni/engine/duplex_orchestrator.py",
            "DuplexOrchestrator",
            {
                "settle_dedicated_session",
                "pause_dedicated_session",
                "_require_exclusive_state_control",
            },
        )
        port = cls()
        barrier, _owner, _pause, _resume = make_barrier(barrier_module)
        barrier.watermark = lambda: dict(c.operation["frontier"])
        barrier.pause_stages = lambda: port.pause_dedicated_session(c.binding["session_id"])

        async def utility(method, *args):
            return getattr(c.core, method)(*args)

        port._state_control_frontend_count = 1
        port._membership = None
        port.duplex_session_config = SimpleNamespace(max_sessions=1)
        port.request_states = {}
        port.session_manager = SimpleNamespace(
            _state_barrier_session=c.binding["session_id"],
            runners={c.binding["session_id"]: SimpleNamespace(state_barrier=barrier)},
            _admitting={},
            _closing={},
        )
        client = SimpleNamespace(call_utility_async=AsyncMock(side_effect=utility))
        port.stage_pools = [
            SimpleNamespace(
                stage_id=stage_id,
                is_distributed=False,
                stage_type="llm",
                stage_vllm_config=c.config,
                live_replica_ids=lambda: (0,),
                collective_rpc=AsyncMock(return_value=None),
                clients=[client],
            )
            for stage_id in range(3)
        ]
        await barrier.quiesce(
            operation_id="a" * 32, native_lease_generation=1, expected_state_generation=0
        )
        c.state.current_turn_ended = False
        with pytest.raises(c.api.SettlementBoundaryNotReachedError) as raised:
            await port.settle_dedicated_session(
                c.binding["session_id"],
                ["duplex-s.bmF0aXZlLXRlc3Qtc2Vzc2lvbg.e.1.r.stage0"],
                c.binding,
            )
        assert raised.value.code == "settlement_boundary_not_reached"
        assert [call.args[0] for call in client.call_utility_async.await_args_list] == [
            "omni_stage0_settlement_readiness"
        ]
        assert getattr(port, "_host_settlement_uncertain", False) is False
        assert c.model._minicpmo45_duplex_pending_samples is c.pending
        await barrier.resume(operation_id="a" * 32, native_lease_generation=1, state_generation=1)
        assert barrier.phase == "running" and not barrier.blocks_input

    asyncio.run(run())


@pytest.mark.parametrize(
    ("final", "is_speech", "query", "ready"),
    [
        (11, False, True, True),  # listen on silence after a closed turn: the duplex idle point
        (12, False, True, False),  # chunk_eos closing a spoken unit (the failing H100 boundary)
        (11, True, True, False),  # listening while the user is still speaking
        (11, False, False, False),  # sample not yet complete on the device: never assumed
    ],
)
def test_idle_listening_boundary_is_read_only_and_reversible(
    settlement, final, is_speech, query, ready
):
    """H100 A/B: settling right after a spoken turn broke continuation; after listening it held."""
    c = settlement
    c.pending.token_ids = {"turn_eos_token_id": 13, "listen_token_id": 11, "chunk_eos_token_id": 12}
    c.model._minicpmo45_native_duplex_token_ids_cache = c.pending.token_ids
    c.pending.host[0, 0] = final
    c.pending.row_payloads[0]["is_speech"] = is_speech
    c.pending.event.query = Mock(return_value=query)
    before = (list(c.state.generated_tokens), c.state.current_turn_ended)
    result = c.core.omni_stage0_settlement_readiness(
        ["duplex-s.bmF0aXZlLXRlc3Qtc2Vzc2lvbg.e.1.r.stage0"], c.binding
    )
    assert result["ready"] is ready
    if not ready:
        assert worker_readiness_failure(result["refusal"])["reasons"] == ["idle_listening"]
    assert (list(c.state.generated_tokens), c.state.current_turn_ended) == before
    assert c.model._minicpmo45_duplex_pending_samples is c.pending
    c.pending.event.synchronize.assert_not_called()
    assert getattr(c.core, "_deferred_settlement", None) is None
