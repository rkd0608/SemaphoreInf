"""Parked native AR installation and normal next-input preparation; CPU, no model activation."""

import enum
import importlib.util
import itertools
import math
import sys
from abc import ABC, abstractmethod
from collections import deque
from dataclasses import replace
from types import MethodType, SimpleNamespace
from typing import cast
from unittest.mock import Mock

import pytest

from infra.engine.tests.test_quiesce import source_methods
from infra.engine.tests.test_request_state import capture as capture
from infra.engine.tests.test_request_state import census as census
from infra.engine.tests.test_request_state import codec as codec
from infra.engine.tests.test_request_state import execution as execution
from infra.engine.tests.test_request_state import image
from infra.engine.tests.test_request_state import inspection as inspection
from infra.engine.tests.test_request_state import kv as kv
from infra.engine.tests.test_request_state import native_allocator as native_allocator
from infra.engine.tests.test_request_state import request_state as request_state
from infra.engine.tests.test_request_state import target as target
from infra.engine.tests.test_state_inventory import ast_module

torch = pytest.importorskip("torch")
np = pytest.importorskip("numpy")


@pytest.fixture
def native_batch(source, vllm_source, request_state, monkeypatch):
    buffer = ast_module(
        vllm_source,
        "vllm/v1/utils.py",
        {"CpuGpuBuffer", "copy_slice"},
        "native_installed_buffers",
        monkeypatch,
        scope={"PIN_MEMORY": False},
    )
    blocks = ast_module(
        vllm_source,
        "vllm/v1/worker/block_table.py",
        {"BlockTable", "MultiGroupBlockTable", "SlotMappingMode", "get_block_table_width"},
        "native_installed_block_tables",
        monkeypatch,
        scope={
            "Enum": enum.Enum,
            "CpuGpuBuffer": buffer.CpuGpuBuffer,
            "math": math,
            "cdiv": lambda a, b: (a + b - 1) // b,
            "get_pcp_group": lambda: SimpleNamespace(world_size=1, rank_in_group=0),
            "get_dcp_group": lambda: SimpleNamespace(world_size=1, rank_in_group=0),
            "_COMPUTE_SLOT_MAPPING_KERNEL": SimpleNamespace(register_warmup=lambda **kwargs: None),
        },
    )
    state = ast_module(
        vllm_source,
        "vllm/v1/sample/logits_processor/state.py",
        {"BatchUpdateBuilder", "LogitsProcessors"},
        "native_installed_logits",
        monkeypatch,
        scope={"chain": itertools.chain},
    )
    metadata = ast_module(
        vllm_source,
        "vllm/v1/sample/metadata.py",
        {"SamplingMetadata"},
        "native_installed_sampling_metadata",
        monkeypatch,
    )
    batch = ast_module(
        vllm_source,
        "vllm/v1/worker/gpu_input_batch.py",
        {"InputBatch"},
        "native_installed_batch",
        monkeypatch,
        scope={
            "MultiGroupBlockTable": blocks.MultiGroupBlockTable,
            "PIN_MEMORY": False,
            "BatchUpdateBuilder": state.BatchUpdateBuilder,
            "LogitsProcessors": state.LogitsProcessors,
            "maybe_create_thinking_budget_state_holder": lambda *args: None,
            "SamplingMetadata": metadata.SamplingMetadata,
            "copy_slice": buffer.copy_slice,
            "cast": cast,
            "SamplingType": request_state.sampling.SamplingType,
            "length_from_prompt_token_ids_or_embeds": lambda ids, embeds: len(ids),
        },
    )
    instance = batch.InputBatch(1, 32, 32, torch.device("cpu"), 100, [4], [8])
    return instance


@pytest.fixture
def installation(source, vllm_source, request_state, native_batch, monkeypatch):
    r, t = request_state, request_state.t
    pause = sys.modules["vllm.v1.core.sched.interface"].PauseState
    update = ast_module(
        vllm_source,
        "vllm/v1/request.py",
        {"StreamingUpdate"},
        "native_installed_update",
        monkeypatch,
    ).StreamingUpdate
    interface = source_methods(
        vllm_source,
        "vllm/v1/core/sched/interface.py",
        "SchedulerInterface",
        {"has_unfinished_requests"},
    )
    native = ast_module(
        vllm_source,
        "vllm/v1/core/sched/scheduler.py",
        {"Scheduler"},
        "vllm.v1.core.sched.scheduler",
        monkeypatch,
        scope={
            "SchedulerInterface": interface,
            "MULTIMODAL_REGISTRY": object(),
            "RequestStatus": r.native.RequestStatus,
            "PauseState": pause,
            "deque": deque,
            "StreamingUpdate": update,
            "logger": Mock(),
            "replace": replace,
        },
    )
    queues = ast_module(
        vllm_source,
        "vllm/v1/core/sched/request_queue.py",
        {"RequestQueue", "FCFSRequestQueue", "PriorityRequestQueue"},
        "vllm.v1.core.sched.request_queue",
        monkeypatch,
        scope={
            "ABC": ABC,
            "abstractmethod": abstractmethod,
            "deque": deque,
            "Request": r.native.Request,
        },
    )
    mixin = ast_module(
        source,
        "vllm_omni/core/sched/omni_scheduler_mixin.py",
        {"OmniSchedulerMixin"},
        "native_installed_omni_mixin",
        monkeypatch,
        scope={"_SchedulerMixinBase": object, "RequestStatus": r.native.RequestStatus},
    )
    kstep = ast_module(
        source,
        "vllm_omni/model_executor/models/minicpmo_4_5/talker_kstep_contract.py",
        {"talker_kstep_frames"},
        "native_install_kstep",
        monkeypatch,
        scope={"MINICPMO_TALKER_FRAMES_MAX": 16},
    )
    omni = ast_module(
        source,
        "vllm_omni/core/sched/omni_ar_scheduler.py",
        {"OmniARScheduler"},
        "vllm_omni.core.sched.omni_ar_scheduler",
        monkeypatch,
        scope={
            "OmniSchedulerMixin": mixin.OmniSchedulerMixin,
            "VLLMScheduler": native.Scheduler,
            "RequestStatus": r.native.RequestStatus,
            "talker_kstep_frames": kstep.talker_kstep_frames,
        },
    )
    # Runtime startup is isolated; the scheduler class and all methods used below are pinned source.
    scheduler = omni.OmniARScheduler.__new__(omni.OmniARScheduler)
    scheduler.vllm_config = t.c.core.vllm_config
    scheduler.kv_cache_manager = t.manager
    scheduler.requests = {}
    scheduler.waiting = queues.FCFSRequestQueue()
    scheduler.kv_holding_waiting = queues.FCFSRequestQueue()
    scheduler.deferred_waiting = set()
    scheduler.num_waiting_for_streaming_input = 0
    scheduler.running = []
    scheduler.finished_req_ids = set()
    scheduler.deferred_frees = deque()
    scheduler.connector = scheduler.ec_connector = None
    scheduler.requests_needing_kv_transfer = {}
    scheduler.active_kv_transfers = set()
    scheduler.waiting_for_transfer_free = set()
    scheduler._pause_state = pause.PAUSED_ALL
    scheduler._overflowed_streaming_requests = set()
    scheduler._new_prompt_len_snapshot = {}
    scheduler.chunk_transfer_adapter = None
    scheduler.max_model_len, scheduler.hash_block_size = 32, 4
    scheduler.log_stats = False
    scheduler._omits_kv_transfer_cache = {}
    t.c.core.scheduler = scheduler
    t.c.core.engines_running = False
    core = source_methods(
        vllm_source,
        "vllm/v1/engine/core.py",
        "EngineCore",
        {"is_scheduler_paused"},
        scope={"PauseState": pause},
    )
    core_proc = source_methods(
        vllm_source, "vllm/v1/engine/core.py", "EngineCoreProc", {"has_work"}
    )
    t.c.core.has_work = MethodType(core_proc.has_work, t.c.core)
    t.c.core.is_scheduler_paused = MethodType(core.is_scheduler_paused, t.c.core)
    t.c.worker.model_runner.input_batch = native_batch
    t.c.worker.model_runner.model_intermediate_buffer = {}
    meta, reservation = r.api.stage_native_ar_target(
        t.c.core, t.c.worker, image(r), t.image, binding=t.c.binding, require_isolated=t.isolated
    )
    reservation.prepare(t.image)
    name = "vllm_omni.worker.ar_restore_install"
    spec = importlib.util.spec_from_file_location(
        name, source / "vllm_omni/worker/ar_restore_install.py"
    )
    api = importlib.util.module_from_spec(spec)
    monkeypatch.setitem(sys.modules, name, api)
    spec.loader.exec_module(api)
    quarantine = Mock()
    installer = api.NativeARInstallation(reservation, meta, require_quarantined=quarantine)
    return SimpleNamespace(
        r=r,
        t=t,
        meta=meta,
        kv=reservation,
        api=api,
        installer=installer,
        scheduler=scheduler,
        batch=native_batch,
        quarantine=quarantine,
        pause=pause,
    )


def test_parked_registration_is_idle_and_verified_discard_restores_capacity(installation):
    x = installation
    free = x.t.manager.block_pool.get_num_free_blocks()
    torch.rand(3)  # Process RNG may advance independently after staging.
    process_rng = torch.get_rng_state().clone()
    receipt = x.installer.install()
    assert torch.equal(torch.get_rng_state(), process_rng)
    assert receipt["ar_waiting_request_registered"]
    assert receipt["target_active"] is receipt["runnable_batch_registered"] is False
    assert x.scheduler.pause_state is x.pause.PAUSED_ALL
    assert not x.t.c.core.has_work() and not x.batch.req_id_to_index
    assert x.scheduler.num_waiting_for_streaming_input == 1
    assert x.meta.request in x.scheduler.deferred_waiting
    assert list(x.scheduler.kv_holding_waiting) == [x.meta.request]
    assert x.installer.install() == receipt
    with pytest.raises(x.t.api.KVTargetError, match="requires_reconciliation"):
        x.kv.discard()  # The component cannot free registered owners behind the installer's back.
    assert x.installer.discard()["phase"] == "discarded"
    assert not x.scheduler.requests and not x.t.c.worker.model_runner.requests
    assert not x.scheduler.kv_holding_waiting and not x.scheduler.deferred_waiting
    assert x.scheduler.num_waiting_for_streaming_input == 0
    assert x.t.manager.block_pool.get_num_free_blocks() == free + 2
    assert x.installer.discard()["phase"] == "discarded"


def test_quarantine_failure_cannot_install_or_release(installation):
    x = installation
    x.quarantine.side_effect = RuntimeError("lease gate lost")
    free = x.t.manager.block_pool.get_num_free_blocks()
    with pytest.raises(RuntimeError, match="lease gate lost"):
        x.installer.install()
    assert not x.scheduler.requests and not x.t.c.worker.model_runner.requests
    assert x.t.manager.block_pool.get_num_free_blocks() == free


def test_ambiguous_queue_install_keeps_pages_and_refuses_retry(installation):
    x = installation
    real = x.scheduler._enqueue_waiting_request

    def lose_ack(request):
        real(request)
        raise RuntimeError("queue outcome ambiguous")

    x.scheduler._enqueue_waiting_request = lose_ack
    # Unexpected dispatch refuses before mutation.
    with pytest.raises(x.api.ARInstallError, match="queue_dispatch"):
        x.installer.install()
    x.scheduler._enqueue_waiting_request = real
    x.t.c.worker.synchronize_device.side_effect = [None, RuntimeError("device outcome ambiguous")]
    with pytest.raises(RuntimeError, match="device outcome ambiguous"):
        x.installer.install()
    assert x.installer.phase == "uncertain"
    assert x.scheduler.requests and x.t.c.worker.model_runner.requests
    with pytest.raises(x.api.ARInstallError, match="requires_reconciliation"):
        x.installer.discard()
    with pytest.raises(x.api.ARInstallError, match="requires_reconciliation"):
        x.installer.install()


def test_rebound_owner_cannot_receive_positive_receipt_or_free(installation):
    x = installation
    x.installer.install()
    free = x.t.manager.block_pool.get_num_free_blocks()
    x.t.c.worker.model_runner.requests = dict(x.t.c.worker.model_runner.requests)
    with pytest.raises(x.api.ARInstallError, match="owner_rebound"):
        x.installer.receipt()
    with pytest.raises(x.api.ARInstallError, match="owner_rebound"):
        x.installer.discard()
    assert x.t.manager.block_pool.get_num_free_blocks() == free


def test_changed_staged_history_refuses_installation(installation):
    x = installation
    x.meta.request.prompt_token_ids[0] = 99
    x.meta.request._all_token_ids[0] = (
        99  # Keep structural invariants valid while changing causal history.
    )
    with pytest.raises(x.r.api.RequestStateError, match="staged_component_changed"):
        x.installer.install()
    assert not x.scheduler.requests and not x.t.c.worker.model_runner.requests
    assert x.kv.phase == "kv_ready"


def test_changed_private_rng_refuses_installation(installation):
    x = installation
    torch.rand(1, generator=x.meta.cached.generator)
    with pytest.raises(x.r.api.RequestStateError, match="staged_component_changed"):
        x.installer.install()
    assert not x.scheduler.requests


def test_partial_native_queue_mutation_stays_uncertain(installation):
    x = installation
    real_add = x.scheduler.kv_holding_waiting.add_request

    def fail_after_add(request):
        real_add(request)
        raise RuntimeError("queue acknowledgement lost")

    x.scheduler.kv_holding_waiting.add_request = fail_after_add
    with pytest.raises(RuntimeError, match="acknowledgement lost"):
        x.installer.install()
    assert x.installer.phase == "uncertain"
    assert list(x.scheduler.kv_holding_waiting) == [x.meta.request]
    assert x.installer.receipt()["native_pages_reserved"] is None
    with pytest.raises(x.api.ARInstallError, match="requires_reconciliation"):
        x.installer.discard()


def test_lost_free_ack_after_detach_cannot_report_release(installation):
    x = installation
    x.installer.install()
    real_free = x.t.manager.free

    def lose_ack(request):
        real_free(request)
        raise RuntimeError("free acknowledgement lost")

    x.t.manager.free = lose_ack
    with pytest.raises(RuntimeError, match="acknowledgement lost"):
        x.installer.discard()
    assert x.installer.phase == "uncertain" and x.kv.phase == "discard_uncertain"
    assert x.installer.receipt()["native_pages_reserved"] is None
    with pytest.raises(x.api.ARInstallError, match="requires_reconciliation"):
        x.installer.discard()


def test_next_native_input_rebuilds_actual_batch_without_resetting_rng(
    installation, source, vllm_source, monkeypatch
):
    from types import ModuleType

    x = installation
    x.installer.install()
    runner = x.t.c.worker.model_runner
    rng = x.meta.cached.generator.get_state().clone()
    # This test calls native metadata methods explicitly; no engine/model is activated or executed.
    helper = source_methods(
        source,
        "vllm_omni/model_executor/models/minicpmo_4_5/duplex/window_kv.py",
        "MiniCPMO45DuplexSchedulerHelper",
        {"find_duplex_window_manager"},
        scope={
            "MiniCPMO45DuplexWindowManager": type("WindowManager", (), {}),
            "ChunkWindowManager": type("ChunkManager", (), {}),
        },
    )
    module = ModuleType("vllm_omni.model_executor.models.minicpmo_4_5.duplex.window_kv")
    module.MiniCPMO45DuplexSchedulerHelper = helper
    monkeypatch.setitem(sys.modules, module.__name__, module)
    update = x.r.native.Request(
        x.meta.request.request_id,
        [13, 14],
        x.meta.request.sampling_params,
        None,
        resumable=True,
        session_id=x.meta.request.session_id,
    )
    x.scheduler.add_request(update)
    assert x.scheduler.num_waiting_for_streaming_input == 0
    assert x.meta.request.prompt_token_ids == [0, 1, 2, 3, 4, 5, 6, 13, 14]
    x.scheduler.set_pause_state(x.pause.UNPAUSED)
    assert x.scheduler.get_num_unfinished_requests() == 1
    x.scheduler.set_pause_state(x.pause.PAUSED_ALL)
    # Native scheduling reserves the extra page needed by the new prompt before worker preparation.
    x.t.manager.allocate_slots(x.meta.request, 2, delay_cache_blocks=True)
    blocks = x.t.manager.get_block_ids(x.meta.request.request_id)
    gpu = source_methods(
        vllm_source,
        "vllm/v1/worker/gpu_model_runner.py",
        "GPUModelRunner",
        {"_update_streaming_request"},
        scope={"length_from_prompt_token_ids_or_embeds": lambda ids, embeds: len(ids)},
    )
    runner.uses_mrope = False
    runner.late_interaction_runner = SimpleNamespace(register_request=Mock())
    new_data = SimpleNamespace(
        prompt_token_ids=x.meta.request.prompt_token_ids,
        mm_features=[],
        prompt_embeds=None,
        sampling_params=x.meta.request.sampling_params,
        pooling_params=None,
        block_ids=blocks,
        num_computed_tokens=7,
    )
    cached = gpu._update_streaming_request(runner, x.meta.request.request_id, new_data)
    row = x.batch.add_request(cached)
    sampling = x.batch._make_sampling_metadata()
    assert row == 0 and x.batch.num_prompt_tokens[0] == 9
    assert x.batch.num_computed_tokens_cpu[0] == 7
    assert x.batch.token_ids_cpu[0, :9].tolist() == x.meta.request.prompt_token_ids
    assert (
        x.batch.block_table.block_tables[0].block_table.cpu[0, : len(blocks[0])].tolist()
        == blocks[0]
    )
    assert sampling.generators[0] is cached.generator
    assert torch.equal(cached.generator.get_state(), rng)
    assert sampling.temperature[0].item() == pytest.approx(0.7)
    assert x.scheduler.pause_state is x.pause.PAUSED_ALL
    with pytest.raises(x.api.ARInstallError):
        x.installer.receipt()  # Parked receipts cannot certify a request advanced by other code.


def test_valid_mixed_prompt_snapshot_is_explicitly_unsupported_for_installation(installation):
    x = installation
    x.kv.discard()
    embeds = torch.arange(16, dtype=torch.bfloat16).reshape(4, 4)
    x.r.request.prompt_embeds = x.r.cached.prompt_embeds = embeds
    x.r.request.prompt_is_token_ids = x.r.cached.prompt_is_token_ids = [True] * 4
    metadata, kv_target = x.r.api.stage_native_ar_target(
        x.t.c.core,
        x.t.c.worker,
        image(x.r),
        x.t.image,
        binding=x.t.c.binding,
        require_isolated=x.t.isolated,
    )
    kv_target.prepare(x.t.image)
    candidate = x.api.NativeARInstallation(kv_target, metadata, require_quarantined=x.quarantine)
    with pytest.raises(x.api.ARInstallError, match="mixed_prompt_mask_unsupported"):
        candidate.install()
    assert not x.scheduler.requests and not x.t.c.worker.model_runner.requests
    kv_target.discard()
