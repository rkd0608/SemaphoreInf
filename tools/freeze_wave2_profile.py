"""Resolve one offline development profile using the pinned upstream YAML helpers.

This verifies inheritance, not native typed configuration, HF defaults or a running engine.
No weights, image, credentials, network or CUDA runtime are used.
"""

import argparse
import ast
import hashlib
import importlib.util
import json
import logging
import subprocess
import tempfile
from pathlib import Path
from typing import Any

from prepare_engine_checkout import prepare

ROOT = Path(__file__).resolve().parents[1]
PROFILE = ROOT / "infra/engine/qualification"
BASE = "vllm_omni/deploy/minicpmo_4_5.yaml"
CONFIG = "vllm_omni/config/stage_config.py"
YAML_UTIL = "vllm_omni/config/yaml_util.py"
HELPERS = {
    "_merge_config_fields",
    "_deep_merge_stage",
    "_get_recursively_merged_dict",
    "_merge_stage_lists",
    "_merge_platforms",
    "_merge_connectors",
    "resolve_deploy_yaml",
}
CONSTANTS = {"_DEEP_MERGE_KEYS", "_DEPLOY_DEEP_MERGE_KEYS"}


def digest(data: bytes) -> str:
    """Fingerprint one input or generated artifact."""
    return hashlib.sha256(data).hexdigest()


def encoded(value: Any) -> bytes:
    """Produce stable, readable JSON bytes."""
    return (json.dumps(value, indent=2, sort_keys=True) + "\n").encode()


def load_resolver(source: Path, commit: str) -> dict:
    """Execute unchanged upstream inheritance code without importing the serving runtime."""
    for name in (BASE, CONFIG, YAML_UTIL):
        original = subprocess.check_output(["git", "-C", str(source), "show", f"{commit}:{name}"])
        if (source / name).is_symlink() or (source / name).read_bytes() != original:
            raise ValueError(f"profile_dependency_changed:{name}")
    spec = importlib.util.spec_from_file_location("profile_yaml_util", source / YAML_UTIL)
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    tree = ast.parse((source / CONFIG).read_text())
    nodes = [
        node
        for node in tree.body
        if (isinstance(node, ast.FunctionDef) and node.name in HELPERS)
        or (
            isinstance(node, ast.Assign)
            and any(isinstance(t, ast.Name) and t.id in CONSTANTS for t in node.targets)
        )
    ]
    names = {node.name for node in nodes if isinstance(node, ast.FunctionDef)}
    if names != HELPERS:
        raise ValueError("profile_merge_helpers_missing")
    scope = {
        "Path": Path,
        "Any": Any,
        "logger": logging.getLogger(__name__),
        "load_yaml_config": module.load_yaml_config,
        "to_dict": module.to_dict,
    }
    exec(compile(ast.Module(body=nodes, type_ignores=[]), CONFIG, "exec"), scope)
    return scope


def check_policy(config: dict, helpers: dict) -> None:
    """Refuse contradictory capacities or graph policies in the selected CUDA dictionary."""
    expected = {
        "pipeline": "minicpmo_4_5",
        "session_mode": "duplex",
        "model_runner": "v1",
        "dtype": "bfloat16",
        "data_parallel_size": 1,
        "pipeline_parallel_size": 1,
        "async_chunk": True,
        "cuda_mps": False,
        "enable_prefix_caching": False,
    }
    if any(type(config.get(k)) is not type(v) or config[k] != v for k, v in expected.items()):
        raise ValueError("unsupported_pipeline_policy")
    if config["duplex_session"]["max_sessions"] != 1 or config["active_stream_window"] != 1:
        raise ValueError("single_session_required")
    stages = config["stages"]
    if len(stages) != 3 or {s["stage_id"] for s in stages} != {0, 1, 2}:
        raise ValueError("exact_three_stages_required")
    stages = helpers["_merge_stage_lists"](stages, config["platforms"]["cuda"].get("stages"))
    for stage in stages:
        expected_stage = {
            "devices": "0",
            "num_replicas": 1,
            "tensor_parallel_size": 1,
            "max_num_seqs": 1,
            "enforce_eager": True,
        }
        if any(
            type(stage.get(k)) is not type(v) or stage[k] != v for k, v in expected_stage.items()
        ):
            raise ValueError("unsupported_stage_policy")
        if stage["stage_id"] < 2 and stage.get("async_scheduling") is not False:
            raise ValueError("synchronous_ar_required")
    extra = config["connectors"]["connector_of_shared_memory"]["extra"]
    disabled = (
        "enable_hift_graph",
        "enable_cfm_graph",
        "enable_code2wav_encoder_graph",
        "cfm_encoder_cuda_graph",
        "cfm_slot_pool",
        "cfm_row_offset_merge",
        "cfm_fused_body",
        "token2wav_float16",
        "token2wav_ref_prefetch",
        "token2wav_ref_prefetch_setup",
    )
    if (
        any(extra.get(key) is not False for key in disabled)
        or extra.get("token2wav_allow_tf32") != "off"
    ):
        raise ValueError("unsupported_codec_policy")
    thinker = next(s for s in stages if s["stage_id"] == 0)
    overrides = thinker["engine_args"]["hf_overrides"]
    if any(
        overrides.get(k) is not False
        for k in (
            "encoder_cuda_graph",
            "vision_cuda_graph",
            "duplex_audio_encoder_cuda_graph",
            "duplex_incremental_fbank",
        )
    ):
        raise ValueError("unsupported_encoder_policy")


def freeze(source: Path, vllm_source: Path, *, write: bool = False) -> None:
    """Verify the sources and compare or regenerate the development profile artifacts."""
    verified = prepare(source, vllm_source=vllm_source)
    helpers = load_resolver(source, verified["base_commit"])
    overlay = (PROFILE / "single-session-v1.overlay.json").read_bytes()
    with tempfile.TemporaryDirectory(prefix="semaphore-profile-") as folder:
        scratch = Path(folder)
        (scratch / "minicpmo_4_5.yaml").write_bytes((source / BASE).read_bytes())
        (scratch / "overlay.json").write_bytes(overlay)
        resolved = helpers["resolve_deploy_yaml"](scratch / "overlay.json")
    # The artifact deliberately includes only the selected platform block.
    resolved["platforms"] = {"cuda": resolved["platforms"]["cuda"]}
    check_policy(resolved, helpers)
    deploy = encoded(resolved)
    pins = json.loads((ROOT / "infra/validation/pins.json").read_text())
    manifest = json.loads((ROOT / "engine/manifest.json").read_text())
    if pins["engine_commit"] != verified["base_commit"]:
        raise ValueError("validation_engine_pin_mismatch")
    lock = {
        "schema_version": 1,
        "profile": "single-session-v1-development",
        "engine_commit": verified["base_commit"],
        "vllm_commit": manifest["reviewed_vllm_dependency"]["commit"],
        "engine_manifest_sha256": digest((ROOT / "engine/manifest.json").read_bytes()),
        "model": pins["model"],
        "model_revision": pins["model_revision"],
        "source_dependencies": {
            name: digest((source / name).read_bytes()) for name in (BASE, CONFIG, YAML_UTIL)
        },
        "overlay_sha256": digest(overlay),
        "resolved_deploy_sha256": digest(deploy),
        "platform": "cuda",
        "target_hardware": "one NVIDIA H100 80GB",
        "validation_scope": "upstream YAML inheritance and selected dictionary policy only",
        "native_typed_config_validated": False,
        "runtime_attested": False,
        "state_roundtrip_implemented": False,
        "gpu_qualified": False,
    }
    for name, content in {
        "single-session-v1.resolved.json": deploy,
        "single-session-v1.lock.json": encoded(lock),
    }.items():
        path = PROFILE / name
        if write:
            path.write_bytes(content)
        elif not path.is_file() or path.read_bytes() != content:
            raise ValueError(f"frozen_profile_drift:{name}")


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--source", type=Path, required=True)
    parser.add_argument("--vllm-source", type=Path, required=True)
    parser.add_argument("--write", action="store_true")
    args = parser.parse_args()
    freeze(args.source, args.vllm_source, write=args.write)
    print(
        "Development profile verified; native runtime, state round trip and GPU remain unqualified."
    )
