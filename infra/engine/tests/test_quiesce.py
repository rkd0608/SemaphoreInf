"""Actual native barrier and stage-control code isolated from CUDA imports."""

import ast
import asyncio
from types import SimpleNamespace
from unittest.mock import AsyncMock, Mock

import pytest


def make_barrier(module, **kwargs):
    owner = SimpleNamespace(generation=1)

    def confirm(generation):
        if generation != owner.generation:
            raise module.BarrierError("stale_owner")

    pause, resume = AsyncMock(), AsyncMock()
    barrier = module.DedicatedTurnBarrier(
        assert_idle=kwargs.pop("assert_idle", Mock()),
        confirm_native_lease=confirm,
        pause_stages=pause,
        resume_stages=resume,
        watermark=lambda: {"input_seq": 7},
        **kwargs,
    )
    return barrier, owner, pause, resume


def test_idempotency_and_consumed_operation_identity(barrier_module):
    async def run():
        barrier, owner, pause, resume = make_barrier(barrier_module)
        args = {
            "operation_id": "a" * 32,
            "native_lease_generation": 1,
            "expected_state_generation": 0,
        }
        first = await barrier.quiesce(**args)
        assert barrier.blocks_input and first["phase"] == "paused"
        assert first == await barrier.quiesce(**args) and pause.await_count == 1
        assert not first["checkpoint_supported"] and not first["streaming_pause_supported"]
        result = await barrier.resume(
            operation_id="a" * 32, native_lease_generation=1, state_generation=1
        )
        assert result["phase"] == "running" and not barrier.blocks_input
        await barrier.resume(operation_id="a" * 32, native_lease_generation=1, state_generation=1)
        assert resume.await_count == 1
        with pytest.raises(barrier_module.BarrierError):
            await barrier.quiesce(**args)
        await barrier.quiesce(
            operation_id="b" * 32, native_lease_generation=1, expected_state_generation=1
        )
        assert barrier.generation == 2
        owner.generation = 2
        with pytest.raises(barrier_module.BarrierError, match="stale_owner"):
            await barrier.resume(
                operation_id="b" * 32, native_lease_generation=1, state_generation=2
            )
        with pytest.raises(barrier_module.BarrierError, match="identity"):
            await barrier.resume(
                operation_id="b" * 32, native_lease_generation=2, state_generation=2
            )
        assert barrier.blocks_input

    asyncio.run(run())


@pytest.mark.parametrize("failure", ["pause", "resume", "owner", "timeout", "cancel", "late_work"])
def test_uncertainty_retains_admission_gate(barrier_module, failure):
    async def run():
        barrier, owner, pause, resume = make_barrier(barrier_module, timeout_s=0.01)
        if failure == "pause":
            pause.side_effect = RuntimeError("stage failed")
        elif failure == "owner":
            pause.side_effect = lambda: setattr(owner, "generation", 2)
        elif failure in {"timeout", "cancel"}:
            pause.side_effect = asyncio.Event().wait
        elif failure == "late_work":
            barrier.assert_idle.side_effect = [None, RuntimeError("late output")]
        args = {
            "operation_id": "a" * 32,
            "native_lease_generation": 1,
            "expected_state_generation": 0,
        }
        if failure == "resume":
            await barrier.quiesce(**args)
            resume.side_effect = RuntimeError("resume failed")
            with pytest.raises(RuntimeError):
                await barrier.resume(
                    operation_id="a" * 32, native_lease_generation=1, state_generation=1
                )
        elif failure == "cancel":
            task = asyncio.create_task(barrier.quiesce(**args))
            await asyncio.sleep(0)
            task.cancel()
            with pytest.raises(asyncio.CancelledError):
                await task
        else:
            with pytest.raises((RuntimeError, TimeoutError)):
                await barrier.quiesce(**args)
        assert barrier.blocks_input and barrier.phase == "uncertain"
        resume.side_effect = None
        await barrier.release_after_close()
        assert not barrier.blocks_input

    asyncio.run(run())


def test_busy_boundary_and_wrong_generation_have_no_stage_effect(barrier_module):
    async def run():
        barrier, _, pause, _ = make_barrier(
            barrier_module, assert_idle=Mock(side_effect=RuntimeError("busy"))
        )
        with pytest.raises(RuntimeError, match="busy"):
            await barrier.quiesce(
                operation_id="a" * 32, native_lease_generation=1, expected_state_generation=0
            )
        assert not barrier.blocks_input and not barrier.used_ids
        with pytest.raises(barrier_module.BarrierError):
            await barrier.quiesce(
                operation_id="a" * 32, native_lease_generation=True, expected_state_generation=0
            )
        pause.assert_not_awaited()

    asyncio.run(run())


def test_concurrent_retry_and_bounded_operation_history(barrier_module):
    async def run():
        barrier, _, pause, _ = make_barrier(barrier_module)
        gate = asyncio.Event()
        pause.side_effect = gate.wait
        args = {
            "operation_id": "a" * 32,
            "native_lease_generation": 1,
            "expected_state_generation": 0,
        }
        tasks = [asyncio.create_task(barrier.quiesce(**args)) for _ in range(2)]
        await asyncio.sleep(0)
        assert barrier.blocks_input
        gate.set()
        results = await asyncio.gather(*tasks)
        assert results[0] == results[1] and pause.await_count == 1
        barrier.used_ids.update(f"{i:032x}" for i in range(64))
        await barrier.resume(operation_id="a" * 32, native_lease_generation=1, state_generation=1)
        with pytest.raises(barrier_module.BarrierError, match="history_full"):
            await barrier.quiesce(
                operation_id="b" * 32, native_lease_generation=1, expected_state_generation=1
            )
        assert not barrier.blocks_input

    asyncio.run(run())


def source_methods(source, path, name, methods, scope=None):
    tree = ast.parse((source / path).read_text())
    parent = next(n for n in tree.body if isinstance(n, ast.ClassDef) and n.name == name)
    parent.bases, parent.keywords, parent.decorator_list = [], [], []
    parent.body = [n for n in parent.body if getattr(n, "name", "") in methods]
    assert len(parent.body) == len(methods)
    module = ast.Module(
        body=[
            ast.ImportFrom(module="__future__", names=[ast.alias(name="annotations")], level=0),
            parent,
        ],
        type_ignores=[],
    )
    env = {"asyncio": asyncio, **(scope or {})}
    exec(compile(ast.fix_missing_locations(module), str(source / path), "exec"), env)
    return env[name]


def stage_harness(source):
    cls = source_methods(
        source,
        "vllm_omni/engine/duplex_orchestrator.py",
        "DuplexOrchestrator",
        {"_require_exclusive_state_control", "pause_dedicated_session", "resume_dedicated_session"},
    )
    value = cls()
    value._state_control_frontend_count = 1
    value._membership = None
    value.duplex_session_config = SimpleNamespace(max_sessions=1)
    value.session_manager = SimpleNamespace(
        _state_barrier_session="native", runners={"native": object()}, _admitting=set(), _closing={}
    )
    value.request_states = {"request": SimpleNamespace(session_id="native")}
    value.stage_pools = [
        SimpleNamespace(
            stage_id=i,
            is_distributed=False,
            stage_type="llm",
            live_replica_ids=lambda: (0,),
            collective_rpc=AsyncMock(return_value=None),
            stage_vllm_config=SimpleNamespace(
                parallel_config=SimpleNamespace(
                    tensor_parallel_size=1, pipeline_parallel_size=1, data_parallel_size=1
                )
            ),
        )
        for i in range(3)
    ]
    return value


def test_orchestrator_pauses_all_stages_without_cache_clear(source):
    async def run():
        value = stage_harness(source)
        await value.pause_dedicated_session("native")
        for pool in value.stage_pools:
            pool.collective_rpc.assert_awaited_once_with(
                replica_id=0,
                method="pause_scheduler",
                timeout=4,
                kwargs={"mode": "keep", "clear_cache": False},
            )
        await value.resume_dedicated_session("native")
        for pool in value.stage_pools:
            assert pool.collective_rpc.await_args.kwargs["method"] == "resume_scheduler"

    asyncio.run(run())


@pytest.mark.parametrize(
    "kind",
    [
        "shared",
        "multi_frontend",
        "unrelated",
        "remote",
        "diffusion",
        "unknown_type",
        "stage_limit",
        "tp",
        "missing_ack",
    ],
)
def test_stage_guards_reject_unsafe_pause(source, kind):
    async def run():
        value = stage_harness(source)
        if kind == "shared":
            value.duplex_session_config.max_sessions = 2
        elif kind == "multi_frontend":
            value._state_control_frontend_count = 2
        elif kind == "unrelated":
            value.request_states["other"] = object()
        elif kind == "remote":
            value.stage_pools[0].is_distributed = True
        elif kind == "diffusion":
            value.stage_pools[0].stage_type = "diffusion"
        elif kind == "unknown_type":
            value.stage_pools[0].stage_type = "unknown"
        elif kind == "stage_limit":
            value.stage_pools *= 3
        elif kind == "tp":
            value.stage_pools[0].stage_vllm_config.parallel_config.tensor_parallel_size = 2
        else:
            value.stage_pools[0].collective_rpc.return_value = {"supported": False}
        with pytest.raises(RuntimeError):
            await value.pause_dedicated_session("native")
        if kind != "missing_ack":
            for pool in value.stage_pools:
                pool.collective_rpc.assert_not_awaited()

    asyncio.run(run())


def idle_runner(source, barrier_module):
    cls = source_methods(
        source,
        "vllm_omni/engine/duplex/session/runner.py",
        "DuplexSessionRunner",
        {"assert_turn_boundary"},
        {"BarrierError": barrier_module.BarrierError},
    )
    value = cls()
    value.closing, value._handling_item, value._pending_input_appends = False, False, 0
    value._mailbox = asyncio.Queue()
    value.session = SimpleNamespace(
        active_response_id=None, _response=SimpleNamespace(draining_response_by_request={})
    )
    value.tasks = SimpleNamespace(append_tasks={}, active_response_task=None)
    value._background_tasks, value._deferred_silence = set(), None
    value.model_state = SimpleNamespace(
        pending_silence_task=None,
        committed_audio_payload=None,
        deferred_response_create=False,
        context_locked=True,
        audio_buffer=SimpleNamespace(has_pending=lambda: False, has_reserved=lambda: False),
    )
    value.control = SimpleNamespace(_detector=None)
    value.tool_calls = []
    value.model = SimpleNamespace(_input_transcriptions={})
    value.ctx = SimpleNamespace(history_calibration=None)
    return value


@pytest.mark.parametrize("accepted", [True, False])
def test_actual_append_context_latch_preserves_idle_pause_and_resume(
    source, barrier_module, accepted
):
    async def run():
        value = idle_runner(source, barrier_module)
        value.model_state.context_locked = False
        # Execute the actual pinned append method, including the sticky policy
        # assignment, rather than substituting a manually unlocked idle state.
        cls = source_methods(
            source,
            "vllm_omni/engine/duplex/session/append_task.py",
            "AppendAttempt",
            {"_submit"},
            {"DuplexSessionState": SimpleNamespace(CLOSED="closed")},
        )
        attempt = cls()
        value.session.state = "open"
        value.session.epoch = 0
        attempt.ctx = SimpleNamespace(session=value.session, model_state=value.model_state)
        attempt.model = SimpleNamespace(
            append_runtime_input=AsyncMock(return_value=(accepted, True))
        )
        attempt.retained_committed_payload = attempt.pcm_reservation = None
        attempt.payload, attempt.operation_id, attempt.epoch, attempt.final = {}, "input", 0, False
        attempt.input_audio_part = attempt.input_audio_parts = attempt.on_append_accepted = None
        attempt.discard_retained_audio, attempt.abandon = Mock(), Mock()
        assert await attempt._submit() is accepted
        attempt.model.append_runtime_input.assert_awaited_once()
        assert value.model_state.context_locked is accepted

        barrier, _, pause, resume = make_barrier(
            barrier_module, assert_idle=value.assert_turn_boundary
        )
        receipt = await barrier.quiesce(
            operation_id="a" * 32, native_lease_generation=1, expected_state_generation=0
        )
        assert receipt["phase"] == "paused"
        assert value.model_state.context_locked is accepted
        await barrier.resume(operation_id="a" * 32, native_lease_generation=1, state_generation=1)
        assert barrier.phase == "running" and value.model_state.context_locked is accepted
        pause.assert_awaited_once()
        resume.assert_awaited_once()

    asyncio.run(run())


@pytest.mark.parametrize(
    "kind",
    [
        "active",
        "mailbox",
        "handling",
        "input",
        "append_task",
        "response_task",
        "background",
        "silence",
        "buffer",
        "commit",
        "vad",
        "tools",
        "asr",
        "calibration",
    ],
)
def test_real_runner_refuses_unsettled_owners(source, barrier_module, kind):
    async def run():
        value = idle_runner(source, barrier_module)
        value.assert_turn_boundary()
        future = asyncio.get_running_loop().create_future()
        if kind == "active":
            value.session.active_response_id = "response"
        elif kind == "mailbox":
            value._mailbox.put_nowait(object())
        elif kind == "handling":
            value._handling_item = True
        elif kind == "input":
            value._pending_input_appends = 1
        elif kind == "append_task":
            value.tasks.append_tasks[future] = object()
        elif kind == "response_task":
            value.tasks.active_response_task = future
        elif kind == "background":
            value._background_tasks.add(future)
        elif kind == "silence":
            value.model_state.pending_silence_task = future
        elif kind == "buffer":
            value.model_state.audio_buffer.has_reserved = lambda: True
        elif kind == "commit":
            value.model_state.committed_audio_payload = {"private": "input"}
        elif kind == "vad":
            value.control._detector = object()
        elif kind == "tools":
            value.tool_calls.append(object())
        elif kind == "asr":
            value.model._input_transcriptions["request"] = object()
        else:
            value.ctx.history_calibration = SimpleNamespace(tasks={"response": future})
        with pytest.raises(barrier_module.BarrierError):
            value.assert_turn_boundary()
        assert not future.cancelled()

    asyncio.run(run())


@pytest.mark.parametrize("phase", ["paused", "resuming", "uncertain"])
def test_late_stage_output_cannot_emit_after_paused_boundary(source, phase):
    cls = source_methods(
        source,
        "vllm_omni/engine/duplex/session/runner.py",
        "DuplexSessionRunner",
        {"on_stage_output"},
    )
    value = cls()
    value.state_barrier = SimpleNamespace(phase=phase)
    value._invalidate_state_barrier = Mock()
    value.model = SimpleNamespace(is_input_transcription=Mock())
    assert value.on_stage_output(0, object(), None, request_id="request", context=object()) is True
    value._invalidate_state_barrier.assert_called_once()
    value.model.is_input_transcription.assert_not_called()


def test_admission_refuses_before_reserving_and_close_remains_available(source):
    class Close:
        reason = "client_close"

    cls = source_methods(
        source,
        "vllm_omni/engine/duplex/session/manager.py",
        "DuplexSessionManager",
        {"_dispatch_command"},
        {"CloseSession": Close},
    )
    manager = cls()
    runner = SimpleNamespace(session=SimpleNamespace(session_id="native", epoch=4))
    manager.runners = {"native": runner}
    manager._state_barrier_session = "native"
    manager._emit_raw, manager._error_event, manager.close_from_runner = Mock(), Mock(), Mock()
    manager._dispatch_command(SimpleNamespace(session_id="native", command=object()))
    manager._emit_raw.assert_called_once()
    manager._dispatch_command(SimpleNamespace(session_id="native", command=Close()))
    manager.close_from_runner.assert_called_once_with(runner, "client_close")
