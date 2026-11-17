"""Verify and record a Nebius worker profile using read-only Compute and VPC calls."""

import argparse
import ipaddress
import json
import subprocess
from datetime import UTC, datetime

PROFILES = {
    "cpu": ("cpu-d3", "2vcpu-8gb", 0, 2, 8),
    "h100": ("gpu-h100-sxm", "1gpu-16vcpu-200gb", 1, 16, 200),
}
PRIVATE_IPV4 = tuple(map(ipaddress.IPv4Network, ("10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16")))


def inspect_profile(*, project, region, subnet, profile, read):
    """Bind an exact preset and subnet to an active, independently read project."""
    platform_name, preset_name, gpus, vcpus, ram = PROFILES[profile]
    account = read("iam", "v2", "project", "get", "--id", project)
    if (
        account["metadata"]["id"] != project
        or account["spec"]["region"] != region
        or account["status"]["project_state"] != "ACTIVE"
    ):
        raise ValueError("Nebius project is not active in the requested region")
    # The project-scoped list can return catalog entries owned by a public project.
    catalog = read("compute", "platform", "list", "--parent-id", project, "--all")
    if catalog.get("next_page_token"):
        raise ValueError("Nebius returned an incomplete project platform list")
    platforms = [item for item in catalog["items"] if item["metadata"]["name"] == platform_name]
    if len(platforms) != 1:
        raise ValueError(f"expected exactly one offered Nebius platform {platform_name}")
    platform = platforms[0]
    matches = [entry for entry in platform["spec"]["presets"] if entry["name"] == preset_name]
    if len(matches) != 1:
        raise ValueError(f"expected exactly one Nebius preset {preset_name}")
    facts = matches[0]["resources"]
    if (facts.get("gpu_count", 0), facts["vcpu_count"], facts["memory_gibibytes"]) != (
        gpus,
        vcpus,
        ram,
    ):
        raise ValueError("Nebius preset does not match the pinned worker size")
    network = read("vpc", "subnet", "get", "--id", subnet)
    if (
        network["metadata"]["id"] != subnet
        or network["metadata"]["parent_id"] != project
        or not network["spec"]["network_id"]
    ):
        raise ValueError("Nebius subnet receipt does not match the selected project and subnet")
    return {
        "provider": "nebius",
        "evidence": "project_profile",
        "observed_at": datetime.now(UTC).isoformat(),
        "project": project,
        "region": region,
        "subnet": subnet,
        "network": network["spec"]["network_id"],
        "platform": platform_name,
        "preset": preset_name,
        "gpu_count": gpus,
        "vcpu_count": vcpus,
        "memory_gibibytes": ram,
    }


def main():
    """Run from a terminal with a configured Nebius AI Cloud CLI session."""
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--project", required=True)
    parser.add_argument("--region", required=True)
    parser.add_argument("--subnet", required=True)
    parser.add_argument("--worker-profile", choices=PROFILES, required=True)
    parser.add_argument("--cli-profile")
    parser.add_argument("--instance", help="also inspect an existing private worker VM directly")
    args = parser.parse_args()

    def read(*command):
        options = ["--format", "json", "--no-browser", "--no-check-update", "--no-progress"]
        if args.cli_profile:
            options += ["--profile", args.cli_profile]
        result = subprocess.run(
            ["nebius", *command, *options],
            stdin=subprocess.DEVNULL,
            capture_output=True,
            timeout=45,
            check=False,
        )
        if result.returncode:
            label = " ".join(command[: command.index("--id")] if "--id" in command else command[:3])
            raise ValueError(f"Nebius {label} failed with exit code {result.returncode}")
        return json.loads(result.stdout)

    try:
        evidence = inspect_profile(
            project=args.project,
            region=args.region,
            subnet=args.subnet,
            profile=args.worker_profile,
            read=read,
        )
        if args.instance:
            receipt = read("compute", "instance", "get", "--id", args.instance)
            evidence["instance"] = inspect_instance(receipt, args.instance, evidence)
    except FileNotFoundError:
        parser.error("install and configure the Nebius AI Cloud CLI")
    except subprocess.TimeoutExpired:
        parser.error("a Nebius read timed out; verify the local CLI session")
    except (KeyError, TypeError) as error:
        parser.error(f"unexpected Nebius response schema ({type(error).__name__})")
    except ValueError as error:
        parser.error(str(error))
    print(json.dumps(evidence, indent=2))


def inspect_instance(receipt, instance_id, profile):
    """Check independently observed placement and a single private ingress interface."""
    metadata, spec, status = (receipt[key] for key in ("metadata", "spec", "status"))
    if metadata["id"] != instance_id or metadata["parent_id"] != profile["project"]:
        raise ValueError("Nebius instance receipt does not match the selected project and instance")
    resources = spec["resources"]
    if (resources["platform"], resources["preset"]) != (profile["platform"], profile["preset"]):
        raise ValueError("Nebius instance does not match the selected platform and preset")
    if status["state"] != "RUNNING" or status.get("reconciling", False):
        raise ValueError("Nebius worker is not stably running")
    interfaces, observed = spec["network_interfaces"], status["network_interfaces"]
    if len(interfaces) != 1 or len(observed) != 1:
        raise ValueError("Nebius worker must have exactly one interface")
    intent, actual = interfaces[0], observed[0]
    if (
        intent["subnet_id"] != profile["subnet"]
        or not intent["name"]
        or intent["name"] != actual["name"]
        or "public_ip_address" in intent
        or "public_ip_address" in actual
    ):
        raise ValueError("Nebius worker interface does not match the selected private route")
    address = ipaddress.ip_interface(actual["ip_address"]["address"]).ip
    if not isinstance(address, ipaddress.IPv4Address) or not any(
        address in network for network in PRIVATE_IPV4
    ):
        raise ValueError("Nebius worker did not report a private IPv4 address")
    return {"id": instance_id, "state": status["state"], "private_ipv4": str(address)}


if __name__ == "__main__":
    main()
