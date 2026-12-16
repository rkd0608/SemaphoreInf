"""Plan-23 Phase 2 raw baseline: the same vLLM image, command and weights as the platform arm."""

import shlex
import sys
from pathlib import Path

import pytest

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
import llm_fixture
import raw_vllm

IMAGE = "docker.io/vllm/vllm-openai@sha256:" + "d" * 64
FILES = [
    {"path": "config.json", "size": 659, "sha256": "1" * 64},
    {"path": "model.safetensors", "size": 988097824, "sha256": "2" * 64},
]


def test_model_files_accepts_the_pinned_manifest_shape():
    assert raw_vllm.model_files({"files": {"http_llm": FILES}}) == FILES


@pytest.mark.parametrize(
    "bad",
    [
        {"path": "../etc/passwd", "size": 1, "sha256": "1" * 64},
        {"path": "/abs", "size": 1, "sha256": "1" * 64},
        {"path": "a b", "size": 1, "sha256": "1" * 64},
        {"path": "x", "size": 0, "sha256": "1" * 64},
        {"path": "x", "size": 1, "sha256": "sha256:" + "1" * 64},
    ],
)
def test_model_files_refuses_traversal_empty_or_unpinned_entries(bad):
    with pytest.raises(ValueError, match="model file"):
        raw_vllm.model_files({"files": {"http_llm": [bad]}})


def test_fetch_command_pins_repo_and_revision_and_verifies_every_file():
    command = raw_vllm.fetch_weights_command("Qwen/Qwen2.5-0.5B-Instruct", "a" * 40)
    assert "https://huggingface.co/Qwen/Qwen2.5-0.5B-Instruct/resolve/" + "a" * 40 in command
    assert "sha256" in command and raw_vllm.MODEL_FILES in command
    assert raw_vllm.HOST_ROOT + "/artifacts/model" in command
    for repo, revision in (("Qwen/../x", "a" * 40), ("Qwen/Qwen", "main"), ("x;y/z", "a" * 40)):
        with pytest.raises(ValueError, match="pinned"):
            raw_vllm.fetch_weights_command(repo, revision)


def test_start_command_runs_the_platform_command_with_tls_on_the_raw_port():
    command = raw_vllm.start_command("89.169.1.2", IMAGE)
    run = shlex.join(
        [
            "--entrypoint",
            llm_fixture.COMMAND[0],
            IMAGE,
            *llm_fixture.COMMAND[1:],
            "--ssl-keyfile",
            "/tls/key.pem",
            "--ssl-certfile",
            "/tls/cert.pem",
        ]
    )
    assert run in command
    assert f"--publish {raw_vllm.RAW_PORT}:{llm_fixture.SERVE_PORT}" in command
    assert (
        f"type=bind,source={raw_vllm.HOST_ROOT}/artifacts,target={llm_fixture.MODEL_MOUNT},readonly"
        in command
    )
    for env in llm_fixture.ENV:
        assert f"--env {env}" in command
    assert "subjectAltName=IP:89.169.1.2" in command
    assert f"https://127.0.0.1:{raw_vllm.RAW_PORT}/health" in command
    # Fail fast when the container dies, and bound each probe.
    assert "{{.State.Running}}" in command and "curl -fsk -m 5" in command
    # Same profile as the platform's app container (pkg/agent/container_profile.go).
    for flag in ("--init", "no-new-privileges=true", "--cap-drop NET_RAW", "--cap-drop SYS_CHROOT"):
        assert flag in command
    assert "$LIMITS" in command
    # The smoke check proves the token-count assumption before any lane spends on it.
    assert f"-eq {llm_fixture.BENCH_MAX_TOKENS + 1}" in command
    with pytest.raises(ValueError):
        raw_vllm.start_command("not-an-ip", IMAGE)
    with pytest.raises(ValueError, match="pinned"):
        raw_vllm.start_command("89.169.1.2", "vllm/vllm-openai:latest")


def test_endpoint_is_the_completions_path_over_https():
    assert raw_vllm.endpoint("89.169.1.2") == "https://89.169.1.2:8765/v1/completions"


def _plan(**over):
    models = {"http_llm": {"image": IMAGE, "model": "Qwen/Q", "revision": "a" * 40}}
    receipt = {
        "status": "pass",
        "preflight": {"image_id": "computeimage-x"},
        "prepulled_images": {IMAGE: {"id": "sha256:" + "e" * 64, "repo_digest": "r@x"}},
    }
    plan = {
        "mode": "vllm",
        "source_image": "computeimage-x",
        "disk_gib": raw_vllm.DISK_GIB,
        "vllm_image": IMAGE,
        "model": "Qwen/Q",
        "revision": "a" * 40,
    }
    plan.update(over)
    return plan, models, receipt


def test_vllm_plan_binds_the_baked_image_and_the_fixture_pins():
    raw_vllm.validate_plan(*_plan())


@pytest.mark.parametrize(
    "over",
    [
        {"source_image": "computeimage-other"},
        {"disk_gib": 60},
        {"vllm_image": IMAGE.replace("d", "f")},
        {"revision": "b" * 40},
        {"model": "Qwen/Other"},
    ],
)
def test_vllm_plan_refuses_drift_from_the_bake_or_fixture(over):
    with pytest.raises(ValueError, match="raw vLLM"):
        raw_vllm.validate_plan(*_plan(**over))


def test_vllm_plan_refuses_a_bake_without_the_prepulled_runtime():
    plan, models, receipt = _plan()
    receipt["prepulled_images"] = {}
    with pytest.raises(ValueError, match="raw vLLM"):
        raw_vllm.validate_plan(plan, models, receipt)


def test_raw_container_validates_a_vllm_plan_bound_to_a_pinned_bake():
    """The real validate path: pinned inputs, the bake receipt, and the fixture pins."""
    import json

    import raw_container as rc
    from ec2_run import plan_digest

    llm = json.loads(rc.MODELS_PATH.read_text())["http_llm"]
    bake = rc.REPO_ROOT / "dist" / "test-raw-vllm-bake"
    bake.mkdir(exist_ok=True)
    receipt = bake / "result.json"
    try:
        receipt.write_text(
            json.dumps(
                {
                    "status": "pass",
                    "preflight": {"image_id": "computeimage-baked"},
                    "prepulled_images": {llm["image"]: {"id": "sha256:" + "e" * 64}},
                }
            )
        )
        runner = Path(rc.__file__).resolve()
        files = {
            str(src.relative_to(rc.REPO_ROOT)): rc.digest(src)
            for src in (*rc.VLLM_SOURCES, receipt, runner)
        }
        plan = {
            "kind": "bench-raw-container",
            "run_id": "benchraw-20261127-vllm",
            "project": rc.GPU_PROJECT,
            "region": "eu-north1",
            "network": rc.GPU_NETWORK,
            "subnet": rc.GPU_SUBNET,
            "platform": rc.PRESET[0],
            "preset": rc.PRESET[1],
            "gpu_count": 1,
            "echo_port": rc.ECHO_PORT,
            "max_instances": 1,
            "max_wall_clock_s": 3600,
            "maximum_attempts": 1,
            "no_retries": True,
            "runner": str(runner.relative_to(rc.REPO_ROOT)),
            "operator_cidr": "203.0.113.7/32",
            "files": files,
            "mode": "vllm",
            "source_image": "computeimage-baked",
            "disk_gib": raw_vllm.DISK_GIB,
            "vllm_image": llm["image"],
            "model": llm["model"],
            "revision": llm["revision"],
            "bake_result": str(receipt.relative_to(rc.REPO_ROOT)),
        }
        plan["plan_sha256"] = plan_digest(plan)
        rc.validate(plan)
        h100_platform, h100_preset = rc.RAW_GPU_PRESETS["H100"]
        h100 = {**plan, "platform": h100_platform, "preset": h100_preset}
        h100["plan_sha256"] = plan_digest(h100)
        with pytest.raises(ValueError, match="bake GPU"):
            rc.validate(h100)
        h100_receipt = json.loads(receipt.read_text())
        h100_receipt["preflight"]["gpu_type"] = "H100"
        receipt.write_text(json.dumps(h100_receipt))
        h100["files"] = {**files, str(receipt.relative_to(rc.REPO_ROOT)): rc.digest(receipt)}
        h100["plan_sha256"] = plan_digest(h100)
        rc.validate(h100)
        receipt_before = {**h100_receipt, "preflight": {"image_id": "computeimage-baked"}}
        # The drift assertion below exercises the vLLM image binding before pin drift.
        receipt.write_text(json.dumps(receipt_before))
        plan["files"][str(receipt.relative_to(rc.REPO_ROOT))] = rc.digest(receipt)
        drifted = {**plan, "source_image": "computeimage-other"}
        drifted["plan_sha256"] = plan_digest(drifted)
        with pytest.raises(ValueError, match="raw vLLM"):
            rc.validate(drifted)
        # Teardown never runs the image, so a moved pin must not strand a live container.
        rc.validate(drifted, teardown_only=True)
    finally:
        receipt.unlink(missing_ok=True)
        bake.rmdir()


@pytest.mark.parametrize(
    "ncpu, mem_gib, expected",
    [
        # pkg/agent container defaults for one slot (cmd/sema-app/container_limits.go).
        (
            8,
            32,
            "--cpus 7.75 --memory 32256m --memory-swap 32256m --pids-limit 4096 --shm-size 8064m",
        ),
        (
            16,
            200,
            "--cpus 15.75 --memory 204288m --memory-swap 204288m "
            "--pids-limit 4096 --shm-size 16384m",
        ),
    ],
)
def test_raw_limits_match_the_platform_slot_defaults(ncpu, mem_gib, expected):
    assert raw_vllm.platform_limits(ncpu, mem_gib * 1024**3) == expected
    import subprocess

    out = subprocess.run(
        [sys.executable, "-I", "-c", raw_vllm.LIMITS_PY, str(ncpu), str(mem_gib * 1024**3)],
        capture_output=True,
        text=True,
        check=True,
    ).stdout.strip()
    assert out == expected


def test_raw_container_runs_vllm_on_the_whole_eight_gpu_machine():
    """Plan 38 M6: the raw TP=8 arm is the whole H100 machine, pins the set command source and
    needs a bake proven on an 8-GPU machine; echo stays one GPU."""
    import json

    import multi_gpu_campaign as mg
    import raw_container as rc
    from ec2_run import plan_digest

    llm = json.loads(rc.MODELS_PATH.read_text())["http_llm"]
    bake = rc.REPO_ROOT / "dist" / "test-raw-vllm-set-bake"
    bake.mkdir(exist_ok=True)
    receipt = bake / "result.json"
    runner = Path(rc.__file__).resolve()

    def write_receipt(gpu_count):
        preflight = {"image_id": "computeimage-baked", "gpu_type": "H100", "gpu_count": gpu_count}
        receipt.write_text(
            json.dumps({"status": "pass", "preflight": preflight, "prepulled_images": {llm["image"]: {"id": "sha256:" + "e" * 64}}})
        )

    def plan_for(**over):
        sources = (*rc.VLLM_SOURCES, *rc.SET_SOURCES, receipt, runner)
        platform, preset = rc.RAW_SET_PRESETS[("H100", 8)]
        plan = {
            "kind": "bench-raw-container",
            "run_id": "benchraw-20261216-tp8",
            "project": rc.GPU_PROJECT,
            "region": "eu-north1",
            "network": rc.GPU_NETWORK,
            "subnet": rc.GPU_SUBNET,
            "platform": platform,
            "preset": preset,
            "gpu_count": 8,
            "tensor_parallel": 8,
            "echo_port": rc.ECHO_PORT,
            "max_instances": 1,
            "max_wall_clock_s": 3600,
            "maximum_attempts": 1,
            "no_retries": True,
            "runner": str(runner.relative_to(rc.REPO_ROOT)),
            "operator_cidr": "203.0.113.7/32",
            "files": {str(src.relative_to(rc.REPO_ROOT)): rc.digest(src) for src in sources},
            "mode": "vllm",
            "source_image": "computeimage-baked",
            "disk_gib": raw_vllm.DISK_GIB,
            "vllm_image": llm["image"],
            "model": llm["model"],
            "revision": llm["revision"],
            "bake_result": str(receipt.relative_to(rc.REPO_ROOT)),
        }
        plan.update(over)
        plan = {k: v for k, v in plan.items() if v is not None}
        plan["plan_sha256"] = plan_digest(plan)
        return plan

    try:
        write_receipt(8)
        plan = plan_for()
        rc.validate(plan)
        assert rc.raw_label(plan) == "8x H100" and rc.raw_shape(plan) == ("H100", 8)
        for over in (
            {"gpu_count": 1},  # the preset is the whole machine
            {"gpu_count": 4},
            {"tensor_parallel": 16},
            {"tensor_parallel": 3},
            {"tensor_parallel": 1},  # 1 is written by leaving the field out
            {"tensor_parallel": "8"},
            {"tensor_parallel": None},  # the set's sharding must be named
            {"mode": "echo", "echo_sha256": "x"},  # echo is one GPU
        ):
            with pytest.raises(ValueError):
                rc.validate(plan_for(**over))
        rc.validate(plan_for(tensor_parallel=4))  # a smaller TP on the whole machine is allowed
        unpinned = plan_for()
        unpinned["files"] = {k: v for k, v in unpinned["files"].items() if "multi_gpu_campaign" not in k}
        unpinned["plan_sha256"] = plan_digest(unpinned)
        with pytest.raises(ValueError, match="not pinned"):
            rc.validate(unpinned)
        write_receipt(1)
        with pytest.raises(ValueError, match="GPU count"):
            rc.validate(plan_for())
        # The run starts the set command: devices 0-7, shared memory per GPU, TP=8.
        image = "registry/vllm@sha256:" + "a" * 64
        command = mg.raw_set_start_command("10.0.0.5", image, rc.tensor_parallel(plan))
        assert "device=0,1,2,3,4,5,6,7" in command and "--tensor-parallel-size 8" in command
        assert mg.raw_set_start_command("10.0.0.5", image, rc.tensor_parallel({})) == raw_vllm.start_command("10.0.0.5", image)
    finally:
        receipt.unlink(missing_ok=True)
        bake.rmdir()
