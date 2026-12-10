"""Offline bake preparation never confuses synthetic inputs with AMI qualification."""

import base64
import copy
import json
import sys
from pathlib import Path

import pytest

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
from remote_build_prepare import BINARIES, RECIPE, ROOT, encoded, prepare, sha, verify_pack


def candidate(tmp_path):
    """Synthetic ELF-shaped bytes for parsing tests, never executable qualification inputs."""
    inputs = tmp_path / "inputs"
    inputs.mkdir()
    binary = bytearray(64)
    binary[:6], binary[18:20] = b"\x7fELF\x02\x01", b"\x3e\x00"
    for name in BINARIES:
        (inputs / name).write_bytes(binary)
    key = b"\x00\x00\x00\x0bssh-ed25519\x00\x00\x00\x20" + bytes(range(32))
    return {
        "manifest": {
            "schema_version": 1,
            "source_commit": "a" * 40,
            "account": "012345678901",
            "region": "us-east-1",
            "base_ami": "ami-0123456789abcdef0",
            "base_owner": "012345678901",
            "root_device": "/dev/sda1",
            "kernel_release": "6.8.0-100-fixture",
            "kernel_sha256": "b" * 64,
            "packages_sha256": "c" * 64,
            "supervisor_public_key": "ssh-ed25519 " + base64.b64encode(key).decode(),
            "transfer_ipv4": "10.1.2.4",
            "dns_ipv4": "10.1.0.2",
            "binaries": {n: sha(bytes(binary)) for n in BINARIES},
            "recipe": {n: sha((ROOT / "infra/build-ami" / n).read_bytes()) for n in RECIPE},
        },
        "bake": {
            "namespace": "offline-fixture",
            "subnet": "subnet-0123456789abcdef0",
            "security_group": "sg-0123456789abcdef0",
            "ssh_username": "ubuntu",
        },
    }, inputs


def test_offline_pack_is_deterministic_private_and_held(tmp_path, monkeypatch):
    config, inputs = candidate(tmp_path)
    # Any accidental cloud command/subprocess makes this test fail.
    import subprocess

    monkeypatch.setattr(subprocess, "Popen", lambda *a, **kw: pytest.fail("offline prep spawned"))
    first, second = tmp_path / "first", tmp_path / "second"
    receipt = prepare(config, inputs, first)
    assert prepare(config, inputs, second) == receipt == verify_pack(first)
    assert not receipt["launch_ready"] and not receipt["paid_run_started"]
    assert receipt["execution_status"] == "not_run"
    assert receipt["ami_manifest_sha256"] == "sha256:" + sha(encoded(config["manifest"]))
    assert first.stat().st_mode & 0o777 == 0o700
    template = json.loads((first / "remote-build.pkr.json").read_bytes())
    source = template["source"]["amazon-ebs"]["remote_build"]
    assert source["associate_public_ip_address"] is False
    assert source["ssh_interface"] == "private_ip" and source["encrypt_boot"]
    assert source["force_deregister"] is False and source["force_delete_snapshot"] is False
    assert source["metadata_options"]["http_tokens"] == "required"
    assert not {"iam_instance_profile", "user_data", "access_key", "secret_key"} & source.keys()
    assert set(receipt["files"]) == {
        "remote-build.pkr.json",
        "payload/manifest.json",
        "payload/inputs/binaries.sha256",
        "payload/inputs/supervisor.pub",
        "payload/inputs/transfer-ipv4",
        "payload/inputs/dns-ipv4",
        *("payload/inputs/" + n for n in BINARIES),
        *("payload/recipe/" + n for n in RECIPE),
    }
    with pytest.raises(FileExistsError):
        prepare(config, inputs, first)


@pytest.mark.parametrize(
    "failure",
    ["digest", "architecture", "symlink", "recipe", "public-ip", "private-key", "unknown-input"],
)
def test_prepare_rejects_wrong_or_unreviewed_inputs(tmp_path, failure):
    config, inputs = candidate(tmp_path)
    config = copy.deepcopy(config)
    if failure == "digest":
        (inputs / "buildctl").write_bytes(b"different")
    elif failure == "architecture":
        (inputs / "buildctl").write_bytes(b"MZ" + bytes(64))
        config["manifest"]["binaries"]["buildctl"] = sha((inputs / "buildctl").read_bytes())
    elif failure == "symlink":
        (inputs / "buildctl").unlink()
        (inputs / "buildctl").symlink_to(inputs / "sema-app")
    elif failure == "recipe":
        config["manifest"]["recipe"]["bootstrap.sh"] = "0" * 64
    elif failure == "public-ip":
        config["manifest"]["dns_ipv4"] = "8.8.8.8"
    elif failure == "private-key":
        config["manifest"]["supervisor_public_key"] = "-----BEGIN OPENSSH PRIVATE KEY-----"
    else:
        config["manifest"]["password"] = "unexpected"
    with pytest.raises(ValueError):
        prepare(config, inputs, tmp_path / "out")
    assert not (tmp_path / "out").exists()


@pytest.mark.parametrize("mutation", ["extra", "missing", "changed", "symlink"])
def test_prepared_pack_refuses_drift(tmp_path, mutation):
    config, inputs = candidate(tmp_path)
    output = tmp_path / "out"
    prepare(config, inputs, output)
    path = output / "payload/inputs/buildctl"
    if mutation == "extra":
        (output / "unreviewed").write_text("extra")
    elif mutation == "missing":
        path.unlink()
    elif mutation == "changed":
        path.write_text("changed")
    else:
        path.unlink()
        path.symlink_to(inputs / "buildctl")
    with pytest.raises(ValueError):
        verify_pack(output)
