"""Real prompt-cache eviction methods, CPU tensors and local files; no model inference."""

import gc
import logging
import os
import stat
import sys
import tempfile
import weakref
from collections import OrderedDict
from hashlib import sha256
from pathlib import Path
from types import MethodType, SimpleNamespace
from unittest.mock import Mock

import pytest
import torch

from infra.engine.tests.test_async_output_ownership import deferred, output_value
from infra.engine.tests.test_quiesce import source_methods
from infra.engine.tests.test_state_inventory import MODEL, ast_module

VOCODER = MODEL + "minicpmo_4_5_code2wav.py"


@pytest.fixture
def model(source, monkeypatch, tmp_path):
    owners = ast_module(
        source,
        VOCODER,
        {"_RuntimePrompt", "_RefPrefetch", "_RequestState"},
        "prompt_retirement_owners",
        monkeypatch,
    )
    backend_owners = ast_module(
        source,
        MODEL + "batched_token2wav.py",
        {"PromptFeatures", "BatchedToken2WavState"},
        "prompt_backend_owners",
        monkeypatch,
    )
    backend_type = source_methods(
        source,
        MODEL + "batched_token2wav.py",
        "BatchedToken2Wav",
        {"evict_prompt", "_setup_cache_key"},
    )
    cls = source_methods(
        source,
        VOCODER,
        "MiniCPMO45Code2Wav",
        {
            "retire_idle_runtime_prompts",
            "on_requests_finished",
            "_release_request_prompt",
            "_drop_prefetch",
            "_trim_runtime_prompts",
            "_evict_runtime_prompt",
            "retire_idle_whole_euler_graphs",
            "retire_idle_auxiliary_graphs",
            "retire_idle_encoder_graphs",
        },
        {
            "OrderedDict": OrderedDict,
            "tempfile": tempfile,
            "stat": stat,
            "os": os,
            "Path": Path,
            "_RuntimePrompt": owners._RuntimePrompt,
            "BatchedToken2Wav": backend_type,
            "_REF_TARGET_SAMPLE_RATE": 24000,
            "logger": logging.getLogger(__name__),
        },
    )
    value = cls()
    value.backend = backend_type()
    value.backend._prompt_features = {}
    value.backend._setup_cache = OrderedDict()
    value.backend._cfm_graph_wrapper = None
    value.backend._cfm_graph_bucket_frames = 0
    value._runtime_prompts = OrderedDict()
    value._states = {}
    value._request_prompt_keys = {}
    value._prefetch_queue = OrderedDict()
    value._prefetch_pins = {}
    value._prefetch_setup_holder = value._prefetch_setup_features = None
    value._runtime_prompt_cache_size = 4
    # Keep the actual owner, not merely its path; the control checks lifetime.
    value._runtime_prompt_dir = tempfile.TemporaryDirectory(dir=tmp_path)
    value.test_owners = owners
    value.test_backend_owners = backend_owners
    monkeypatch.setitem(
        sys.modules,
        "vllm_omni.model_executor.models.minicpmo_4_5.minicpmo_4_5_code2wav",
        SimpleNamespace(MiniCPMO45Code2Wav=cls),
    )
    try:
        yield value
    finally:
        value._runtime_prompt_dir.cleanup()


def seed(model, *, identity="r", content=b"reference-audio", owned=False):
    digest = sha256(content).hexdigest()
    path = Path(model._runtime_prompt_dir.name) / f"minicpmo45_ref_{digest[:24]}_24000.wav"
    path.write_bytes(content)  # Byte sentinel; no WAV decode/voice synthesis is needed.
    entry = model.test_owners._RuntimePrompt(
        cache_id=f"runtime-ref-{digest[:24]}-24000",
        path=str(path),
        owners={identity} if owned else set(),
    )
    model._runtime_prompts[digest] = entry
    tensor = torch.ones(16)
    reference = weakref.ref(tensor)
    cache_key = (entry.cache_id, entry.path)
    features = model.test_backend_owners.PromptFeatures(cache_key, tensor, tensor, tensor)
    state = model.test_backend_owners.BatchedToken2WavState({"prompt": tensor}, {"prompt": tensor})
    model.backend._prompt_features[cache_key] = features
    model.backend._setup_cache[model.backend._setup_cache_key(features)] = state
    if owned:
        model._request_prompt_keys[identity] = digest
        model._states[identity] = state
        model._prefetch_pins[identity] = digest
        entry.pins.add(identity)
        model._prefetch_queue[identity] = model.test_owners._RefPrefetch(tensor, 24000, entry)
        model._prefetch_setup_holder = identity
        model._prefetch_setup_features = features
    return digest, entry, path, reference


def assert_scoped(report):
    assert report["scope"] == "idle_vocoder_runtime_reference_files_and_declared_caches_only"
    assert report["runtime_reference_registry_empty"] is True
    assert report["tracked_runtime_reference_files_and_cache_entries_absent"] is True
    for flag in (
        "shared_codec_aliases_verified",
        "model_session_state_released",
        "worker_transfer_absence_verified",
        "admission_eligible",
    ):
        assert report[flag] is False


def test_normal_finish_retains_runtime_reference_then_explicit_control_retires_it(model):
    digest, entry, path, reference = seed(model, owned=True)
    model.on_requests_finished(["r"])
    gc.collect()
    assert not model._states and not model._request_prompt_keys and not model._prefetch_queue
    assert not entry.owners and not entry.pins
    assert path.is_file() and digest in model._runtime_prompts and reference() is not None
    report = model.retire_idle_runtime_prompts()
    gc.collect()
    assert_scoped(report)
    assert report["retired_runtime_prompts"] == 1 and reference() is None
    assert not path.exists() and not model._runtime_prompts
    assert not model.backend._prompt_features and not model.backend._setup_cache
    assert model.retire_idle_runtime_prompts()["retired_runtime_prompts"] == 0


def test_shared_default_cache_and_external_alias_survive_without_global_absence_claim(model):
    _, _, path, reference = seed(model)
    held = reference()
    default_key = ("default", "/model/default.wav")
    model.backend._prompt_features[default_key] = model.backend._prompt_features[
        next(iter(model.backend._prompt_features))
    ]
    report = model.retire_idle_runtime_prompts()
    assert_scoped(report)
    assert not path.exists() and reference() is held
    assert set(model.backend._prompt_features) == {default_key}


@pytest.mark.parametrize(
    "owner",
    [
        "_states",
        "_request_prompt_keys",
        "_prefetch_queue",
        "_prefetch_pins",
        "_prefetch_setup_holder",
        "_prefetch_setup_features",
    ],
)
def test_active_or_unknown_model_owners_refuse_before_eviction(model, owner):
    digest, _, path, _ = seed(model)
    setattr(
        model,
        owner,
        {"live": object()} if owner.startswith("_prefetch_setup") is False else object(),
    )
    with pytest.raises(RuntimeError):
        model.retire_idle_runtime_prompts()
    assert path.exists() and digest in model._runtime_prompts and model.backend._prompt_features


@pytest.mark.parametrize(
    "fault",
    [
        "owners",
        "pins",
        "unknown_field",
        "path",
        "cache_id",
        "bad_key",
        "symlink",
        "directory",
        "orphan_feature",
        "orphan_setup",
        "unknown_backend",
        "wrong_features",
        "wrong_setups",
    ],
)
def test_preflight_refuses_unknown_identity_schema_and_orphans(model, tmp_path, fault):
    digest, entry, path, _ = seed(model)
    external = tmp_path / "keep.wav"
    external.write_bytes(b"outside")
    if fault == "owners":
        entry.owners.add("other")
    elif fault == "pins":
        entry.pins.add("other")
    elif fault == "unknown_field":
        entry.future = object()
    elif fault == "path":
        entry.path = str(external)
    elif fault == "cache_id":
        entry.cache_id = "default"
    elif fault == "bad_key":
        model._runtime_prompts["bad"] = model._runtime_prompts.pop(digest)
    elif fault == "symlink":
        path.unlink()
        path.symlink_to(external)
    elif fault == "directory":
        path.unlink()
        path.mkdir()
    elif fault == "orphan_feature":
        model.backend._prompt_features[("runtime-ref-orphan", "/other")] = object()
    elif fault == "orphan_setup":
        model.backend._setup_cache[(("runtime-ref-orphan", "/other"), 1)] = object()
    elif fault == "unknown_backend":
        model.backend = object()
    elif fault == "wrong_features":
        model.backend._prompt_features = OrderedDict()
    else:
        model.backend._setup_cache = {}
    with pytest.raises((RuntimeError, NotImplementedError)):
        model.retire_idle_runtime_prompts()
    assert model._runtime_prompts and path.exists() and external.read_bytes() == b"outside"


def test_all_entries_validated_before_any_eviction(model):
    _, _, first, _ = seed(model, content=b"first")
    _, entry, second, _ = seed(model, content=b"second")
    entry.pins.add("active")
    with pytest.raises(RuntimeError):
        model.retire_idle_runtime_prompts()
    assert first.exists() and second.exists() and len(model.backend._prompt_features) == 2


def test_unlink_failure_retains_ledger_and_retry_can_finish(model, monkeypatch):
    digest, entry, path, _ = seed(model)
    original = Path.unlink

    def refused(self, **kwargs):
        if self == path:
            raise PermissionError("injected unlink failure")
        return original(self, **kwargs)

    with monkeypatch.context() as context:
        context.setattr(Path, "unlink", refused)
        with pytest.raises(PermissionError):
            model.retire_idle_runtime_prompts()
    assert model._runtime_prompts[digest] is entry and path.exists()
    assert not model.backend._prompt_features and not model.backend._setup_cache
    assert_scoped(model.retire_idle_runtime_prompts())


def test_noop_backend_or_unlink_cannot_produce_confirmation(model, monkeypatch):
    digest, entry, path, _ = seed(model)
    original = model.backend.evict_prompt
    model.backend.evict_prompt = lambda *args: None
    with pytest.raises(RuntimeError, match="unconfirmed"):
        model.retire_idle_runtime_prompts()
    assert not path.exists() and model._runtime_prompts[digest] is entry
    model.backend.evict_prompt = original
    assert_scoped(model.retire_idle_runtime_prompts())
    digest, entry, path, _ = seed(model)
    with monkeypatch.context() as context:
        context.setattr(Path, "unlink", lambda *args, **kwargs: None)
        with pytest.raises(RuntimeError, match="unconfirmed"):
            model.retire_idle_runtime_prompts()
    assert path.exists() and model._runtime_prompts[digest] is entry
    assert_scoped(model.retire_idle_runtime_prompts())


@pytest.fixture
def worker(source, model):
    cls = source_methods(
        source, "vllm_omni/worker/base.py", "OmniGPUWorkerBase", {"retire_idle_vocoder_prompts"}
    )
    value = cls()
    value.model_runner = SimpleNamespace(model=model)
    value.vllm_config = SimpleNamespace(
        model_config=SimpleNamespace(model_stage="code2wav", worker_type="generation", stage_id=2)
    )
    value._async_output_registry = object()
    value.rank = 0
    value.inspect_payload_transport_idle = Mock()
    value.synchronize_device = Mock()
    return value


def test_worker_device_fence_reaches_actual_model_retirement(worker, model):
    _, _, path, _ = seed(model)
    report = worker.retire_idle_vocoder_prompts()
    assert_scoped(report)
    assert not path.exists() and report["stage_id"] == 2 and report["worker_rank"] == 0
    worker.synchronize_device.assert_called_once()
    assert worker.inspect_payload_transport_idle.call_count == 3


@pytest.mark.parametrize(
    "fault", ["busy", "device_failure", "model_change", "registry_change", "role", "type"]
)
def test_worker_failure_or_replacement_does_not_retire_prompts(worker, model, fault):
    _, _, path, _ = seed(model)
    if fault == "busy":
        worker.inspect_payload_transport_idle.side_effect = RuntimeError("busy")
    elif fault == "device_failure":
        worker.synchronize_device.side_effect = RuntimeError("device")
    elif fault == "model_change":
        worker.synchronize_device.side_effect = lambda: setattr(
            worker.model_runner, "model", object()
        )
    elif fault == "registry_change":
        worker.synchronize_device.side_effect = lambda: setattr(
            worker, "_async_output_registry", object()
        )
    elif fault == "role":
        worker.vllm_config.model_config.model_stage = "tts"
    else:
        worker.model_runner.model = object()
    with pytest.raises((RuntimeError, NotImplementedError)):
        worker.retire_idle_vocoder_prompts()
    assert path.exists()


@pytest.fixture
def native(source, worker, monkeypatch):
    def require_empty(report):
        if report != "empty":
            raise RuntimeError("pages remain")

    monkeypatch.setitem(
        sys.modules,
        "vllm_omni.core.sched.session_inventory",
        SimpleNamespace(require_no_selected_scheduler_ownership=require_empty),
    )
    cls = source_methods(
        source,
        "vllm_omni/engine/stage_engine_core_proc.py",
        "StageEngineCoreProc",
        {"omni_retire_idle_vocoder_prompts"},
    )
    value = cls()
    value.scheduler = SimpleNamespace(requests={})
    value.vllm_config = worker.vllm_config
    value.omni_inspect_scheduler_ownership = Mock(return_value="empty")
    value.model_executor = SimpleNamespace(
        collective_rpc=Mock(side_effect=lambda *a, **kw: [worker.retire_idle_vocoder_prompts()])
    )
    return value


def test_native_control_reaches_worker_and_model_with_scoped_ack(native, model):
    _, _, path, _ = seed(model)
    report = native.omni_retire_idle_vocoder_prompts(["retired"])
    assert_scoped(report)
    assert not path.exists() and native.omni_inspect_scheduler_ownership.call_count == 2
    native.model_executor.collective_rpc.assert_called_once_with(
        "retire_idle_vocoder_prompts", timeout=4
    )


@pytest.mark.parametrize(
    "fault",
    [
        "live",
        "role",
        "late_pages",
        "late_requests",
        "replace_scheduler",
        "scope",
        "schema",
        "count",
        "stage",
        "rank",
        "overclaim",
        "missing",
        "extra",
    ],
)
def test_native_rejects_changed_ownership_and_overclaiming_ack(native, worker, fault):
    def result(*args, **kwargs):
        report = worker.retire_idle_vocoder_prompts()
        if fault == "late_pages":
            native.omni_inspect_scheduler_ownership.return_value = "busy"
        elif fault == "late_requests":
            native.scheduler.requests["late"] = object()
        elif fault == "replace_scheduler":
            native.scheduler = SimpleNamespace(requests={})
        elif fault == "scope":
            report["scope"] = "full_session"
        elif fault == "schema":
            report["schema_version"] = True
        elif fault == "count":
            report["retired_runtime_prompts"] = True
        elif fault == "stage":
            report["stage_id"] = 1
        elif fault == "rank":
            report["worker_rank"] = False
        elif fault == "overclaim":
            report["shared_codec_aliases_verified"] = True
        elif fault == "missing":
            del report["runtime_reference_registry_empty"]
        elif fault == "extra":
            report["extra"] = True
        return [report]

    native.model_executor.collective_rpc.side_effect = result
    if fault == "live":
        native.scheduler.requests["live"] = object()
    elif fault == "role":
        native.vllm_config.model_config.model_stage = "tts"
    with pytest.raises((RuntimeError, NotImplementedError)):
        native.omni_retire_idle_vocoder_prompts(["retired"])


@pytest.mark.parametrize("bucket", [0, 64])
def test_actual_setup_key_supports_disabled_and_enabled_bucket_modes(model, bucket):
    model.backend._cfm_graph_bucket_frames = bucket
    model.backend._cfm_graph_wrapper = SimpleNamespace(enabled=True) if bucket else None
    seed(model)
    assert next(iter(model.backend._setup_cache))[1] == bucket
    assert_scoped(model.retire_idle_runtime_prompts())


@pytest.mark.parametrize("owner", ["prompts", "features", "setups"])
def test_bounded_cleanup_refuses_large_owners_without_partial_mutation(model, owner):
    digest, entry, path, _ = seed(model)
    if owner == "prompts":
        model._runtime_prompts.update({str(i): entry for i in range(257)})
    elif owner == "features":
        model.backend._prompt_features.update({str(i): object() for i in range(257)})
    else:
        model.backend._setup_cache.update({str(i): object() for i in range(257)})
    with pytest.raises(NotImplementedError):
        model.retire_idle_runtime_prompts()
    assert path.exists() and model._runtime_prompts[digest] is entry


def test_final_ownership_change_refuses_ack(model):
    seed(model)
    original = model.backend.evict_prompt

    def changed(*args):
        original(*args)
        model._states["new"] = object()

    model.backend.evict_prompt = changed
    with pytest.raises(RuntimeError, match="changed_at_fence"):
        model.retire_idle_runtime_prompts()
    assert "new" in model._states


def test_actual_output_registry_blocks_retirement_until_async_consumption(
    source, worker, model, output_ownership
):
    cls = source_methods(
        source,
        "vllm_omni/worker/base.py",
        "OmniGPUWorkerBase",
        {"inspect_payload_transport_idle"},
        {"OutputWorkRegistry": output_ownership.OutputWorkRegistry},
    )
    runner = worker.model_runner
    runner.requests = {}
    runner.input_batch = SimpleNamespace(req_id_to_index={})
    runner.model_intermediate_buffer = {}
    runner.execute_model_state = None
    runner._omni_connector_initialized = True
    runner.inspect_payload_transport_idle = Mock(return_value={})
    worker.inspect_payload_transport_idle = MethodType(cls.inspect_payload_transport_idle, worker)
    registry = worker._async_output_registry = output_ownership.OutputWorkRegistry()
    output = deferred(output_ownership, output_value(output_ownership))
    tracked = registry.track_call(lambda: output)
    _, _, path, _ = seed(model)
    with pytest.raises(RuntimeError, match="not_settled"):
        worker.retire_idle_vocoder_prompts()
    assert path.exists()
    worker.synchronize_device.assert_not_called()
    tracked.get_output()
    assert_scoped(worker.retire_idle_vocoder_prompts())
    assert not path.exists()


@pytest.mark.parametrize("name", ["minicpmo45_ref_orphan.wav", ".minicpmo45_ref_failed-temp.wav"])
def test_untracked_reference_files_refuse_without_glob_deletion(model, name):
    _, _, path, _ = seed(model)
    orphan = Path(model._runtime_prompt_dir.name) / name
    orphan.write_bytes(b"unknown")
    with pytest.raises(RuntimeError, match="untracked_reference_file"):
        model.retire_idle_runtime_prompts()
    assert orphan.read_bytes() == b"unknown" and path.exists()


def test_unobservable_file_removal_retains_ledger(model, monkeypatch):
    digest, entry, path, _ = seed(model)
    original = Path.lstat
    calls = 0

    def unavailable(self):
        nonlocal calls
        if self == path:
            calls += 1
            if calls == 2:
                raise PermissionError("injected post-unlink observation failure")
        return original(self)

    with monkeypatch.context() as context:
        context.setattr(Path, "lstat", unavailable)
        with pytest.raises(PermissionError):
            model.retire_idle_runtime_prompts()
    assert model._runtime_prompts[digest] is entry
    assert_scoped(model.retire_idle_runtime_prompts())
