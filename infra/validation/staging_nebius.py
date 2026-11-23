"""The Nebius placement of a staging fleet run (Plan 22 run matrix R6, ADR-106).

The staging controller places workers on AWS and Nebius. Everything Nebius-specific a run needs
lives here:

- the two-placement provider catalog the controller and API read (credential-free);
- a per-run object-store access key for the controller's service account, created at boot with
  the run's deadline as its expiry and deleted (and checked gone) at teardown;
- a per-run security group for Nebius workers that admits port 18443 only from the staging
  gateways' outbound address, deleted at teardown;
- the runtime secret the API and controller hosts read from the run's SSM SecureString.

Registry access needs no key: the controller mints IAM tokens from its service account
(user decision 2026-11-22: per-run credentials, nothing long-lived).
"""

from __future__ import annotations

import ipaddress
import json
import re
import secrets
import subprocess
from datetime import UTC, datetime
from pathlib import Path

AWS_PROFILE = "aws-cpu"
NEBIUS_PROFILE = "nebius-cpu"
L40S_PROFILE = "nebius-l40s"
# A Nebius region with no CPU quota: every create is refused at once (R6 MC-02/MC-04).
REFUSING_PROFILE = "nebius-refusing"
# The Nebius placement's object-store credential prefix (<prefix>_ACCESS_KEY / _SECRET_KEY).
NEBIUS_STORE_ENV = "SEMA_PLACEMENT_NEBIUS_S3"
WORKER_INGRESS_PORT = 18443
# The SSM standard tier holds at most 4 KB per parameter.
PARAMETER_LIMIT = 4096
CLI = Path.home() / ".local/bin/nebius"


class NebiusNotFound(Exception):
    """The Nebius API says the resource does not exist."""


def nebius_cli(*args, timeout=180):
    """Run the operator's Nebius CLI (their signed-in profile) and return its JSON answer."""
    result = None
    try:
        result = subprocess.run(
            [str(CLI), *args, "--format", "json"],
            capture_output=True,
            text=True,
            timeout=timeout,
        )
    except subprocess.TimeoutExpired as expired:
        # A create can queue on provider capacity far longer than the wait; say what the
        # CLI managed to print, so a stall is diagnosable instead of a bare timeout (R7
        # 2026-11-23: two creates stalled silently at 180s).
        partial = (expired.stdout or "") + (expired.stderr or "")
        raise RuntimeError(
            f"nebius {' '.join(args[:3])} timed out after {timeout}s; partial output: "
            f"{partial.strip()[-600:]!r}"
        ) from None
    if result.returncode:
        text = result.stderr.strip()
        if re.search(r"not ?found|NotFound|NOT_FOUND", text):
            raise NebiusNotFound(text[-300:])
        # The CLI's error never carries a secret; keep only its tail.
        raise RuntimeError(f"nebius {' '.join(args[:3])} failed: {text[-400:]}")
    return json.loads(result.stdout or "{}")


# -- catalog --------------------------------------------------------------------------------


def artifact_store(nebius):
    """Where the placement's artifact bucket lives: its project and region.

    By default the workers' own; an optional "store" block names another (R6 2026-11-22: the
    us-north1 project has no bucket-size quota, so its workers read from the eu-north1 bucket).
    """
    store = nebius.get("store") or {}
    return {
        "project": store.get("project", nebius["project"]),
        "region": store.get("region", nebius["region"]),
        "bucket": nebius["bucket"],
    }


def registry_repository(nebius):
    """The Nebius registry repository the controller mirrors revisions into."""
    registry = nebius["registry"].removeprefix("registry-")
    return f"cr.{nebius['region']}.nebius.cloud/{registry}/apps"


def fleet_catalog(*, aws, nebius, control_url, agent_sha256, app_port, ingress_port, ice_udp_port):
    """The staging fleet's provider catalog: today's AWS worker and a Nebius CPU worker.

    The AWS entry carries exactly what the legacy single-provider controller read from its
    environment; the Nebius entry keeps its own artifact copies (ADR-112).
    """
    billing = {"increment_seconds": 1, "minimum_seconds": 60}
    no_gpu = {"type": "", "count": 0}
    store = artifact_store(nebius)
    gpu = bool(nebius.get("gpu"))
    if gpu and nebius.get("refusing"):
        raise ValueError("R7 has one working L40S placement; no refusing CPU placement")
    if not gpu and aws is None:
        raise ValueError("CPU fleet requires its AWS worker image")
    catalog = {
        "profiles": [
            {
                "name": L40S_PROFILE if nebius.get("gpu") else NEBIUS_PROFILE,
                "provider": "nebius",
                "pricing": {"instance_micros_per_hour": nebius["price_micros"]},
                "max_allocations": nebius["cap"],
                "artifacts": {
                    "endpoint": f"https://storage.{store['region']}.nebius.cloud",
                    "region": store["region"],
                    "bucket": store["bucket"],
                    "credentials_env": NEBIUS_STORE_ENV,
                    "registry": {
                        "repository": registry_repository(nebius),
                        "auth": "nebius-service-account",
                    },
                },
                "config": nebius_worker_profile(
                    nebius,
                    control_url=control_url,
                    agent_sha256=agent_sha256,
                    app_port=app_port,
                    ingress_port=ingress_port,
                ),
            },
        ]
    }
    if not gpu:
        catalog["profiles"].insert(
            0,
            {
                "name": AWS_PROFILE,
                "provider": "ec2",
                "pricing": {"instance_micros_per_hour": aws["price_micros"]},
                "max_allocations": aws["cap"],
                "config": {
                    "region": aws["region"],
                    "availability_zone": aws["zone"],
                    "account": aws["account"],
                    "image": aws["image"],
                    "instance_type": aws["instance_type"],
                    "subnet": aws["subnet"],
                    "vpc": aws["vpc"],
                    "instance_profile": aws["instance_profile"],
                    "security_group": aws["security_group"],
                    "control_url": control_url,
                    "agent_path": "/opt/semaphore/sema-app",
                    "agent_sha256": agent_sha256,
                    "app_port": app_port,
                    "ingress_port": ingress_port,
                    "ice_udp_port": ice_udp_port,
                    "gpu": no_gpu,
                    "billing": billing,
                    "detailed_monitoring": True,
                },
            },
        )
    refusing = nebius.get("refusing")
    if refusing:
        # Priced below both, so the fleet always tries it first; one allocation at most, and no
        # artifact copies, since it never creates anything.
        cheapest = min(aws["price_micros"], nebius["price_micros"])
        catalog["profiles"].append(
            {
                "name": REFUSING_PROFILE,
                "provider": "nebius",
                "pricing": {"instance_micros_per_hour": max(1, cheapest - 1)},
                "max_allocations": 1,
                "config": nebius_worker_profile(
                    {**refusing, "disk_gib": nebius["disk_gib"]},
                    control_url=control_url,
                    agent_sha256=agent_sha256,
                    app_port=app_port,
                    ingress_port=ingress_port,
                ),
            }
        )
    return catalog


def profile_names(catalog):
    """The catalog's profile names, in the order the controller is given them."""
    return [p["name"] for p in catalog["profiles"]]


def nebius_worker_profile(nebius, *, control_url, agent_sha256, app_port, ingress_port):
    """The Nebius catalog entry's config; the API reads it alone to verify Nebius workers."""
    runtime = gpu_runtime(nebius)
    return {
        "project": nebius["project"],
        "region": nebius["region"],
        "subnet": nebius["subnet"],
        "security_group": nebius["security_group"],
        "platform": nebius["platform"],
        "preset": nebius["preset"],
        "image_id": nebius["image_id"],
        "disk_gib": nebius["disk_gib"],
        "service_account_id": nebius["worker_service_account"],
        "gpu": nebius.get("gpu", {"type": "", "count": 0}),
        **runtime,
        "billing": {"increment_seconds": 1, "minimum_seconds": 60},
        "control_url": control_url,
        "agent_path": "/opt/semaphore/sema-app",
        "agent_sha256": agent_sha256,
        "app_port": app_port,
        "ingress_port": ingress_port,
    }


def gpu_runtime(nebius):
    """Refuse a GPU shape without the exact R7 runtime pin; never reinterpret it as CPU."""
    keys = {"gpu", "gpu_profile_path", "gpu_profile_sha256"}
    if not keys.intersection(nebius) and not nebius["platform"].startswith("gpu-"):
        return {}
    if (
        nebius.get("gpu") != {"type": "L40S", "count": 1}
        or nebius["platform"] != "gpu-l40s-a"
        or nebius["preset"] != "1gpu-8vcpu-32gb"
        or nebius["region"] != "eu-north1"
        or not re.fullmatch(r"/[A-Za-z0-9._/-]{1,255}", nebius.get("gpu_profile_path", ""))
        or not re.fullmatch(r"[0-9a-f]{64}", nebius.get("gpu_profile_sha256", ""))
        or nebius.get("cap") != 1
        or nebius.get("refusing") is not None
    ):
        raise ValueError("R7 requires one eu-north1 L40S with its pinned runtime profile")
    return {key: nebius[key] for key in keys - {"gpu"}}


# -- per-run access key ---------------------------------------------------------------------


def create_run_access_key(cli, *, nebius, run_id, expires_at: datetime):
    """Create the run's object-store key for the controller's service account.

    It is made in the artifact bucket's project, and expires at the run's deadline, so a run
    that never reaches teardown still loses it.
    Returns its ID, access key ID and secret (kept in memory, delivered by SSM SecureString).
    """
    answer = cli(
        "iam",
        "v2",
        "access-key",
        "create",
        "--parent-id",
        artifact_store(nebius)["project"],
        "--account-service-account-id",
        nebius["controller_service_account"],
        "--expires-at",
        expires_at.strftime("%Y-%m-%dT%H:%M:%SZ"),
        "--secret-delivery-mode",
        "inline",
        "--description",
        f"SemaphoreInf staging run {run_id}",
        "--labels",
        f"run={run_id}",
    )
    key = {
        "id": answer.get("metadata", {}).get("id", ""),
        "access_key_id": answer.get("status", {}).get("aws_access_key_id", ""),
        "secret_key": answer.get("status", {}).get("secret", ""),
    }
    if not all(key.values()):
        if key["id"]:
            delete_run_access_key(cli, key["id"])
        raise RuntimeError("Nebius did not return the access key inline")
    return key


def delete_run_access_key(cli, key_id):
    """Delete the run's access key; deleting one already gone is fine."""
    try:
        cli("iam", "v2", "access-key", "delete", "--id", key_id)
    except NebiusNotFound:
        pass


def access_key_exists(cli, key_id):
    """Whether Nebius still has the access key."""
    try:
        cli("iam", "v2", "access-key", "get", "--id", key_id)
    except NebiusNotFound:
        return False
    return True


# -- per-run worker security group ----------------------------------------------------------


def gateway_cidrs(gateway_ips):
    """The gateways' public addresses as /32 networks; private or malformed ones are refused."""
    cidrs = []
    for text in gateway_ips:
        try:
            address = ipaddress.IPv4Address(text)
        except ValueError:
            raise ValueError(f"not an IPv4 address: {text!r}") from None
        if not address.is_global:
            raise ValueError(f"gateway address must be public: {text}")
        cidrs.append(f"{address}/32")
    if not cidrs:
        raise ValueError("at least one gateway address is required")
    return cidrs


def create_run_worker_group(cli, *, nebius, run_id, gateway_ips):
    """A security group for the run's Nebius workers: 18443 in from the gateways, all out."""
    cidrs = gateway_cidrs(gateway_ips)
    group = cli(
        "vpc",
        "security-group",
        "create",
        "--parent-id",
        nebius["project"],
        "--network-id",
        nebius["network"],
        "--name",
        f"semaphore-{run_id}-workers",
        "--labels",
        f"run={run_id}",
        timeout=900,  # the fleet's create stalled at 180s once (R7 2026-11-23 morning)
    )["metadata"]["id"]
    try:
        cli(
            "vpc",
            "security-rule",
            "create",
            "--parent-id",
            group,
            "--name",
            "gateways-to-worker-ingress",
            "--access",
            "ALLOW",
            "--protocol",
            "TCP",
            "--ingress-source-cidrs",
            ",".join(cidrs),
            "--ingress-destination-ports",
            str(WORKER_INGRESS_PORT),
        )
        cli(
            "vpc",
            "security-rule",
            "create",
            "--parent-id",
            group,
            "--name",
            "worker-egress",
            "--access",
            "ALLOW",
            "--protocol",
            "ANY",
            "--egress-destination-cidrs",
            "0.0.0.0/0",
        )
    except Exception:
        delete_run_worker_group(cli, group)
        raise
    return group


def delete_run_worker_group(cli, group):
    """Delete the run's worker group and its rules; one already gone is fine."""
    try:
        rules = cli("vpc", "security-rule", "list", "--parent-id", group, "--all").get("items", [])
    except NebiusNotFound:
        return
    for rule in rules:
        try:
            cli("vpc", "security-rule", "delete", "--id", rule["metadata"]["id"])
        except NebiusNotFound:
            pass
    try:
        cli("vpc", "security-group", "delete", "--id", group)
    except NebiusNotFound:
        pass


def worker_group_exists(cli, group):
    """Whether Nebius still has the run's worker group."""
    try:
        cli("vpc", "security-group", "get", "--id", group)
    except NebiusNotFound:
        return False
    return True


# -- runtime secret ---------------------------------------------------------------------------


def runtime_secret(*, service_account, launch_key, access_key):
    """The Nebius secrets for the API and controller hosts, as one SecureString value."""
    if not re.fullmatch(r"[0-9a-f]{64}", launch_key):
        raise ValueError("the Nebius launch key must be 64 hex digits")
    json.loads(service_account)  # refuse a key file that is not JSON
    value = json.dumps(
        {
            "service_account": service_account,
            "launch_key": launch_key,
            "store_access_key": access_key["access_key_id"],
            "store_secret_key": access_key["secret_key"],
        }
    )
    if len(value.encode()) > PARAMETER_LIMIT:
        raise ValueError("the Nebius runtime secret exceeds one standard SSM parameter")
    return value


# -- teardown ---------------------------------------------------------------------------------


def list_run_workers(cli, kind, project, run_id, *, timeout=180):
    """List instances or disks for the run's bare cluster and fleet placements."""
    listed = cli("compute", kind, "list", "--parent-id", project, "--all", timeout=timeout)
    if listed.get("next_page_token"):
        raise RuntimeError(f"Nebius {kind} inventory has an unconsumed page")
    matches = []
    for item in listed.get("items", []):
        cluster = (item["metadata"].get("labels") or {}).get("semaphore-cluster", "")
        if cluster == run_id or cluster.startswith(f"{run_id}-"):
            matches.append(item)
    return matches


def worker_evidence(cli, *, nebius, run_id, state):
    """Read-only worker-side state: instances, disks, worker group, serial consoles.

    Evidence, not judgment: a run whose worker never enrolled shows what the provider
    still knows. The serial console is best effort — a console failure is recorded as
    evidence, never raised (shortcut: the console verb is unverified against the live
    CLI; a real run's captured error settles the exact form).
    """
    evidence: dict = {
        "run_id": run_id,
        "captured_at": datetime.now(UTC).isoformat(),
        "errors": [],
    }
    items = []
    try:
        items = list_run_workers(cli, "instance", nebius["project"], run_id, timeout=30)
        evidence["instances"] = [
            {
                "id": i["metadata"]["id"],
                "name": i["metadata"].get("name", ""),
                "status": str(i.get("status", "")),
            }
            for i in items
        ]
    except Exception as error:
        evidence["errors"].append(f"instance list: {str(error)[-200:]}")
    consoles = {}
    for item in items:
        try:
            console = cli(
                "compute",
                "instance",
                "get-serial-console",
                "--id",
                item["metadata"]["id"],
                timeout=30,
            )
            consoles[item["metadata"]["id"]] = str(console)[-4000:]
        except Exception as error:
            consoles[item["metadata"]["id"]] = f"unavailable: {str(error)[-200:]}"
    evidence["serial_console"] = consoles
    try:
        evidence["disks"] = [
            item["metadata"]["id"]
            for item in list_run_workers(cli, "disk", nebius["project"], run_id, timeout=30)
        ]
    except Exception as error:
        evidence["errors"].append(f"disk list: {str(error)[-200:]}")
    group = state.get("group")
    if group:
        try:
            evidence["group"] = {"id": group, "exists": worker_group_exists(cli, group)}
        except Exception as error:
            evidence["group"] = {"id": group, "exists": None, "error": str(error)[-200:]}
    return evidence


def cleanup_run(cli, *, nebius, run_id, state):
    """Delete everything this run left on Nebius, then list it again to prove it is gone.

    Runs after the AWS side is destroyed, so no controller can start another VM meanwhile.
    VMs go first, then their disks, then the run's access key and worker group. Returns the
    remaining resources (all lists empty when clean) and any errors.
    """
    project = nebius["project"]
    errors = []

    def listed(kind):
        return [item["metadata"]["id"] for item in list_run_workers(cli, kind, project, run_id)]

    for kind in ("instance", "disk"):
        try:
            for item in listed(kind):
                try:
                    cli("compute", kind, "delete", "--id", item)
                except NebiusNotFound:
                    pass
        except Exception as error:
            errors.append(f"nebius {kind} delete: {str(error)[-200:]}")
    if state.get("access_key"):
        try:
            delete_run_access_key(cli, state["access_key"])
        except Exception as error:
            errors.append(f"nebius access key delete: {str(error)[-200:]}")
    if state.get("group"):
        try:
            delete_run_worker_group(cli, state["group"])
        except Exception as error:
            errors.append(f"nebius worker group delete: {str(error)[-200:]}")
    listings = {}
    try:
        listings["nebius_instances"] = listed("instance")
        listings["nebius_disks"] = listed("disk")
        key = state.get("access_key")
        listings["nebius_access_key"] = [key] if key and access_key_exists(cli, key) else []
        group = state.get("group")
        listings["nebius_group"] = [group] if group and worker_group_exists(cli, group) else []
    except Exception as error:
        errors.append(f"nebius cleanup verification: {str(error)[-200:]}")
    return {"listings": listings, "errors": errors}


# -- boot -------------------------------------------------------------------------------------

AWS_CAP = 2


def boot_fleet(cli, *, inputs, outputs, expires_at, service_account, save_state):
    """Create the run's Nebius pieces and return the catalog and secret for the hosts.

    The worker group comes first and each ID is saved as soon as it exists, so a run that stops
    half-way still finds what to delete at teardown.
    """
    nebius = inputs["nebius"]
    control, relay = outputs["control_settings"], outputs["relay_settings"]
    state = {}
    state["group"] = create_run_worker_group(
        cli, nebius=nebius, run_id=inputs["run_id"], gateway_ips=[control["egress_ip"]]
    )
    save_state(state)
    key = create_run_access_key(cli, nebius=nebius, run_id=inputs["run_id"], expires_at=expires_at)
    state["access_key"] = key["id"]
    save_state(state)
    catalog = fleet_catalog(
        aws=None
        if nebius.get("gpu")
        else {
            "region": inputs["region"],
            "zone": control["worker_zone"],
            "account": inputs["account_id"],
            "image": outputs["worker_ami"],
            "instance_type": inputs["worker_instance_type"],
            "subnet": control["worker_subnet"],
            "vpc": control["worker_vpc"],
            "instance_profile": control["worker_profile"],
            "security_group": control["worker_group"],
            "price_micros": inputs["worker_hourly_cost_micros"],
            "cap": AWS_CAP,
        },
        nebius={**nebius, "security_group": state["group"]},
        control_url=control["api_origin"],
        agent_sha256=inputs["agent_sha256"],
        app_port=inputs["worker_app_port"],
        ingress_port=control["worker_port"],
        ice_udp_port=relay["worker_ice_port"],
    )
    secret = runtime_secret(
        service_account=service_account,
        launch_key=secrets.token_hex(32),
        access_key=key,
    )
    return {"catalog": catalog, "secret": secret}


# -- freeze -----------------------------------------------------------------------------------

INPUT_PATTERNS = {
    "project": r"project-[a-z0-9]{12,40}",
    "region": r"[a-z]+-[a-z]+[0-9]",
    "subnet": r"vpcsubnet-[a-z0-9]{12,40}",
    "network": r"vpcnetwork-[a-z0-9]{12,40}",
    "platform": r"[a-z0-9-]{2,32}",
    "preset": r"[a-z0-9-]{2,32}",
    "image_id": r"computeimage-[a-z0-9]{12,40}",
    "worker_service_account": r"serviceaccount-[a-z0-9]{12,40}",
    "controller_service_account": r"serviceaccount-[a-z0-9]{12,40}",
    "bucket": r"[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]",
    "registry": r"registry-[a-z0-9]{12,40}",
}
INPUT_INTEGERS = {"disk_gib": (10, 1024), "price_micros": (1, 100_000_000), "cap": (1, 8)}


REFUSING_PATTERNS = {
    key: INPUT_PATTERNS[key]
    for key in ("project", "region", "subnet", "network", "image_id", "platform", "preset")
} | {
    "security_group": r"vpcsecuritygroup-[a-z0-9]{12,40}",
    "worker_service_account": INPUT_PATTERNS["worker_service_account"],
}


STORE_PATTERNS = {key: INPUT_PATTERNS[key] for key in ("project", "region")}


def validate_inputs(nebius):
    """Refuse a Nebius placement whose frozen inputs are malformed (no network calls).

    The worker group is not an input: each run creates its own at boot. An optional
    "refusing" block names a zero-quota region for a placement that always refuses.
    """
    expected = set(INPUT_PATTERNS) | set(INPUT_INTEGERS)
    gpu_runtime(nebius)
    if (
        set(nebius) - {"refusing", "store", "gpu", "gpu_profile_path", "gpu_profile_sha256"}
        != expected
    ):
        raise ValueError(f"Nebius inputs must be exactly {sorted(expected)} (and refusing, store)")
    store = nebius.get("store")
    if store is not None:
        if not isinstance(store, dict) or set(store) != set(STORE_PATTERNS):
            raise ValueError(f"store inputs must be exactly {sorted(STORE_PATTERNS)}")
        for key, pattern in STORE_PATTERNS.items():
            if not isinstance(store[key], str) or not re.fullmatch(pattern, store[key]):
                raise ValueError(f"invalid store {key}")
    refusing = nebius.get("refusing")
    if refusing is not None:
        if set(refusing) != set(REFUSING_PATTERNS):
            raise ValueError(f"refusing inputs must be exactly {sorted(REFUSING_PATTERNS)}")
        for key, pattern in REFUSING_PATTERNS.items():
            if not isinstance(refusing[key], str) or not re.fullmatch(pattern, refusing[key]):
                raise ValueError(f"invalid refusing {key}")
        if refusing["project"] == nebius["project"]:
            raise ValueError("the refusing placement must be another project than the working one")
    for key, pattern in INPUT_PATTERNS.items():
        if not isinstance(nebius[key], str) or not re.fullmatch(pattern, nebius[key]):
            raise ValueError(f"invalid Nebius {key}")
    for key, (low, high) in INPUT_INTEGERS.items():
        value = nebius[key]
        if type(value) is not int or not low <= value <= high:
            raise ValueError(f"Nebius {key} must be an integer from {low} to {high}")
    if nebius["controller_service_account"] == nebius["worker_service_account"]:
        raise ValueError("the controller and the workers must use different service accounts")


def preset_vcpus(preset):
    """The vCPUs a Nebius preset asks for, from its name (for example 2vcpu-8gb)."""
    match = re.match(r"(\d+)vcpu", preset)
    if not match:
        raise ValueError(f"cannot read the vCPUs of preset {preset}")
    return int(match.group(1))


def verify_refusing(cli, refusing, *, tenant):
    """The refusing region must exist and have less CPU quota than its preset needs.

    A quota raised later would turn the refusing placement into a real VM, so the freeze
    refuses it.
    """

    def read(*args):
        try:
            return cli(*args)
        except NebiusNotFound:
            raise ValueError(f"Nebius {args[-1]} does not exist or is not visible") from None

    project = read("iam", "v2", "project", "get", "--id", refusing["project"])
    if project.get("spec", {}).get("region") != refusing["region"]:
        raise ValueError("the refusing project is not in its frozen region")
    subnet = read("vpc", "subnet", "get", "--id", refusing["subnet"])
    if subnet.get("spec", {}).get("network_id") != refusing["network"]:
        raise ValueError("the refusing subnet is not in its frozen network")
    read("iam", "service-account", "get", "--id", refusing["worker_service_account"])
    tenant = tenant or project.get("metadata", {}).get("parent_id")
    allowances = read("quotas", "quota-allowance", "list", "--parent-id", tenant).get("items", [])
    limits = [
        int(item["spec"].get("limit") or 0)
        for item in allowances
        if item.get("metadata", {}).get("name") == "compute.instance.non-gpu.vcpu"
        and item.get("spec", {}).get("region") == refusing["region"]
    ]
    if not limits or max(limits) >= preset_vcpus(refusing["preset"]):
        raise ValueError(
            f"the refusing region's CPU quota ({limits}) would admit the preset; "
            "it is no longer a zero-quota placement"
        )


def verify_inputs(cli, nebius, *, tenant=None):
    """Check every frozen Nebius reference exists, read-only, through the operator's CLI."""
    validate_inputs(nebius)

    def read(*args):
        try:
            return cli(*args)
        except NebiusNotFound:
            raise ValueError(f"Nebius {args[-1]} does not exist or is not visible") from None

    project = read("iam", "v2", "project", "get", "--id", nebius["project"])
    if project.get("spec", {}).get("region") != nebius["region"]:
        raise ValueError("the Nebius project is not in the frozen region")
    if project.get("status", {}).get("project_state") != "ACTIVE":
        raise ValueError("the Nebius project is not active")
    subnet = read("vpc", "subnet", "get", "--id", nebius["subnet"])
    if subnet.get("spec", {}).get("network_id") != nebius["network"]:
        raise ValueError("the Nebius subnet is not in the frozen network")
    image = read("compute", "image", "get", "--id", nebius["image_id"])
    if image.get("status", {}).get("state") != "READY":
        raise ValueError("the Nebius worker image is not ready")
    minimum = image.get("status", {}).get("min_disk_size_bytes")
    try:
        minimum = int(minimum)
    except (TypeError, ValueError):
        raise ValueError(
            "the Nebius worker image minimum disk size is missing or invalid"
        ) from None
    if minimum <= 0 or nebius["disk_gib"] * 1024**3 < minimum:
        raise ValueError(f"Nebius disk_gib is below the image minimum ({minimum} bytes)")
    for key in ("worker_service_account", "controller_service_account"):
        read("iam", "service-account", "get", "--id", nebius[key])
    read("registry", "get", "--id", nebius["registry"])
    store = artifact_store(nebius)
    if store["project"] != nebius["project"]:
        owner = read("iam", "v2", "project", "get", "--id", store["project"])
        if owner.get("spec", {}).get("region") != store["region"]:
            raise ValueError("the artifact store project is not in the frozen store region")
    buckets = read("storage", "bucket", "list", "--parent-id", store["project"], "--all").get(
        "items", []
    )
    named = [b for b in buckets if b.get("metadata", {}).get("name") == store["bucket"]]
    if not named:
        raise ValueError("the Nebius artifact bucket does not exist in its project")
    if named[0].get("spec", {}).get("versioning_policy") != "ENABLED":
        raise ValueError("the Nebius artifact bucket must keep object versions")
    if nebius.get("refusing"):
        verify_refusing(cli, nebius["refusing"], tenant=tenant)


def placement_table(inputs):
    """Each placement's platform provider, declared price and cap, as the catalog sets them.

    The staging target reads this to judge MC-01..06; it derives from the same values as
    fleet_catalog, and a test holds the two together.
    """
    nebius = inputs["nebius"]
    aws_price = inputs["worker_hourly_cost_micros"]
    table = {
        AWS_PROFILE: {"provider": "aws", "price": aws_price, "cap": AWS_CAP},
        NEBIUS_PROFILE: {
            "provider": "nebius",
            "price": nebius["price_micros"],
            "cap": nebius["cap"],
        },
    }
    if nebius.get("gpu"):
        gpu_runtime(nebius)
        return {L40S_PROFILE: table[NEBIUS_PROFILE]}
    if nebius.get("refusing"):
        table[REFUSING_PROFILE] = {
            "provider": "nebius",
            "price": max(1, min(aws_price, nebius["price_micros"]) - 1),
            "cap": 1,
            "refusing": True,
        }
    return table
