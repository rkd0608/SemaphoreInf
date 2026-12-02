"""Plan-23 in-region load client: add it to a kept staging stack, and remove it again.

Fairness rule 1 (plan 23 section 6): the load client is a cloud instance in the serving
region, never the operator's Mac. The client is its own Terraform root
(infra/terraform/bench-client) because the staging root is pinned by the frozen plan; its
inputs are read from the kept stack's live state. Staging teardown calls down() first, so
the stack's VPC is never blocked by the client's security group.

The client leaves through the stack's NAT, so the public API edge and the raw container each
admit that one address; nothing here admits the operator's network.
"""

from __future__ import annotations

import hashlib
import json
import shutil
import subprocess
import time
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
MODULE = ROOT / "infra/terraform/bench-client"
STATE_FILE = "bench-client.json"
RAW_RULE_NAME = "echo-ingress-bench-client"
RAW_PORT = 8765
ONLINE_TIMEOUT_S = 600


class Shell:
    """Commands with the caller's credentials; a nonzero exit raises with a bounded tail."""

    def run(self, argv: list[str], *, cwd: Path | None = None, timeout: int = 1800) -> str:
        """Run one command and return its standard output."""
        result = subprocess.run(argv, cwd=cwd, capture_output=True, text=True, timeout=timeout)
        if result.returncode:
            tail = (result.stderr or result.stdout).strip()[-600:]
            raise RuntimeError(f"{Path(argv[0]).name} {' '.join(argv[1:3])} failed: {tail}")
        return result.stdout


def staging_facts(show: dict, tfvars: dict) -> dict:
    """The kept stack's VPC, subnet, groups, bucket and NAT, from `terraform show -json`."""
    resources = {
        (row["address"]): row["values"]
        for row in show.get("values", {}).get("root_module", {}).get("resources", [])
    }

    def value(address, key):
        if address not in resources:
            raise ValueError(f"the kept stack has no {address}; is it fully applied?")
        return resources[address][key]

    return {
        "region": tfvars["region"],
        "account_id": tfvars["account_id"],
        "run_id": tfvars["run_id"],
        "vpc_id": value("aws_vpc.staging", "id"),
        "subnet_id": value("aws_subnet.services[0]", "id"),
        "endpoints_security_group_id": value("aws_security_group.endpoints", "id"),
        "public_edge_security_group_id": value('aws_security_group.edge["public"]', "id"),
        "artifact_bucket": value("aws_s3_bucket.artifacts", "id"),
        "nat_cidr": f"{value('aws_eip.nat', 'public_ip')}/32",
        # Inside the VPC a private zone maps api_hostname to the INTERNAL balancer (no session
        # routes, client not admitted); the client pins the name to the public one instead.
        "public_edge_dns": value('aws_lb.api["public"]', "dns_name"),
        "api_hostname": tfvars["api_hostname"],
        "ami": tfvars["relay_ami"],
    }


def client_dir(work: Path) -> Path:
    """Where the client's Terraform copy and state live, beside the staging state."""
    return work / "terraform" / "bench-client"


def recorded(work: Path) -> dict | None:
    """The client this work directory created, or None."""
    path = work / STATE_FILE
    return json.loads(path.read_text()) if path.exists() else None


def terraform(shell: Shell, directory: Path, *args: str, timeout: int = 1800) -> str:
    """Terraform in directory, with its plugins/state kept there."""
    return shell.run(["terraform", f"-chdir={directory}", *args, "-no-color"], timeout=timeout)


def up(
    work: Path,
    binary: Path,
    raw_group: str | None,
    *,
    raw_endpoint: str | None = None,
    raw_ca: str | None = None,
    shell=None,
    nebius=None,
) -> dict:
    """Create the client on the kept stack in work; admit it on the raw container; stage the CLI.

    Idempotent: a second call re-applies the same configuration and re-checks every step.
    """
    shell = shell or Shell()
    staging = work / "terraform" / "staging"
    facts = staging_facts(
        json.loads(terraform(shell, staging, "show", "-json")),
        json.loads((staging / "w0.tfvars.json").read_text()),
    )
    directory = client_dir(work)
    directory.mkdir(parents=True, exist_ok=True)
    for name in ("main.tf", "variables.tf", ".terraform.lock.hcl"):
        shutil.copy2(MODULE / name, directory / name)
    variables = {k: v for k, v in facts.items() if k not in ("public_edge_dns", "api_hostname")}
    (directory / "client.tfvars.json").write_text(json.dumps(variables, indent=2))
    terraform(shell, directory, "init", "-input=false", "-lockfile=readonly")
    terraform(
        shell, directory, "apply", "-input=false", "-auto-approve", "-var-file=client.tfvars.json"
    )
    outputs = json.loads(terraform(shell, directory, "output", "-json"))
    client = {
        "instance_id": outputs["instance_id"]["value"],
        "security_group_id": outputs["security_group_id"]["value"],
        "bucket": facts["artifact_bucket"],
        "region": facts["region"],
        "nat_cidr": facts["nat_cidr"],
        "binary_key": "bench/sema-app",
        "load_binary_sha256": hashlib.sha256(Path(binary).read_bytes()).hexdigest()
        if Path(binary).is_file()
        else None,
        "public_edge_dns": facts["public_edge_dns"],
        "api_hostname": facts["api_hostname"],
        "raw_group": raw_group,
        # The direct arm's live target and the certificate the client must trust for it.
        "raw_endpoint": raw_endpoint,
        "raw_ca": raw_ca,
    }
    # Recorded before anything else can fail, so down() always finds what exists.
    (work / STATE_FILE).write_text(json.dumps(client, indent=2))
    aws = ["aws", "--region", facts["region"], "--output", "json"]
    shell.run(
        [
            *aws,
            "s3",
            "cp",
            "--only-show-errors",
            str(binary),
            f"s3://{client['bucket']}/{client['binary_key']}",
        ]
    )
    if raw_group:
        admit_on_raw_container(nebius or nebius_cli, raw_group, facts["nat_cidr"])
    wait_online(shell, aws, client["instance_id"])
    return client


def nebius_cli(*args: str) -> dict:
    """The operator's signed-in Nebius CLI, JSON out."""
    result = subprocess.run(
        [str(Path.home() / ".local/bin/nebius"), *args, "--format", "json"],
        capture_output=True,
        text=True,
        timeout=300,
    )
    if result.returncode:
        raise RuntimeError(f"nebius {' '.join(args[:3])} failed: {result.stderr.strip()[-400:]}")
    return json.loads(result.stdout or "{}")


def raw_rules(nebius, group: str) -> list[dict]:
    """Every security rule in the raw container's group (one page is all the group has)."""
    answer = nebius("vpc", "security-rule", "list", "--parent-id", group, "--all")
    if answer.get("next_page_token"):
        raise RuntimeError("Raw-control security-rule inventory is incomplete")
    return answer.get("items", [])


def admit_on_raw_container(nebius, group: str, cidr: str) -> None:
    """Let the client's NAT address reach the raw echo port, once."""
    for rule in raw_rules(nebius, group):
        if rule["metadata"].get("name") == RAW_RULE_NAME:
            sources = rule["spec"].get("ingress", {}).get("source_cidrs", [])
            if sources == [cidr]:
                return
            nebius("vpc", "security-rule", "delete", "--id", rule["metadata"]["id"])
    nebius(
        "vpc",
        "security-rule",
        "create",
        "--parent-id",
        group,
        "--name",
        RAW_RULE_NAME,
        "--access",
        "ALLOW",
        "--protocol",
        "TCP",
        "--ingress-source-cidrs",
        cidr,
        "--ingress-destination-ports",
        str(RAW_PORT),
    )


def wait_online(
    shell: Shell, aws: list[str], instance: str, *, sleep=time.sleep, clock=time.monotonic
):
    """Wait until Systems Manager can run commands on the client."""
    deadline = clock() + ONLINE_TIMEOUT_S
    filters = json.dumps([{"Key": "InstanceIds", "Values": [instance]}])
    while True:
        answer = json.loads(
            shell.run([*aws, "ssm", "describe-instance-information", "--filters", filters])
        )
        rows = answer.get("InstanceInformationList", [])
        if rows and rows[0].get("PingStatus") == "Online":
            return
        if clock() > deadline:
            raise TimeoutError(f"bench client {instance} never came online in Systems Manager")
        sleep(10)


def down(work: Path, *, shell=None, nebius=None) -> list[str]:
    """Destroy the client and its raw-container rule; return errors (empty when gone)."""
    client, directory = recorded(work), client_dir(work)
    if client is None and not directory.exists():
        return []
    shell = shell or Shell()
    errors = []
    groups = (
        (client.get("raw_groups") or ([client["raw_group"]] if client.get("raw_group") else []))
        if client
        else []
    )
    for group in groups:
        try:
            for rule in raw_rules(nebius or nebius_cli, group):
                if rule["metadata"].get("name") == RAW_RULE_NAME:
                    (nebius or nebius_cli)(
                        "vpc", "security-rule", "delete", "--id", rule["metadata"]["id"]
                    )
        except RuntimeError as error:
            if "not found" not in str(error).lower() and "NotFound" not in str(error):
                errors.append(f"raw container rule: {str(error)[-200:]}")
    if directory.exists():
        try:
            # Idempotent, and repairs a cache-linked plugin dir in a fresh teardown process.
            terraform(shell, directory, "init", "-input=false", "-lockfile=readonly")
            if not terraform(shell, directory, "state", "list").split():
                directory = None  # nothing was ever created (init or first apply failed)
        except RuntimeError as error:
            errors.append(f"bench client init: {str(error)[-300:]}")
            directory = None
    if directory is not None and directory.exists():
        try:
            terraform(
                shell,
                directory,
                "destroy",
                "-input=false",
                "-auto-approve",
                "-var-file=client.tfvars.json",
            )
            left = terraform(shell, directory, "state", "list").split()
            if left:
                errors.append(f"bench client resources left in state: {left}")
        except RuntimeError as error:
            errors.append(f"bench client destroy: {str(error)[-300:]}")
    if not errors and client is not None:
        (work / STATE_FILE).unlink()
    return errors
