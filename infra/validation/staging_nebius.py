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
import subprocess
from datetime import datetime
from pathlib import Path

AWS_PROFILE = "aws-cpu"
NEBIUS_PROFILE = "nebius-cpu"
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
    result = subprocess.run(
        [str(CLI), *args, "--format", "json"],
        capture_output=True,
        text=True,
        timeout=timeout,
    )
    if result.returncode:
        text = result.stderr.strip()
        if re.search(r"not ?found|NotFound|NOT_FOUND", text):
            raise NebiusNotFound(text[-300:])
        # The CLI's error never carries a secret; keep only its tail.
        raise RuntimeError(f"nebius {' '.join(args[:3])} failed: {text[-400:]}")
    return json.loads(result.stdout or "{}")


# -- catalog --------------------------------------------------------------------------------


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
    return {
        "profiles": [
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
            {
                "name": NEBIUS_PROFILE,
                "provider": "nebius",
                "pricing": {"instance_micros_per_hour": nebius["price_micros"]},
                "max_allocations": nebius["cap"],
                "artifacts": {
                    "endpoint": f"https://storage.{nebius['region']}.nebius.cloud",
                    "region": nebius["region"],
                    "bucket": nebius["bucket"],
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


def nebius_worker_profile(nebius, *, control_url, agent_sha256, app_port, ingress_port):
    """The Nebius catalog entry's config; the API reads it alone to verify Nebius workers."""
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
        "gpu": {"type": "", "count": 0},
        "billing": {"increment_seconds": 1, "minimum_seconds": 60},
        "control_url": control_url,
        "agent_path": "/opt/semaphore/sema-app",
        "agent_sha256": agent_sha256,
        "app_port": app_port,
        "ingress_port": ingress_port,
    }


# -- per-run access key ---------------------------------------------------------------------


def create_run_access_key(cli, *, nebius, run_id, expires_at: datetime):
    """Create the run's object-store key for the controller's service account.

    It expires at the run's deadline, so a run that never reaches teardown still loses it.
    Returns its ID, access key ID and secret (kept in memory, delivered by SSM SecureString).
    """
    answer = cli(
        "iam",
        "v2",
        "access-key",
        "create",
        "--parent-id",
        nebius["project"],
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
        rules = cli("vpc", "security-rule", "list", "--parent-id", group).get("items", [])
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
