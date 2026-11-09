"""Native release controls on real pinned owner methods/CPU state, no GPU proof."""

import asyncio
import hashlib
import importlib.util
import json
import sys
from collections import defaultdict, deque
from types import SimpleNamespace
from unittest.mock import AsyncMock, Mock

import pytest

from infra.engine.tests.test_finished_model_state import talker as talker
from infra.engine.tests.test_idle_sampling_processors import sampling as sampling
from infra.engine.tests.test_idle_worker_feedback import feedback as feedback
from infra.engine.tests.test_quiesce import source_methods
from infra.engine.tests.test_scheduler_ownership import census as census
from infra.engine.tests.test_scheduler_ownership import scheduler
from infra.engine.tests.test_state_inventory import ast_module
from infra.engine.tests.test_state_inventory import inspection as inspection
from infra.engine.tests.test_vocoder_prompt_retirement import model as model
from infra.engine.tests.test_vocoder_prompt_retirement import seed


def load(source, name, monkeypatch):
    spec = importlib.util.spec_from_file_location(name, source / (name.replace(".", "/") + ".py"))
    module = importlib.util.module_from_spec(spec)
    monkeypatch.setitem(sys.modules, name, module)
    spec.loader.exec_module(module)
    return module


@pytest.fixture
def release():
    return sys.modules["vllm_omni.engine.session_release"]


def config(release, stage=0):
    return SimpleNamespace(
        model_config=SimpleNamespace(
            revision=release.MODEL_REVISION,
            stage_id=stage,
            enforce_eager=True,
            use_v2_model_runner=False,
        ),
        scheduler_config=SimpleNamespace(max_num_seqs=1),
        parallel_config=SimpleNamespace(
            tensor_parallel_size=1, pipeline_parallel_size=1, data_parallel_size=1
        ),
    )


@pytest.mark.parametrize(
    "field,value",
    [
        ("revision", "wrong"),
        ("stage_id", True),
        ("stage_id", 3),
        ("enforce_eager", False),
        ("use_v2_model_runner", True),
    ],
)
def test_tracking_cannot_silently_expand_execution_policy(release, field, value):
    c = config(release)
    assert release.tracking_required(c)
    setattr(c.model_config, field, value)
    assert not release.tracking_required(c)


def test_receipt_requires_every_domain_and_exact_binding(release):
    binding = {
        "session_id": "private-session",
        "profile_sha256": release.PROFILE_SHA256,
        "request_ids_sha256": "f" * 64,
    }
    receipt = release.stage_receipt(1, binding)
    release.validate_stage_receipt(receipt, 1, binding)
    for key in release.DOMAINS:
        receipt["domains"][key] = False
        with pytest.raises(RuntimeError, match="domains"):
            release.validate_stage_receipt(receipt, 1, binding)
        receipt["domains"][key] = True
    for key in ("schema_version", "stage_id", "checkpoint_supported", "session_owners_absent"):
        original = receipt[key]
        receipt[key] = bool(original) if type(original) is int else int(original)
        with pytest.raises(RuntimeError):
            release.validate_stage_receipt(receipt, 1, binding)
        receipt[key] = original
    with pytest.raises(RuntimeError, match="binding"):
        release.validate_stage_receipt(receipt, 1, {**binding, "session_id": "other"})


@pytest.fixture
def native(release, census):
    module, _, _ = census
    value, mapping = scheduler(census)
    value.requests.clear()
    mapping.clear()
    value.finished_req_ids = set()
    value.deferred_waiting = set()
    value._pending_data_plane_terminal_req_ids = set()
    value.running = []
    value.waiting = deque()
    value.kv_holding_waiting = deque()
    value._omni_connector_output_inbox = __import__("queue").SimpleQueue()
    value.connector = value.ec_connector = value.input_coordinator = None
    for name in (
        "_pending_input_timeout_outputs",
        "_pending_request_prewarms",
        "requests_needing_kv_transfer",
        "_omits_kv_transfer_cache",
        "_kv_wait_start_ts",
        "_new_prompt_len_snapshot",
        "_streaming_context_overflow",
        "_held_token_ids",
    ):
        setattr(value, name, {})
    for name in (
        "waiting_for_transfer_free",
        "active_kv_transfers",
        "pending_stop_after_extraction",
        "transfer_triggered_requests",
        "_overflowed_streaming_requests",
    ):
        setattr(value, name, set())
    value.finished_req_ids_dict = defaultdict(set)
    for name in (
        "prev_step_scheduled_req_ids",
        "reset_preempted_req_ids",
        "finished_recving_kv_req_ids",
        "failed_recving_kv_req_ids",
        "grammar_compile_error_reqs",
        "encoder_cache_mismatch_reqs",
    ):
        setattr(value, name, set())
    value.num_waiting_for_streaming_input = 0
    value.encoder_cache_manager = SimpleNamespace(
        cached={},
        num_embeds_by_hash={},
        request_cached_ids={},
        freeable={},
        freed=[],
        num_free_slots=0,
        num_freeable_slots=0,
        cache_size=0,
    )
    blocks = [census[2](i, 0, is_null=(i == 0)) for i in range(16)]
    pool = SimpleNamespace(
        blocks=blocks,
        null_block=blocks[0],
        num_gpu_blocks=16,
        enable_caching=False,
        get_num_free_blocks=lambda: 15,
        cached_block_hash_to_block={},
        cached_block_hashes_by_block={},
    )
    value.kv_cache_manager.block_pool = value.kv_cache_manager.coordinator.block_pool = pool
    manager = value.kv_cache_manager.coordinator.single_type_managers[0]
    for key in ("num_cached_block", "_partial_hit_reqs"):
        setattr(manager, key, {})
    for key in ("new_block_ids", "_pending_cow_copies", "_pending_boundary_state_offloads"):
        setattr(manager, key, [])
    core = SimpleNamespace(
        scheduler=value,
        vllm_config=config(release),
        _require_idle_local_state_control=Mock(),
        omni_inspect_scheduler_ownership=lambda ids: module.inspect_scheduler_ownership(value, ids),
    )
    return core


def test_native_census_uses_real_kv_dataclasses_without_allocator_mutation(release, native):
    release.inspect_scheduler(native, ["private-request"])
    native.scheduler.kv_cache_manager.get_blocks.assert_not_called()
    native.scheduler.kv_cache_manager.coordinator.single_type_managers[0].req_to_blocks[
        "other"
    ] = []
    with pytest.raises(RuntimeError, match="kv_request_mapping"):
        release.inspect_scheduler(native, ["private-request"])


@pytest.mark.parametrize(
    "name,kind",
    [
        ("requests", dict),
        ("_pending_request_prewarms", dict),
        ("running", list),
        ("finished_req_ids", set),
        ("_held_token_ids", dict),
        ("active_kv_transfers", set),
        ("_pending_data_plane_terminal_req_ids", set),
        ("waiting", deque),
    ],
)
def test_each_native_late_owner_prevents_absence(release, native, name, kind):
    owner = kind({"private-request": object()}) if kind is dict else kind(["private-request"])
    setattr(native.scheduler, name, owner)
    with pytest.raises((RuntimeError, AttributeError)):
        release.inspect_scheduler(native, ["private-request"])
    assert getattr(native.scheduler, name) is owner and owner


def stage_native(release, native, stage):
    """Shape the census fixture as the pinned constructors leave each stage on DP1."""
    native.vllm_config = config(release, stage)
    scheduler = native.scheduler
    if stage == 2:
        scheduler._pending_finish_reqs = []
        scheduler._pending_chunk_error_outputs = []
        scheduler._chunk_started = set()
        scheduler._stream_audio = {}
        scheduler.finished_req_ids_dict = None  # OmniGenerationScheduler keeps no ledger
    else:
        scheduler.finished_req_ids_dict = defaultdict(set)  # OmniARScheduler installs one
    scheduler._latest_omni_connector_output = None
    return native


@pytest.mark.parametrize("stage", [0, 1, 2])
def test_finished_ledger_census_matches_each_stage_construction(release, native, stage):
    release.inspect_scheduler(stage_native(release, native, stage), ["private-request"])


@pytest.mark.parametrize(
    "stage,ledger",
    [
        (0, None),
        (1, None),
        (0, defaultdict(set, {0: {"private-request"}})),
        (1, {0: {"private-request"}}),
        (1, {0: ["private-request"]}),
        (2, defaultdict(set)),
        (2, {0: {"private-request"}}),
        (2, {}),
    ],
)
def test_finished_ledger_refuses_undeclared_or_undrained_state(release, native, stage, ledger):
    stage_native(release, native, stage).scheduler.finished_req_ids_dict = ledger
    with pytest.raises(RuntimeError, match=r"^session_release:finished_output_ledger$"):
        release.inspect_scheduler(native, ["private-request"])
    assert native.scheduler.finished_req_ids_dict is ledger


@pytest.mark.parametrize("stage", [0, 1, 2])
def test_finished_ledger_must_exist_as_an_attribute(release, native, stage):
    del stage_native(release, native, stage).scheduler.finished_req_ids_dict
    with pytest.raises(RuntimeError, match=r"^session_release:finished_output_ledger$"):
        release.inspect_scheduler(native, ["private-request"])


def _attribute_assignments(path, class_name, attr):
    import ast

    tree = ast.parse(path.read_text())
    cls = next(n for n in ast.walk(tree) if isinstance(n, ast.ClassDef) and n.name == class_name)
    values = []
    for node in ast.walk(cls):
        if isinstance(node, (ast.Assign, ast.AnnAssign)):
            targets = node.targets if isinstance(node, ast.Assign) else [node.target]
            values += [
                ast.unparse(node.value)
                for t in targets
                if isinstance(t, ast.Attribute) and t.attr == attr
            ]
    return values


def test_stage_ledger_shapes_derive_from_pinned_constructors(source, vllm_source):
    """The fixture's per-stage ledger is tied to the source; v0.52 H100 refused stage 2 on None."""
    import ast

    attr = "finished_req_ids_dict"
    assert _attribute_assignments(
        vllm_source / "vllm/v1/core/sched/scheduler.py", "Scheduler", attr
    ) == ["defaultdict(set) if include_finished_set else None"]
    core_path = vllm_source / "vllm/v1/engine/core.py"
    tree = ast.parse(core_path.read_text())
    classes = {n.name: n for n in ast.walk(tree) if isinstance(n, ast.ClassDef)}
    inits = {
        name: next(
            n for n in classes[name].body if isinstance(n, ast.FunctionDef) and n.name == "__init__"
        )
        for name in ("EngineCore", "EngineCoreProc")
    }
    base = inits["EngineCore"].args
    defaults = dict(
        zip([a.arg for a in base.args][-len(base.defaults) :], base.defaults, strict=True)
    )
    assert ast.unparse(defaults["include_finished_set"]) == "False"
    proc = inits["EngineCoreProc"]
    assert "include_finished_set" not in {a.arg for a in proc.args.args + proc.args.kwonlyargs}
    supers = [
        c
        for c in ast.walk(proc)
        if isinstance(c, ast.Call)
        and isinstance(c.func, ast.Attribute)
        and c.func.attr == "__init__"
    ]
    assert supers and all("include_finished_set" not in ast.unparse(c) for c in supers)
    assert (
        "include_finished_set"
        not in (source / "vllm_omni/engine/stage_engine_core_proc.py").read_text()
    )
    sched = source / "vllm_omni/core/sched"
    assert _attribute_assignments(sched / "omni_ar_scheduler.py", "OmniARScheduler", attr) == [
        "defaultdict(set)"
    ]
    assert (
        _attribute_assignments(
            sched / "omni_generation_scheduler.py", "OmniGenerationScheduler", attr
        )
        == []
    )
    assert (
        _attribute_assignments(sched / "omni_scheduler_mixin.py", "OmniSchedulerMixin", attr) == []
    )


@pytest.fixture
def worker_module(source, release, sampling, monkeypatch):
    return load(source, "vllm_omni.worker.session_release", monkeypatch)


@pytest.fixture
def worker(source, release, worker_module, sampling, talker, model, monkeypatch):
    path = "vllm_omni/model_executor/models/minicpmo_4_5/minicpmo_4_5_omni.py"
    wrapper = source_methods(
        source, path, "MiniCPMO45OmniForConditionalGeneration", {"on_requests_finished"}
    )
    monkeypatch.setitem(
        sys.modules,
        "vllm_omni.model_executor.models.minicpmo_4_5.minicpmo_4_5_omni",
        SimpleNamespace(MiniCPMO45OmniForConditionalGeneration=wrapper),
    )
    cls = source_methods(
        source,
        "vllm_omni/worker/base.py",
        "OmniGPUWorkerBase",
        {
            "settle_idle_worker_feedback",
            "retire_finished_session_owners",
            "verify_session_owner_absence",
        },
    )
    value = cls()
    value.model_runner = sampling.runner
    value.vllm_config = config(release)
    value.rank = 0
    value.synchronize_device = Mock()
    value._async_output_registry = SimpleNamespace(fail=Mock())
    value.inspect_payload_transport_idle = Mock()
    value.settle_idle_sampling_processors = lambda: sampling.module.settle_idle_sampling_processors(
        value.model_runner,
        synchronize=value.synchronize_device,
        require_idle=Mock(),
        mark_uncertain=Mock(),
    )
    # Native-KV transport is exercised independently in its pinned source suite;
    # isolate that collaborator here to run the actual model/batch/control path.
    monkeypatch.setitem(
        sys.modules,
        "vllm_omni.worker.transfer_inventory",
        SimpleNamespace(inspect_disabled_kv_transfer=Mock()),
    )
    stage0 = wrapper()
    stage0.model_stage = "llm"
    stage0.model = object()
    stage0._minicpmo45_duplex_data_plane_helper = SimpleNamespace(
        sessions={}, _prefetched_vision={}
    )
    stage0._minicpmo45_duplex_request_sessions = {}
    stage0._minicpmo45_force_listen_applied_segments = set()
    for name in worker_module.STAGE0_ROWS:
        setattr(stage0, name, [0] if name.endswith("rows") else {0: object()})
    stage0._minicpmo45_duplex_pending_samples = object()
    talker._device_codec_state = None
    for name in worker_module.TALKER_MAPS:
        getattr(talker, name).clear()
    for name in worker_module.TALKER_STEPS:
        setattr(talker, name, object())
    stage1 = wrapper()
    stage1.model_stage = "tts"
    stage1.talker = talker
    for name in (
        "_whole_euler_graph_wrapper",
        "hift_graph_wrapper",
        "_cfm_graph_wrapper",
        "_encoder_graphs",
        "_chunk_encoder_graph",
    ):
        setattr(model.backend, name, None)
    model._default_prompt_id = "static-default"
    value.models = [stage0, stage1, model]
    value.model_runner.model = stage0
    return value


@pytest.mark.parametrize("stage", [0, 1, 2])
def test_actual_model_batch_retirement_then_independent_worker_census(worker_module, worker, stage):
    worker.vllm_config.model_config.stage_id = stage
    worker.model_runner.model = worker.models[stage]
    if stage == 2:
        seed(worker.models[2])
    if stage < 2:
        with pytest.raises(RuntimeError):
            worker.verify_session_owner_absence(["finished"], {"generation": "one"})
    worker.retire_finished_session_owners(["finished"])
    result = worker.verify_session_owner_absence(["finished"], {"generation": "one"})
    assert result == {
        "stage_id": stage,
        "worker_rank": 0,
        "binding": {"generation": "one"},
        "worker_session_owners_absent": True,
    }
    # Reinsert a real owner after successful cleanup. A cached success is useless.
    if stage == 0:
        worker.models[0]._minicpmo45_duplex_data_plane_helper.sessions["session"] = object()
    elif stage == 1:
        worker.models[1].talker._request_generators["finished"] = object()
    else:
        worker.models[2]._states["finished"] = object()
    with pytest.raises(RuntimeError):
        worker.verify_session_owner_absence(["finished"], {"generation": "one"})


def test_worker_refuses_live_requests_before_sync_or_discard(worker):
    worker.model_runner.requests["live"] = object()
    old = worker.models[0]._minicpmo45_duplex_pending_samples
    with pytest.raises(RuntimeError):
        worker.retire_finished_session_owners(["finished"])
    worker.synchronize_device.assert_not_called()
    assert worker.models[0]._minicpmo45_duplex_pending_samples is old


def test_talker_requires_actual_finish_notification(worker):
    worker.vllm_config.model_config.stage_id = 1
    worker.model_runner.model = worker.models[1]
    talker = worker.models[1].talker
    talker._request_audio_states["finished"] = object()
    with pytest.raises(RuntimeError, match="finished_notification"):
        worker.retire_finished_session_owners(["finished"])
    assert "finished" in talker._request_audio_states
    talker.on_requests_finished(["finished"])
    worker.retire_finished_session_owners(["finished"])
    assert worker.verify_session_owner_absence(["finished"], {})["worker_session_owners_absent"]


@pytest.fixture
def orchestrator(source, release, inspection, monkeypatch):
    import base64

    contracts = ast_module(
        source,
        "vllm_omni/engine/duplex/contracts.py",
        {
            "DuplexFence",
            "duplex_resource_request_id",
            "_duplex_resource_request_fields",
            "duplex_resource_request_belongs_to_session",
        },
        "vllm_omni.engine.duplex.contracts",
        monkeypatch,
        scope={"base64": base64},
    )
    prefix = load(source, "vllm_omni.engine.output_prefix", monkeypatch)
    rid = contracts.duplex_resource_request_id(contracts.DuplexFence("session"), "stage0")
    binding = {
        "session_id": "session",
        "profile_sha256": release.PROFILE_SHA256,
        "request_ids_sha256": hashlib.sha256(json.dumps([rid]).encode()).hexdigest(),
    }
    manager = SimpleNamespace(
        _closing={"session": object()}, runners={}, _admitting=set(), _state_barrier_session=None
    )
    pools = []
    calls = []
    for stage in range(3):

        async def call(method, *args, stage=stage):
            calls.append((stage, method))
            if method == "omni_retire_finished_session_owners":
                return None
            if method == "omni_confirm_output_prefix":
                return prefix.prefix_report(7, stage)
            report = release.stage_receipt(stage, binding)
            report["domains"]["output_prefix"] = False
            report["session_owners_absent"] = False
            return report

        pools.append(
            SimpleNamespace(
                stage_id=stage,
                clients=[SimpleNamespace(call_utility_async=AsyncMock(side_effect=call))],
                collective_rpc=AsyncMock(return_value=None),
                _release_flushers={},
                _pending_releases={},
                _request_bindings={},
                _affinity={},
            )
        )
    owner = SimpleNamespace(
        session_manager=manager,
        stage_pools=pools,
        _require_exclusive_state_control=Mock(),
        request_states={},
        _pd_kv_params={},
    )
    monkeypatch.setattr(release, "inspect_frontend_output_idle", Mock())
    return owner, rid, calls


def test_full_all_stage_two_pass_composition_keeps_native_gate_until_manager_release(
    release, orchestrator
):
    owner, rid, calls = orchestrator
    assert asyncio.run(release.verify_orchestrator(owner, "session", [rid])) is True
    assert owner.session_manager._state_barrier_session == "session"
    assert "session" in owner.session_manager._closing
    assert [stage for stage, method in calls if method == "omni_verify_session_owner_absence"] == [
        0,
        1,
        2,
        0,
        1,
        2,
    ]
    for pool in owner.stage_pools:
        assert [
            c.kwargs.get("kwargs", {}).get("mode") for c in pool.collective_rpc.await_args_list
        ] == ["wait", "keep", None]


@pytest.mark.parametrize(
    "failure", ["timeout", "cancel", "rank", "domain", "stage", "binding", "owner_changed"]
)
def test_uncertain_or_stale_stage_proof_never_reopens_or_releases(release, orchestrator, failure):
    owner, rid, _calls = orchestrator
    original = owner.stage_pools[1].clients[0].call_utility_async.side_effect

    async def broken(method, *args):
        if method == "omni_verify_session_owner_absence":
            if failure == "timeout":
                raise TimeoutError()
            if failure == "cancel":
                raise asyncio.CancelledError()
            result = await original(method, *args)
            if failure == "rank":
                result["stage_id"] = True
            elif failure == "domain":
                result["domains"]["scheduler_chunk_and_shm"] = False
            elif failure == "stage":
                result["stage_id"] = 2
            elif failure == "binding":
                result["binding"]["session_id"] = "other"
            else:
                owner.session_manager._closing["session"] = object()
            return result
        return await original(method, *args)

    owner.stage_pools[1].clients[0].call_utility_async.side_effect = broken
    with pytest.raises((RuntimeError, TimeoutError, asyncio.CancelledError)):
        asyncio.run(release.verify_orchestrator(owner, "session", [rid]))
    assert (
        owner.session_manager._state_barrier_session == "session"
        and "session" in owner.session_manager._closing
    )
    for pool in owner.stage_pools:
        assert all(
            c.kwargs["method"] != "resume_scheduler" for c in pool.collective_rpc.await_args_list
        )


def test_actual_event_loop_drops_previous_audio_batch_before_next_wait(source):
    import gc
    import logging
    import time
    import weakref

    cls = source_methods(
        source,
        "vllm_omni/engine/orchestrator.py",
        "OrchestratorBase",
        {"_orchestration_loop_event_driven"},
        {
            "_time": time,
            "_ORCH_READER_RECONCILE_INTERVAL_S": 10,
            "_EVENT_DRIVEN_ORCH_ENV": "test",
            "logger": logging.getLogger(__name__),
            "EngineDeadError": RuntimeError,
        },
    )

    class Batch:
        pass

    async def run():
        queue = asyncio.Queue()
        value = cls()
        value._shutdown_event = asyncio.Event()
        value._orch_monitor = SimpleNamespace(set_dispatch_queue_size=Mock(), note_loop=Mock())
        value.num_stages = 1
        client = object()
        pool = SimpleNamespace(
            stage_type="llm",
            clients=[client],
            available_replica_ids=lambda: (0,),
            read_llm_raw_output=lambda _client: queue.get(),
            membership_listener=None,
        )
        value.stage_pools = [pool]
        handled = asyncio.Event()

        async def process(_stage, _replica, payload, _terminal):
            return [payload]

        async def handle(_stage, _replica, _outputs):
            handled.set()

        value._process_llm_stage_outputs = process
        value._handle_processed_outputs = handle
        value._finish_raw_terminal_requests = AsyncMock()
        batch = Batch()
        reference = weakref.ref(batch)
        queue.put_nowait(batch)
        del batch
        task = asyncio.create_task(value._orchestration_loop_event_driven())
        try:
            await asyncio.wait_for(handled.wait(), 1)
            # Yield through the actual reader and dispatcher, not a GC-based
            # cleanup mechanism. No second model output arrives to overwrite it.
            for _ in range(3):
                await asyncio.sleep(0)
            gc.collect()
            assert reference() is None
            assert value._release_output_state["dispatching"] is False
            assert value._release_output_state["queue"].empty()
        finally:
            value._shutdown_event.set()
            await asyncio.wait_for(task, 1)

    asyncio.run(run())


def test_stage0_finish_retains_last_step_until_separate_close_retirement(worker, worker_module):
    model = worker.models[0]
    session = object()
    model._minicpmo45_duplex_request_sessions["finished"] = "native-session"
    model._minicpmo45_duplex_data_plane_helper.sessions["native-session"] = session
    model.on_requests_finished(["finished"])
    assert not model._minicpmo45_duplex_data_plane_helper.sessions
    # Real on_requests_finished does not drop the previous step's payload.
    assert model._minicpmo45_duplex_row_payloads
    with pytest.raises(RuntimeError, match="row"):
        worker.verify_session_owner_absence(["finished"], {})
    worker.retire_finished_session_owners(["finished"])
    assert worker.verify_session_owner_absence(["finished"], {})["worker_session_owners_absent"]


def test_sampler_residual_views_are_observed_independently_of_cleanup_success(worker, sampling):
    from infra.engine.tests.test_idle_sampling_processors import transition

    worker.retire_finished_session_owners(["finished"])
    transition(sampling)
    transition(sampling, remove=True)
    assert sampling.values[0].min_p_count == 0 and sampling.values[0].min_p.numel() == 1
    with pytest.raises(RuntimeError, match="sampling_cache_reference"):
        worker.verify_session_owner_absence(["finished"], {})
    worker.retire_finished_session_owners(["finished"])
    assert worker.verify_session_owner_absence(["finished"], {})["worker_session_owners_absent"]


def test_frontend_census_checks_real_decoder_task_frames(source, vllm_source, release, monkeypatch):
    import weakref

    client_type = source_methods(
        vllm_source,
        "vllm/v1/engine/core_client.py",
        "AsyncMPClient",
        {"_ensure_output_queue_task"},
        {
            "weakref": weakref,
            "_process_utility_output": lambda *_args: None,
            "EEP_NOTIFICATION_CALL_ID": -1,
            "FT_STATUS_CALL_ID": -2,
            "EngineDeadError": RuntimeError,
        },
    )
    monkeypatch.setitem(
        sys.modules, "vllm.v1.engine.core_client", SimpleNamespace(AsyncMPClient=client_type)
    )

    async def reader():
        raw_outputs = None
        await asyncio.Event().wait()
        return raw_outputs

    async def run():
        owner = SimpleNamespace(_event_driven_orch=True, stage_pools=[])
        queue = asyncio.Queue()
        pending = asyncio.create_task(queue.get())
        readers = {}
        owner._release_output_state = {
            "queue": queue,
            "pending_get": pending,
            "dispatching": False,
            "readers": readers,
        }
        owner._cfg_tracker = SimpleNamespace(
            **dict.fromkeys(
                [
                    "_companion_map",
                    "_companion_to_parent",
                    "_done",
                    "_pending_parents",
                    "_companion_outputs",
                ]
            )
        )
        for name in vars(owner._cfg_tracker):
            setattr(owner._cfg_tracker, name, {})
        owner._cfg_tracker._companion_ids = set()
        tasks = [pending]
        try:
            for stage in range(3):
                packets = asyncio.Queue()
                socket = SimpleNamespace(
                    recv_multipart=lambda _packets=packets, **_kwargs: _packets.get()
                )
                client = client_type()
                client.outputs_queue = asyncio.Queue()
                client.utility_results = {}
                client.decoder = SimpleNamespace(decode=lambda frames: frames, aux_buffers=())
                client.resources = SimpleNamespace(
                    output_queue_task=None,
                    output_socket=socket,
                    validate_alive=lambda _frames: None,
                )
                client._ensure_output_queue_task()
                task = client.resources.output_queue_task
                tasks.append(task)
                metadata = SimpleNamespace(
                    outputs=[], utility_output=SimpleNamespace(call_id=1), scheduler_stats=None
                )
                packets.put_nowait(metadata)
                read = asyncio.create_task(reader())
                tasks.append(read)
                readers[(stage, 0)] = (read, client)
                owner.stage_pools.append(
                    SimpleNamespace(
                        clients=[client],
                        output_processor=SimpleNamespace(
                            request_states={},
                            parent_requests={},
                            external_req_ids=defaultdict(list),
                        ),
                    )
                )
            await asyncio.sleep(0)
            release.inspect_frontend_output_idle(owner)
            # A private payload retained in a real decoder loop blocks even
            # though both decoded output queues remain empty.
            client = owner.stage_pools[1].clients[0]
            frame = client.resources.output_queue_task.get_coro().cr_frame
            previous = frame.f_locals["outputs"]
            previous.outputs.append(object())
            with pytest.raises(RuntimeError, match="decoder_payload"):
                release.inspect_frontend_output_idle(owner)
            previous.outputs.clear()
            owner._release_output_state["dispatching"] = True
            with pytest.raises(RuntimeError, match="frontend_output_work"):
                release.inspect_frontend_output_idle(owner)
            owner._release_output_state["dispatching"] = False
            owner._cfg_tracker._companion_outputs["orphan"] = object()
            with pytest.raises(RuntimeError, match="companion_outputs"):
                release.inspect_frontend_output_idle(owner)
        finally:
            for task in tasks:
                task.cancel()
            await asyncio.gather(*tasks, return_exceptions=True)

    asyncio.run(run())


def test_orphan_real_kv_block_refuses_even_without_request_mappings(release, native):
    pool = native.scheduler.kv_cache_manager.block_pool
    assert not native.scheduler.kv_cache_manager.coordinator.single_type_managers[0].req_to_blocks
    pool.blocks[3].ref_cnt = 1
    with pytest.raises(RuntimeError, match="orphan_kv_page"):
        release.inspect_scheduler(native, ["private-request"])
    assert pool.blocks[3].ref_cnt == 1


def test_retirement_device_failure_latches_uncertainty_before_any_reuse(worker, output_ownership):
    registry = output_ownership.OutputWorkRegistry()
    worker._async_output_registry = registry
    worker.inspect_payload_transport_idle = lambda **_kwargs: registry.require_idle()
    worker.retire_finished_session_owners(["finished"])
    worker.synchronize_device = Mock(side_effect=RuntimeError("device fence failed"))
    with pytest.raises(RuntimeError, match="device fence failed"):
        worker.retire_finished_session_owners(["finished"])
    worker.synchronize_device = Mock()
    with pytest.raises(RuntimeError):
        worker.verify_session_owner_absence(["finished"], {})


@pytest.mark.parametrize("registered", [True, False])
def test_actual_close_resource_lists_keep_census_strict_for_shared_and_empty_sets(
    source, inspection, monkeypatch, registered
):
    import base64

    from infra.engine.tests.test_resource_release import classes, harness

    types = ast_module(
        source,
        "vllm_omni/engine/duplex/session/engine_session.py",
        {"DuplexRequestResource"},
        "release_native_resource",
        monkeypatch,
    )
    cls = source_methods(
        source,
        "vllm_omni/engine/duplex/session/engine_session.py",
        "DuplexEngineSession",
        {
            "reserve_stage_request",
            "bind_stage_request",
            "resource_request_ids",
            "release_all_requests",
        },
        {"DuplexRequestResource": types.DuplexRequestResource},
    )
    scope = classes(source)
    manager, runner = harness(scope)
    native = cls()
    native.session_id = runner.session.session_id
    native.lease_generation = runner.session.lease_generation
    native.begin_close = native.close = Mock()
    native.accept_fence = native._validate_fence = Mock()
    native.request_resources = {}
    fence = SimpleNamespace(session_id=native.session_id, epoch=1)
    rid = (
        "duplex-s."
        + base64.urlsafe_b64encode(native.session_id.encode()).decode().rstrip("=")
        + ".e.1.r.stage0"
    )
    if registered:
        native.bind_stage_request(0, rid, fence=fence)
        native.reserve_stage_request(1, rid, fence=fence)
        native.reserve_stage_request(2, rid, fence=fence)
    submitted = native.resource_request_ids(submitted=True)
    reserved = native.resource_request_ids(submitted=False)
    assert submitted == reserved == ([rid] if registered else [])
    # The two lists are separately unique, but their concatenation is not.
    validator = sys.modules["vllm_omni.model_executor.state_inventory"].validate_request_ids
    with pytest.raises(ValueError, match="invalid_state_inventory_request_ids"):
        validator(submitted + reserved)
    runner.session = native

    async def verify(session_id, request_ids):
        assert session_id == native.session_id
        validator(request_ids)
        assert request_ids == [rid]
        return True

    manager.stage_port.verify_session_released.side_effect = verify
    if not registered:
        with pytest.raises(ValueError, match="count=0"):
            asyncio.run(manager._close_runner(runner, kind="close", reason="client_close"))
        assert native.session_id in manager._closing
        manager.stage_port.release_session.assert_not_called()
        return
    asyncio.run(manager._close_runner(runner, kind="close", reason="client_close"))
    manager.stage_port.verify_session_released.assert_awaited_once_with(native.session_id, [rid])
    assert not native.request_resources and not manager._closing


@pytest.mark.parametrize(
    "ids,reason",
    [
        ([], "count=0"),
        (["private-id"] * 129, "count=129"),
        (("private-id",), "container_type=tuple"),
        (["private-id", "private-id"], "duplicates:count=2,unique=1"),
        (["private-id", None], "item_type:index=1"),
        (["private-id", "x" * 257], "item_length:index=1,length=257"),
    ],
)
def test_invalid_private_rpc_list_reports_bounded_shape_without_request_contents(
    inspection, ids, reason
):
    with pytest.raises(ValueError) as failure:
        inspection.validate_request_ids(ids)
    assert str(failure.value) == "invalid_state_inventory_request_ids:" + reason
    assert "private-id" not in str(failure.value)


def test_ordered_wire_close_preserves_native_resources_until_manager_snapshot(
    source, inspection, monkeypatch
):
    from infra.engine.tests.test_resource_release import classes, harness

    owners = ast_module(
        source,
        "vllm_omni/engine/duplex/session/engine_session.py",
        {"DuplexRequestResource"},
        "ordered_close_resources",
        monkeypatch,
    )
    session_type = source_methods(
        source,
        "vllm_omni/engine/duplex/session/engine_session.py",
        "DuplexEngineSession",
        {
            "reserve_stage_request",
            "bind_stage_request",
            "resource_request_ids",
            "release_all_requests",
            "release_resources_for_request_ids",
        },
        {"DuplexRequestResource": owners.DuplexRequestResource},
    )
    command_type = source_methods(
        source,
        "vllm_omni/engine/duplex/session/runner.py",
        "DuplexSessionRunner",
        {"_on_close_command"},
    )
    manager_type = source_methods(
        source,
        "vllm_omni/engine/duplex/session/manager.py",
        "DuplexSessionManager",
        {"close_from_runner"},
    )
    manager, prior = harness(classes(source))
    session = session_type()
    session.session_id = prior.session.session_id
    session.lease_generation = prior.session.lease_generation
    session.request_resources = {}
    session._validate_fence = session.accept_fence = Mock()
    session.begin_close = session.close = Mock()
    fence = SimpleNamespace(session_id=session.session_id, epoch=1, turn_id=1)
    rid = "duplex-s.bmF0aXZlLXNlc3Npb24.e.1.r.stage0"
    session.bind_stage_request(0, rid, fence=fence)
    runner = command_type()
    runner.session = session
    runner._begin_close = Mock()
    runner._worker_stopped = False
    runner.closed_emitted = False
    runner.state_barrier = None
    runner.mark_closed_emitted = Mock(side_effect=lambda: setattr(runner, "closed_emitted", True))
    runner.manager = manager
    manager.runners[session.session_id] = runner
    manager.close_from_runner = manager_type.close_from_runner.__get__(manager)
    snapshots, controls = [], []

    # A close's cancellation can retire an older-turn request binding. Exercise
    # the actual native pruning operation, rather than making a fake empty list.
    async def teardown(_reason, **_kwargs):
        session.release_resources_for_request_ids([rid])

    runner.close = AsyncMock(side_effect=teardown)

    def schedule(_session_id, _name, callback):
        snapshots.append(session.resource_request_ids())
        controls.append(asyncio.create_task(callback()))

    manager._run_control = schedule

    async def verify(_session_id, ids):
        inspection.validate_request_ids(ids)
        assert ids == [rid]
        return True

    manager.stage_port.verify_session_released.side_effect = verify

    async def run():
        await runner._on_close_command("wire_close")
        await asyncio.gather(*controls)

    asyncio.run(run())
    assert snapshots == [[rid]]
    assert runner._worker_stopped is True
    assert runner.close.await_count == 1
    manager.stage_port.verify_session_released.assert_awaited_once_with(session.session_id, [rid])
    assert not manager._closing


def test_actual_mailbox_exits_after_ordered_close_without_handling_the_next_item(source):
    class AppendAudio:
        pass

    cls = source_methods(
        source,
        "vllm_omni/engine/duplex/session/runner.py",
        "DuplexSessionRunner",
        {"_run", "_on_close_command"},
        {"AppendAudio": AppendAudio},
    )

    async def run():
        runner = cls()
        runner._worker_stopped = False
        runner._mailbox = asyncio.Queue()
        runner._mailbox.put_nowait("close")
        runner._mailbox.put_nowait("later-input")
        runner._begin_close = Mock()
        runner.manager = SimpleNamespace(close_from_runner=Mock())
        seen = []

        async def handle(item):
            seen.append(item)
            await runner._on_close_command("client_close")

        runner._handle_item = handle
        await asyncio.wait_for(runner._run(), 1)
        assert seen == ["close"] and runner._mailbox.qsize() == 1
        runner.manager.close_from_runner.assert_called_once_with(runner, "client_close")

    asyncio.run(run())
