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
import os
import re
import secrets
import socket
import subprocess
from datetime import UTC, datetime
from pathlib import Path
from urllib.parse import urlsplit

import worker_images

AWS_PROFILE = "aws-cpu"
NEBIUS_PROFILE = "nebius-cpu"
L40S_PROFILE = "nebius-l40s"
H100_PROFILE = "nebius-h100"
R7_GPU_PRESETS = {
    "L40S": ("gpu-l40s-a", "1gpu-8vcpu-32gb"),
    "H100": ("gpu-h100-sxm", "1gpu-16vcpu-200gb"),
}
# Whole-machine GPU sets (Plan 38 M5): one worker is the whole 8-GPU machine, so it runs alone.
SET_GPU_PRESETS = {
    ("H100", 8): ("gpu-h100-sxm", "8gpu-128vcpu-1600gb"),
}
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
        if args[:3] == ("compute", "instance", "logs"):
            raise RuntimeError("Nebius serial log query timed out") from None

        # A create can queue on provider capacity far longer than the wait; say what the
        # CLI managed to print, so a stall is diagnosable instead of a bare timeout (R7
        # 2026-11-23: two creates stalled silently at 180s).
        def decoded(value):
            return (
                value.decode("utf-8", errors="replace") if isinstance(value, bytes) else value or ""
            )

        partial = decoded(expired.stdout) + decoded(expired.stderr)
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
    if args[:3] == ("compute", "instance", "logs"):
        return [json.loads(line) for line in result.stdout.splitlines() if line.strip()]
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


# The newest CUDA the Nebius GPU worker image's pinned driver (575.57.08) supports. The image
# CUDA preflight (ADR-145) refuses images that need more; change it with the worker image.
NEBIUS_DRIVER_CUDA_MAX = "12.9"


def fleet_catalog(*, aws, nebius, control_url, agent_sha256, app_port, ingress_port, ice_udp_port,
                  cpu_beside_gpu=False):
    """The fleet's provider catalog: the Nebius worker, and an AWS CPU worker when aws is given.

    The AWS entry carries exactly what the legacy single-provider controller read from its
    environment; the Nebius entry keeps its own artifact copies (ADR-112). A GPU fleet may add
    the AWS CPU worker too, so CPU apps place beside GPU apps; with an agent_url it boots a
    stock or runtime-only image and downloads the pinned agent.
    """
    billing = {"increment_seconds": 1, "minimum_seconds": 60}
    no_gpu = {"type": "", "count": 0}
    store = artifact_store(nebius)
    gpu = bool(nebius.get("gpu"))
    if gpu and nebius.get("refusing"):
        raise ValueError("R7 requires exactly one GPU placement")
    if not gpu and aws is None:
        raise ValueError("CPU fleet requires its AWS worker image")
    catalog = {
        "profiles": [
            {
                "name": placement_name(nebius),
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
    if aws is not None and (not gpu or cpu_beside_gpu):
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
                    "control_url": aws.get("control_url", control_url),
                    "agent_path": "/opt/semaphore/sema-app",
                    "agent_sha256": agent_sha256,
                    "app_port": app_port,
                    "ingress_port": ingress_port,
                    "ice_udp_port": ice_udp_port,
                    "gpu": no_gpu,
                    "billing": billing,
                    "detailed_monitoring": True,
                    **({"prepared_runtime": True} if aws.get("prepared_runtime") else {}),
                    **({"agent_url": aws["agent_url"]} if aws.get("agent_url") else {}),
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
    return declare_cuda(catalog)


def declare_cuda(catalog):
    """Give each GPU profile the CUDA maximum its pinned driver supports (ADR-145/146).

    The value comes from the profile's pinned runtime (worker_images.placement_cuda), so a
    catalog never declares a driver fact its image does not have; a disagreement raises.
    """
    for profile in catalog["profiles"]:
        cuda = worker_images.placement_cuda(profile["config"], profile.get("cuda"))
        if cuda:
            profile["cuda"] = cuda
    return catalog


def profile_names(catalog):
    """The catalog's profile names, in the order the controller is given them."""
    return [p["name"] for p in catalog["profiles"]]


def placement_name(nebius):
    """The catalog name of the working Nebius placement."""
    gpu = nebius.get("gpu")
    return "nebius-" + gpu["type"].lower() if gpu else NEBIUS_PROFILE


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
        # ADR-150: the boot disk type bounds a cold start; absent keeps Network SSD.
        **({"disk_type": nebius["disk_type"]} if "disk_type" in nebius else {}),
        "service_account_id": nebius["worker_service_account"],
        "gpu": nebius.get("gpu", {"type": "", "count": 0}),
        **runtime,
        "billing": {"increment_seconds": 1, "minimum_seconds": 60},
        "control_url": control_url,
        "agent_path": "/opt/semaphore/sema-app",
        "agent_sha256": agent_sha256,
        # Permanent environments download the release agent at boot instead of baking it.
        **({"agent_url": nebius["agent_url"]} if nebius.get("agent_url") else {}),
        "app_port": app_port,
        "ingress_port": ingress_port,
        # ADR-117 rollout: only an explicit input sets it, so existing plans render unchanged.
        **({"serving_check": nebius["serving_check"]} if "serving_check" in nebius else {}),
        **({"private": True, "worker_path": "link"} if nebius.get("private") else {}),
        **gpu_supply(nebius),
    }


def gpu_supply(nebius):
    """The supply block a GPU placement's controller needs before it starts any worker.

    Since the provider-supply gate (pkg/directory/appdir allocator), a GPU profile without it
    never leaves "provider supply not ready" (M0 run s5-20261214-0317-8d36). The quota is the
    tenant's regional GPU allowance; one worker uses gpu.count units.
    """
    gpu = nebius.get("gpu") or {}
    if not gpu.get("type"):
        return {}
    if not re.fullmatch(TENANT_PATTERN, nebius.get("tenant") or ""):
        raise ValueError("a GPU placement requires its Nebius tenant for the supply check")
    quota = f"compute.instance.gpu.{gpu['type'].lower()}"
    return {
        "supply": {"tenant": nebius["tenant"], "quotas": [{"name": quota, "units": gpu["count"]}]}
    }


def gpu_runtime(nebius):
    """Refuse a GPU shape without the exact R7 runtime pin; never reinterpret it as CPU."""
    keys = {"gpu", "gpu_profile_path", "gpu_profile_sha256"}
    if not keys.intersection(nebius) and not nebius["platform"].startswith("gpu-"):
        return {}
    gpu = nebius.get("gpu") or {}
    gpu_type = gpu.get("type") if isinstance(gpu, dict) else None
    count = gpu.get("count") if isinstance(gpu, dict) else None
    if count == 1:
        # Up to the tenant's H100 quota of 8 one-GPU machines; prod sets its own limit.
        preset, caps = R7_GPU_PRESETS.get(gpu_type), tuple(range(1, 9))
    else:
        preset, caps = SET_GPU_PRESETS.get((gpu_type, count)), (1,)
    if (
        gpu != {"type": gpu_type, "count": count}
        or not isinstance(gpu_type, str)
        or type(count) is not int
        or preset != (nebius["platform"], nebius["preset"])
        or nebius["region"] != "eu-north1"
        or not re.fullmatch(r"/[A-Za-z0-9._/-]{1,255}", nebius.get("gpu_profile_path", ""))
        or not re.fullmatch(r"[0-9a-f]{64}", nebius.get("gpu_profile_sha256", ""))
        or type(nebius.get("cap")) is not int
        or nebius["cap"] not in caps
        or nebius.get("refusing") is not None
    ):
        raise ValueError(
            "Nebius requires a supported eu-north1 GPU shape (one GPU with cap one to eight, "
            "or a whole 8-GPU machine with cap one) and its pinned runtime profile"
        )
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
    private = nebius.get("private", False)
    rules = private_egress_rules(nebius) if private else None
    cidrs = gateway_cidrs(gateway_ips) if not private else []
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
        if private:
            for index, rule in enumerate(rules):
                cli(
                    "vpc",
                    "security-rule",
                    "create",
                    "--parent-id",
                    group,
                    "--name",
                    f"egress-{index}-{rule['purpose']}",
                    "--access",
                    "ALLOW",
                    "--protocol",
                    rule["protocol"],
                    "--egress-destination-cidrs",
                    ",".join(rule["cidrs"]),
                    "--egress-destination-ports",
                    str(rule["port"]),
                )
            return group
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


def private_egress_rules(nebius, *, allow_references=False):
    """Require an explicit frozen list of single-address destinations and ports."""
    rules = nebius.get("egress_allowlist")
    required = {"control-plane", "gateway-links", "registry", "object-storage", "dns", "metadata"}
    if nebius.get("worker_path") != "link" or not isinstance(rules, list) or not rules:
        raise ValueError("Private workers require link mode and an explicit egress allowlist")
    seen = set()
    for rule in rules:
        if not isinstance(rule, dict) or set(rule) != {"purpose", "protocol", "port", "cidrs"}:
            raise ValueError("Private egress rule fields differ from the frozen contract")
        purpose = rule["purpose"]
        port = rule["port"]
        protocol = rule["protocol"]
        if purpose not in required or protocol not in ("TCP", "UDP") or type(port) is not int:
            raise ValueError("Unsupported private egress purpose or transport")
        if purpose == "dns":
            valid = port == 53
        elif purpose == "metadata":
            valid = port == 80 and protocol == "TCP"
        elif purpose == "gateway-links":
            valid = 18444 <= port <= 18445 and protocol == "TCP"
        else:
            valid = port in (443, 8443) and protocol == "TCP"
        if not valid or not isinstance(rule["cidrs"], list) or not rule["cidrs"]:
            raise ValueError("Private egress requires a destination-scoped service port")
        for cidr in rule["cidrs"]:
            if (
                allow_references
                and cidr == "@" + purpose
                and purpose in {"gateway-links", "control-plane", "registry", "object-storage"}
            ):
                continue
            network = ipaddress.IPv4Network(cidr)
            if (
                network.prefixlen != 32
                or network.network_address.is_multicast
                or network.network_address.is_unspecified
                or network.network_address.is_loopback
            ):
                raise ValueError("Private egress must pin individual destination addresses")
            if purpose not in ("metadata", "dns") and not network.network_address.is_global:
                raise ValueError("Private egress cannot expose management or peer networks")
        seen.add(purpose)
    if seen != required:
        raise ValueError("Private egress omits a required runtime dependency")
    return rules


def resolve_private_egress(nebius, outputs, *, resolve=None):
    """Resolve only named run dependencies, once, before creating any worker policy.

    The frozen policy specifies purposes and ports. Applied outputs supply the
    new stack's addresses; DNS drift never expands an already created group.
    """
    if resolve is None:

        def resolve(host):
            return sorted(
                {
                    row[4][0]
                    for row in socket.getaddrinfo(host, None, socket.AF_INET, socket.SOCK_STREAM)
                }
            )

    rules = private_egress_rules(nebius, allow_references=True)
    origin = urlsplit(outputs["control_settings"].get("nebius_worker_origin", ""))
    if origin.scheme != "https" or not origin.hostname or origin.username or origin.password:
        raise ValueError("Private workers require the applied HTTPS control origin")
    control_port = origin.port or 443
    if control_port not in {r["port"] for r in rules if r["purpose"] == "control-plane"}:
        raise ValueError("Private policy omits the applied control port")
    listeners = outputs.get("worker_link_settings", {}).get("addresses", [])
    if not listeners:
        raise ValueError("Private workers require applied gateway listeners")
    ports = {int(address.rsplit(":", 1)[1]) for address in listeners}
    if not ports <= {r["port"] for r in rules if r["purpose"] == "gateway-links"}:
        raise ValueError("Private policy omits an applied gateway listener port")
    store = artifact_store(nebius)
    hosts = {
        "control-plane": [origin.hostname],
        "registry": [f"cr.{nebius['region']}.nebius.cloud"],
        "object-storage": [
            f"storage.{store['region']}.nebius.cloud",
            f"{store['bucket']}.storage.{store['region']}.nebius.cloud",
        ],
    }
    resolved = []
    for rule in rules:
        cidrs = set()
        for cidr in rule["cidrs"]:
            if not cidr.startswith("@"):
                cidrs.add(cidr)
                continue
            purpose = rule["purpose"]
            if purpose == "gateway-links":
                ips = outputs.get("worker_link_settings", {}).get("destination_ips", [])
            else:
                names = hosts[purpose]
                if not all(names):
                    raise ValueError("Applied worker control origin is missing")
                ips = [ip for name in names for ip in resolve(name)]
            if not ips:
                raise ValueError(f"No applied destinations for {purpose}")
            cidrs.update(str(ipaddress.IPv4Address(ip)) + "/32" for ip in ips)
        resolved.append({**rule, "cidrs": sorted(cidrs)})
    result = {**nebius, "egress_allowlist": resolved}
    private_egress_rules(result)
    return result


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


def worker_boot_events(records):
    """Project serial records onto a small credential-free set of boot observations."""
    events = {}
    for record in records:
        if not isinstance(record, dict):
            continue
        line = record.get("line") or record.get("message") or record.get("msg") or ""
        if not isinstance(line, str):
            continue
        if "Failed at merging in cloud config part" in line:
            events["cloud-config-rejected"] = None
        if re.search(r"Cloud-init .* finished at", line):
            events["cloud-init-finished"] = None
        if "semaphore worker bootstrap: started" in line:
            events["bootstrap-started"] = None
        if re.search(r"/run/semaphore/worker-bootstrap: Permission denied\b", line):
            events["bootstrap-invocation-denied"] = None
        if "semaphore worker bootstrap: failed" in line:
            events["bootstrap-failed"] = None
        if "worker claim refused; retrying" in line:
            events["claim-retrying"] = None
        if match := re.search(
            r"worker boot stage.*\bstage=(runtime-verify|http-client|enroll|claim|join|heartbeat)\b"
            r".*\bstatus=(started|ok|failed)\b",
            line,
        ):
            events[f"{match[1]}-{match[2]}"] = None
    return list(events)


def worker_evidence(cli, *, nebius, run_id, state):
    """Read-only worker state, including the outcome of asynchronous VM creates.

    A create can be accepted and later fail before boot. Read the operation history
    while the inventory still identifies the instance, even if its logs are empty.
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
    evidence["instance_operations"] = operations = {}
    evidence["serial_console"] = consoles = {}
    evidence["boot_events"] = boot = {}
    for item in items:
        instance_id = item["metadata"]["id"]
        try:
            history = cli(
                "compute",
                "instance",
                "operation",
                "list",
                "--resource-id",
                instance_id,
                "--all",
                timeout=30,
            )
            operations[instance_id] = history.get("operations", [])
            if history.get("next_page_token"):
                evidence["errors"].append(f"instance {instance_id}: incomplete operation history")
        except Exception as error:
            evidence["errors"].append(f"instance {instance_id} operations: {str(error)[-200:]}")
        try:
            console = cli(
                "compute",
                "instance",
                "logs",
                "--id",
                instance_id,
                "--project-id",
                nebius["project"],
                "--limit",
                "4000",
                timeout=30,
            )
            if isinstance(console, list):
                boot[instance_id] = worker_boot_events(console)
            else:
                consoles[instance_id] = str(console)[-4000:]
        except Exception as error:
            consoles[instance_id] = f"unavailable: {str(error)[-200:]}"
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
    worker_origin = control.get("nebius_worker_origin")
    if not worker_origin and not nebius.get("gpu"):
        worker_origin = control["api_origin"]
    if not worker_origin:
        raise ValueError("GPU staging is missing the dedicated Nebius worker origin")
    state = {}
    if nebius.get("private"):
        nebius = resolve_private_egress(nebius, outputs)
        state["resolved_egress_allowlist"] = nebius["egress_allowlist"]
        save_state(state)
    state["group"] = create_run_worker_group(
        cli, nebius=nebius, run_id=inputs["run_id"], gateway_ips=[control["egress_ip"]]
    )
    save_state(state)
    key = create_run_access_key(cli, nebius=nebius, run_id=inputs["run_id"], expires_at=expires_at)
    state["access_key"] = key["id"]
    save_state(state)
    # A GPU fleet adds AWS CPU workers only when the inputs name a stock-image CPU worker.
    cpu = inputs.get("aws_cpu_worker")
    catalog = fleet_catalog(
        aws=None
        if nebius.get("gpu") and not cpu
        else {
            "region": inputs["region"],
            "zone": control["worker_zone"],
            "account": inputs["account_id"],
            "image": cpu["image"] if cpu else outputs["worker_ami"],
            "instance_type": inputs["worker_instance_type"],
            "subnet": control["worker_subnet"],
            "vpc": control["worker_vpc"],
            "instance_profile": control["worker_profile"],
            "security_group": control["worker_group"],
            "price_micros": cpu["price_micros"] if cpu else inputs["worker_hourly_cost_micros"],
            "control_url": control["api_origin"],
            "cap": cpu.get("cap", AWS_CAP) if cpu else AWS_CAP,
            **({"prepared_runtime": True} if cpu and cpu.get("prepared_runtime") else {}),
            **({"agent_url": cpu["agent_url"]} if cpu and cpu.get("agent_url") else {}),
        },
        nebius={**nebius, "security_group": state["group"]},
        control_url=worker_origin,
        agent_sha256=inputs["agent_sha256"],
        app_port=inputs["worker_app_port"],
        ingress_port=control["worker_port"],
        ice_udp_port=relay["worker_ice_port"],
        cpu_beside_gpu=bool(cpu),
    )
    secret = runtime_secret(
        service_account=service_account,
        launch_key=secrets.token_hex(32),
        access_key=key,
    )
    return {"catalog": catalog, "secret": secret}


# -- freeze -----------------------------------------------------------------------------------

TENANT_PATTERN = r"tenant-[a-z0-9]{12,40}"
MIXED_FLEET_ENV = "SEMA_STAGING_MIXED_FLEET"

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
# The prepared worker's --serving-check modes (ADR-117); pkg/directory/appdir/serving_set.go.
SERVING_CHECKS = {"directory", "local"}
# Boot disk types (pkg/provider/nebiusprov/boot_disk.go, ADR-150). The NVMe-backed types are
# sized in 93 GiB allocation units.
DISK_TYPES = {"network_ssd", "network_ssd_non_replicated", "network_ssd_io_m3"}
NVME_DISK_UNIT_GIB = 93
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
        set(nebius)
        - {
            "refusing",
            "store",
            "gpu",
            "gpu_profile_path",
            "gpu_profile_sha256",
            "serving_check",
            "disk_type",
            "private",
            "worker_path",
            "egress_allowlist",
            "tenant",
        }
        != expected
    ):
        raise ValueError(f"Nebius inputs must be exactly {sorted(expected)} (and refusing, store)")
    if "tenant" in nebius and not re.fullmatch(TENANT_PATTERN, str(nebius["tenant"])):
        raise ValueError("Nebius tenant must be a tenant ID")
    if "private" in nebius and type(nebius["private"]) is not bool:
        raise ValueError("Nebius private must be boolean")
    if nebius.get("private"):
        private_egress_rules(nebius, allow_references=True)
    elif "egress_allowlist" in nebius or "worker_path" in nebius:
        raise ValueError("Explicit private networking controls require private=true")
    if "serving_check" in nebius and not (
        isinstance(nebius["serving_check"], str) and nebius["serving_check"] in SERVING_CHECKS
    ):
        raise ValueError(f"Nebius serving_check must be one of {sorted(SERVING_CHECKS)}")
    validate_disk(nebius)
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


def validate_disk(nebius):
    """Refuse an unknown boot disk type, or an NVMe-backed one off its 93 GiB unit."""
    if "disk_type" not in nebius:
        return
    kind = nebius["disk_type"]
    if not isinstance(kind, str) or kind not in DISK_TYPES:
        raise ValueError(f"Nebius disk_type must be one of {sorted(DISK_TYPES)}")
    size = nebius.get("disk_gib")
    if kind != "network_ssd" and (type(size) is not int or size % NVME_DISK_UNIT_GIB):
        raise ValueError(f"a {kind} boot disk must be a multiple of {NVME_DISK_UNIT_GIB} GiB")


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
        gpu = {placement_name(nebius): table[NEBIUS_PROFILE]}
        # A GPU fleet that also runs the AWS CPU placement (M0 on s5-20261214-0317-8d36 added
        # it live) must count it, or every app is clamped to the GPU cap and CM-07's
        # replacement never has room.
        if os.environ.get(MIXED_FLEET_ENV) == "1":
            gpu[AWS_PROFILE] = table[AWS_PROFILE]
        return gpu
    if nebius.get("refusing"):
        table[REFUSING_PROFILE] = {
            "provider": "nebius",
            "price": max(1, min(aws_price, nebius["price_micros"]) - 1),
            "cap": 1,
            "refusing": True,
        }
    return table
