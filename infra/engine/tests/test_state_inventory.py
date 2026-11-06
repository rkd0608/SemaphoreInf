"""Actual tensor storage and source-owned state inspection; no GPU/model inference."""

import ast
import asyncio
import hashlib
import importlib.util
import json
import sys
import types
from dataclasses import dataclass, field
from pathlib import Path
from types import SimpleNamespace

import pytest

torch = pytest.importorskip("torch", reason="use the pinned engine CPU test environment")
np = pytest.importorskip("numpy")

MODEL = "vllm_omni/model_executor/models/minicpmo_4_5/"


def ast_module(root, path, names, module_name, monkeypatch, *, method=None, scope=None):
    module = types.ModuleType(module_name)
    module.__dict__.update({"dataclass": dataclass, "field": field, "torch": torch, "np": np})
    module.__dict__.update(scope or {})
    nodes = [
        n for n in ast.parse((root / path).read_text()).body if getattr(n, "name", "") in names
    ]
    if method:
        nodes = [n for parent in nodes for n in parent.body if getattr(n, "name", "") == method]
    assert len(nodes) == len(names)
    tree = ast.Module(
        body=[
            ast.ImportFrom(module="__future__", names=[ast.alias(name="annotations")], level=0),
            *nodes,
        ],
        type_ignores=[],
    )
    monkeypatch.setitem(sys.modules, module_name, module)
    exec(compile(ast.fix_missing_locations(tree), str(root / path), "exec"), module.__dict__)
    return module


@pytest.fixture
def inspection(source, monkeypatch):
    name = "vllm_omni.model_executor.state_inventory"
    spec = importlib.util.spec_from_file_location(
        name, source / "vllm_omni/model_executor/state_inventory.py"
    )
    module = importlib.util.module_from_spec(spec)
    monkeypatch.setitem(sys.modules, name, module)
    spec.loader.exec_module(module)
    return module


@pytest.fixture
def worker_inventory(source, vllm_source, inspection, monkeypatch):
    path = "vllm/v1/worker/gpu_input_batch.py"
    manifest = json.loads(
        (Path(__file__).resolve().parents[3] / "engine/manifest.json").read_text()
    )
    assert (
        hashlib.sha256((vllm_source / path).read_bytes()).hexdigest()
        == manifest["reviewed_vllm_dependency"]["files"][path]
    )
    owner = ast_module(
        vllm_source,
        path,
        {"CachedRequestState"},
        "vllm.v1.worker.gpu_input_batch",
        monkeypatch,
        scope={
            "length_from_prompt_token_ids_or_embeds": lambda tokens, embeds: len(
                tokens if tokens is not None else embeds
            )
        },
    )
    name = "vllm_omni.worker.state_inventory"
    spec = importlib.util.spec_from_file_location(
        name, source / "vllm_omni/worker/state_inventory.py"
    )
    module = importlib.util.module_from_spec(spec)
    monkeypatch.setitem(sys.modules, name, module)
    spec.loader.exec_module(module)
    return module, owner.CachedRequestState


def test_real_tensor_aliases_capacity_without_content_or_rng_changes(inspection):
    state = torch.arange(32, dtype=torch.float32)
    view = state[8:16]
    generator = torch.Generator().manual_seed(85234)
    previous_rng = generator.get_state().clone()
    inventory = inspection.StateInventory()
    inventory.add_root("test.state", {"private transcript sentinel": [state, view, generator]})
    report = inventory.report()
    assert report["referenced_storage_bytes"] == state.untyped_storage().nbytes() == 128
    assert len(report["storages"]) == 1
    assert [node["offset"] for node in report["nodes"] if node["kind"] == "tensor"] == [0, 8]
    assert "private transcript sentinel" not in json.dumps(report)
    assert "85234" not in json.dumps(report)
    assert report["observed_roots_covered"]
    assert not report["complete_session_inventory"] and not report["checkpoint_supported"]
    assert not report["admission_eligible"] and not report["barrier_confirmed"]
    assert torch.equal(previous_rng, generator.get_state())
    assert torch.equal(state, torch.arange(32, dtype=torch.float32))


def test_opaque_owners_new_fields_and_live_tasks_block_coverage(inspection):
    @dataclass
    class Owner:
        data: object

    value = Owner(torch.ones(4))
    value.new_mutable_field = "must not be silently omitted"
    inventory = inspection.StateInventory(registered_types=(Owner,))
    inventory.add_root("owner", value)
    inventory.add_root("processor", object())
    assert len(inventory.report()["unknown_nodes"]) == 2
    assert not inventory.report()["observed_roots_covered"]

    async def pending():
        future = asyncio.get_running_loop().create_future()
        inventory = inspection.StateInventory()
        inventory.add_root("task", future)
        assert inventory.report()["nodes"][0]["kind"] == "live_task"
        assert not future.done()

    asyncio.run(pending())


@pytest.mark.parametrize(
    "value",
    [
        lambda: torch.empty(3, device="meta"),
        lambda: torch.sparse_coo_tensor([[0]], [1.0], (2,), check_invariants=True),
        lambda: np.ones(8)[::2],
    ],
)
def test_unreviewed_storage_cannot_silently_qualify(inspection, value):
    inventory = inspection.StateInventory()
    inventory.add_root("state", value())
    assert inventory.report()["unknown_nodes"] == [0]
    assert not inventory.report()["observed_roots_covered"]


def test_bounds_cycles_and_partial_reports(inspection):
    for kwargs, value in [
        ({"max_nodes": 3}, [1, 2, 3]),
        ({"max_depth": 2}, [[[[1]]]]),
        ({"max_bytes": 100}, {"x": [1, 2]}),
    ]:
        inventory = inspection.StateInventory(**kwargs)
        with pytest.raises(inspection.InventoryLimitError):
            inventory.add_root("state", value)
        with pytest.raises(inspection.InventoryLimitError, match="partial"):
            inventory.report()
    inventory = inspection.StateInventory()
    cycle = []
    cycle.append(cycle)
    inventory.add_root("cycle", cycle)
    assert inventory.report()["nodes"][0]["children"] == [0]
    small = inspection.StateInventory(max_bytes=200)
    small.add_root("state", None)
    with pytest.raises(inspection.InventoryLimitError, match="serialized_limit"):
        small.report()
    with pytest.raises(inspection.InventoryLimitError, match="partial"):
        small.report()


@pytest.mark.parametrize("container", [list, tuple, set, frozenset])
@pytest.mark.parametrize("length", [2048, 40960])
def test_large_scalar_sequences_have_bounded_content_free_metadata(inspection, container, length):
    values = container(range(length))
    inventory = inspection.StateInventory(max_bytes=32768)
    inventory.add_root("request.tokens", values)
    report = inventory.report()
    assert len(report["nodes"]) == 1
    assert report["nodes"][0]["length"] == length
    assert report["nodes"][0]["scalar_counts"] == {"int": length}
    assert report["observed_roots_covered"]
    assert len(json.dumps(report).encode()) < 2048
    assert not report["checkpoint_supported"] and not report["complete_session_inventory"]


def test_scalar_compaction_retains_aliases_and_does_not_hide_unknown_owners(inspection):
    tokens = [987654321] * 2048
    inventory = inspection.StateInventory()
    inventory.add_root("first", tokens)
    inventory.add_root("alias", tokens)
    report = inventory.report()
    assert report["roots"][0]["node"] == report["roots"][1]["node"]
    assert "987654321" not in json.dumps(report)
    assert tokens == [987654321] * 2048
    mixed = inspection.StateInventory()
    mixed.add_root("mixed", [0] * 63 + [object()])
    assert mixed.report()["unknown_nodes"] and not mixed.report()["observed_roots_covered"]


def test_scalar_scan_work_is_bounded_across_roots_and_failure_poisoned(inspection):
    inventory = inspection.StateInventory(max_items=160)
    inventory.add_root("first", [0] * 64)
    with pytest.raises(inspection.InventoryLimitError, match="scan_limit"):
        inventory.add_root("second", [0] * 64)
    with pytest.raises(inspection.InventoryLimitError, match="partial"):
        inventory.report()


@pytest.mark.parametrize(
    "limits",
    [
        {"max_nodes": True},
        {"max_depth": 1.5},
        {"max_bytes": 0},
        {"max_items": True},
        {"max_items": 0},
        {"max_items": 1.5},
    ],
)
def test_inventory_budgets_are_exact_bounded_counts(inspection, limits):
    with pytest.raises(ValueError, match="limits"):
        inspection.StateInventory(**limits)


@pytest.mark.parametrize("value", [[], ["id", "id"], ["x"] * 129, [True], ["x" * 257], "id"])
def test_request_scope_validation(inspection, value):
    with pytest.raises(ValueError, match="request_ids"):
        inspection.validate_request_ids(value)


def test_actual_stage0_state_and_encoder_storage(source, inspection, monkeypatch):
    path = MODEL + "duplex/stage0.py"
    owners = ast_module(
        source,
        path,
        {"_MiniCPMO45WindowUnit", "_MiniCPMO45Stage0SessionState"},
        "vllm_omni.model_executor.models.minicpmo_4_5.duplex.stage0",
        monkeypatch,
    )
    encoder = ast_module(
        source,
        MODEL + "streaming_audio_encoder.py",
        {"StreamingAudioKVCache"},
        "vllm_omni.model_executor.models.minicpmo_4_5.streaming_audio_encoder",
        monkeypatch,
        scope={"DEFAULT_KV_PAGE_POSITIONS": 250},
    )
    state = owners._MiniCPMO45Stage0SessionState(session_id="private-native-id")
    state.context_embeds = [torch.ones(3, 8)]
    state.audio_past_key_values = encoder.StreamingAudioKVCache(1, 8, 2, 50)
    state.audio_past_key_values._buffer = torch.empty(1, 2, 50, 8)
    pending = ast_module(
        source,
        MODEL + "minicpmo_4_5_omni.py",
        {"_MiniCPMO45PendingSamples"},
        "pending_sample_owner",
        monkeypatch,
    )
    method = ast_module(
        source,
        MODEL + "minicpmo_4_5_omni.py",
        {"MiniCPMO45OmniForConditionalGeneration"},
        "stage0_hook",
        monkeypatch,
        method="inspect_session_state",
        scope={"_MiniCPMO45PendingSamples": pending._MiniCPMO45PendingSamples},
    )
    model = SimpleNamespace(
        model_stage="llm",
        _minicpmo45_duplex_request_sessions={"request": "native"},
        _minicpmo45_duplex_data_plane_helper=SimpleNamespace(sessions={"native": state}),
    )
    report = method.inspect_session_state(model, ["request"])
    assert report["coverage"] == "stage0_model_owners_only"
    assert report["referenced_storage_bytes"] == (3 * 8 + 1 * 2 * 50 * 8) * 4
    assert "private-native-id" not in json.dumps(report)
    assert report["missing_owners"] and not report["complete_session_inventory"]
    model.model_stage = "tts"
    model.talker = SimpleNamespace(
        inspect_session_state=lambda ids: {"coverage": "delegated_talker"}
    )
    assert method.inspect_session_state(model, ["request"])["coverage"] == "delegated_talker"
    model.model_stage = "unsupported"
    with pytest.raises(NotImplementedError):
        method.inspect_session_state(model, ["request"])


def test_actual_talker_hook_and_worker_rpc_do_not_run_sampler(
    source, inspection, worker_inventory, monkeypatch
):
    owners = ast_module(
        source,
        MODEL + "talker_codec_sample.py",
        {"TalkerCodecDeviceState"},
        "talker_state_owner",
        monkeypatch,
    )
    state = owners.TalkerCodecDeviceState(torch.ones(4), *[torch.ones(1) for _ in range(4)])
    method = ast_module(
        source,
        MODEL + "minicpmo_4_5_omni_tts.py",
        {"MiniCPMO45OmniTTSForConditionalGeneration"},
        "talker_hook",
        monkeypatch,
        method="inspect_session_state",
        scope={"TalkerCodecDeviceState": owners.TalkerCodecDeviceState},
    )
    model = SimpleNamespace(
        _request_codec_device_states={"request": state},
        _request_generators={"request": torch.Generator().manual_seed(95173)},
        _request_audio_states={"request": {"private-words": "hidden talker content"}},
    )
    model.inspect_session_state = lambda ids: method.inspect_session_state(model, ids)
    worker_method = ast_module(
        source,
        "vllm_omni/worker/base.py",
        {"OmniGPUWorkerBase"},
        "worker_hook",
        monkeypatch,
        method="inspect_session_state",
        scope={"json": json},
    )
    worker = SimpleNamespace(
        model_runner=SimpleNamespace(
            model=model,
            requests={},
            input_batch=SimpleNamespace(req_id_to_index={}, _req_ids=[], generators={}),
            model_intermediate_buffer={},
        ),
        rank=0,
        vllm_config=SimpleNamespace(model_config=SimpleNamespace(stage_id=1)),
    )
    report = worker_method.inspect_session_state(worker, ["request"])
    assert report["stage_id"] == 1 and report["worker_rank"] == 0
    assert report["referenced_storage_bytes"] == 32
    assert report["coverage"] == "talker_model_owners_only"
    assert not report["worker_request_state"]["absence_verified"]
    assert "hidden talker content" not in json.dumps(report)
    assert "private-words" not in json.dumps(report)
    assert "95173" not in json.dumps(report)
    with pytest.raises(ValueError):
        worker_method.inspect_session_state(worker, [])
    worker.model_runner.model = object()
    with pytest.raises(NotImplementedError):
        worker_method.inspect_session_state(worker, ["request"])


def test_worker_request_inventory_uses_real_dependency_owner_without_copy_or_other_sessions(
    worker_inventory,
):
    module, owner_type = worker_inventory
    generator = torch.Generator().manual_seed(703985)
    rng = generator.get_state().clone()
    tensor = torch.ones(8)
    owner = owner_type("private-request", [811273], [], None, generator, ([6, 7],), 1, [])
    owner.prompt_embeds_cpu = tensor[:4]
    owner.additional_information_cpu = {"private-words": "sensitive context"}
    runner = SimpleNamespace(
        requests={"private-request": owner, "unrelated": object()},
        input_batch=SimpleNamespace(
            req_id_to_index={"private-request": 0},
            _req_ids=["private-request"],
            generators={0: generator},
        ),
        model_intermediate_buffer={"private-request": {"sensitive context": tensor[4:]}},
    )
    report = module.inspect_worker_request_state(runner, ["private-request", "missing"])
    assert report["referenced_storage_bytes"] == 32 and len(report["storages"]) == 1
    assert report["request_presence"] == [
        {"request_owner_present": True, "batch_slot_present": True},
        {"request_owner_present": False, "batch_slot_present": False},
    ]
    assert not report["absence_verified"] and not report["checkpoint_supported"]
    encoded = json.dumps(report)
    for sentinel in ("private-request", "private-words", "sensitive context", "811273", "703985"):
        assert sentinel not in encoded
    assert torch.equal(rng, generator.get_state()) and torch.equal(tensor, torch.ones(8))


@pytest.mark.parametrize("drift", ["field", "identity", "slot", "schema", "opaque_sampling"])
def test_worker_inventory_refuses_unreviewed_state(worker_inventory, monkeypatch, drift):
    module, owner_type = worker_inventory
    owner = owner_type("request", [], [], None, None, ([],), 0, [])
    runner = SimpleNamespace(
        requests={"request": owner},
        input_batch=SimpleNamespace(
            req_id_to_index={"request": 0}, _req_ids=["request"], generators={}
        ),
        model_intermediate_buffer={},
    )
    if drift == "field":
        owner.future_mutable_state = torch.ones(1)
    elif drift == "identity":
        owner.req_id = "different"
    elif drift == "slot":
        runner.input_batch.req_id_to_index["request"] = True
    elif drift == "schema":
        monkeypatch.setattr(module, "CACHED_REQUEST_FIELDS", frozenset())
    else:
        owner.sampling_params = object()
        report = module.inspect_worker_request_state(runner, ["request"])
        assert not report["observed_roots_covered"] and report["unknown_nodes"]
        return
    with pytest.raises((RuntimeError, NotImplementedError)):
        module.inspect_worker_request_state(runner, ["request"])


def test_actual_vocoder_state_hook_deduplicates_shared_tensor_storage(
    source, inspection, monkeypatch
):
    owners = ast_module(
        source,
        MODEL + "minicpmo_4_5_code2wav.py",
        {"_RequestState", "_RuntimePrompt", "_RefPrefetch"},
        "vocoder_owners",
        monkeypatch,
    )
    codec = ast_module(
        source,
        MODEL + "batched_token2wav.py",
        {"BatchedToken2WavState"},
        "vocoder_codec_owner",
        monkeypatch,
    )
    storage = torch.ones(12)
    state = owners._RequestState(
        1,
        7,
        "private-prompt",
        "/private/reference.wav",
        codec.BatchedToken2WavState({"flow": storage[:8]}, {"hift": storage[8:]}),
    )
    method = ast_module(
        source,
        MODEL + "minicpmo_4_5_code2wav.py",
        {"MiniCPMO45Code2Wav"},
        "vocoder_hook",
        monkeypatch,
        method="inspect_session_state",
        scope={
            "_RequestState": owners._RequestState,
            "_RuntimePrompt": owners._RuntimePrompt,
            "_RefPrefetch": owners._RefPrefetch,
            "BatchedToken2WavState": codec.BatchedToken2WavState,
        },
    )
    report = method.inspect_session_state(SimpleNamespace(_states={"request": state}), ["request"])
    assert report["referenced_storage_bytes"] == 48 and len(report["storages"]) == 1
    assert report["coverage"] == "vocoder_model_owners_only"
    assert "private-prompt" not in json.dumps(
        report
    ) and "/private/reference.wav" not in json.dumps(report)
    assert not report["checkpoint_supported"] and report["missing_owners"]
