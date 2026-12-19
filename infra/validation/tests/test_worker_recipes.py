"""Worker image recipes deliver images fast (ADR-150 item 3, ADR-153): pigz for Docker,
six parallel layer downloads, hardening kept, and only digest-pinned pre-pulls."""

import json
import os
import re
import subprocess

import engine_prepull as ep
import pytest

ROOT = ep.ROOT
AMI = ROOT / "infra/worker-ami/provision.sh"
NEBIUS = ROOT / "infra/worker-image-nebius/provision.sh"
R7 = ROOT / "infra/worker-image-nebius/provision-r7-gpu.sh"
HARDENING = {"userns-remap": "default", "no-new-privileges": True}
PINNED = "docker.io/vllm/vllm-openai@sha256:" + "5" * 64
PINNED2 = "ghcr.io/speaches-ai/speaches@sha256:" + "6" * 64


def daemon_configs(path):
    """Every daemon.json the script writes, parsed."""
    pattern = r"cat > /etc/docker/daemon\.json <<'JSON'\n(.*?)\nJSON"
    bodies = re.findall(pattern, path.read_text(), re.S)
    assert bodies, f"{path.name} writes no daemon.json"
    return [json.loads(body) for body in bodies]


@pytest.mark.parametrize("path, cdi", [(AMI, None), (NEBIUS, True), (R7, True)])
def test_daemon_json_adds_parallel_downloads_and_keeps_every_hardening_key(path, cdi):
    configs = daemon_configs(path)
    for config in configs:
        assert config["max-concurrent-downloads"] == 6
        assert HARDENING.items() <= config.items()
    features = [c.get("features", {}).get("cdi") for c in configs]
    if cdi:
        assert all(features)
    else:  # the AMI writes a CPU file and a GPU (CDI) file
        assert features == [None, True]


@pytest.mark.parametrize("path", [AMI, NEBIUS, R7])
def test_pigz_is_installed_so_docker_decompresses_with_unpigz(path):
    script = path.read_text()
    installs = [line for line in script.splitlines() if re.search(r"(dnf|apt-get) .*install", line)]
    continuation = script.replace("\\\n", " ")
    assert any("pigz" in line for line in continuation.splitlines() if "install" in line), installs
    assert "command -v unpigz" in script


def test_ami_installs_pigz_on_cpu_and_gpu_paths():
    script = AMI.read_text()
    assert "dnf -y install docker pigz" in script
    assert "dnf -y install ca-certificates curl iptables shadow-utils pigz" in script


@pytest.mark.parametrize("path", [AMI, NEBIUS])
def test_prepull_runs_after_the_daemon_and_helper_and_before_the_preflight(path):
    script = path.read_text()
    helper = script.index('docker pull --platform linux/amd64 "$helper"')
    prepull = script.index('timeout 1800 docker pull --platform linux/amd64 "$ref"')
    preflight = script.index("/opt/semaphore/sema-app worker-preflight")
    assert script.index("/etc/docker/daemon.json") < helper < prepull < preflight


def run_until_installs(path, env, tmp_path):
    """Run a recipe with package managers stubbed to exit 42: past validation means 42."""
    stubs = tmp_path / "bin"
    stubs.mkdir()
    for tool in ("dnf", "apt-get", "sha256sum"):
        exit_code = 0 if tool == "sha256sum" else 42
        body = f"#!/bin/sh\ncat >/dev/null 2>&1; exit {exit_code}\n"
        (stubs / tool).write_text(body)
        (stubs / tool).chmod(0o755)
    agent = tmp_path / "sema-app"
    agent.write_text("agent")
    full = {
        "PATH": f"{stubs}:{os.environ['PATH']}",
        "AGENT_SOURCE": str(agent),
        "AGENT_SHA256": "a" * 64,
        **env,
    }
    return subprocess.run(["sh", str(path)], env=full, capture_output=True, text=True, timeout=30)


@pytest.mark.parametrize("path", [AMI, NEBIUS])
@pytest.mark.parametrize(
    "refs",
    [
        "docker.io/vllm/vllm-openai:v0.35.0",
        PINNED + " docker.io/vllm/vllm-openai:latest",
        "docker.io/vllm/vllm-openai:v0.35.0@sha256:" + "5" * 64,
        PINNED.upper(),
    ],
)
def test_recipes_refuse_unpinned_prepull_refs_before_installing_anything(path, refs, tmp_path):
    result = run_until_installs(path, {"PREPULL_IMAGES": refs}, tmp_path)
    assert result.returncode == 1 and "not digest-pinned" in result.stderr, result


@pytest.mark.parametrize("path", [AMI, NEBIUS])
@pytest.mark.parametrize("refs", ["", PINNED, PINNED + " " + PINNED2])
def test_recipes_accept_digest_pinned_prepull_refs(path, refs, tmp_path):
    result = run_until_installs(path, {"PREPULL_IMAGES": refs}, tmp_path)
    assert result.returncode == 42, result  # reached the package manager


def test_ami_prepull_list_is_documented_for_the_builder():
    readme = (ROOT / "infra/worker-ami/README.md").read_text()
    assert "prepull-images.json" in readme and "PREPULL_IMAGES" in readme
