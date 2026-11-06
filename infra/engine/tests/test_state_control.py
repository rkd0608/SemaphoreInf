"""Native manager authorization, ownership changes and inspection result boundaries."""

import asyncio
import json
from types import SimpleNamespace
from unittest.mock import AsyncMock, Mock

import pytest

from infra.engine.tests.test_quiesce import source_methods


class NativeError(RuntimeError):
    def __init__(self, message, *, code, **_kwargs):
        super().__init__(message)
        self.code = code


def manager_harness(source):
    cls = source_methods(
        source,
        "vllm_omni/engine/duplex/session/manager.py",
        "DuplexSessionManager",
        {"_require_runner", "_check_native_state_lease", "inspect_state", "query_state"},
        {"DuplexSessionError": NativeError},
    )
    manager = cls()
    session = SimpleNamespace(
        session_id="native",
        lease_generation=3,
        resource_request_ids=lambda: ["request"],
        lease=SimpleNamespace(
            terminal_reason=None,
            idle_expired=lambda _: False,
            disconnect_grace_expired=lambda _: False,
        ),
    )
    runner = SimpleNamespace(
        session=session,
        closing=False,
        state_barrier=SimpleNamespace(phase="uncertain", result=lambda: {"phase": "uncertain"}),
    )
    manager.runners = {"native": runner}
    manager._clock = lambda: 1
    manager._put_result = AsyncMock()
    manager.stage_port = SimpleNamespace(
        inspect_session_state=AsyncMock(return_value={"stages": []})
    )
    return manager, session


@pytest.mark.parametrize("change", ["valid", "replacement", "expired"])
def test_manager_rechecks_native_barrier_after_stage_await(source, barrier_module, change):
    class QuiesceMessage:
        pass

    async def run():
        cls = source_methods(
            source,
            "vllm_omni/engine/duplex/session/manager.py",
            "DuplexSessionManager",
            {"_require_runner", "_check_native_state_lease", "control_state_barrier"},
            {"DuplexSessionError": NativeError, "QuiesceDuplexSessionMessage": QuiesceMessage},
        )
        original, session = manager_harness(source)
        manager = cls()
        manager.__dict__.update(original.__dict__)
        manager.runtime_config = SimpleNamespace(max_sessions=1)
        manager._admitting = set()
        manager._state_barrier_session = None
        runner = manager.runners["native"]

        async def pause():
            if change == "replacement":
                manager.runners["native"] = SimpleNamespace(session=session, closing=False)
            elif change == "expired":
                session.lease.terminal_reason = "expired"

        runner.state_barrier = barrier_module.DedicatedTurnBarrier(
            assert_idle=Mock(),
            confirm_native_lease=lambda g: manager._check_native_state_lease(session, g),
            pause_stages=pause,
            resume_stages=AsyncMock(),
            watermark=lambda: {"input_seq": 0},
        )
        message = QuiesceMessage()
        message.session_id = "native"
        message.operation_id = "a" * 32
        message.expected_lease_generation = 3
        message.expected_state_generation = 0
        await manager.control_state_barrier(message)
        assert manager._put_result.await_args.kwargs["ok"] is (change == "valid")
        assert manager._state_barrier_session == "native" and runner.state_barrier.blocks_input

    asyncio.run(run())


@pytest.mark.parametrize(
    "change", ["none", "stale", "expiry", "replacement", "no_owners", "boolean", "terminal"]
)
def test_real_manager_rechecks_authority_across_worker_await(source, change):
    async def run():
        manager, session = manager_harness(source)
        generation = 3
        if change == "stale":

            async def worker(_):
                session.lease_generation = 4
                return {"stages": []}

            manager.stage_port.inspect_session_state.side_effect = worker
        elif change == "replacement":

            async def worker(_):
                manager.runners["native"] = SimpleNamespace(session=session, closing=False)
                return {"stages": []}

            manager.stage_port.inspect_session_state.side_effect = worker
        elif change == "expiry":
            session.lease.idle_expired = lambda _: True
        elif change == "no_owners":
            session.resource_request_ids = lambda: []
        elif change == "boolean":
            generation = True
        elif change == "terminal":
            session.lease.terminal_reason = "closed"
        await manager.inspect_state(
            SimpleNamespace(session_id="native", expected_lease_generation=generation)
        )
        result = manager._put_result.await_args.kwargs
        assert result["ok"] is (change == "none")
        if change == "none":
            assert result["state_barrier"] == {"phase": "uncertain"}
        if change != "none":
            assert isinstance(result["error"], NativeError)
            assert "state_inventory" not in result
        if change in {"expiry", "no_owners", "boolean", "terminal"}:
            manager.stage_port.inspect_session_state.assert_not_awaited()

    asyncio.run(run())


@pytest.mark.parametrize("change", ["valid", "stale", "expired", "boolean", "missing"])
def test_native_barrier_query_does_not_depend_on_worker_health(source, change):
    manager, session = manager_harness(source)
    manager.stage_port.inspect_session_state.side_effect = RuntimeError("worker_dead")
    generation = 3
    if change == "stale":
        generation = 2
    elif change == "expired":
        session.lease.disconnect_grace_expired = lambda _: True
    elif change == "boolean":
        generation = True
    elif change == "missing":
        manager.runners.clear()
    asyncio.run(
        manager.query_state(
            SimpleNamespace(session_id="native", expected_lease_generation=generation)
        )
    )
    result = manager._put_result.await_args.kwargs
    assert result["ok"] is (change == "valid")
    if change == "valid":
        assert result["state_barrier"] == {"phase": "uncertain"}
        assert "state_inventory" not in result
    else:
        assert "state_barrier" not in result
    manager.stage_port.inspect_session_state.assert_not_awaited()


@pytest.mark.parametrize("change", ["valid", "expired", "failed"])
def test_paused_session_inspection_includes_scheduler_owners_and_rechecks_native_lease(
    source, change
):
    async def run():
        manager, session = manager_harness(source)
        manager.runners["native"].state_barrier.phase = "paused"

        async def census(_ids):
            if change == "expired":
                session.lease.terminal_reason = "expired"
            elif change == "failed":
                raise RuntimeError("scheduler unavailable")
            return {"stages": [{"scope": "scheduler owners"}]}

        manager.stage_port.inspect_scheduler_ownership = AsyncMock(side_effect=census)
        await manager.inspect_state(
            SimpleNamespace(session_id="native", expected_lease_generation=3)
        )
        result = manager._put_result.await_args.kwargs
        assert result["ok"] is (change == "valid")
        if change == "valid":
            assert result["state_inventory"]["scheduler_ownership"]["stages"]
        else:
            assert "state_inventory" not in result
        manager.stage_port.inspect_scheduler_ownership.assert_awaited_once_with(["request"])

    asyncio.run(run())


@pytest.mark.parametrize(
    "change", ["valid", "unsupported", "wrong_stage", "false_capability", "huge", "shared"]
)
def test_native_stage_inspection_requires_bounded_exact_ack(source, monkeypatch, change):
    # The imported validator is a protocol bound, not model execution.
    import sys
    import types

    name = "vllm_omni.model_executor.state_inventory"
    module = types.ModuleType(name)
    module.validate_request_ids = lambda ids: None
    monkeypatch.setitem(sys.modules, name, module)
    cls = source_methods(
        source,
        "vllm_omni/engine/duplex_orchestrator.py",
        "DuplexOrchestrator",
        {"inspect_session_state"},
        {"json": json},
    )
    value = cls()
    report = {
        "stage_id": 0,
        "worker_rank": 0,
        "schema_version": 1,
        "complete_session_inventory": False,
        "barrier_confirmed": False,
        "checkpoint_supported": False,
        "admission_eligible": False,
    }
    result = [report]
    if change == "unsupported":
        result = {"supported": False}
    elif change == "wrong_stage":
        report["stage_id"] = 9
    elif change == "false_capability":
        report["checkpoint_supported"] = True
    elif change == "huge":
        report["extra"] = "x" * 65536
    value.stage_pools = [
        SimpleNamespace(
            stage_id=0,
            is_distributed=False,
            live_replica_ids=lambda: (0, 1) if change == "shared" else (0,),
            collective_rpc=AsyncMock(return_value=result),
        )
    ]
    if change == "valid":
        actual = asyncio.run(value.inspect_session_state(["request"]))
        assert len(actual["stages"]) == 1 and not actual["barrier_confirmed"]
    else:
        with pytest.raises((RuntimeError, NotImplementedError)):
            asyncio.run(value.inspect_session_state(["request"]))
