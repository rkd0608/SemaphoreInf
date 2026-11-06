"""Actual source cleanup with POSIX SHM, sender threads and native Future dispatch.

Only payload serialization and Linux lockfile locations are isolated. These tests
prove tracked-name cleanup, never CUDA, mapped-reader or complete worker absence.
"""

import ast
import builtins
import fcntl
import logging
import os
import subprocess
import sys
import threading
import time
import types
import uuid
from collections import OrderedDict, defaultdict, deque
from concurrent.futures import Future
from contextlib import contextmanager
from dataclasses import dataclass, replace
from multiprocessing import shared_memory
from types import SimpleNamespace
from unittest.mock import Mock

import pytest

from infra.engine.tests.test_quiesce import source_methods

CONNECTORS = "vllm_omni/distributed/omni_connectors/"


@pytest.fixture
def connector(source, tmp_path):
    created = []

    def lock_path(path):
        return tmp_path / os.path.basename(path)

    def stat(path):
        if path.startswith("/dev/shm/") and not path.endswith(".lock"):
            value = shared_memory.SharedMemory(name=os.path.basename(path))
            value.close()
            return object()
        return os.stat(lock_path(path))

    file_os = SimpleNamespace(
        remove=lambda path: os.remove(lock_path(path)),
        stat=stat,
        path=SimpleNamespace(exists=lambda path: os.path.exists(lock_path(path))),
    )

    def write(data, *, name):
        segment = shared_memory.SharedMemory(name=name, create=True, size=len(data))
        created.append(name)
        segment.buf[: len(data)] = data
        segment.close()
        return {"name": name, "size": len(data)}

    cls = source_methods(
        source,
        CONNECTORS + "connectors/shm_connector.py",
        "SharedMemoryConnector",
        {
            "put",
            "cleanup",
            "_cleanup_key_locked",
            "cleanup_prefix",
            "cleanup_prefix_confirmed",
            "reap_consumed",
        },
        {
            "shm_pkg": shared_memory,
            "os": file_os,
            "fcntl": fcntl,
            "open": lambda path, mode: builtins.open(lock_path(path), mode),
            "shm_write_bytes": write,
            "logger": logging.getLogger(__name__),
        },
    )
    value = cls()
    value.stage_id = 0
    value._pending_keys = OrderedDict()
    value._pending_keys_lock = threading.Lock()
    value._metrics = {"puts": 0, "gets": 0, "bytes_transferred": 0}
    value.serialize_obj = lambda data: data
    value._wake_receiver = lambda _: None
    value.test_os = file_os
    value.test_write = write
    value.test_scope = cls.put.__globals__

    # These historical tests isolate name cleanup, not local mapping proof.
    # The separate mapping suite runs the real ownership implementation.
    @contextmanager
    def open_mapping(name, *, cleanup=False):
        segment = value.test_scope["shm_pkg"].SharedMemory(name=name)
        try:
            yield segment
        finally:
            segment.close()

    value._mapping_owner = SimpleNamespace(open=open_mapping)
    value._write_shm_bytes = lambda data, **kwargs: value.test_scope["shm_write_bytes"](
        data, **kwargs
    )
    try:
        yield value
    finally:
        for name in created:
            try:
                segment = shared_memory.SharedMemory(name=name)
                segment.unlink()
                segment.close()
            except FileNotFoundError:
                pass


def key():
    # Darwin's POSIX SHM names are shorter than Linux names.
    return "st_" + uuid.uuid4().hex[:16]


def put(connector, name):
    assert connector.put("0", "1", name, b"private-payload")[0]


def absent(name):
    with pytest.raises(FileNotFoundError):
        shared_memory.SharedMemory(name=name)


def test_actual_strict_cleanup_reclaims_names_without_touching_sibling(connector):
    prefix = key() + "_0_"
    own = [prefix + str(i) for i in range(2)]
    sibling = prefix + "1_0"
    for name in [*own, sibling]:
        put(connector, name)
    report = connector.cleanup_prefix_confirmed(prefix)
    assert report["tracked_names_absent"] and report["examined_keys"] == 2
    assert report["unlinked_segments"] == 2
    assert not report["worker_absence_verified"]
    assert not report["mapped_reader_absence_verified"] and not report["admission_eligible"]
    for name in own:
        absent(name)
    assert set(connector._pending_keys) == {sibling}
    assert connector.cleanup_prefix_confirmed(prefix)["examined_keys"] == 0


def test_partial_put_failure_remains_in_cleanup_ledger(connector):
    prefix = key() + "_0_"
    name = prefix + "0"
    original = connector.test_write

    def fail_after_create(data, *, name):
        original(data, name=name)
        raise OSError("injected failure after allocating shared memory")

    connector.test_scope["shm_write_bytes"] = fail_after_create
    assert not connector.put("0", "1", name, b"private-payload")[0]
    assert name in connector._pending_keys
    assert connector.cleanup_prefix_confirmed(prefix)["unlinked_segments"] == 1
    absent(name)


def test_posix_unlink_is_not_mapped_reader_or_worker_absence(connector):
    prefix = key() + "_0_"
    name = prefix + "0"
    put(connector, name)
    reader = shared_memory.SharedMemory(name=name)
    try:
        report = connector.cleanup_prefix_confirmed(prefix)
        absent(name)
        assert bytes(reader.buf[:15]) == b"private-payload"
        assert report["tracked_names_absent"]
        assert not report["mapped_reader_absence_verified"] and not report["admission_eligible"]
    finally:
        reader.close()


@pytest.mark.parametrize("failure", ["unlink", "lockfile", "probe", "recreated"])
def test_failure_is_retained_and_cannot_produce_confirmation(connector, failure):
    prefix = key() + "_0_"
    name = prefix + "0"
    put(connector, name)
    actual_open = shared_memory.SharedMemory
    remove = connector.test_os.remove
    opens = 0

    def open_segment(*args, **kwargs):
        nonlocal opens
        opens += 1
        if failure == "probe" and opens == 2:
            raise PermissionError("injected observation failure")
        if failure == "recreated" and opens == 2:
            # Simulate a writer violating the retired-producer requirement.
            return actual_open(name=name, create=True, size=1)
        segment = actual_open(*args, **kwargs)
        if failure == "unlink":
            return SimpleNamespace(
                close=segment.close,
                unlink=lambda: (_ for _ in ()).throw(PermissionError("injected unlink failure")),
            )
        return segment

    connector.test_scope["shm_pkg"] = SimpleNamespace(SharedMemory=open_segment)
    if failure == "lockfile":
        connector.test_os.remove = lambda _: (_ for _ in ()).throw(
            PermissionError("injected lock failure")
        )
    with pytest.raises(RuntimeError, match="unconfirmed"):
        connector.cleanup_prefix_confirmed(prefix)
    assert name in connector._pending_keys
    connector.test_scope["shm_pkg"] = shared_memory
    connector.test_os.remove = remove
    assert connector.cleanup_prefix_confirmed(prefix)["tracked_names_absent"]
    absent(name)


def test_best_effort_cleanup_failure_does_not_erase_strict_evidence(connector):
    prefix = key() + "_0_"
    name = prefix + "0"
    put(connector, name)
    original = connector.test_os.remove
    connector.test_os.remove = lambda _: (_ for _ in ()).throw(PermissionError("lock retained"))
    connector.cleanup(name)
    assert name in connector._pending_keys
    connector.reap_consumed()
    assert name in connector._pending_keys
    with pytest.raises(RuntimeError, match="unconfirmed"):
        connector.cleanup_prefix_confirmed(prefix)
    connector.test_os.remove = original
    assert connector.cleanup_prefix_confirmed(prefix)["tracked_names_absent"]


@pytest.mark.parametrize("failure", ["partial_write", "lock_cleanup"])
def test_original_source_loses_resource_tracking_on_failure(source, connector, tmp_path, failure):
    path = CONNECTORS + "connectors/shm_connector.py"
    original = subprocess.check_output(
        ["git", "-C", str(source), "show", f"HEAD:{path}"], text=True
    )
    (tmp_path / "original_shm.py").write_text(original)
    scope = dict(connector.test_scope)
    prefix = key() + "_0_"
    name = prefix + "0"
    method = "put" if failure == "partial_write" else "cleanup"
    if failure == "partial_write":

        def fail_after_create(data, *, name):
            connector.test_write(data, name=name)
            raise OSError("injected failure after segment creation")

        scope["shm_write_bytes"] = fail_after_create
    else:
        put(connector, name)
        connector.test_os.remove = lambda _: (_ for _ in ()).throw(PermissionError("lock retained"))
    cls = source_methods(tmp_path, "original_shm.py", "SharedMemoryConnector", {method}, scope)
    if failure == "partial_write":
        assert not cls.put(connector, "0", "1", name, b"private-payload")[0]
        leaked = shared_memory.SharedMemory(name=name)
        leaked.close()
    else:
        cls.cleanup(connector, name)
        connector.test_os.stat(f"/dev/shm/shm_{name}_lockfile.lock")
    assert name not in connector._pending_keys


@pytest.mark.parametrize("limit", [0, True, 4097])
def test_invalid_cleanup_budget_has_no_destructive_effect(connector, limit):
    prefix = key() + "_0_"
    put(connector, prefix + "0")
    with pytest.raises(ValueError):
        connector.cleanup_prefix_confirmed(prefix, max_keys=limit)
    assert prefix + "0" in connector._pending_keys


def test_over_budget_cleanup_does_not_partially_reclaim(connector):
    prefix = key() + "_0_"
    put(connector, prefix + "0")
    put(connector, prefix + "1")
    with pytest.raises(RuntimeError, match="key_limit"):
        connector.cleanup_prefix_confirmed(prefix, max_keys=1)
    assert len(connector._pending_keys) == 2


@pytest.fixture
def adapter(source, connector, monkeypatch):
    from infra.engine.tests.test_worker_payload_idle import fence_type

    class ObservedCondition(threading.Condition):
        def __init__(self):
            super().__init__()
            self.parked = threading.Event()

        def wait(self, timeout=None):
            self.parked.set()
            return super().wait(timeout)

    name = "confirmed_sender_under_test"
    module = types.ModuleType(name)
    module.__dict__.update(
        {
            "threading": SimpleNamespace(
                Thread=threading.Thread,
                Lock=threading.Lock,
                Event=threading.Event,
                Condition=ObservedCondition,
            ),
            "deque": deque,
            "defaultdict": defaultdict,
            "OrderedDict": OrderedDict,
            "Future": Future,
            "dataclass": dataclass,
            "time": time,
            "SharedMemoryConnector": type(connector),
            "logger": logging.getLogger(__name__),
            "_RECLAIM_WARN_INTERVAL": 1000,
            "PayloadIOFence": fence_type(source),
        }
    )
    monkeypatch.setitem(sys.modules, name, module)
    selected = []
    for path in ["transfer_adapter/base.py", "transfer_adapter/chunk_transfer_adapter.py"]:
        for node in ast.parse((source / (CONNECTORS + path)).read_text()).body:
            if isinstance(node, ast.ClassDef) and node.name in {
                "OmniTransferAdapterBase",
                "_ConfirmedSHMRelease",
                "_ConfirmedReceiverDrain",
                "_LoadEntry",
                "OmniChunkTransferAdapter",
            }:
                if node.name == "OmniChunkTransferAdapter":
                    methods = {
                        "release_shm_resources_confirmed",
                        "_run_confirmed_shm_release",
                        "_send_single_request",
                        "_release_shm_prefix",
                        "shutdown",
                        "load_async",
                        "_poll_single_request",
                        "cleanup_receiver",
                        "_clear_receiver_state_locked",
                        "_discard_from_chunk_deque",
                        "confirm_receiver_drain",
                        "_run_confirmed_receiver_drain",
                        "inspect_idle_transport",
                    }
                    node.body = [n for n in node.body if getattr(n, "name", "") in methods]
                selected.append(node)
    tree = ast.Module(
        body=[
            ast.ImportFrom(module="__future__", names=[ast.alias(name="annotations")], level=0),
            *selected,
        ],
        type_ignores=[],
    )
    exec(compile(ast.fix_missing_locations(tree), name, "exec"), module.__dict__)
    value = module.OmniChunkTransferAdapter.__new__(module.OmniChunkTransferAdapter)
    value.connector = connector
    value._sender_state_lock = threading.Lock()
    value._release_confirmations = set()
    value._receiver_confirmations = set()
    value._receiver_draining_ids = {}
    value._receiver_state_lock = threading.Lock()
    value._registered_load_entries = {}
    value._sender_tokens = {}
    value.request_ids_mapping = {}
    value._reclaimed_shm_total = 0
    value.receives_chunks = True
    for field in (
        "_active_streams",
        "get_req_chunk",
        "requests_origin_status",
        "_pending_ar_prompt_updates",
        "_streaming_condition_lengths",
        "_streaming_condition_seqs",
        "_waiting_since",
    ):
        setattr(value, field, defaultdict(int) if field == "get_req_chunk" else {})
    for field in (
        "upstream_exhausted_requests",
        "segment_finished_requests",
        "requests_with_ready_chunks",
        "replaced_streaming_prompt_ids",
    ):
        setattr(value, field, set())
    for field in (
        "waiting_for_chunk_waiting_requests",
        "waiting_for_chunk_running_requests",
        "_held_non_active",
    ):
        setattr(value, field, deque())
    connector.close = lambda: None
    connector.reap_consumed = lambda *, max_keys=64: None
    module.OmniTransferAdapterBase.__init__(value, SimpleNamespace())
    try:
        yield value
    finally:
        value.shutdown()
        value.recv_thread.join(timeout=2)
        value.save_thread.join(timeout=2)
        assert not value.recv_thread.is_alive() and not value.save_thread.is_alive()


def test_real_sender_queue_ack_waits_for_earlier_put_and_uses_native_future(
    source, vllm_source, adapter, connector
):
    started, allow_put, replied = threading.Event(), threading.Event(), threading.Event()
    external = key()
    name = external + "_0_0"
    real_send = adapter._send_single_request

    def send(task):
        if task.get("test_put"):
            started.set()
            assert allow_put.wait(timeout=2)
            put(connector, name)
        else:
            real_send(task)

    adapter._send_single_request = send
    with adapter._save_cond:
        adapter._pending_save_reqs.append({"test_put": True})
        adapter._save_cond.notify()
    assert started.wait(timeout=2)
    core_type = source_methods(
        source,
        "vllm_omni/engine/stage_engine_core_proc.py",
        "StageEngineCoreProc",
        {"omni_confirm_shm_release"},
    )
    core = core_type()
    core.scheduler = SimpleNamespace(requests={}, chunk_transfer_adapter=adapter)
    try:
        future = core.omni_confirm_shm_release("internal", external)
        utility = source_methods(
            vllm_source,
            "vllm/v1/engine/core.py",
            "EngineCoreProc",
            {"_invoke_utility_method"},
            {
                "Future": Future,
                "UtilityResult": lambda report: report,
                "logger": logging.getLogger(__name__),
            },
        )
        output = SimpleNamespace(result=None, failure_message=None)
        utility._invoke_utility_method(
            "confirmed_cleanup", lambda: future, output, lambda _: replied.set()
        )
        assert not future.done() and not replied.is_set()
        allow_put.set()
        report = future.result(timeout=2)
        assert (
            replied.wait(timeout=2) and output.result == report and output.failure_message is None
        )
        assert report["sender_queue_prefix_drained"] and report["unlinked_segments"] == 1
        assert not report["admission_eligible"] and not report["worker_absence_verified"]
        absent(name)
    finally:
        allow_put.set()


def test_sender_must_be_retired_before_confirmation(adapter):
    external = key()
    adapter._sender_tokens[external] = object()
    future = adapter.release_shm_resources_confirmed(
        request_id="internal", external_request_id=external
    )
    with pytest.raises(RuntimeError, match="not_retired"):
        future.result(timeout=2)


def test_explicit_binding_cannot_silently_fall_back_after_mapping_cleanup(adapter):
    adapter.request_ids_mapping["internal"] = "different-external"
    with pytest.raises(ValueError, match="binding_mismatch"):
        adapter.release_shm_resources_confirmed(request_id="internal", external_request_id="wrong")
    assert not adapter._release_confirmations


@pytest.mark.parametrize("invalid", [True, "", "x" * 257])
def test_invalid_binding_never_enters_sender_queue(adapter, invalid):
    with pytest.raises(ValueError):
        adapter.release_shm_resources_confirmed(request_id=invalid, external_request_id="external")
    assert not adapter._release_confirmations


def test_cancelled_markers_remain_bounded_behind_stuck_sender(adapter):
    started, allow = threading.Event(), threading.Event()
    original = adapter._send_single_request

    def send(task):
        if task.get("block"):
            started.set()
            assert allow.wait(timeout=2)
        else:
            original(task)

    adapter._send_single_request = send
    with adapter._save_cond:
        adapter._pending_save_reqs.append({"block": True})
        adapter._save_cond.notify()
    assert started.wait(timeout=2)
    try:
        for _ in range(64):
            future = adapter.release_shm_resources_confirmed(
                request_id="i", external_request_id="e"
            )
            assert future.cancel()
        with pytest.raises(RuntimeError, match="release_limit"):
            adapter.release_shm_resources_confirmed(request_id="i", external_request_id="e")
        assert len(adapter._release_confirmations) == 64
    finally:
        allow.set()


def test_expired_marker_cannot_return_success(adapter):
    started, allow = threading.Event(), threading.Event()
    original = adapter._send_single_request

    def send(task):
        if task.get("block"):
            started.set()
            assert allow.wait(timeout=2)
        else:
            original(task)

    adapter._send_single_request = send
    with adapter._save_cond:
        adapter._pending_save_reqs.append({"block": True})
        adapter._save_cond.notify()
    assert started.wait(timeout=2)
    try:
        future = adapter.release_shm_resources_confirmed(request_id="i", external_request_id="e")
        task = adapter._pending_save_reqs[-1]
        task["confirm_shm_release"] = replace(task["confirm_shm_release"], deadline=0)
    finally:
        allow.set()
    with pytest.raises(TimeoutError, match="deadline"):
        future.result(timeout=2)


def test_stopped_sender_refuses_confirmed_cleanup(adapter):
    adapter.shutdown()
    with pytest.raises(RuntimeError, match="sender_stopped"):
        adapter.release_shm_resources_confirmed(request_id="i", external_request_id="e")


@pytest.mark.parametrize("change", ["elapsed", "reactivated"])
def test_cleanup_completion_rechecks_deadline_and_sender_generation(adapter, connector, change):
    original = connector.cleanup_prefix_confirmed
    clock = [100.0]
    adapter._run_confirmed_shm_release.__func__.__globals__["time"] = SimpleNamespace(
        monotonic=lambda: clock[0]
    )

    def cleanup(prefix):
        report = original(prefix)
        if change == "elapsed":
            clock[0] = 106
        else:
            adapter._sender_tokens["e"] = object()
        return report

    connector.cleanup_prefix_confirmed = cleanup
    future = adapter.release_shm_resources_confirmed(request_id="i", external_request_id="e")
    with pytest.raises((RuntimeError, TimeoutError)):
        future.result(timeout=2)


@pytest.mark.parametrize("failure", ["cleanup_error", "cancelled"])
def test_native_utility_reports_failure_instead_of_publishing_cleanup_proof(vllm_source, failure):
    future = Future()
    utility = source_methods(
        vllm_source,
        "vllm/v1/engine/core.py",
        "EngineCoreProc",
        {"_invoke_utility_method"},
        {
            "Future": Future,
            "UtilityResult": lambda report: report,
            "logger": logging.getLogger(__name__),
        },
    )
    output = SimpleNamespace(result=None, failure_message=None)
    sink = Mock()
    utility._invoke_utility_method("confirmed_cleanup", lambda: future, output, sink)
    sink.assert_not_called()
    if failure == "cleanup_error":
        future.set_exception(RuntimeError("shm_name_cleanup_unconfirmed"))
    else:
        future.cancel()
    sink.assert_called_once_with(output)
    assert output.result is None and output.failure_message


@pytest.mark.parametrize("state", ["live", "missing", "unavailable"])
def test_native_core_refuses_live_or_unobservable_scheduler(source, state):
    cls = source_methods(
        source,
        "vllm_omni/engine/stage_engine_core_proc.py",
        "StageEngineCoreProc",
        {"omni_confirm_shm_release"},
    )
    value = cls()
    release = Mock()
    value.scheduler = SimpleNamespace(
        requests={"i": object()} if state == "live" else None if state == "missing" else {},
        chunk_transfer_adapter=SimpleNamespace(release_shm_resources_confirmed=release)
        if state != "unavailable"
        else None,
    )
    with pytest.raises((RuntimeError, NotImplementedError)):
        value.omni_confirm_shm_release("i", "e")
    release.assert_not_called()
