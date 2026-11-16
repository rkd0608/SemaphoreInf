"""Resolve read-only AWS inputs and freeze an executable W0 packet."""

import argparse
import ipaddress
import json
import os
import re
import secrets
from datetime import UTC, datetime
from pathlib import Path

from ec2_run import ROOT, Shell, plan_digest
from staging_boot import digest
from staging_w0 import temporary_aws_session, validate


def freeze(config: dict, assets: Path, *, subject: str, operator_cidr: str, cloud) -> dict:
    """Pin the release and choose a supported AWS topology without mutations."""
    if not subject or any(c in subject for c in "\r\n\0"):
        raise ValueError("supply the Auth0 test user's exact user_id")
    network = ipaddress.IPv4Network(operator_cidr)
    region, account = config["region"], config["account_id"]
    if region != "us-east-1":
        raise ValueError("this rehearsal packet uses the supplied us-east-1 staging region")

    def aws(*args):
        return json.loads(
            cloud.run(["aws", "--region", region, "--output", "json", *args], timeout=45)
        )

    if aws("sts", "get-caller-identity")["Account"] != account:
        raise ValueError("temporary AWS credentials point to the wrong account")
    # Four control-plane instances, TURN, and one builder or fixture worker.
    # Each t3.small uses 2 vCPUs.
    required_vcpus = 12
    quota = aws(
        "service-quotas",
        "get-service-quota",
        "--service-code",
        "ec2",
        "--quota-code",
        "L-1216C47A",
    )["Quota"]["Value"]
    if quota < required_vcpus:
        raise ValueError(
            f"W0 requires {required_vcpus} Standard On-Demand EC2 vCPUs in {region}; "
            f"the applied quota is {quota:g}"
        )
    zones = {
        item["ZoneName"]
        for item in aws(
            "ec2",
            "describe-availability-zones",
            "--filters",
            "Name=state,Values=available",
            "Name=zone-type,Values=availability-zone",
        )["AvailabilityZones"]
    }
    database_class = "db.t4g.medium"
    database = aws(
        "rds",
        "describe-orderable-db-instance-options",
        "--engine",
        "postgres",
        "--db-instance-class",
        database_class,
    )["OrderableDBInstanceOptions"]
    choices = []
    for option in database:
        match = re.fullmatch(r"17\.(\d+)", option["EngineVersion"])
        eligible = sorted(zones & {item["Name"] for item in option["AvailabilityZones"]})
        if (
            match
            and len(eligible) >= 2
            and option["MultiAZCapable"]
            and option["StorageType"] == "gp3"
            and option["SupportsStorageEncryption"]
        ):
            choices.append((int(match[1]), eligible[:2]))
    if not choices:
        raise ValueError("no Multi-AZ PostgreSQL 17 option was found in two available zones")
    minor, selected_zones = max(choices)
    ami = aws(
        "ssm",
        "get-parameter",
        "--name",
        "/aws/service/ami-amazon-linux-latest/al2023-ami-kernel-default-x86_64",
    )["Parameter"]["Value"]
    run_id = f"w0-{datetime.now(UTC):%Y%m%d-%H%M}-{secrets.token_hex(2)}"
    release = json.loads((assets / "release.json").read_text())
    deployed_sources = (
        "infra/terraform/staging",
        "infra/terraform/modules/staging-turn",
        "infra/staging",
        "infra/worker-ami",
        "infra/migrations",
    )
    paths = {
        path
        for area in deployed_sources
        for path in (ROOT / area).iterdir()
        if path.is_file()
        and (path.suffix in (".tf", ".sql", ".sh") or path.name == ".terraform.lock.hcl")
    }
    paths.update(
        ROOT / "infra/validation" / name
        for name in (
            "staging_w0.py",
            "staging_boot.py",
            "staging_evidence.py",
            "ec2_run.py",
        )
    )
    tf = {
        "run_id": run_id,
        "region": region,
        "account_id": account,
        "availability_zones": selected_zones,
        "operator_cidr": str(network),
        "public_zone_id": config["public_zone_id"],
        "turn_hostname": config["turn_hostname"],
        "api_hostname": config["api_hostname"],
        "relay_ami": ami,
        "relay_instance_type": "t3.small",
        "service_instance_type": "t3.small",
        "postgres_instance_class": database_class,
        "postgres_version": f"17.{minor}",
        "worker_ice_port": 50000,
        "worker_ingress_port": 18443,
        "turn_ports": {"first": 45000, "last": 45007},
    }
    inputs = {
        "run_id": run_id,
        "region": region,
        "account_id": account,
        "terraform": tf,
        "oidc_issuer": config["oidc_issuer"],
        "oidc_client_id": config["oidc_client_id"],
        "oidc_pilot_subjects": [subject],
        "worker_app_port": 18080,
        "worker_instance_type": "t3.small",
        "browser_executable": config["browser_executable"],
        "worker_hourly_cost_micros": 20800,
    }
    for name, path in release["files"].items():
        inputs[f"{name}_sha256"] = release["artifacts"][path]
    plan = {
        **release,
        "kind": "aws-staging-w0",
        "max_wall_clock_s": 3 * 3600,
        "inputs": inputs,
        "sources": {str(path.relative_to(ROOT)): digest(path) for path in sorted(paths)},
    }
    plan["plan_sha256"] = plan_digest(plan)
    validate(plan, assets)
    return plan


def main():
    """Write a credential-free frozen plan using the terminal's temporary AWS session."""
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--config", type=Path, required=True)
    parser.add_argument("--artifacts", type=Path, required=True)
    parser.add_argument("--auth0-subject", required=True)
    parser.add_argument("--operator-cidr", required=True)
    parser.add_argument("--out", type=Path, required=True)
    args = parser.parse_args()
    if not temporary_aws_session():
        parser.error("load temporary AWS credentials in this terminal first")
    plan = freeze(
        json.loads(args.config.read_text()),
        args.artifacts.resolve(),
        subject=args.auth0_subject,
        operator_cidr=args.operator_cidr,
        cloud=Shell(),
    )
    fd = os.open(args.out, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600)
    with os.fdopen(fd, "w") as output:
        json.dump(plan, output, indent=2)
        output.write("\n")
    print(f"Frozen W0 packet {plan['plan_sha256']} at {args.out}")


if __name__ == "__main__":
    main()
