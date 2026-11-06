"""Exercise actual patched engine teardown methods without importing a GPU runtime.

This deliberately isolates source methods, not a model implementation. It proves
control-flow behavior only; upstream runtime suites and GPU tests remain required.
"""

import ast
import asyncio
import hashlib
import json
import logging
import subprocess
from collections.abc import Mapping
from dataclasses import dataclass, field, fields
from pathlib import Path
from types import SimpleNamespace
from typing import ClassVar
from unittest.mock import AsyncMock, Mock
from uuid import uuid4

import pytest

COMMIT = "5917730a4b02aedb44d374173cdc1b10484ccd52"
MANAGER = "vllm_omni/engine/duplex/session/manager.py"
EVENTS = "vllm_omni/protocol/duplex/events.py"
BASE = "vllm_omni/protocol/realtime/events.py"


def test_reviewed_patch_reproduces_the_candidate(source, tmp_path):
    engine = Path(__file__).resolve().parents[3] / "engine"
    manifest = json.loads((engine / "manifest.json").read_text())
    assert manifest["base_commit"] == COMMIT
    for item in manifest["files"]:
        if item["base_sha256"] is None:
            assert not (tmp_path / item["path"]).exists()
            continue
        data = subprocess.check_output(["git", "-C", str(source), "show", f"HEAD:{item['path']}"])
        assert hashlib.sha256(data).hexdigest() == item["base_sha256"]
        target = tmp_path / item["path"]
        target.parent.mkdir(parents=True, exist_ok=True)
        target.write_bytes(data)
    for item in manifest["patches"]:
        patch = engine / item["path"]
        assert hashlib.sha256(patch.read_bytes()).hexdigest() == item["sha256"]
        subprocess.run(["git", "apply", "--check", str(patch)], cwd=tmp_path, check=True)
        subprocess.run(["git", "apply", str(patch)], cwd=tmp_path, check=True)
    for item in manifest["files"]:
        assert (
            hashlib.sha256((tmp_path / item["path"]).read_bytes()).hexdigest()
            == item["patched_sha256"]
        )
        assert (source / item["path"]).read_bytes() == (tmp_path / item["path"]).read_bytes()


def classes(root, *, original=False):
    scope = {
        "asyncio": asyncio,
        "dataclass": dataclass,
        "field": field,
        "fields": fields,
        "Mapping": Mapping,
        "ClassVar": ClassVar,
        "uuid4": uuid4,
        "logger": logging.getLogger(__name__),
        "__name__": __name__,
    }

    def load(path, names, methods=None):
        text = (
            subprocess.check_output(["git", "-C", str(root), "show", f"HEAD:{path}"], text=True)
            if original
            else (root / path).read_text()
        )
        selected = []
        for node in ast.parse(text).body:
            name = getattr(node, "name", None)
            if isinstance(node, ast.Assign):
                name = getattr(node.targets[0], "id", None)
            if name in names:
                if methods and name == "DuplexSessionManager":
                    node.body = [n for n in node.body if getattr(n, "name", "") in methods]
                selected.append(node)
        module = ast.Module(
            body=[
                ast.ImportFrom(module="__future__", names=[ast.alias(name="annotations")], level=0),
                *selected,
            ],
            type_ignores=[],
        )
        exec(compile(ast.fix_missing_locations(module), str(root / path), "exec"), scope)

    load(BASE, {"new_event_id", "wire_value", "_IDENTITY_FIELDS", "RealtimeEvent"})
    load(EVENTS, {"SessionClosed", "SessionExpired"})
    load(
        MANAGER,
        {"_PendingSessionCleanup", "_PendingRequestCleanup", "DuplexSessionManager"},
        {
            "_close_runner",
            "_finalize_pending_cleanup",
            "finalize_closed_sessions",
            "_run_request_cleanup",
            "_rollback_open",
        },
    )
    return scope


def harness(scope):
    session = SimpleNamespace(
        session_id="native-session",
        lease_generation=7,
        resource_request_ids=lambda *, submitted: ["submitted" if submitted else "reserved"],
        begin_close=Mock(),
        close=Mock(),
        release_all_requests=Mock(),
    )
    runner = SimpleNamespace(
        session=session,
        closed_emitted=False,
        close=AsyncMock(),
        expire=AsyncMock(),
        shutdown=AsyncMock(),
    )
    runner.mark_closed_emitted = Mock(side_effect=lambda: setattr(runner, "closed_emitted", True))
    manager = scope["DuplexSessionManager"]()
    manager.runners = {session.session_id: runner}
    manager._closing = {}
    manager._session_snapshots = {session.session_id: session}
    manager._state_barrier_session = None
    manager._outputs = {}
    manager._pending_request_cleanups = {}
    manager._request_cleanups_in_progress = set()
    manager.runtime_config = SimpleNamespace(replica_policy="legacy")
    manager.stage_port = SimpleNamespace(
        cleanup=AsyncMock(),
        release_session=Mock(),
        verify_session_released=AsyncMock(return_value=True),
    )
    manager._unregister_session_requests = Mock()
    manager.emit = Mock()
    return manager, runner


def terminal(manager):
    return manager.emit.call_args.args[1][0].to_realtime()


def test_original_engine_closes_even_when_cleanup_failed(source):
    scope = classes(source, original=True)
    manager, runner = harness(scope)
    manager.stage_port.cleanup.side_effect = RuntimeError("stage unavailable")
    with pytest.raises(RuntimeError, match="stage unavailable"):
        asyncio.run(manager._close_runner(runner, kind="close", reason="client_close"))
    assert runner.session.session_id in manager._closing
    assert terminal(manager)["type"] == "session.closed"
    assert "resources_released" not in terminal(manager)


@pytest.mark.parametrize("kind", ["close", "expired"])
def test_release_requires_all_cleanup_before_signal(source, kind):
    manager, runner = harness(classes(source))
    observed = []
    manager.stage_port.release_session.side_effect = lambda _: observed.append("release")
    manager.emit.side_effect = lambda *_: observed.append("terminal")
    asyncio.run(manager._close_runner(runner, kind=kind, reason="test"))
    assert terminal(manager)["type"] == ("session.closed" if kind == "close" else "session.expired")
    assert terminal(manager)["resources_released"] is True
    assert observed == ["release", "terminal"]
    assert manager._closing == {} and manager._session_snapshots == {}
    assert manager.stage_port.cleanup.await_count == 2


@pytest.mark.parametrize("failure", ["submitted", "reserved", "slot", "runner", "cancel"])
def test_uncertain_cleanup_never_attests_release(source, failure):
    manager, runner = harness(classes(source))
    if failure in {"submitted", "reserved", "cancel"}:
        error = asyncio.CancelledError() if failure == "cancel" else RuntimeError("cleanup failed")
        manager.stage_port.cleanup.side_effect = [None, error] if failure == "reserved" else error
    elif failure == "slot":
        manager.stage_port.release_session.side_effect = RuntimeError("release failed")
    else:
        runner.close.side_effect = RuntimeError("runner failed")
    with pytest.raises(asyncio.CancelledError if failure == "cancel" else RuntimeError):
        asyncio.run(manager._close_runner(runner, kind="close", reason="test"))
    assert runner.session.session_id in manager._closing
    if failure == "runner":
        manager.stage_port.release_session.assert_not_called()
    assert terminal(manager)["resources_released"] is False


def test_runtime_terminal_is_conservative_and_not_emitted_twice(source):
    scope = classes(source)
    assert scope["SessionClosed"]().to_realtime()["resources_released"] is False
    assert scope["SessionExpired"]().to_realtime()["resources_released"] is False
    manager, runner = harness(scope)
    runner.close.side_effect = lambda *_args, **_kwargs: setattr(runner, "closed_emitted", True)
    asyncio.run(manager._close_runner(runner, kind="close", reason="test"))
    manager.emit.assert_not_called()


def test_failed_barrier_reopen_cannot_attest_reusable_capacity(source):
    scope = classes(source)
    manager, runner = harness(scope)
    manager._state_barrier_session = runner.session.session_id
    runner.state_barrier = SimpleNamespace(
        release_after_close=AsyncMock(side_effect=RuntimeError("stage paused"))
    )
    with pytest.raises(RuntimeError, match="stage paused"):
        asyncio.run(manager._close_runner(runner, kind="close", reason="test"))
    assert terminal(manager)["resources_released"] is False
    assert manager._state_barrier_session == runner.session.session_id
    assert runner.session.session_id in manager._closing
    manager.stage_port.release_session.assert_not_called()
    pending = manager._closing[runner.session.session_id]
    runner.state_barrier.release_after_close.side_effect = None
    assert asyncio.run(manager._finalize_pending_cleanup(pending, runner.session))
    assert manager._state_barrier_session is None and not manager._closing
    manager.stage_port.release_session.assert_called_once()


def test_request_cleanup_retry_cannot_bypass_absence_or_barrier_reopen(source):
    async def run():
        scope = classes(source)
        manager, runner = harness(scope)
        manager.stage_port.verify_session_released.return_value = False
        with pytest.raises(RuntimeError, match="absence_unconfirmed"):
            await manager._close_runner(runner, kind="close", reason="test")
        pending = manager._closing[runner.session.session_id]
        key = (pending.session_id, pending.lease_generation)
        request_cleanup = scope["_PendingRequestCleanup"](
            session_id=pending.session_id,
            lease_generation=pending.lease_generation,
            request_ids=("submitted", "reserved"),
            abort=True,
            closing=pending,
        )
        manager._pending_request_cleanups[key] = request_cleanup
        manager._request_cleanups_in_progress.add(key)
        with pytest.raises(RuntimeError, match="absence_unconfirmed"):
            await manager._run_request_cleanup(key, request_cleanup)
        assert manager._pending_request_cleanups[key] is request_cleanup
        assert manager._closing[pending.session_id] is pending
        manager.stage_port.release_session.assert_not_called()
        manager.stage_port.verify_session_released.return_value = True
        await manager._run_request_cleanup(key, request_cleanup)
        assert not manager._closing and not manager._pending_request_cleanups
        assert not manager._request_cleanups_in_progress
        manager.stage_port.release_session.assert_called_once_with(pending.session_id)

    asyncio.run(run())


def test_failed_open_with_started_runner_keeps_reservation_until_proof(source):
    async def run():
        manager, runner = harness(classes(source))
        manager.stage_port.verify_session_released.return_value = False
        await manager._rollback_open(
            runner.session.session_id,
            session=runner.session,
            runner=runner,
            release_reservation=True,
        )
        runner.shutdown.assert_awaited_once()
        assert runner.session.session_id in manager._closing
        manager.stage_port.release_session.assert_not_called()
        manager.stage_port.verify_session_released.return_value = True
        pending = manager._closing[runner.session.session_id]
        assert await manager._finalize_pending_cleanup(pending, runner.session)
        manager.stage_port.release_session.assert_called_once()

    asyncio.run(run())


@pytest.mark.parametrize("proof", [False, None, 1, "true"])
def test_logical_cleanup_without_explicit_worker_absence_holds_native_slot(source, proof):
    scope = classes(source)
    manager, runner = harness(scope)
    manager.stage_port.verify_session_released.return_value = proof
    with pytest.raises(RuntimeError, match="absence_unconfirmed"):
        asyncio.run(manager._close_runner(runner, kind="close", reason="test"))
    assert runner.session.session_id in manager._closing
    assert terminal(manager)["resources_released"] is False
    manager.stage_port.release_session.assert_not_called()
