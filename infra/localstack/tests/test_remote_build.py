"""Build qualification refuses wrong scope, false denial evidence and partial cleanup."""

import copy
import hashlib
import shlex
import socket
import sys
from pathlib import Path
from types import SimpleNamespace

import pytest

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
from remote_build import dockerfile, ran_marker, validate_controls
from staging_target import StagingTarget


def frozen():
    """One offline CPU pool proposal; this fixture never launches resources."""
    return {
        "max_wall_clock_s": 3000,
        "inputs": {"aws": {"account_id": "012345678901", "region": "us-east-1"}},
        "plan29_remote_build": {
            "base_image": "docker.io/library/python@sha256:" + "a" * 64,
            "config_sha256": "sha256:" + "b" * 64,
            "ami_manifest_sha256": "sha256:" + "c" * 64,
            "namespace": "fixture",
            "image": "ami-0123456789abcdef0",
            "account": "012345678901",
            "region": "us-east-1",
            "private_probe_url": "https://10.1.2.3/health",
            "timeout_s": 600,
            "security_group": "sg-0123456789abcdef0",
            "supervisor_security_group": "sg-11111111111111111",
            "subnet": "subnet-0123456789abcdef0",
            "transfer_ipv4": "10.1.2.4",
            "dependency_ipv4_cidrs": ["1.1.1.1/32"],
        },
    }


def test_gpu_time_allowance_covers_model_boot_load_and_release():
    plan = frozen()
    plan["max_wall_clock_s"] = 4200
    assert validate_controls(plan, gpu=True)
    plan["max_wall_clock_s"] -= 1
    with pytest.raises(ValueError, match="boot/load/release"):
        validate_controls(plan, gpu=True)


@pytest.mark.parametrize(
    "failure", [None, "owner", "shared", "manifest", "unencrypted", "extra-disk", "snapshot"]
)
def test_image_readback_refuses_wrong_or_shared_bake(failure):
    controls = frozen()["plan29_remote_build"]
    image = {
        "ImageId": controls["image"],
        "OwnerId": controls["account"],
        "State": "available",
        "Architecture": "x86_64",
        "VirtualizationType": "hvm",
        "RootDeviceType": "ebs",
        "RootDeviceName": "/dev/sda",
        "Public": False,
        "Tags": [{"Key": "semaphore:build-manifest-sha256", "Value": "c" * 64}],
        "BlockDeviceMappings": [
            {
                "DeviceName": "/dev/sda",
                "Ebs": {
                    "Encrypted": True,
                    "VolumeSize": 40,
                    "DeleteOnTermination": True,
                    "SnapshotId": "snap-0123456789abcdef0",
                },
            }
        ],
    }
    permissions = {"ImageId": controls["image"], "LaunchPermissions": []}
    snapshot = {
        "SnapshotId": "snap-0123456789abcdef0",
        "OwnerId": controls["account"],
        "State": "completed",
        "Encrypted": True,
        "VolumeSize": 40,
    }
    if failure == "owner":
        image["OwnerId"] = "999999999999"
    elif failure == "shared":
        permissions["LaunchPermissions"] = [{"UserId": "999999999999"}]
    elif failure == "manifest":
        image["Tags"][0]["Value"] = "wrong"
    elif failure == "unencrypted":
        image["BlockDeviceMappings"][0]["Ebs"]["Encrypted"] = False
    elif failure == "extra-disk":
        image["BlockDeviceMappings"].append({"DeviceName": "/dev/sdb"})
    elif failure == "snapshot":
        snapshot["OwnerId"] = "999999999999"

    def aws(*args):
        return {
            "describe-images": {"Images": [image]},
            "describe-image-attribute": permissions,
            "describe-snapshots": {"Snapshots": [snapshot]},
        }[args[1]]

    target = object.__new__(StagingTarget)
    target.runner = SimpleNamespace(aws=aws)
    if failure:
        with pytest.raises(ValueError):
            target.verify_build_image(controls, {"root_device": "/dev/sda"})
    else:
        assert target.verify_build_image(controls, {"root_device": "/dev/sda"})["image"] == image


@pytest.mark.parametrize(
    "raw,observed",
    [
        (b"#4 [3/3] RUN printf 'sema-build-cancel\\n'; sleep 120\n", False),
        (b"#4 0.003 sema-build-cancel\n", True),
        (b"#4 ERROR: command sema-build-cancel never started\n", False),
    ],
)
def test_fault_requires_runtime_output_not_a_step_title(raw, observed):
    assert ran_marker(raw, "sema-build-cancel") is observed


@pytest.mark.parametrize(
    "failure", ["missing", "hash", "account", "region", "base", "probe", "budget"]
)
def test_freeze_refuses_unreviewed_build_scope(failure):
    plan = frozen()
    assert validate_controls(plan) == plan["plan29_remote_build"]
    cfg = plan["plan29_remote_build"]
    if failure == "missing":
        del plan["plan29_remote_build"]
    elif failure == "hash":
        cfg["config_sha256"] = "latest"
    elif failure in ("account", "region"):
        cfg[failure] = "foreign"
    elif failure == "base":
        cfg["base_image"] = "python:latest"
    elif failure == "probe":
        cfg["private_probe_url"] = "http://127.0.0.1"
    else:
        plan["max_wall_clock_s"] -= 1
    with pytest.raises(ValueError):
        validate_controls(plan)


@pytest.mark.parametrize("reachable", [False, True])
def test_dockerfile_probe_requires_connection_denial(monkeypatch, capsys, reachable):
    text = dockerfile(validate_controls(frozen()), "success")
    lines = text.splitlines()
    # A generated RUN must be one valid Dockerfile line despite multiline Python.
    assert len(lines) == 3 and lines[1].startswith("RUN python -c ")
    code = shlex.split(lines[1])[3]
    destinations = []

    def connect(address, *, timeout):
        destinations.append(address)
        assert timeout == 2
        if reachable:
            return SimpleNamespace(close=lambda: None)
        raise TimeoutError("fixture denied")

    monkeypatch.setattr(socket, "create_connection", connect)
    monkeypatch.setattr(socket, "setdefaulttimeout", lambda _: None)
    if reachable:
        with pytest.raises(RuntimeError, match="egress was allowed"):
            exec(compile(code, "fixture-build", "exec"), {})
        assert "sema-private-egress-denied" not in capsys.readouterr().out
    else:
        exec(compile(code, "fixture-build", "exec"), {})
        assert destinations == [("169.254.169.254", 80), ("10.1.2.3", 443)]
        assert "sema-private-egress-denied" in capsys.readouterr().out


@pytest.mark.parametrize(
    "failure", [None, "account", "public", "iam", "child", "two-vms", "metadata"]
)
def test_inventory_checks_all_pages_and_positive_cleanup(failure):
    controls = frozen()["plan29_remote_build"]
    attempt = "bld_" + "d" * 64 + "-f1"
    cluster = "plan29-build-fixture"
    token = hashlib.sha256(f"{cluster}/{attempt}".encode()).hexdigest()
    vm = {
        "InstanceId": "i-0123456789abcdef0",
        "ImageId": controls["image"],
        "InstanceType": "c7i.xlarge",
        "SubnetId": controls["subnet"],
        "SecurityGroups": [{"GroupId": controls["security_group"]}],
        "ClientToken": token,
        "State": {"Name": "terminated"},
        "MetadataOptions": {"HttpEndpoint": "disabled"},
        "Tags": [
            {"Key": "semaphore:cluster", "Value": cluster},
            {"Key": "semaphore:allocation", "Value": token},
        ],
    }
    if failure == "public":
        vm["NetworkInterfaces"] = [{"Association": {"PublicIp": "203.0.113.5"}}]
    if failure == "iam":
        vm["IamInstanceProfile"] = {"Arn": "foreign"}
    if failure == "metadata":
        vm["MetadataOptions"]["HttpEndpoint"] = "enabled"
    calls = []

    def aws(*args):
        calls.append(args)
        assert "--no-paginate" in args
        assert f"Name=tag:semaphore:allocation,Values={token}" in args
        if args[1] == "describe-instances":
            if "--next-token" not in args:
                return {"Reservations": [], "NextToken": "second"}
            return {
                "Reservations": [
                    {
                        "OwnerId": "foreign" if failure == "account" else controls["account"],
                        "Instances": [vm, copy.deepcopy(vm)] if failure == "two-vms" else [vm],
                    }
                ]
            }
        if args[1] == "describe-volumes" and failure == "child":
            if "--next-token" not in args:
                return {"Volumes": [], "NextToken": "last"}
            return {"Volumes": [{"VolumeId": "vol-leftover"}]}
        return {}

    target = object.__new__(StagingTarget)
    target.runner = SimpleNamespace(aws=aws)
    if failure:
        with pytest.raises(ValueError):
            target.build_inventory(controls, attempt)
    else:
        assert target.build_inventory(controls, attempt)["cleanup_confirmed"]
        assert {call[1] for call in calls} == {
            "describe-instances",
            "describe-volumes",
            "describe-network-interfaces",
            "describe-addresses",
        }
        assert len([c for c in calls if c[1] == "describe-instances"]) == 2
    assert not any(call[1] == "terminate-instances" for call in calls)


@pytest.mark.parametrize(
    "failure", [None, "public-ingress", "default-egress", "missing", "owner", "duplicate"]
)
def test_independent_network_boundary_requires_every_page(failure):
    controls = frozen()["plan29_remote_build"]
    common = {
        "GroupId": controls["security_group"],
        "GroupOwnerId": controls["account"],
        "IpProtocol": "tcp",
    }
    ingress = {
        **common,
        "IsEgress": False,
        "FromPort": 22,
        "ToPort": 22,
        "ReferencedGroupInfo": {"GroupId": controls["supervisor_security_group"]},
    }
    transfer = {
        **common,
        "IsEgress": True,
        "FromPort": 443,
        "ToPort": 443,
        "CidrIpv4": controls["transfer_ipv4"] + "/32",
    }
    dependency = {**transfer, "CidrIpv4": "1.1.1.1/32"}
    second = [transfer, dependency]
    if failure == "public-ingress":
        second.append({**ingress, "CidrIpv4": "0.0.0.0/0", "ReferencedGroupInfo": {}})
    elif failure == "default-egress":
        second.append({**dependency, "CidrIpv4": "0.0.0.0/0"})
    elif failure == "missing":
        second.pop()
    elif failure == "owner":
        dependency["GroupOwnerId"] = "foreign"
    elif failure == "duplicate":
        second.append(dependency.copy())
    calls = []

    def aws(*args):
        calls.append(args)
        assert args[1] == "describe-security-group-rules"
        if "--next-token" not in args:
            return {"SecurityGroupRules": [ingress], "NextToken": "last"}
        return {"SecurityGroupRules": second}

    target = object.__new__(StagingTarget)
    target.runner = SimpleNamespace(aws=aws)
    if failure:
        with pytest.raises(ValueError):
            target.verify_build_network(controls)
    else:
        assert target.verify_build_network(controls)["verified"]
    assert len(calls) == 2
