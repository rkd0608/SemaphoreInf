"""Actual connector mapping code, POSIX objects and controlled close failures.

Linux lockfile paths and object serialization are isolated. No CUDA/model runtime
is initialized and no result represents peer, heap-payload or complete absence.
"""

import ast
import builtins
import fcntl
import hashlib
import importlib.util
import logging
import os
import sys
import threading
import uuid
from collections import OrderedDict
from contextlib import ExitStack
from multiprocessing import shared_memory
from types import SimpleNamespace
from typing import Any
from unittest.mock import Mock

import pytest

from infra.engine.tests.test_quiesce import source_methods
from infra.engine.tests.test_worker_payload_idle import host, start, stop

ROOT = "vllm_omni/distributed/omni_connectors/"


@pytest.fixture
def ownership(source):
    spec = importlib.util.spec_from_file_location(
        "shm_ownership_under_test", source / (ROOT + "utils/shm_ownership.py")
    )
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    # Isolate fault injection from the stdlib used by other fixtures.
    module.shared_memory = SimpleNamespace(SharedMemory=shared_memory.SharedMemory)
    return module


@pytest.fixture
def connector(source, ownership, tmp_path):
    def local(path):
        return tmp_path / os.path.basename(path)

    class FileOS:
        def __getattr__(self, name):
            return getattr(os, name)

        def remove(self, path):
            os.remove(local(path))

    cls = source_methods(
        source,
        ROOT + "connectors/shm_connector.py",
        "SharedMemoryConnector",
        {
            "__init__",
            "put",
            "get",
            "_get_by_key",
            "_get_data_with_lock",
            "_read_shm_bytes",
            "_write_shm_bytes",
            "cleanup",
            "_cleanup_key_locked",
            "cleanup_prefix_confirmed",
            "retire_local_mappings_confirmed",
            "close",
        },
        {
            "Any": Any,
            "OrderedDict": OrderedDict,
            "threading": threading,
            "os": FileOS(),
            "hashlib": hashlib,
            "fcntl": fcntl,
            "open": lambda path, mode: builtins.open(local(path), mode),
            "SharedMemoryOwnership": ownership.SharedMemoryOwnership,
            "logger": logging.getLogger(__name__),
            "_wakeup_directory": lambda: str(tmp_path),
        },
    )
    value = cls({})
    value.serialize_obj = value.deserialize_obj = lambda data: data
    value.reap_consumed = lambda **kwargs: None
    value._wake_receiver = lambda _: None
    value._close_wakeups = lambda: None
    yield value
    value.close()


def key():
    return "mo_" + uuid.uuid4().hex[:16]


def assert_scoped(report):
    assert report["scope"] == "connector_owned_local_shm_mappings_only"
    assert report["local_mappings_absent"] is True
    for flag in (
        "other_process_readers_verified",
        "shm_names_absent",
        "worker_transfer_absence_verified",
        "admission_eligible",
    ):
        assert report[flag] is False


@pytest.mark.parametrize("metadata", [True, False])
def test_actual_connector_round_trip_closes_every_mapping(connector, metadata):
    name = key()
    success, size, meta = connector.put("0", "1", name, b"private-payload")
    assert success and size == 15
    assert not connector._mapping_owner._handles
    payload, received_size = connector.get("0", "1", name, meta if metadata else None)
    assert payload.startswith(b"private-payload") and not any(payload[15:])
    # Darwin rounds POSIX allocation sizes. Key-only lookup preserves existing
    # physical-size semantics; production Linux/framing is a separate runtime gate.
    assert received_size == len(payload) and (not metadata or received_size == 15)
    assert not connector._mapping_owner._handles
    assert_scoped(connector.retire_local_mappings_confirmed())
    with pytest.raises(FileNotFoundError):
        shared_memory.SharedMemory(name=name)


def test_key_replacement_owns_old_unlink_handle_too(connector):
    name = key()
    assert connector.put("0", "1", name, b"old")[0]
    assert connector.put("0", "1", name, b"replacement")[0]
    payload, size = connector.get("0", "1", name)
    assert payload.startswith(b"replacement") and not any(payload[11:]) and size == len(payload)
    assert_scoped(connector.retire_local_mappings_confirmed())


def test_strict_name_cleanup_closes_both_unlink_and_probe_handles(connector):
    prefix = key() + "_"
    assert connector.put("0", "1", prefix + "0", b"data")[0]
    assert connector.cleanup_prefix_confirmed(prefix)["tracked_names_absent"]
    assert_scoped(connector.retire_local_mappings_confirmed())


@pytest.mark.parametrize("size", [0, -1, True, 1.5, "3", 1 << 20])
def test_invalid_read_size_cannot_escape_a_mapping(connector, size):
    name = key()
    assert connector.put("0", "1", name, b"data")[0]
    with pytest.raises(ValueError, match="payload_size"):
        connector._read_shm_bytes({"name": name, "size": size})
    assert_scoped(connector.retire_local_mappings_confirmed())
    assert connector.cleanup(name)


def test_exported_view_survives_unlink_and_blocks_confirmation_until_released(ownership):
    owner = ownership.SharedMemoryOwnership()
    name = key()
    view = None
    try:
        with pytest.raises(ownership.SharedMemoryOwnershipError, match="exported_view"):
            with owner.open(name, create=True, size=4) as segment:
                segment.buf[:4] = b"live"
                view = segment.buf[:4]
                segment.unlink()
        assert bytes(view) == b"live"
        assert len(owner._handles) == len(owner._retryable) == 1
        with pytest.raises(ownership.SharedMemoryOwnershipError, match="exported_view"):
            owner.retire_confirmed()
        with pytest.raises(ownership.SharedMemoryOwnershipError, match="unavailable"):
            with owner.open(name):
                pass
        view.release()
        assert_scoped(owner.retire_confirmed())
        assert not owner._handles and not owner._retryable
        assert segment._mmap is None and segment._fd == -1
    finally:
        if view is not None:
            view.release()
        owner.retire_confirmed()


def test_local_confirmation_does_not_unlink_names_or_retire_peer_readers(ownership):
    owner = ownership.SharedMemoryOwnership()
    name = key()
    with owner.open(name, create=True, size=4) as segment:
        segment.buf[:4] = b"live"
        peer = shared_memory.SharedMemory(name=name)
    try:
        assert_scoped(owner.retire_confirmed())
        assert bytes(peer.buf[:4]) == b"live"
        probe = shared_memory.SharedMemory(name=name)
        probe.close()
    finally:
        peer.unlink()
        peer.close()


@pytest.mark.parametrize("operation", ["missing", "exists"])
def test_expected_constructor_misses_have_no_mapping(ownership, operation):
    owner = ownership.SharedMemoryOwnership()
    name = key()
    existing = (
        shared_memory.SharedMemory(name=name, create=True, size=1)
        if operation == "exists"
        else None
    )
    try:
        error = FileExistsError if existing else FileNotFoundError
        with pytest.raises(error):
            with owner.open(name, create=existing is not None, size=1):
                pass
        assert_scoped(owner.retire_confirmed())
        assert not owner._handles and not owner._active
    finally:
        if existing:
            existing.unlink()
            existing.close()


@pytest.mark.parametrize("failure", [OSError, FileNotFoundError, FileExistsError, ValueError])
def test_failed_constructor_retains_partially_initialized_object(ownership, failure):
    class FailedInit(shared_memory.SharedMemory):
        def __init__(self, *args, **kwargs):
            super().__init__(*args, **kwargs)
            raise failure("injected after OS allocation")

    ownership.shared_memory.SharedMemory = FailedInit
    owner = ownership.SharedMemoryOwnership()
    with pytest.raises(failure):
        with owner.open(key(), create=True, size=1):
            pass
    assert len(owner._handles) == 1 and owner._uncertain and owner._active == 0
    retained = next(iter(owner._handles.values()))
    try:
        with pytest.raises(ownership.SharedMemoryOwnershipError, match="uncertain"):
            owner.retire_confirmed()
        assert retained._fd >= 0
    finally:
        retained.unlink()
        shared_memory.SharedMemory.close(retained)


@pytest.mark.parametrize("after_close", [True, False])
def test_uncertain_os_close_is_retained_and_never_retried(ownership, after_close):
    calls = []

    class FailedClose(shared_memory.SharedMemory):
        def close(self):
            calls.append(self)
            if after_close:
                super().close()
            raise OSError("injected uncertain descriptor result")

    ownership.shared_memory.SharedMemory = FailedClose
    owner = ownership.SharedMemoryOwnership()
    try:
        with pytest.raises(OSError):
            with owner.open(key(), create=True, size=1) as segment:
                segment.unlink()
        assert len(calls) == 1
        for _ in range(2):
            with pytest.raises(ownership.SharedMemoryOwnershipError, match="uncertain"):
                owner.retire_confirmed()
        assert len(calls) == 1 and len(owner._handles) == 1
    finally:
        shared_memory.SharedMemory.close(segment)
        # Prevent the injected test-only destructor from logging another error.
        segment.close = lambda: None


def test_active_mapping_refuses_observation_and_bound_is_enforced(ownership):
    owner = ownership.SharedMemoryOwnership()
    with owner.open(key(), create=True, size=1) as segment:
        segment.unlink()
        with pytest.raises(ownership.SharedMemoryOwnershipError, match="still_active"):
            owner.retire_confirmed()
    assert_scoped(owner.retire_confirmed())
    name = key()
    seed = shared_memory.SharedMemory(name=name, create=True, size=1)
    try:
        with ExitStack() as stack:
            for _ in range(64):
                stack.enter_context(owner.open(name))
            with pytest.raises(ownership.SharedMemoryOwnershipError, match="limit"):
                stack.enter_context(owner.open(name))
        assert_scoped(owner.retire_confirmed())
    finally:
        seed.unlink()
        seed.close()


def test_close_blocks_data_opens_but_allows_cleanup_without_erasing_uncertainty(ownership):
    owner = ownership.SharedMemoryOwnership()
    name = key()
    seed = shared_memory.SharedMemory(name=name, create=True, size=1)
    try:
        owner.stop_new_transfers()
        with pytest.raises(ownership.SharedMemoryOwnershipError, match="unavailable"):
            with owner.open(name):
                pass
        with owner.open(name, cleanup=True) as segment:
            segment.unlink()
        assert_scoped(owner.retire_confirmed())
    finally:
        seed.close()


def test_connector_close_refuses_further_transfers(connector):
    assert connector.put("0", "1", key(), b"data")[0]
    connector.close()
    assert not connector.put("0", "1", key(), b"data")[0]
    assert_scoped(connector.retire_local_mappings_confirmed())


def test_worker_observes_real_connector_inside_loop_fence(source, connector):
    value = host(source)
    value._omni_connector = connector
    value.inspect_payload_transport_idle.__func__.__globals__["SharedMemoryConnector"] = type(
        connector
    )
    start(value)
    try:
        assert value._work_available.entered.wait(timeout=2)
        assert value._save_work_available.entered.wait(timeout=2)
        report = value.inspect_payload_transport_idle(retire_local_shm_mappings=True)
        assert_scoped(report["local_shm_mappings"])
        assert not report["worker_transfer_absence_verified"] and not report["admission_eligible"]
        with connector._mapping_owner.open(key(), create=True, size=1) as segment:
            segment.unlink()
            with pytest.raises(RuntimeError, match="still_active"):
                value.inspect_payload_transport_idle(retire_local_shm_mappings=True)
        # Pending owners block the control before any mapping retirement.
        value._pending_save_counts["r"] = 1
        with pytest.raises(RuntimeError, match="state_remaining"):
            value.inspect_payload_transport_idle(retire_local_shm_mappings=True)
    finally:
        stop(value)


@pytest.mark.parametrize("bad", [True, None, object()])
def test_worker_mapping_observation_rejects_unreviewed_connector(source, bad):
    value = host(source)
    value.inspect_payload_transport_idle.__func__.__globals__["SharedMemoryConnector"] = type(
        "Expected", (), {}
    )
    value._omni_connector = bad
    # None is a recognized no-connector layout; unknown objects need live loops
    # before reaching the exact connector check.
    finished = threading.Event()
    threads = [] if bad is None else [threading.Thread(target=finished.wait) for _ in range(2)]
    for thread in threads:
        thread.start()
    if threads:
        value._recv_thread, value._save_thread = threads
    try:
        with pytest.raises(NotImplementedError, match="connector_layout"):
            value.inspect_payload_transport_idle(retire_local_shm_mappings=True)
    finally:
        finished.set()
        for thread in threads:
            thread.join(timeout=2)
            assert not thread.is_alive()


def test_worker_rejects_nonboolean_mapping_control(source):
    with pytest.raises(ValueError, match="mapping_observation"):
        host(source).inspect_payload_transport_idle(retire_local_shm_mappings=1)


def test_original_read_reports_success_despite_live_mapping_then_candidate_refuses(
    source, ownership, connector
):
    """Reproduce the swallowed BufferError in the pinned helper, then new behavior."""
    retained, views = [], []

    class RetainedView(shared_memory.SharedMemory):
        def __init__(self, *args, **kwargs):
            super().__init__(*args, **kwargs)
            retained.append(self)
            views.append(self.buf[:4])

    tree = ast.parse((source / "vllm_omni/entrypoints/stage_utils.py").read_text())
    function = next(
        node
        for node in tree.body
        if isinstance(node, ast.FunctionDef) and node.name == "shm_read_bytes"
    )
    scope = {"_shm": SimpleNamespace(SharedMemory=RetainedView), "Any": Any}
    exec(compile(ast.Module(body=[function], type_ignores=[]), "stage_utils.py", "exec"), scope)
    ownership.shared_memory.SharedMemory = RetainedView
    try:
        name = key()
        seed = shared_memory.SharedMemory(name=name, create=True, size=4)
        seed.buf[:4] = b"data"
        seed.close()
        assert scope["shm_read_bytes"]({"name": name, "size": 4}) == b"data"
        assert retained[0]._mmap is not None and bytes(views[0]) == b"data"
        views[0].release()
        retained[0].close()
        # Use an ordinary producer so only the candidate reader exports a view.
        name = key()
        seed = shared_memory.SharedMemory(name=name, create=True, size=4)
        seed.buf[:4] = b"data"
        seed.close()
        with pytest.raises(ownership.SharedMemoryOwnershipError, match="exported_view"):
            connector._read_shm_bytes({"name": name, "size": 4})
        assert bytes(views[1]) == b"data" and len(connector._mapping_owner._handles) == 1
        with pytest.raises(ownership.SharedMemoryOwnershipError, match="exported_view"):
            connector.retire_local_mappings_confirmed()
        views[1].release()
        assert_scoped(connector.retire_local_mappings_confirmed())
    finally:
        for view in views:
            view.release()
        for segment in retained:
            try:
                segment.unlink()
            except FileNotFoundError:
                pass
            segment.close()


def test_retirement_excludes_new_io_until_close_returns(ownership):
    owner = ownership.SharedMemoryOwnership()
    view = None
    try:
        with pytest.raises(ownership.SharedMemoryOwnershipError, match="exported_view"):
            with owner.open(key(), create=True, size=4) as segment:
                segment.unlink()
                view = segment.buf[:4]
        view.release()
        entered, allow = threading.Event(), threading.Event()
        original_close = segment.close

        def delayed_close():
            entered.set()
            assert allow.wait(timeout=2)
            original_close()

        segment.close = delayed_close
        results = []

        def retire():
            try:
                results.append(owner.retire_confirmed())
            except BaseException as error:
                results.append(error)

        thread = threading.Thread(target=retire)
        thread.start()
        try:
            assert entered.wait(timeout=2)
            with pytest.raises(ownership.SharedMemoryOwnershipError, match="unavailable"):
                with owner.open(key()):
                    pass
            with pytest.raises(ownership.SharedMemoryOwnershipError, match="still_active"):
                owner.retire_confirmed()
        finally:
            allow.set()
            thread.join(timeout=2)
            assert not thread.is_alive()
            segment.close = original_close
        assert len(results) == 1
        assert_scoped(results[0])
    finally:
        if view is not None:
            view.release()
        owner.retire_confirmed()


@pytest.fixture
def native_path(source, connector, ownership, output_ownership, monkeypatch):
    monkeypatch.setitem(
        sys.modules, "vllm_omni.distributed.omni_connectors.utils.shm_ownership", ownership
    )
    runner = host(source)
    runner._omni_connector = connector
    runner.inspect_payload_transport_idle.__func__.__globals__["SharedMemoryConnector"] = type(
        connector
    )
    runner.requests = {}
    runner.input_batch = SimpleNamespace(req_id_to_index={})
    runner.model_intermediate_buffer = {}
    runner.execute_model_state = None
    worker_type = source_methods(
        source,
        "vllm_omni/worker/base.py",
        "OmniGPUWorkerBase",
        {"inspect_payload_transport_idle"},
        {"OutputWorkRegistry": output_ownership.OutputWorkRegistry},
    )
    worker = worker_type()
    worker.model_runner = runner
    worker.rank = 0
    worker._async_output_registry = output_ownership.OutputWorkRegistry()
    worker.vllm_config = SimpleNamespace(model_config=SimpleNamespace(stage_id=1))

    def require_empty(report):
        if report != "empty":
            raise RuntimeError("scheduler_pages_remain")

    monkeypatch.setitem(
        sys.modules,
        "vllm_omni.core.sched.session_inventory",
        SimpleNamespace(require_no_selected_scheduler_ownership=require_empty),
    )
    core_type = source_methods(
        source,
        "vllm_omni/engine/stage_engine_core_proc.py",
        "StageEngineCoreProc",
        {"omni_inspect_worker_payload_idle"},
    )
    core = core_type()
    core.scheduler = SimpleNamespace(requests={})
    core.vllm_config = worker.vllm_config
    core.omni_inspect_scheduler_ownership = Mock(return_value="empty")

    def dispatch(method, *, timeout, kwargs=None):
        assert timeout == 2
        return [getattr(worker, method)(**(kwargs or {}))]

    core.model_executor = SimpleNamespace(collective_rpc=Mock(side_effect=dispatch))
    start(runner)
    try:
        assert runner._work_available.entered.wait(timeout=2)
        assert runner._save_work_available.entered.wait(timeout=2)
        yield core, worker, runner, connector, dispatch
    finally:
        stop(runner)


def test_native_mapping_control_reaches_actual_worker_runtime_and_connector(native_path):
    core, _worker, runner, connector, _ = native_path
    report = core.omni_inspect_worker_payload_idle(["retired"], retire_local_shm_mappings=True)
    assert_scoped(report["local_shm_mappings"])
    assert report["stage_id"] == 1 and report["worker_rank"] == 0
    assert not report["worker_transfer_absence_verified"] and not report["admission_eligible"]
    core.model_executor.collective_rpc.assert_called_once_with(
        "inspect_payload_transport_idle", timeout=2, kwargs={"retire_local_shm_mappings": True}
    )
    assert core.omni_inspect_scheduler_ownership.call_count == 2
    with connector._mapping_owner.open(key(), create=True, size=1) as segment:
        segment.unlink()
        with pytest.raises(RuntimeError, match="still_active"):
            core.omni_inspect_worker_payload_idle(["retired"], retire_local_shm_mappings=True)
    runner.requests["live"] = object()
    with pytest.raises(RuntimeError, match="not_idle"):
        core.omni_inspect_worker_payload_idle(["retired"], retire_local_shm_mappings=True)


@pytest.mark.parametrize(
    "fault",
    [
        "missing",
        "extra",
        "scope",
        "schema",
        "absence",
        "peer",
        "names",
        "worker",
        "admission",
        "late_pages",
    ],
)
def test_native_control_refuses_malformed_or_overclaiming_mapping_ack(native_path, fault):
    core, _, _, _, dispatch = native_path

    def altered(*args, **kwargs):
        result = dispatch(*args, **kwargs)
        mapping = result[0]["local_shm_mappings"]
        if fault == "missing":
            del result[0]["local_shm_mappings"]
        elif fault == "extra":
            mapping["unreviewed"] = True
        elif fault == "scope":
            mapping["scope"] = "whole_session"
        elif fault == "schema":
            mapping["schema_version"] = True
        elif fault == "absence":
            mapping["local_mappings_absent"] = False
        elif fault == "late_pages":
            core.omni_inspect_scheduler_ownership.return_value = "busy"
        else:
            name = {
                "peer": "other_process_readers_verified",
                "names": "shm_names_absent",
                "worker": "worker_transfer_absence_verified",
                "admission": "admission_eligible",
            }[fault]
            mapping[name] = True
        return result

    core.model_executor.collective_rpc.side_effect = altered
    with pytest.raises(RuntimeError, match=r"mapping_report_invalid|scheduler_pages_remain"):
        core.omni_inspect_worker_payload_idle(["retired"], retire_local_shm_mappings=True)


def test_native_and_worker_refuse_nonboolean_mapping_option_before_rpc(native_path):
    core, worker, _, _, _ = native_path
    with pytest.raises(ValueError, match="mapping_observation"):
        core.omni_inspect_worker_payload_idle(["retired"], retire_local_shm_mappings=1)
    core.model_executor.collective_rpc.assert_not_called()
    with pytest.raises(ValueError, match="mapping_observation"):
        worker.inspect_payload_transport_idle(retire_local_shm_mappings=1)


def test_worker_replacement_during_mapping_observation_is_not_acknowledged(native_path):
    _core, worker, runner, _connector, _ = native_path
    original = runner.inspect_payload_transport_idle

    def replaced(**kwargs):
        report = original(**kwargs)
        worker.model_runner = SimpleNamespace()
        return report

    runner.inspect_payload_transport_idle = replaced
    with pytest.raises(RuntimeError, match="changed_at_fence"):
        worker.inspect_payload_transport_idle(retire_local_shm_mappings=True)


def test_partial_write_closes_mapping_but_retains_name_for_confirmed_cleanup(connector, ownership):
    class ReadOnlyMapping(shared_memory.SharedMemory):
        @property
        def buf(self):
            return super().buf.toreadonly()

    ownership.shared_memory.SharedMemory = ReadOnlyMapping
    prefix = key() + "_"
    assert not connector.put("0", "1", prefix + "0", b"data")[0]
    assert prefix + "0" in connector._pending_keys
    assert_scoped(connector.retire_local_mappings_confirmed())
    report = connector.cleanup_prefix_confirmed(prefix)
    assert report["tracked_names_absent"] and report["unlinked_segments"] == 1


def test_missing_key_is_normal_poll_without_error_log_or_mapping(connector, caplog):
    assert connector.get("0", "1", key()) is None
    assert not caplog.records and not connector._mapping_owner._handles
    assert_scoped(connector.retire_local_mappings_confirmed())


def test_busy_writer_does_not_open_a_reader_mapping(connector, caplog):
    name = key()
    assert connector.put("0", "1", name, b"data")[0]
    file_open = connector._get_data_with_lock.__func__.__globals__["open"]
    with file_open(f"/dev/shm/shm_{name}_lockfile.lock", "rb+") as lock:
        fcntl.flock(lock, fcntl.LOCK_EX)
        assert connector.get("0", "1", name) is None
        assert not connector._mapping_owner._handles and not caplog.records
    assert connector.get("0", "1", name)[0].startswith(b"data")
