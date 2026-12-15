"""Resolve read-only AWS inputs and freeze an executable W0 packet."""

import argparse
import ipaddress
import json
import os
import re
import secrets
from datetime import UTC, datetime
from pathlib import Path

import staging_nebius
from ec2_run import ROOT, Shell, plan_digest
from r7_authorization import budget as r7_budget
from staging_boot import digest
from staging_capacity import capacity_args, resolve
from staging_database import database_contract
from staging_w0 import temporary_aws_session, validate

DEFAULT_DATABASE_CLASS = "db.t4g.medium"
DATABASE_CLASS = re.compile(r"db\.[a-z0-9]{2,8}\.[a-z0-9]{4,10}")


def freeze(
    config: dict,
    assets: Path,
    *,
    subject: str,
    operator_cidr: str,
    cloud,
    worker_hourly_cost_micros=None,
    suite=False,
    nebius=None,
    nebius_cli=None,
    r7_preflight=None,
    capacity_experiment=None,
    **capacity_options,
) -> dict:
    """Pin the release and choose a supported AWS topology without mutations.

    A suite packet (Plan 20 phase 5) runs the load harness's workloads on several CPU workers
    at once (window w1) and pins the harness sources; a W0 packet runs its two fixtures.
    """
    if not subject or any(c in subject for c in "\r\n\0"):
        raise ValueError("supply the Auth0 test user's exact user_id")
    if "plan31_m0" in config and type(config["plan31_m0"]) is not bool:
        raise ValueError("plan31_m0 must be boolean")
    m0 = config.get("plan31_m0") is True
    if m0 and not suite:
        raise ValueError("Plan 31 M0 requires a suite packet")
    network = ipaddress.IPv4Network(operator_cidr)
    region, account = config["region"], config["account_id"]
    if not isinstance(region, str) or not region:
        raise ValueError("supply the staging region in the config")
    gpu_type = ((nebius or {}).get("gpu") or {}).get("type", "L40S")
    capacity = resolve(window="w1" if suite else "w0", nebius_gpu_type=gpu_type, **capacity_options)
    topology = config.get("topology") or {}
    database = None
    if m0 or "database" in topology:
        database = database_contract(
            topology.get("database"),
            topology.get("database_class"),
            capacity["gateway_count"],
            config.get("capacity_wakeups", False),
        )
    if bool(capacity.get("nebius_gpu")) != bool(nebius and nebius.get("gpu")):
        if capacity.get("nebius_gpu") or (nebius and nebius.get("gpu")):
            raise ValueError("R7 GPU capacity and the Nebius GPU profile must be selected together")
    if capacity.get("nebius_gpu") and nebius.get("cap") != capacity["peak_worker_count"]:
        raise ValueError("Nebius profile cap must match the explicit GPU worker count")
    if worker_hourly_cost_micros is None and capacity["worker_instance_type"] == "t3.small":
        worker_hourly_cost_micros = 20800
    if type(worker_hourly_cost_micros) is not int or worker_hourly_cost_micros <= 0:
        raise ValueError("supply a positive hourly price in micros for the selected worker")

    def aws(*args):
        return json.loads(
            cloud.run(["aws", "--region", region, "--output", "json", *args], timeout=45)
        )

    if aws("sts", "get-caller-identity")["Account"] != account:
        raise ValueError("temporary AWS credentials point to the wrong account")
    required_vcpus = capacity["required_standard_vcpus"]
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
    service_type = capacity["service_instance_type"]
    build_worker_ami = capacity.get("build_worker_ami", True)
    primary_types = {service_type, capacity["relay_instance_type"]}
    if build_worker_ami:
        primary_types.update((capacity["builder_instance_type"], capacity["worker_instance_type"]))
    offerings = aws(
        "ec2",
        "describe-instance-type-offerings",
        "--location-type",
        "availability-zone",
        "--filters",
        f"Name=instance-type,Values={','.join(sorted(primary_types))}",
    )["InstanceTypeOfferings"]
    by_zone = {
        zone: {item["InstanceType"] for item in offerings if item["Location"] == zone}
        for zone in zones
    }
    # Plan 25 D6 / plan 23 rule 4: a benchmark config names a non-burstable class; the default
    # keeps earlier plans' pins unchanged.
    database_class = (config.get("topology") or {}).get("database_class", DEFAULT_DATABASE_CLASS)
    if not isinstance(database_class, str) or not DATABASE_CLASS.fullmatch(database_class):
        raise ValueError("topology.database_class must be an RDS class such as db.m6i.large")
    database_options = aws(
        "rds",
        "describe-orderable-db-instance-options",
        "--engine",
        "postgres",
        "--db-instance-class",
        database_class,
    )["OrderableDBInstanceOptions"]
    choices = []
    for option in database_options:
        match = re.fullmatch(r"17\.(\d+)", option["EngineVersion"])
        eligible = sorted(zones & {item["Name"] for item in option["AvailabilityZones"]})
        if (
            match
            and option["MultiAZCapable"]
            and option["StorageType"] == "gp3"
            and option["SupportsStorageEncryption"]
        ):
            for primary in eligible:
                if not primary_types <= by_zone[primary]:
                    continue
                for secondary in eligible:
                    if secondary != primary and (
                        capacity["gateway_count"] == 1 or service_type in by_zone[secondary]
                    ):
                        choices.append((int(match[1]), [primary, secondary]))
    if not choices:
        raise ValueError("no zone pair offers the selected EC2 types and Multi-AZ PostgreSQL 17")
    minor, selected_zones = min(choices, key=lambda entry: (-entry[0], entry[1]))
    ami = aws(
        "ssm",
        "get-parameter",
        "--name",
        "/aws/service/ami-amazon-linux-latest/al2023-ami-kernel-default-x86_64",
    )["Parameter"]["Value"]
    prefix = "s5" if suite else "w0"
    run_id = f"{prefix}-{datetime.now(UTC):%Y%m%d-%H%M}-{secrets.token_hex(2)}"
    release = json.loads((assets / "release.json").read_text())
    deployed_sources = (
        "infra/terraform/staging",
        "infra/terraform/modules/staging-turn",
        "infra/staging",
        "infra/worker-ami",
        "infra/build-ami",
        "infra/terraform/modules/remote-build-network",
        "infra/migrations",
    )
    paths = {
        path
        for area in deployed_sources
        for path in (ROOT / area).iterdir()
        if path.is_file()
        and (
            path.suffix in (".tf", ".sql", ".sh", ".service") or path.name == ".terraform.lock.hcl"
        )
    }
    paths.update(
        ROOT / "infra/validation" / name
        for name in (
            "staging_w0.py",
            "staging_boot.py",
            "staging_capacity.py",
            "staging_evidence.py",
            "staging_nebius.py",
            "staging_database.py",
            "remote_build_prepare.py",
            "llm_fixture.py",
            "r7_authorization.py",
            "ec2_run.py",
        )
    )
    if suite:
        paths.add(ROOT / "infra/validation/bench_client.py")
        paths.update(
            path
            for path in (ROOT / "infra/terraform/bench-client").iterdir()
            if path.suffix == ".tf" or path.name == ".terraform.lock.hcl"
        )
        paths.add(ROOT / "infra/validation/rds_failover_evidence.py")
        paths.update(
            path
            for path in (ROOT / "infra/localstack").iterdir()
            if path.suffix == ".py" or path.name == "operator.sh"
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
        **({"nebius_worker_ingress": True} if capacity.get("nebius_gpu") else {}),
        **({"worker_links": True} if (nebius or {}).get("private") else {}),
        **({"build_worker_ami": False} if not build_worker_ami else {}),
        **{
            key: capacity[key]
            for key in (
                "relay_instance_type",
                "service_instance_type",
                "builder_instance_type",
                "gateway_count",
            )
        },
        "postgres_instance_class": database_class,
        **(
            {"postgres_diagnostics": True, "postgres_max_connections": database["max_connections"]}
            if database
            else {}
        ),
        "postgres_version": f"17.{minor}",
        "worker_ice_port": 50000,
        "worker_ingress_port": 18443,
        "turn_ports": {"first": 45000, "last": 45007},
    }
    if config.get("console_hostname"):
        console = config["console_hostname"]
        if not re.fullmatch(r"[a-z0-9.-]+", console) or console == config["api_hostname"]:
            raise ValueError(
                "console_hostname must be a lowercase hostname other than api_hostname"
            )
        tf["console_hostname"] = console
    if "central_service_logs" in config:
        if type(config["central_service_logs"]) is not bool:
            raise ValueError("central_service_logs must be boolean")
        tf["central_service_logs"] = config["central_service_logs"]
    inputs = {
        "run_id": run_id,
        "region": region,
        "account_id": account,
        "terraform": tf,
        "oidc_issuer": config["oidc_issuer"],
        "oidc_client_id": config["oidc_client_id"],
        "oidc_pilot_subjects": [subject],
        "worker_app_port": 18080,
        "worker_instance_type": capacity["worker_instance_type"],
        "capacity": capacity,
        **({"database": database} if database else {}),
        "applied_standard_vcpu_quota": quota,
        "browser_executable": config["browser_executable"],
        "worker_hourly_cost_micros": worker_hourly_cost_micros,
    }
    if "oidc_connections" in config:
        connections = config["oidc_connections"]
        if not (
            type(connections) is dict
            and 0 < len(connections) <= 8
            and all(type(k) is str and type(v) is str and k and v for k, v in connections.items())
        ):
            raise ValueError("oidc_connections must map provider names to connection names")
        inputs["oidc_connections"] = dict(connections)
    if "oidc_open_signup" in config:
        # Anyone who signs up may create an organization (user decision 2026-12-02).
        if type(config["oidc_open_signup"]) is not bool:
            raise ValueError("oidc_open_signup must be true or false")
        inputs["oidc_open_signup"] = config["oidc_open_signup"]
    if "admission_mode" in config:
        if config["admission_mode"] not in ("go", "function"):
            raise ValueError("admission_mode must be go or function")
        inputs["admission_mode"] = config["admission_mode"]
    if "capacity_wakeups" in config:
        if type(config["capacity_wakeups"]) is not bool:
            raise ValueError("capacity_wakeups must be boolean")
        inputs["capacity_wakeups"] = config["capacity_wakeups"]
    if nebius is not None:
        # A fleet packet (R6): every Nebius reference is checked read-only, then frozen.
        if not suite:
            raise ValueError("a Nebius placement needs a suite packet")
        staging_nebius.verify_inputs(nebius_cli or staging_nebius.nebius_cli, nebius)
        inputs["nebius"] = dict(nebius)
    if capacity.get("nebius_gpu"):
        if not r7_preflight:
            raise ValueError("R7 needs the approved bake's real-device preflight receipt")
        inputs["r7_preflight"] = r7_preflight
    for name, path in release["files"].items():
        inputs[f"{name}_sha256"] = release["artifacts"][path]
    for name, sha256 in release.get("source_provenance", {}).items():
        path = ROOT / name
        if digest(path) != sha256:
            raise ValueError(f"built source drift: {name}")
        paths.add(path)
    hours = 4 if suite else 3
    if capacity.get("nebius_h100_count") and not m0:
        hours = 2
    plan = {
        **release,
        "kind": "aws-staging-suite" if suite else "aws-staging-w0",
        "max_wall_clock_s": hours * 3600,
        "inputs": inputs,
        "sources": {str(path.relative_to(ROOT)): digest(path) for path in sorted(paths)},
    }
    if m0:
        plan["plan31_m0"] = True
    if "plan28_copy_reuse" in config:
        if not suite:
            raise ValueError("copy reuse controls require a suite packet")
        plan["plan28_copy_reuse"] = dict(config["plan28_copy_reuse"])
    if "plan29_remote_build" in config:
        if not suite:
            raise ValueError("remote build controls require a suite packet")
        from remote_build import validate_gpu_controls, validate_image_controls

        plan["plan29_remote_build"] = dict(config["plan29_remote_build"])
        plan["plan29_build_ami_manifest"] = config.get("plan29_build_ami_manifest")
        validate_image_controls(plan, gpu="plan29_remote_build_gpu" in config)
        if "plan29_remote_build_gpu" in config:
            plan["plan29_remote_build_gpu"] = dict(config["plan29_remote_build_gpu"])
            validate_gpu_controls(plan, assets)
    elif "plan29_remote_build_gpu" in config:
        raise ValueError("remote GPU delivery requires the frozen build service and AMI")
    if capacity_experiment is not None:
        if not suite:
            raise ValueError("Capacity controls require a suite packet")
        plan["plan28_capacity"] = capacity_experiment
    plan["plan_sha256"] = plan_digest(plan)
    if capacity.get("nebius_gpu"):
        plan.update(maximum_attempts=1, no_retries=True, budget=r7_budget(20))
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
    parser.add_argument("--worker-hourly-cost-micros", type=int)
    parser.add_argument(
        "--r7-preflight", type=Path, help="real-device receipt from the approved GPU bake"
    )
    parser.add_argument(
        "--capacity-controls",
        type=Path,
        help="Credential-free fixture/control template for the Plan 28 paired capacity workload",
    )
    capacity_args(parser)
    parser.add_argument(
        "--suite", action="store_true", help="a workload-suite packet (several workers, w1)"
    )
    parser.add_argument(
        "--nebius",
        type=Path,
        help="JSON of the Nebius placement's IDs, image and prices (R6 fleet; no secrets)",
    )
    args = parser.parse_args()
    if not temporary_aws_session():
        parser.error("load temporary AWS credentials in this terminal first")
    plan = freeze(
        json.loads(args.config.read_text()),
        args.artifacts.resolve(),
        subject=args.auth0_subject,
        operator_cidr=args.operator_cidr,
        cloud=Shell(),
        worker_hourly_cost_micros=args.worker_hourly_cost_micros,
        suite=args.suite,
        nebius=json.loads(args.nebius.read_text()) if args.nebius else None,
        r7_preflight=json.loads(args.r7_preflight.read_text()) if args.r7_preflight else None,
        capacity_experiment=json.loads(args.capacity_controls.read_text())
        if args.capacity_controls
        else None,
        **{
            key: vars(args)[key]
            for key in (
                "standard_vcpus",
                "gateway_count",
                "service_type",
                "relay_type",
                "builder_type",
                "worker_type",
                "worker_count",
                "nebius_gpu",
                "nebius_gpu_count",
            )
        },
    )
    fd = os.open(args.out, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600)
    with os.fdopen(fd, "w") as output:
        json.dump(plan, output, indent=2)
        output.write("\n")
    print(f"Frozen W0 packet {plan['plan_sha256']} at {args.out}")


if __name__ == "__main__":
    main()
