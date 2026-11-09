"""A customer model is described to the platform by one declared, validated package."""

import copy
import json
from pathlib import Path

import pytest
from semaphore_adapters.model_package import (
    LAUNCH_PLAN_FIELDS,
    PackageError,
    ReleaseMode,
    engine_config,
    launch_plan,
    load_package,
    load_package_text,
    main,
    serve_command,
)
from semaphore_adapters.state_tiers import ContinuityTier
from semaphore_runner.process import load_config

PACKAGES = Path(__file__).resolve().parents[1] / "packages"


def _qwen() -> dict:
    return json.loads((PACKAGES / "qwen3_omni.json").read_text())


def _text(data: dict) -> str:
    return json.dumps(data)


def test_shipped_packages_validate():
    names = sorted(path.name for path in PACKAGES.glob("*.json"))
    assert names == ["minicpmo_4_5.json", "qwen3_omni.json"]
    qwen = load_package(PACKAGES / "qwen3_omni.json")
    assert qwen.model.id == "Qwen/Qwen3-Omni-30B-A3B-Instruct"
    assert qwen.engine.gpus == 2 and qwen.release.mode is ReleaseMode.PROCESS_RESTART
    assert qwen.continuity is ContinuityTier.RESIDENT_ONLY
    minicpm = load_package(PACKAGES / "minicpmo_4_5.json")
    assert minicpm.engine.gpus == 1 and minicpm.release.mode is ReleaseMode.NATIVE_VERIFIED


@pytest.mark.parametrize("name", ["qwen3_omni.json", "minicpmo_4_5.json"])
def test_engine_config_is_exactly_what_the_runner_accepts(tmp_path, name):
    package = load_package(PACKAGES / name)
    path = tmp_path / "engine.json"
    path.write_text(json.dumps(engine_config(package, "ws://127.0.0.1:8099/v1/realtime")))
    config = load_config(path)
    assert config["engine_revision"] == package.engine.commit
    assert config["model_revision"] == package.model.revision
    assert config["session"]["model"] == package.model.id


def test_serve_command_comes_from_the_package_only():
    package = load_package(PACKAGES / "qwen3_omni.json")
    command = serve_command(package, model_path="/m", port=8099, deploy_config_path="/d.yaml")
    assert command[:4] == ["vllm", "serve", "/m", "--omni"]
    assert command[command.index("--revision") + 1] == package.model.revision
    assert command[command.index("--served-model-name") + 1] == package.model.id
    assert command[command.index("--deploy-config") + 1] == "/d.yaml"
    assert command[command.index("--host") + 1] == "127.0.0.1"


def _refused(data: dict, reason: str) -> None:
    with pytest.raises(PackageError, match=reason):
        load_package_text(_text(data))


@pytest.mark.parametrize(
    "path,value,reason",
    [
        (("model", "revision"), "main", "revision"),
        (("engine", "image"), "vllm/vllm-omni:latest", "image"),
        (("engine", "commit"), "5917730", "commit"),
        (("engine", "gpus"), 0, "gpus"),
        (("name",), "Qwen Omni!", "name"),
        (("session", "template", "playback_commit_policy"), "auto", "ack_only"),
        (("session", "template", "model"), "other/model", "template_model"),
    ],
)
def test_unpinned_or_inconsistent_fields_refuse(path, value, reason):
    data = _qwen()
    target = data
    for key in path[:-1]:
        target = target[key]
    target[path[-1]] = value
    _refused(data, reason)


def test_declared_capabilities_must_match_the_session_template():
    data = _qwen()
    data["session"]["template"]["ref_audio"] = "data:audio/wav;base64,AAAA"
    _refused(data, "reference_voice")
    data = _qwen()
    data["session"]["template"]["extra_body"] = {"auto_response": True}
    _refused(data, "turn_policy")
    data = _qwen()
    data["session"]["turn_policy"] = "model_native"
    _refused(data, "turn_policy")


def test_release_mode_is_explicit_and_honest():
    data = _qwen()
    data["release"] = {"mode": "native_verified"}
    _refused(data, "verifier")
    data = _qwen()
    data["release"] = {"mode": "process_restart", "verifier": "x.y"}
    _refused(data, "verifier")


def test_deploy_config_is_either_bundled_or_a_pinned_file():
    data = _qwen()
    data["engine"]["deploy_config"] = {"bundled": "../escape.yaml"}
    _refused(data, "deploy_config")
    data = _qwen()
    data["engine"]["deploy_config"] = {"path": "infra/x.json"}
    _refused(data, "deploy_config")
    data = _qwen()
    data["engine"]["deploy_config"] = {"bundled": "a.yaml", "path": "b.json", "sha256": "0" * 64}
    _refused(data, "deploy_config")


def test_unknown_fields_and_oversized_packages_refuse():
    data = _qwen()
    data["surprise"] = True
    _refused(data, "invalid_package")
    data = _qwen()
    data["session"]["template"]["instructions"] = "x" * (64 * 1024)
    _refused(data, "too_large")


def test_packages_never_carry_credentials():
    for path in PACKAGES.glob("*.json"):
        text = path.read_text().lower()
        assert not any(word in text for word in ("token", "secret", "password", "api_key"))


def test_validation_does_not_mutate_the_input():
    data = _qwen()
    before = copy.deepcopy(data)
    load_package_text(_text(data))
    assert data == before


def test_platform_code_on_the_serving_path_names_no_model():
    """Model facts live in packages; the runner and the package loader stay model-neutral."""
    from semaphore_adapters import name_branching_guard

    root = Path(__file__).resolve().parents[2]
    modules = [
        root / "adapters/src/semaphore_adapters/model_package.py",
        root / "adapters/src/semaphore_adapters/negotiation.py",
        *sorted((root / "runner/src/semaphore_runner").glob("*.py")),
    ]
    names = name_branching_guard._FORBIDDEN_NAME_LITERALS
    hits = [
        (module.name, name)
        for module in modules
        for name in names
        if name in module.read_text().lower()
    ]
    assert hits == []


def test_launch_plan_matches_the_go_agent_fields_exactly():
    go = (Path(__file__).resolve().parents[2] / "pkg/agent/engine_restart.go").read_text()
    import re

    tags = tuple(
        re.findall(r'json:"([a-z_]+)"', go.split("type EngineLaunch struct")[1].split("}")[0])
    )
    assert tags == LAUNCH_PLAN_FIELDS


def test_launch_plan_for_qwen_is_restart_released_on_its_own_gpus(tmp_path):
    package = load_package(PACKAGES / "qwen3_omni.json")
    config = tmp_path / "qwen3_omni_duplex.yaml"
    config.write_text("base_config: qwen3_omni_moe.yaml\n")
    plan = launch_plan(
        package, model_path="/m", port=8099, deploy_config_path=str(config), gpus=["0", "1"]
    )
    assert plan["release_mode"] == "process_restart" and plan["gpus"] == ["0", "1"]
    assert plan["env"] == ["CUDA_VISIBLE_DEVICES=0,1"]
    assert plan["health_url"] == "http://127.0.0.1:8099/health"
    with pytest.raises(PackageError, match="gpu_count"):
        launch_plan(package, model_path="/m", port=8099, deploy_config_path=str(config), gpus=["0"])
    other = tmp_path / "other.yaml"
    other.write_text("x")
    with pytest.raises(PackageError, match="bundled_name"):
        launch_plan(
            package, model_path="/m", port=8099, deploy_config_path=str(other), gpus=["0", "1"]
        )


def test_native_verified_packages_are_not_restart_supervised(tmp_path):
    package = load_package(PACKAGES / "minicpmo_4_5.json")
    with pytest.raises(PackageError, match="process_restart"):
        launch_plan(package, model_path="/m", port=8099, deploy_config_path="x.json", gpus=["0"])


def test_pinned_deploy_config_digest_is_checked(tmp_path):
    data = json.loads((PACKAGES / "minicpmo_4_5.json").read_text())
    data["release"] = {"mode": "process_restart"}
    package = load_package_text(json.dumps(data))
    wrong = tmp_path / "single-session-v1.resolved.json"
    wrong.write_text("{}")
    with pytest.raises(PackageError, match="digest"):
        launch_plan(package, model_path="/m", port=8099, deploy_config_path=str(wrong), gpus=["0"])


def test_launch_plan_cli_writes_both_agent_inputs(tmp_path):
    config = tmp_path / "qwen3_omni_duplex.yaml"
    config.write_text("x")
    launch, engine = tmp_path / "launch.json", tmp_path / "engine.json"
    code = main(
        [
            "launch-plan",
            "--package",
            str(PACKAGES / "qwen3_omni.json"),
            "--model-path",
            "/models/qwen",
            "--deploy-config",
            str(config),
            "--gpus",
            "0,1",
            "--out-launch",
            str(launch),
            "--out-engine",
            str(engine),
        ]
    )
    assert code == 0
    assert tuple(json.loads(launch.read_text())) == LAUNCH_PLAN_FIELDS
    assert load_config(engine)["session"]["model"] == "Qwen/Qwen3-Omni-30B-A3B-Instruct"
