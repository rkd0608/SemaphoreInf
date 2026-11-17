"""Exercise the second-provider profile checks with Nebius API-shaped replies."""

import pytest
from nebius_preflight import PROFILES, inspect_instance, inspect_profile


def fixture(profile, *, region="eu-north1", owner="project-staging", actual_gpus=None):
    platform, preset, gpus, cpu, memory = PROFILES[profile]
    resources = {"vcpu_count": cpu, "memory_gibibytes": memory}
    if gpus or actual_gpus is not None:
        resources["gpu_count"] = gpus if actual_gpus is None else actual_gpus
    return {
        ("iam", "v2", "project", "get", "--id", "project-staging"): {
            "metadata": {"id": "project-staging"},
            "spec": {"region": region},
            "status": {"project_state": "ACTIVE"},
        },
        (
            "compute",
            "platform",
            "list",
            "--parent-id",
            "project-staging",
            "--all",
        ): {
            "items": [
                {
                    "metadata": {"name": platform, "parent_id": "project-e00public-images"},
                    "spec": {"presets": [{"name": preset, "resources": resources}]},
                },
            ],
        },
        ("vpc", "subnet", "get", "--id", "vpcsubnet-worker"): {
            "metadata": {"id": "vpcsubnet-worker", "parent_id": owner},
            "spec": {"network_id": "vpcnetwork-staging"},
        },
    }


def verify(profile, **overrides):
    responses = fixture(profile, **overrides)
    return inspect_profile(
        project="project-staging",
        region="eu-north1",
        subnet="vpcsubnet-worker",
        profile=profile,
        read=lambda *args: responses[args],
    )


@pytest.mark.parametrize(("profile", "gpus"), [("cpu", 0), ("h100", 1)])
def test_record_exact_worker_shape(profile, gpus):
    result = verify(profile)
    assert result["evidence"] == "project_profile"
    assert result["gpu_count"] == gpus
    assert result["network"] == "vpcnetwork-staging"


@pytest.mark.parametrize(
    ("overrides", "message"),
    [
        ({"region": "us-central1"}, "requested region"),
        ({"owner": "project-other"}, "selected project and subnet"),
        ({"actual_gpus": 8}, "pinned worker size"),
    ],
)
def test_refuse_incompatible_profile(overrides, message):
    with pytest.raises(ValueError, match=message):
        verify("h100", **overrides)


def test_refuse_incomplete_platform_inventory():
    responses = fixture("h100")
    responses[("compute", "platform", "list", "--parent-id", "project-staging", "--all")][
        "next_page_token"
    ] = "more"
    with pytest.raises(ValueError, match="incomplete project platform list"):
        inspect_profile(
            project="project-staging",
            region="eu-north1",
            subnet="vpcsubnet-worker",
            profile="h100",
            read=lambda *args: responses[args],
        )


@pytest.mark.parametrize("public", [False, True])
def test_direct_worker_lookup_requires_a_private_interface(public):
    profile = verify("h100")
    interface = {"name": "eth0", "ip_address": {"address": "10.2.0.4/32"}}
    if public:
        interface["public_ip_address"] = {"address": "192.0.2.10"}
    instance = {
        "metadata": {"id": "computeinstance-test", "parent_id": profile["project"]},
        "spec": {
            "resources": {"platform": profile["platform"], "preset": profile["preset"]},
            "network_interfaces": [{"name": "eth0", "subnet_id": profile["subnet"]}],
        },
        "status": {"state": "RUNNING", "network_interfaces": [interface]},
    }
    if public:
        with pytest.raises(ValueError, match="selected private route"):
            inspect_instance(instance, "computeinstance-test", profile)
    else:
        result = inspect_instance(instance, "computeinstance-test", profile)
        assert result["private_ipv4"] == "10.2.0.4"
