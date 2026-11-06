"""Verify the real inheritance result and refuse selected-profile drift, offline."""

import copy
import importlib
import json
from pathlib import Path

import pytest


@pytest.fixture
def profile(monkeypatch):
    monkeypatch.syspath_prepend(str(Path(__file__).resolve().parents[3] / "tools"))
    return importlib.import_module("freeze_wave2_profile")


@pytest.fixture
def resolved(profile, source):
    helpers = profile.load_resolver(source, "5917730a4b02aedb44d374173cdc1b10484ccd52")
    config = json.loads((profile.PROFILE / "single-session-v1.resolved.json").read_text())
    return config, helpers


def test_frozen_artifacts_and_sampling_provenance(profile, source, vllm_source, resolved):
    profile.freeze(source, vllm_source)
    config, helpers = resolved
    upstream = helpers["resolve_deploy_yaml"](source / profile.BASE)
    assert [s["default_sampling_params"] for s in config["stages"]] == [
        s["default_sampling_params"] for s in upstream["stages"]
    ]
    assert config["connectors"]["connector_of_shared_memory"]["extra"]["codec_chunk_frames"] == 25
    assert set(config["platforms"]) == {"cuda"}


def test_cuda_override_cannot_reenable_graph_or_capacity(profile, resolved):
    config, helpers = resolved
    for override in ({"enforce_eager": False}, {"max_num_seqs": 16}):
        candidate = copy.deepcopy(config)
        candidate["platforms"]["cuda"]["stages"].append({"stage_id": 2, **override})
        with pytest.raises(ValueError, match="unsupported_stage_policy"):
            profile.check_policy(candidate, helpers)


def test_optional_paths_and_duplicate_stage_refuse(profile, resolved):
    config, helpers = resolved
    candidate = copy.deepcopy(config)
    candidate["connectors"]["connector_of_shared_memory"]["extra"]["enable_cfm_graph"] = True
    with pytest.raises(ValueError, match="unsupported_codec_policy"):
        profile.check_policy(candidate, helpers)
    candidate = copy.deepcopy(config)
    candidate["stages"].append(candidate["stages"][0])
    with pytest.raises(ValueError, match="exact_three_stages_required"):
        profile.check_policy(candidate, helpers)


def test_missing_encoder_policy_refuses(profile, resolved):
    config, helpers = resolved
    del config["stages"][0]["engine_args"]["hf_overrides"]["duplex_audio_encoder_cuda_graph"]
    with pytest.raises(ValueError, match="unsupported_encoder_policy"):
        profile.check_policy(config, helpers)


def test_generated_capability_promotion_is_drift(
    profile, source, vllm_source, monkeypatch, tmp_path
):
    (tmp_path / "single-session-v1.overlay.json").write_bytes(
        (profile.PROFILE / "single-session-v1.overlay.json").read_bytes()
    )
    monkeypatch.setattr(profile, "PROFILE", tmp_path)
    profile.freeze(source, vllm_source, write=True)
    lock_path = tmp_path / "single-session-v1.lock.json"
    lock = json.loads(lock_path.read_text())
    lock["state_roundtrip_implemented"] = True
    lock_path.write_bytes(profile.encoded(lock))
    with pytest.raises(ValueError, match=r"frozen_profile_drift:single-session-v1\.lock\.json"):
        profile.freeze(source, vllm_source)
